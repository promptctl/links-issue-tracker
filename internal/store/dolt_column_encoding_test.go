package store

import (
	"context"
	"testing"

	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	"github.com/dolthub/dolt/go/libraries/doltcore/ref"
	"github.com/dolthub/dolt/go/libraries/doltcore/schema"
	"github.com/dolthub/dolt/go/store/val"
)

// Every column a store's migrations create is one a Dolt that predates
// adaptive encoding reads: no table holds an adaptive-encoded column, whose
// schema marker such a Dolt refuses. The store holds string columns, so the
// check reads columns adaptive encoding would have taken.
func TestNoColumnAStoreCreatesIsAdaptiveEncoded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := migratedDoltDir(t)
	st, err := Open(ctx, testEnv(), testStderr(), root, "test-workspace-id")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	ddb, err := openCloneChunkStore(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer ddb.Close()
	head, err := ddb.ResolveCommitRef(ctx, ref.NewBranchRef("master"))
	if err != nil {
		t.Fatalf("resolve master: %v", err)
	}
	value, err := head.GetRootValue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names, err := value.GetTableNames(ctx, doltdb.DefaultSchemaName, false)
	if err != nil {
		t.Fatal(err)
	}
	textColumns := 0
	for _, name := range names {
		table, ok, err := value.GetTable(ctx, doltdb.TableName{Name: name})
		if err != nil || !ok {
			t.Fatalf("read table %s: found %v, %v", name, ok, err)
		}
		sch, err := table.GetSchema(ctx)
		if err != nil {
			t.Fatalf("read the schema of %s: %v", name, err)
		}
		if err := sch.GetAllCols().Iter(func(_ uint64, col schema.Column) (bool, error) {
			switch enc := col.TypeInfo.Encoding(); {
			case val.IsAdaptiveEncoding(enc):
				t.Errorf("%s.%s is adaptive-encoded (%v): a Dolt that predates adaptive encoding cannot read %s", name, col.Name, enc, name)
			case enc == val.StringAddrEnc:
				textColumns++
			}
			return false, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if textColumns == 0 {
		t.Fatalf("no table among %v holds a TEXT column, so the check read no column adaptive encoding would have taken", names)
	}
}
