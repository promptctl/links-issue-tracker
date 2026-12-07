package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A remote this store holds no head of has no operability read: it is not
// ahead, and the reconcile does not refuse it.
func TestARemoteThisStoreHoldsNoHeadOfReadsNoVerdict(t *testing.T) {
	t.Parallel()
	op, err := (&Store{}).headOperability(context.Background(), unknownRemoteSchema())
	if err != nil {
		t.Fatalf("headOperability(unknown) error = %v", err)
	}
	if !sameOperability(op, storage.HeadOperability{}) {
		t.Fatalf("headOperability(unknown) = %+v, want the zero value", op)
	}
}

// A head whose verdict cannot be read is not judged: the settle gets the
// head's schema and the read's error, not an error of its own, so a landing
// still adopts the head. A reconcile onto it fails with that error, which a
// retry can clear, never with a refusal of the head's schema. A read cut off
// by its context is the failure here.
func TestAHeadWhoseVerdictCannotBeReadIsNotJudged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openIssueStore(t, ctx)
	ahead := st.schemaSupport().Max + 1
	head := remoteSchema{version: ahead, known: true, head: headCommit(t, ctx, st)}
	cut, cancel := context.WithCancel(ctx)
	cancel()
	op, err := st.headOperability(cut, head)
	if err != nil {
		t.Fatalf("headOperability(a read that fails) error = %v, want the failure beside the head's schema", err)
	}
	if _, readErr := op.Verdict(); op.Writable() || !errors.Is(readErr, context.Canceled) || op.SchemaAhead() != ahead {
		t.Fatalf("headOperability(a read that fails) = %+v, want a head at schema %d not judged, carrying the read's error", op, ahead)
	}
	refusal := refuseSchemaAhead(remoteName(t, "origin"), "main", op)
	var schemaAhead *RemoteSchemaAheadError
	if !errors.Is(refusal, context.Canceled) || errors.As(refusal, &schemaAhead) {
		t.Fatalf("refuseSchemaAhead(a head not judged) = %v, want the read's error and no schema refusal", refusal)
	}
}

// The operability a reconcile judges a remote head by is read AS OF that
// head, apart from the store as it stands: a commit whose minimum writer
// schema is above this binary's support is unwritable, and one that dropped a
// column or a table this binary reads is unreadable, whatever the live store
// holds, and a commit before them stays writable after they land. A commit
// that does not exist is an error, never a store that lacks every table.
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
	droppedColumn := step("a column this binary reads dropped", `ALTER TABLE issues DROP COLUMN work_plan`)
	droppedTable := step("a table this binary reads dropped", `DROP TABLE labels`)

	at := func(commit string) (storage.Operability, error) {
		t.Helper()
		r, err := atCommit(commit)
		if err != nil {
			t.Fatal(err)
		}
		return st.operability(ctx, r, max+1, max)
	}
	read := func(commit string) storage.Operability {
		t.Helper()
		op, err := at(commit)
		if err != nil {
			t.Fatalf("operability at %s: %v", commit, err)
		}
		return op
	}
	if op := read(before); !op.Writable() || op.MinWriterSchema != 0 || len(op.MissingShape) != 0 {
		t.Errorf("operability before = %+v, want writable with no minimum writer and the whole shape", op)
	}
	if op := read(lockedOut); op.Writable() || op.MinWriterSchema != max+1 || len(op.MissingShape) != 0 {
		t.Errorf("operability at the minimum writer row = %+v, want readable but unwritable at minimum writer %d", op, max+1)
	}
	if op := read(droppedColumn); op.Readable() || !slices.Equal(op.MissingShape, []string{"issues.work_plan"}) {
		t.Errorf("operability at the dropped column = %+v, want it to name issues.work_plan alone", op)
	}
	if op := read(droppedTable); op.Readable() || !slices.Equal(op.MissingShape, []string{"issues.work_plan", "labels"}) {
		t.Errorf("operability at the dropped table = %+v, want it to name issues.work_plan and labels", op)
	}
	missing := strings.Repeat("0", 32)
	if op, err := at(missing); err == nil {
		t.Errorf("operability at a commit that does not exist = %+v, want an error", op)
	}
}
