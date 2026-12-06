package store

import (
	"context"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// A store recorded below the applies migration, as an open that does not
// migrate reads it, holds no applies: its config in force says its schema
// predates them, which its version decides, not the missing table.
func TestAStoreBelowTheAppliesMigrationPredatesApplies(t *testing.T) {
	t.Parallel()
	st, _, err := openAtVersion(context.Background(), migratedDoltDir(t), migrations.FS, configAppliesSchema-1)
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
