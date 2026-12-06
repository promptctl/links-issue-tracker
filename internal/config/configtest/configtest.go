// Package configtest holds the fixtures through which a test in any package
// gets the project config it runs under: as checked content, or put in force
// in a store.
package configtest

import (
	"context"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Project is toml as a project config this lit can run on, handed as a value:
// no file is written or read, and no store or git repository is asked. Empty
// toml is a project config that sets nothing, so the built-in defaults (under
// the global layer) are in force.
//
// [LAW:one-source-of-truth] a test that holds its config as a value reaches
// it here, and one that runs a store under a config puts it in force with
// Apply, so a change to how the project config reaches a command is an edit
// here and in no test file. A test in which lit runs end to end commits and
// applies the checkout's file through the CLI's end-to-end helper instead.
func Project(t testing.TB, toml string) config.Checked {
	t.Helper()
	checked, faults := config.Check([]byte(toml))
	if faults != nil {
		t.Fatalf("project config %q: %v", toml, faults)
	}
	return checked
}

// Apply puts toml in force in st, over whatever config st holds in force.
func Apply(t testing.TB, st storage.ConfigStore, toml string) {
	t.Helper()
	ctx := context.Background()
	over, err := st.ConfigInForce(ctx)
	if err != nil {
		t.Fatalf("read the config in force: %v", err)
	}
	if _, _, err := st.ApplyConfig(ctx, storage.ApplyConfigInput{Content: Project(t, toml), By: "test", Against: over}); err != nil {
		t.Fatalf("apply project config %q: %v", toml, err)
	}
}

// ApplyFromNewerLit puts content in force in st as an apply that a newer lit
// made and a sync or import landed: content this lit's Check refuses, which
// no apply through this lit can write. It lands through the whole-store
// import, the path such an apply really arrives by.
func ApplyFromNewerLit(t testing.TB, st storage.Store, content string) {
	t.Helper()
	ctx := context.Background()
	importer, err := storage.Import.Of(st)
	if err != nil {
		t.Fatalf("the store takes no import: %v", err)
	}
	export, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("export the store: %v", err)
	}
	export.ConfigApplies = append(export.ConfigApplies, model.ConfigApply{
		ID: "cfg-newer-lit", Content: content, CreatedAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), CreatedBy: "a newer lit",
	})
	if _, err := importer.ReplaceFromExport(ctx, export); err != nil {
		t.Fatalf("import the newer lit's apply: %v", err)
	}
}
