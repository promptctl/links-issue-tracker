package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

var snapshotsFamily = commandFamily[wsSubcommand]{
	usage: "usage: lit snapshots <new|list|restore> ...",
	subcommands: []subcommandRow[wsSubcommand]{
		{name: "new", payload: wsSubcommand{declare: snapshotsNewLeaf}},
		{name: "list", payload: wsSubcommand{declare: snapshotsListLeaf}},
		{name: "restore", payload: wsSubcommand{declare: snapshotsRestoreLeaf}},
	},
}

// isUserSnapshotName reports whether name is a user snapshot (i.e. produced
// by `lit snapshots new`): every snapshot lit did not take on its own, so the
// user budget never collects a recovery point a migration, reconcile or
// downgrade took. [LAW:one-source-of-truth] The automatic kinds are the
// store's one list; a new kind joins it there and is excluded here unchanged.
func isUserSnapshotName(name string) bool {
	return !store.IsAutomaticSnapshotName(name)
}

// withCommitLock acquires the path-based commit lock used by Store mutations
// so a clone/restore can't interleave with concurrent writes from `lit update`
// or any other in-process mutation. Routes through store.LockCommitPath so the
// lock primitive stays single-source.
//
// Reader-vs-rotator exclusion is owned by the workspace lock (shared holds
// for directory readers, exclusive for rotators — the contract and its
// callers live at store/workspace_lock.go); this commit lock remains the
// writer-vs-writer gate only.
func withCommitLock(ctx context.Context, stderr io.Writer, d deadline.Deadlines, ws workspace.Info, fn func() error) (err error) {
	release, err := store.LockCommitPath(ctx, stderr, d, ws.DatabasePath)
	if err != nil {
		// The snapshots family has no handler-level trace writer, so unlike
		// the mutation family's mid-command commit contention this acquisition
		// would otherwise leave no durable record: stamp it like the rest of
		// the family's acquisition suite. Acquisition only — fn's own errors
		// pass through below untouched.
		return markEngineOpenContention(err, ws)
	}
	// [LAW:single-enforcer] store.SettleCommitLockRelease owns how a release
	// failure combines with fn's outcome — joined beside a failure, demoted to
	// loud stderr after a durable success — so both withCommitLock spellings
	// settle by one rule.
	defer func() {
		err = store.SettleCommitLockRelease(stderr, err, release())
	}()
	return fn()
}

func snapshotsNewLeaf() wsLeaf {
	fs := newCobraFlagSet("snapshots new")
	label := fs.String("label", "", "Optional human-readable label appended to the snapshot name")
	// [LAW:no-silent-failure] A stray positional here is a misfired intent: the
	// sibling `snapshots restore` takes its argument positionally, so
	// `snapshots new nightly` is a natural typo for `--label nightly`, and
	// accepting it would mint an unlabeled snapshot the operator then cannot find
	// by the name they thought they gave it. The refusal is parseLeaf's, and
	// the sentence it prints names --label. It carries its own line anyway: the
	// v1 specification quotes this exact message, and the docclaims gate holds
	// the code to what the chapter says ships. [LAW:one-source-of-truth]
	return wsLeaf{fs: fs, positionals: 0, usage: "usage: lit snapshots new [--label <text>]", work: func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
		// The config is read before the take, from the store without migrating
		// it or waiting on its hold, so neither the read nor the prune waits
		// behind a holder rebuilding the store. The read opens the store, and
		// the open is the one check that knows the store holds its manifest's
		// root. A snapshot is a recovery point: a copy of a store whose journal
		// lost that root would list as the newest one and put the damage back
		// on restore, so that store is refused and nothing is copied. Any
		// other failure to read the config leaves the copy a good recovery
		// point, and only the prune, which decides on the config, is skipped.
		// [LAW:no-ambient-temporal-coupling] [LAW:no-silent-failure]
		read := peekConfig(ctx, inv, ws)
		recordConfig(ctx, inv.Stderr, inv.Env, read)
		cfg, cfgErr := read.run()
		var rootMissing store.StoreRootMissingError
		if errors.As(cfgErr, &rootMissing) {
			return cfgErr
		}
		snap, err := takeUserSnapshot(ctx, inv.Stderr, inv.Env.Deadlines(), ws, strings.TrimSpace(*label))
		// The record prints the moment it exists — before the prune, and even
		// beside a failure that landed after the take (a lock release, the
		// retention prune). [FRAMING:representation] the snapshot is durable and
		// listed from the instant Take returned; a non-zero exit that hides its
		// name sends the operator retrying into a duplicate of a snapshot they
		// already have.
		if snap.Name != "" {
			telemetry.Set(ctx, "snapshots.left_out", snap.LeftOut)
			if _, printErr := fmt.Fprintf(inv.Stdout, "%s %s\n", snap.Name, snap.Path); printErr != nil {
				err = errors.Join(err, printErr)
			}
		}
		if err != nil {
			return err
		}
		if cfgErr != nil {
			return fmt.Errorf("%s was taken; snapshots were not pruned: %w", snap.Name, cfgErr)
		}
		// Prune runs after the workspace hold is released: it deletes only aged
		// snapshot directories under the storage dir and never reads the Dolt
		// directory, so a multi-gigabyte RemoveAll must not keep rotators
		// refusing workspace-busy (their exclusive acquisition is one-attempt).
		// The commit lock still serializes it against concurrent snapshot
		// producers.
		//
		// [LAW:single-enforcer] User-snapshot retention bounds *user* snapshots
		// only; lit's automatic recovery snapshots share the directory but are
		// retired by the store's size-ceiling rule (pruneAutomaticSnapshots).
		// Without the kind filter, `lit snapshots new` could evict a recovery
		// snapshot a migration, reconcile or downgrade is depending on.
		return withCommitLock(ctx, inv.Stderr, inv.Env.Deadlines(), ws, func() error {
			return dbsnapshot.PruneMatching(ws.DatabasePath, cfg.Snapshot.RetentionBudget, isUserSnapshotName)
		})
	}}
}

// takeUserSnapshot brackets the Dolt-directory copy in exactly the holds the
// copy needs and releases them at return, so the caller's housekeeping never
// extends the exclusion window past the last directory read.
func takeUserSnapshot(ctx context.Context, stderr io.Writer, d deadline.Deadlines, ws workspace.Info, label string) (snap dbsnapshot.Taken, err error) {
	err = withDoltDirectoryHeld(ctx, stderr, d, ws, func() error {
		s, err := dbsnapshot.Take(ctx, stderr, ws.DatabasePath, label)
		if err != nil {
			return err
		}
		snap = s
		return nil
	})
	// snap is populated exactly when Take succeeded, so a failure that landed
	// after the take (the lock releases) travels beside the record of the
	// durable snapshot it did not undo, never in place of it.
	// [LAW:no-silent-failure]
	return snap, err
}

// withDoltDirectoryHeld runs fn with the Dolt directory held the way a
// file-by-file copy of it needs — the snapshot copy, and the on-change mirror's
// clone — and releases every hold at return.
//
// [LAW:single-enforcer] The copy reads the Dolt directory file by file — the
// same kind of actor as an open Store — so it takes the same shared workspace
// hold every Store open takes, then Dolt's own journal lock, then the commit
// lock: the workspace→LOCK→commit order package store's doc declares. The
// three holds own, in turn: rotator exclusion (an adopt/restore's exclusive
// hold never meets the commit lock), engine-lifecycle exclusion (a write
// open's journal crash-recovery after an unclean kill runs truncate/fsync;
// under the hold a write open fails fast after its bounded retry, and a read
// open, read-only by contract, writes nothing held or not), and writer
// serialization. One home for that sequence, so the second copier cannot
// take two of the three and call it held.
func withDoltDirectoryHeld(ctx context.Context, stderr io.Writer, d deadline.Deadlines, ws workspace.Info, fn func() error) (err error) {
	// These direct acquisitions are open boundaries like any Store open, so
	// holder contention is stamped for Run's dispatch trace exactly as
	// runWithApp stamps app.Open.
	releaseWorkspace, err := store.LockWorkspaceShared(ctx, stderr, d, ws.DatabasePath)
	if err != nil {
		return markEngineOpenContention(err, ws)
	}
	// [LAW:no-silent-failure] Same release contract as runSnapshotsRestore: a
	// failed release can leave the workspace stuck busy for later commands,
	// so it surfaces via the named return alongside any error from fn.
	defer func() {
		if relErr := releaseWorkspace(); relErr != nil {
			err = errors.Join(err, relErr)
		}
	}()
	// Same post-lock ordering as every store open: only a marker checked
	// under the held workspace lock is binding (a live adopt holds the lock
	// exclusively, so reaching this line proves any marker present belongs
	// to a dead adopt). Without this check the copy would take condemned
	// residue as a good store.
	if err := store.PendingAdopt(ws.DatabasePath); err != nil {
		return err
	}
	releaseJournal, err := store.LockDoltJournalExclusive(ctx, stderr, d, ws.DatabasePath)
	if err != nil {
		return markEngineOpenContention(err, ws)
	}
	// LIFO under the workspace release above; a failed release surfaces the
	// same way. (The hold dies with the process regardless — kernel flock —
	// so a reported failure here is diagnostic, not a stuck workspace.)
	defer func() {
		if relErr := releaseJournal(); relErr != nil {
			err = errors.Join(err, relErr)
		}
	}()
	return withCommitLock(ctx, stderr, d, ws, fn)
}

func snapshotsListLeaf() wsLeaf {
	fs := newCobraFlagSet("snapshots list")
	return wsLeaf{fs: fs, positionals: 0, work: func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
		snapshots, err := dbsnapshot.List(ws.DatabasePath)
		if err != nil {
			return err
		}
		for _, snap := range snapshots {
			if _, err := fmt.Fprintf(inv.Stdout, "%s %s %s\n", snap.Name, snap.Created.Format("2006-01-02T15:04:05Z"), snap.Path); err != nil {
				return err
			}
		}
		return nil
	}}
}

func snapshotsRestoreLeaf() wsLeaf {
	fs := newCobraFlagSet("snapshots restore")
	const usage = "usage: lit snapshots restore <name>"
	return wsLeaf{fs: fs, positionals: 1, usage: usage, work: func(ctx context.Context, inv Invocation, ws workspace.Info, positional []string) error {
		if len(positional) != 1 {
			return UsageError{Message: usage}
		}
		name := strings.TrimSpace(positional[0])
		if name == "" {
			return UsageError{Message: usage}
		}
		// [LAW:single-enforcer] Exclusive workspace lock owns reader-vs-restore
		// exclusion; commit lock (held inside withCommitLock below) owns
		// writer-vs-restore exclusion. Both held while the Dolt directory is
		// rotated so no Store — open or about to open — can observe the rename.
		releaseWorkspace, err := store.LockWorkspaceExclusive(ctx, inv.Stderr, inv.Env.Deadlines(), ws.DatabasePath)
		if err != nil {
			// An open boundary like takeUserSnapshot's: stamp holder contention
			// for Run's dispatch trace.
			return markEngineOpenContention(err, ws)
		}
		// [LAW:no-silent-failure] A release failure is rare but real (e.g.
		// EBADF on a torn FD) and signals workspace-lock state the operator
		// needs to know about; surface it via the named return rather than
		// discarding. errors.Join keeps both observable — a release failure
		// matters whether or not the restore itself succeeded, because either
		// way it can leave the workspace stuck busy for subsequent commands.
		defer func() {
			if relErr := releaseWorkspace(); relErr != nil {
				err = errors.Join(err, relErr)
			}
		}()
		var rotated string
		restored := false
		err = withCommitLock(ctx, inv.Stderr, inv.Env.Deadlines(), ws, func() error {
			// rotated is captured even when Restore then fails: a non-empty path
			// beside an error means the pre-restore directory was already moved
			// aside (Restore's install step failed after its rotation step), and
			// that path is the operator's only pointer to their displaced data.
			r, restoreErr := dbsnapshot.Restore(ws.DatabasePath, name)
			rotated = r
			restored = restoreErr == nil
			return restoreErr
		})
		if !restored && rotated != "" {
			err = fmt.Errorf("the pre-restore database directory was moved aside to %s before this failure and holds the workspace's data: %w", rotated, err)
		}
		// The record prints the moment the restore is durable, even beside a
		// failure that lands after it (the workspace release joined in the defer
		// above). [FRAMING:representation] the snapshot was consumed and the old
		// directory moved the instant Restore returned; an error exit that hides
		// the record sends the operator retrying a name that now reports missing,
		// with no pointer to the rotated-aside pre-restore directory.
		if restored {
			line := fmt.Sprintf("restored %s\n", name)
			if rotated != "" {
				line = fmt.Sprintf("restored %s rotated_to=%s\n", name, rotated)
			}
			if _, printErr := fmt.Fprint(inv.Stdout, line); printErr != nil {
				err = errors.Join(err, printErr)
			}
		}
		return err
	}}
}
