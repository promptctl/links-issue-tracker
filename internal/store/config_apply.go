package store

import (
	"context"
	"database/sql"
	"errors"
	"io"

	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// configAppliesSchema is the schema version whose migration creates the
// config_applies table (00012_config_applies.sql). A store recorded below it
// holds no applies: an open that does not migrate (a sync session, a
// maintenance open) can read one.
const configAppliesSchema = 12

// ApplyConfig records the apply storage.ConfigApplyOf decides against the
// config in force this write reads, inside the write, so two applies decided
// against one config cannot both land.
func (s *Store) ApplyConfig(ctx context.Context, in storage.ApplyConfigInput) (model.ConfigApplied, error) {
	holds, err := s.holdsApplies(ctx)
	if err != nil {
		return model.ConfigApplied{}, err
	}
	var applied model.ConfigApplied
	err = s.withMutation(ctx, "apply project config", func(ctx context.Context, tx *sql.Tx) error {
		held, err := appliesInForce(ctx, tx, holds)
		if err != nil {
			return err
		}
		apply, err := storage.ConfigApplyOf(held, in)
		if err != nil {
			return err
		}
		apply.ID = model.ID("cfg-" + uuid.NewString())
		apply.CreatedAt = s.clock.Now()
		applied = model.ConfigApplied{Apply: apply}
		return insertRecord(ctx, tx, model.ConfigApplies(), apply)
	})
	if err != nil {
		return model.ConfigApplied{}, err
	}
	return applied, nil
}

// ConfigInForce is the config this store's decisions run on now.
func (s *Store) ConfigInForce(ctx context.Context) (model.ConfigInForce, error) {
	holds, err := s.holdsApplies(ctx)
	if err != nil {
		return nil, err
	}
	return appliesInForce(ctx, s.db, holds)
}

// holdsApplies is whether this store's recorded schema holds applies: its
// version's to say, never a missing table's error. It reads through the
// store's one connection, so it runs before a write's transaction takes it;
// the version cannot move under this open's hold, since a migration takes the
// hold exclusively. [LAW:types-are-the-program]
func (s *Store) holdsApplies(ctx context.Context) (bool, error) {
	version, err := s.recordedMigrationVersion(ctx)
	if err != nil {
		return false, err
	}
	return version >= configAppliesSchema, nil
}

// appliesInForce is the config in force q reads in a store that holds applies
// as holds says.
func appliesInForce(ctx context.Context, q rowQueryer, holds bool) (model.ConfigInForce, error) {
	if !holds {
		return model.ConfigPredatesApplies{}, nil
	}
	applies, err := recordsWhere(ctx, q, model.ConfigApplies(), "")
	if err != nil {
		return nil, err
	}
	return model.InForce(applies), nil
}

// PeekConfigInForce reads the config in force of the workspace at doltRootDir
// without migrating it and without waiting: a holder rebuilding the directory
// refuses it at once (ErrWorkspaceBusy). It is for the readers that must
// answer whatever state the store is in — the quickstart guidance, the
// snapshot prune. A store behind the applies migration reads as predating
// them, and a store `lit init` has not created yet holds no apply, so the
// defaults are in force.
func PeekConfigInForce(ctx context.Context, env environ.Env, stderr io.Writer, doltRootDir string, workspaceID string) (_ model.ConfigInForce, err error) {
	if err := validateOpenArgs(doltRootDir, workspaceID); err != nil {
		return nil, err
	}
	if err := requireInitializedWorkspace(doltRootDir); errors.Is(err, ErrWorkspaceNotInitialized) {
		return model.ConfigDefaults{}, nil
	}
	release, err := holdLiveStore(ctx, stderr, env.Deadlines(), doltRootDir, refuseHeld)
	if err != nil {
		return nil, err
	}
	s, err := openStoreConnection(ctx, env, stderr, doltRootDir, workspaceID, engineRead)
	if err != nil {
		return nil, errors.Join(err, release())
	}
	s.releaseWorkspaceLock = release
	defer func() { err = errors.Join(err, s.Close()) }()
	return s.ConfigInForce(ctx)
}
