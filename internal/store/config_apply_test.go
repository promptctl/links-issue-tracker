package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// belowApplies is the schema version just below the migration that holds
// applies.
func belowApplies(t testing.TB) int64 {
	t.Helper()
	registry, err := migrations.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	holding, err := registry.VersionOf(configAppliesMigration)
	if err != nil {
		t.Fatal(err)
	}
	return holding - 1
}

// A store recorded below the applies migration, as an open that does not
// migrate reads it, holds no applies: its config in force says its schema
// predates them, which its version decides, not the missing table.
func TestAStoreBelowTheAppliesMigrationPredatesApplies(t *testing.T) {
	t.Parallel()
	st, _, err := openAtVersion(context.Background(), migratedDoltDir(t), migrations.FS, belowApplies(t))
	if st != nil {
		t.Cleanup(func() { _ = st.Close() })
	}
	if err != nil {
		t.Fatal(err)
	}
	held, err := st.ConfigInForce(context.Background())
	if err != nil {
		t.Fatalf("ConfigInForce() error = %v", err)
	}
	if held != (model.ConfigPredatesApplies{}) {
		t.Fatalf("ConfigInForce() = %#v, want the schema to predate applies", held)
	}
}

// The peek reads the config in force of a store it neither migrates nor
// waits for: applies where the schema holds them, a schema that predates
// them left where it is, and a directory being rebuilt refused at once.
func TestPeekConfigInForceNeitherMigratesNorWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a store that holds applies", func(t *testing.T) {
		dir := migratedDoltDir(t)
		st, err := Open(ctx, testEnv(), testStderr(), dir, "test-workspace-id")
		if err != nil {
			t.Fatal(err)
		}
		content, faults := config.Check([]byte("[snapshot]\nretention_budget = 2\n"))
		if faults != nil {
			t.Fatal(faults)
		}
		applied, _, err := st.ApplyConfig(ctx, storage.ApplyConfigInput{Content: content, By: "ada", Against: model.ConfigDefaults{}})
		if err != nil {
			t.Fatalf("ApplyConfig() error = %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		held, err := PeekConfigInForce(ctx, testEnv(), testStderr(), dir, "test-workspace-id")
		if err != nil || !model.SameInForce(held, applied) {
			t.Fatalf("PeekConfigInForce() = %#v, %v; want the apply", held, err)
		}
	})

	t.Run("a schema that predates applies stays where it is", func(t *testing.T) {
		dir := migratedDoltDir(t)
		st, _, err := openAtVersion(ctx, dir, migrations.FS, belowApplies(t))
		if err == nil {
			err = st.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		held, err := PeekConfigInForce(ctx, testEnv(), testStderr(), dir, "test-workspace-id")
		if err != nil || held != (model.ConfigPredatesApplies{}) {
			t.Fatalf("PeekConfigInForce() = %#v, %v; want the schema to predate applies", held, err)
		}
		if held, err = PeekConfigInForce(ctx, testEnv(), testStderr(), dir, "test-workspace-id"); err != nil || held != (model.ConfigPredatesApplies{}) {
			t.Fatalf("a second PeekConfigInForce() = %#v, %v; want the peek to have migrated nothing", held, err)
		}
	})

	t.Run("a store not created yet", func(t *testing.T) {
		held, err := PeekConfigInForce(ctx, testEnv(), testStderr(), filepath.Join(t.TempDir(), "dolt"), "test-workspace-id")
		if err != nil || held != (model.ConfigDefaults{}) {
			t.Fatalf("PeekConfigInForce() = %#v, %v; want the defaults", held, err)
		}
	})

	t.Run("a directory being rebuilt", func(t *testing.T) {
		dir := migratedDoltDir(t)
		release, err := LockWorkspaceExclusive(ctx, testStderr(), testEnv().Deadlines(), dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = release() })
		if _, err := PeekConfigInForce(ctx, testEnv(), testStderr(), dir, "test-workspace-id"); !errors.Is(err, ErrWorkspaceBusy) {
			t.Fatalf("PeekConfigInForce() error = %v, want ErrWorkspaceBusy at once", err)
		}
	})
}
