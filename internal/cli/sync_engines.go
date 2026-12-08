package cli

import (
	"context"
	"io"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// SyncEngineOpener opens the store engine a sync session or the compaction
// backstop runs on: the one at databasePath, in the hold mode names. It is a
// port the run is handed (Invocation.SyncEngines), as WorkerLauncher is:
// cmd/lit hands EmbeddedSyncEngines, and a test whose subject is what the cli
// does with a sync may hand an engine whose sync it scripts. It returns the
// engine whole, so every capability a caller needs is asked of that one value
// (openSyncEngineAt asks for sync, a reconcile for reconcile), and the
// capabilities of one open cannot come from two engines. Its one method is
// unexported, so every opener is this package's. [LAW:effects-at-boundaries]
// [LAW:one-source-of-truth]
type SyncEngineOpener interface {
	open(ctx context.Context, env environ.Env, stderr io.Writer, mode engine.Mode, databasePath, workspaceID string) (storage.Store, error)
}

// EmbeddedSyncEngines is the opener of lit's own engine, the embedded Dolt
// store (engine.Open).
func EmbeddedSyncEngines() SyncEngineOpener { return embeddedSyncEngines{} }

type embeddedSyncEngines struct{}

func (embeddedSyncEngines) open(ctx context.Context, env environ.Env, stderr io.Writer, mode engine.Mode, databasePath, workspaceID string) (storage.Store, error) {
	return engine.Open(ctx, env, stderr, mode, databasePath, workspaceID)
}
