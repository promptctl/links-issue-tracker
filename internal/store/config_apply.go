package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// configAppliesMigration names the migration that creates the
// config_applies table.
const configAppliesMigration = "config_applies"

// appliesStanding is where a store's schema stands toward applies, which is
// what its config in force is read from. An open that does not migrate (a
// sync session, a maintenance open, a peek) can meet any of the three.
type appliesStanding int

const (
	// appliesUnmigrated is a database no migration has run on: built by
	// EnsureDatabase and never opened to write. Nothing was ever applied to
	// it, so the defaults are in force.
	appliesUnmigrated appliesStanding = iota
	// appliesPredated is a schema below the applies migration: a pre-goose
	// store, or one goose recorded below it.
	appliesPredated
	// appliesHeld is a schema that holds config_applies, whose applies
	// decide.
	appliesHeld
)

// ApplyConfig records the apply storage.ConfigApplyOf decides against the
// config in force this write reads, and in the same write carries every ticket
// onto the statuses it puts in force (storage.SettleOnto), each move a settle
// event in that ticket's history, so no reader sees the apply beside a ticket
// in a status it renamed or removed, and two applies decided against one
// config cannot both land.
// [LAW:no-ambient-temporal-coupling] every read the write plans against — the
// store's schema standing, the config in force, the tickets, each moved
// ticket's lane family — runs under the one commit-lock hold the write lands
// in, on s.db before the tx opens, since the pool's one connection is the tx's
// once it does.
func (s *Store) ApplyConfig(ctx context.Context, in storage.ApplyConfigInput) (model.ConfigApplied, []model.StatusSettle, error) {
	var applied model.ConfigApplied
	var records []model.StatusSettle
	err := s.withCommitLock(ctx, func(ctx context.Context) error {
		standing, err := s.appliesStanding(ctx)
		if err != nil {
			return err
		}
		held, heads, err := appliesInForce(ctx, s.db, standing)
		if err != nil {
			return err
		}
		apply, err := storage.ConfigApplyOf(held, heads, in)
		if err != nil {
			return err
		}
		prior, err := held.Statuses()
		if err != nil {
			return err
		}
		next, err := model.StatusesOf(in.Content.Content())
		if err != nil {
			return err
		}
		leaves, err := s.ListIssues(ctx, storage.ListIssuesFilter{IncludeArchived: true, IncludeDeleted: true})
		if err != nil {
			return err
		}
		// Settled in id order, so two engines given one store write one history.
		slices.SortFunc(leaves, func(a, b model.Issue) int { return cmp.Compare(a.ID, b.ID) })
		settles, err := storage.SettleOnto(leaves, prior, next)
		if err != nil {
			return err
		}
		newest := make([]time.Time, len(settles))
		for i, settle := range settles {
			if newest[i], err = s.newestInLaneFamily(ctx, settle.After.ID); err != nil {
				return err
			}
		}
		stamps := s.stamps.StampEach(s.clock, newest)
		apply.ID = storage.NewConfigApplyID()
		apply.CreatedAt = s.clock.Now()
		reason := storage.ConfigApplySettleReason(apply.ID)
		actor := storage.Actor(in.By)
		if err := s.withMutation(ctx, "apply project config", func(ctx context.Context, tx *sql.Tx) error {
			if err := insertRecord(ctx, tx, model.ConfigApplies(), apply); err != nil {
				return err
			}
			for i, settle := range settles {
				if err := s.settleTx(ctx, tx, settle, stamps[i], reason, actor); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		applied = model.ConfigApplied{Apply: apply}
		records = make([]model.StatusSettle, 0, len(settles))
		for _, settle := range settles {
			records = append(records, settle.Record())
		}
		return nil
	})
	if err != nil {
		return model.ConfigApplied{}, nil, err
	}
	return applied, records, nil
}

// settleTx writes one ticket an apply carried: its status and close payload
// as they land, and the settle event recording the move, at instant at.
func (s *Store) settleTx(ctx context.Context, tx *sql.Tx, settle storage.Settle, at time.Time, reason, actor string) error {
	post := settle.After
	closedAt, resolution, redirectTarget := closeColumns(post)
	if _, err := tx.ExecContext(ctx, `UPDATE issues SET status_name = ?, closed_at = ?, resolution = ?, redirect_target = ?, updated_at = ? WHERE id = ?`,
		statusForStorage(post), closedAt, resolution, redirectTarget, at.Format(time.RFC3339Nano), post.ID); err != nil {
		return fmt.Errorf("settle the status of %s: %w", post.ID, err)
	}
	return s.recordEvent(ctx, tx, post.ID, string(model.ActionSettle), reason, actor, at, settle.Changes())
}

// ConfigInForce is the config this store's decisions run on now.
func (s *Store) ConfigInForce(ctx context.Context) (model.ConfigInForce, error) {
	standing, err := s.appliesStanding(ctx)
	if err != nil {
		return nil, err
	}
	held, _, err := appliesInForce(ctx, s.db, standing)
	return held, err
}

// appliesStanding is where this store's schema stands toward applies: its
// migration phase's and recorded version's to say, never a missing table's
// error. It reads through the store's one connection, so it runs before a
// write's transaction takes it; the schema cannot move under this open's
// hold, since a migration takes the hold exclusively.
// [LAW:types-are-the-program]
func (s *Store) appliesStanding(ctx context.Context) (appliesStanding, error) {
	phase, err := s.migrationPhase(ctx)
	if err != nil {
		return 0, err
	}
	switch phase {
	case phaseFresh:
		return appliesUnmigrated, nil
	case phaseAdopt:
		return appliesPredated, nil
	}
	version, err := s.recordedMigrationVersion(ctx)
	if err != nil {
		return 0, err
	}
	registry, err := migrations.Embedded()
	if err != nil {
		return 0, err
	}
	holding, err := registry.VersionOf(configAppliesMigration)
	if err != nil {
		return 0, err
	}
	if version < holding {
		return appliesPredated, nil
	}
	return appliesHeld, nil
}

// appliesInForce is the config in force q reads in a store whose schema
// stands toward applies as standing says, and the store's heads
// (model.ConfigHeads), none for a store that holds no applies.
func appliesInForce(ctx context.Context, q rowQueryer, standing appliesStanding) (model.ConfigInForce, []model.ConfigApply, error) {
	switch standing {
	case appliesUnmigrated:
		return model.ConfigDefaults{}, nil, nil
	case appliesPredated:
		return model.ConfigPredatesApplies{}, nil, nil
	}
	applies, err := recordsWhere(ctx, q, model.ConfigApplies(), "")
	if err != nil {
		return nil, nil, err
	}
	held, err := model.InForce(applies)
	return held, model.ConfigHeads(applies), err
}

// PeekConfigInForce reads the config in force of the workspace at doltRootDir
// without migrating it and without waiting: a holder rebuilding the directory
// refuses it at once (ErrWorkspaceBusy). It is for the readers that must
// answer whatever state the store is in — the quickstart guidance, the
// snapshot prune. A store behind the applies migration reads as predating
// them; a store `lit init` has not created yet, or one nothing has migrated,
// holds no apply, so the defaults are in force.
func PeekConfigInForce(ctx context.Context, env environ.Env, stderr io.Writer, doltRootDir string, workspaceID string) (_ model.ConfigInForce, err error) {
	if err := validateOpenArgs(doltRootDir, workspaceID); err != nil {
		return nil, err
	}
	switch err := requireInitializedWorkspace(doltRootDir); {
	case errors.Is(err, ErrWorkspaceNotInitialized):
		return model.ConfigDefaults{}, nil
	case err != nil:
		return nil, err
	}
	s, err := openInitialized(ctx, env, stderr, doltRootDir, workspaceID, engineRead, refuseHeld)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return s.ConfigInForce(ctx)
}

// statusesInForce is the status set the store's config in force puts in force,
// the set every read hydrates under and every write plans against. It reads
// through the store's one connection, so a write reads it under its hold and
// before its transaction, as it reads the rest of what it plans against.
func (s *Store) statusesInForce(ctx context.Context) (model.StatusSet, error) {
	held, err := s.ConfigInForce(ctx)
	if err != nil {
		return model.StatusSet{}, err
	}
	return held.Statuses()
}
