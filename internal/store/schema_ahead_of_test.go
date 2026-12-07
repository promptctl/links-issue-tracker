package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A remote head's verdict is the open's: a head above this binary's schema is
// ahead, and it is read-only exactly when this binary may not write it — its
// minimum writer schema is above this binary's support or unreadable, or its
// shape lacks what this binary writes. A newer head this binary may write is
// ahead and writable, which the reconcile replays onto. Its version alone
// never makes it read-only.
func TestARemoteHeadIsReadOnlyOnlyWhenThisBinaryMayNotWriteIt(t *testing.T) {
	t.Parallel()
	const max = 12
	head := func(version int64, op operability) remoteSchema {
		op.workspaceSchema, op.maxSupported = version, max
		return remoteSchema{version: version, known: true, op: op}
	}
	newer := func(minWriter int64, readOnly bool) storage.RemoteSchemaAhead {
		return storage.RemoteSchemaAhead{RemoteSchema: max + 1, BinarySupportedMax: max, MinWriterSchema: minWriter, ReadOnly: readOnly}
	}
	for _, tc := range []struct {
		name   string
		remote remoteSchema
		want   storage.RemoteSchemaAhead
	}{
		{"a remote this store holds no head of", unknownRemoteSchema(), storage.RemoteSchemaAhead{}},
		{"a head at this binary's schema", head(max, operability{}), storage.RemoteSchemaAhead{}},
		{"a head below this binary's schema", head(max-3, operability{}), storage.RemoteSchemaAhead{}},
		{"a newer head declaring no minimum writer", head(max+1, operability{}), newer(0, false)},
		{"a newer head whose minimum writer is this binary's schema", head(max+1, operability{minWriterSchema: max}), newer(max, false)},
		{"a newer head whose minimum writer is above this binary's schema", head(max+1, operability{minWriterSchema: max + 1}), newer(max+1, true)},
		{"a newer head whose minimum writer cannot be read", head(max+1, operability{minWriterSchemaErr: errors.New("not a version")}), newer(0, true)},
		{"a newer head lacking a column this binary writes", head(max+1, operability{missingShape: []string{"issues.title"}}), newer(0, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := schemaAheadOf(tc.remote); got != tc.want {
				t.Fatalf("schemaAheadOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The operability a reconcile judges a remote head by is read AS OF that
// head, apart from the store as it stands: a commit whose minimum writer
// schema is above this binary's support is unwritable, and one that dropped a
// column this binary writes is unreadable, whatever the live store holds, and
// a commit before either stays writable after both land.
func TestOperabilityIsReadAtTheCommitItJudges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	max := st.schemaSupport().Max
	step := func(message string, stmts ...string) string {
		t.Helper()
		for _, stmt := range stmts {
			if _, err := st.db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		if err := st.commitWorkingSet(ctx, message); err != nil {
			t.Fatalf("commit %q: %v", message, err)
		}
		return headCommit(t, ctx, st)
	}
	before := headCommit(t, ctx, st)
	lockedOut := step("a write rule this binary predates",
		fmt.Sprintf(`INSERT INTO meta (meta_key, meta_value) VALUES ('%s', '%d')`, minWriterSchemaKey, max+1))
	dropped := step("a column this binary writes dropped", `ALTER TABLE issues DROP COLUMN work_plan`)

	at := func(commit string) operability {
		t.Helper()
		r, err := atCommit(commit)
		if err != nil {
			t.Fatal(err)
		}
		op, err := st.operability(ctx, r, max+1, max)
		if err != nil {
			t.Fatalf("operability at %s: %v", commit, err)
		}
		return op
	}
	if op := at(before); !op.writable() || op.minWriterSchema != 0 || len(op.missingShape) != 0 {
		t.Errorf("operability before = %+v, want writable with no minimum writer and the whole shape", op)
	}
	if op := at(lockedOut); op.writable() || op.minWriterSchema != max+1 || len(op.missingShape) != 0 {
		t.Errorf("operability at the minimum writer row = %+v, want readable but unwritable at minimum writer %d", op, max+1)
	}
	if op := at(dropped); op.readable() || !slices.Contains(op.missingShape, "issues.work_plan") {
		t.Errorf("operability at the dropped column = %+v, want it to name issues.work_plan", op)
	}
}
