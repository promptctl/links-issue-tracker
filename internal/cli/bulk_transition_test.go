package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// bulkFailures runs a bulk transition and returns its unlanded items' errors by
// id and the run's reason, failing the test unless some item did not land.
func bulkFailures(t *testing.T, h readyTestHarness, stdout io.Writer, spec transitionSpec, args ...string) (map[model.ID]error, commandReason) {
	t.Helper()
	err := runLeaf(t, bulkTransitionLeaf(spec)(), h.ctx, stdout, h.ap, args)
	var bulk BulkError
	if !errors.As(err, &bulk) {
		t.Fatalf("bulk %s %v error = %v (%T), want a BulkError", spec.name, args, err, err)
	}
	if got := ExitCode(err); got == ExitOK {
		t.Fatalf("bulk %s ExitCode = %d, want non-zero", spec.name, got)
	}
	failed := map[model.ID]error{}
	for _, f := range bulk.Unlanded {
		failed[f.IssueID] = f.Err
	}
	return failed, commandErrorReason(err)
}

// The ticket's acceptance, on a ticket `lit open` refuses: an archived one. A
// ticket already open is no refusal, since a same-state transition is a no-op
// for `lit open` too.
func TestBulkOpenReopensTheRestAndFailsTheTicketOpenRefuses(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("epic"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "epic"})
	child := func(title string) model.ID {
		return h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: epic.ID}).ID
	}
	first, archived, second := child("first"), child("archived"), child("second")
	for _, id := range []model.ID{first, archived, second} {
		h.applyAction(id, model.Done{}, "")
	}
	h.applyAction(archived, model.Archive{}, "")
	single := h.runTransitionErr(archived, openSpec)
	if single == nil {
		t.Fatalf("lit open on archived %s succeeded; the test needs a ticket it refuses", archived)
	}

	var out bytes.Buffer
	failed, _ := bulkFailures(t, h, &out, openSpec, "--ids", model.JoinIDs([]model.ID{first, archived, second}, ","))

	if len(failed) != 1 || failed[archived] == nil {
		t.Fatalf("failures = %v, want exactly %s", failed, archived)
	}
	if failed[archived].Error() != single.Error() {
		t.Errorf("bulk open's error for %s = %q, want lit open's %q", archived, failed[archived], single)
	}
	if want := first.Raw() + " ok\n" + second.Raw() + " ok\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	for _, id := range []model.ID{first, second} {
		if got := h.issueDetail(id).StatusValue(); got != "open" {
			t.Errorf("%s status = %s, want open", id, got)
		}
	}
}

// Every bulk transition refuses what its single verb refuses, with the single
// verb's error and reason: on a container, and on frozen work.
func TestBulkTransitionsRefuseWhatTheSingleVerbRefusesInItsWords(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "bulk-parity-sess")
	for _, spec := range []transitionSpec{startSpec, doneSpec, closeSpec, openSpec} {
		for _, target := range []string{"epic", "archived"} {
			t.Run(spec.name+"/"+target, func(t *testing.T) {
				t.Parallel()
				h := newReadyTestHarness(t)
				id := h.epicFixture(1, 0)
				if target == "archived" {
					id = h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("frozen"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: id}).ID
					h.applyAction(id, model.Archive{}, "")
				}
				single := h.runTransitionErr(id, spec, actionFlags[spec.name]...)
				if single == nil {
					t.Fatalf("lit %s on the %s succeeded; the test needs a refusal", spec.name, target)
				}
				failed, reason := bulkFailures(t, h, io.Discard, spec, append([]string{"--ids", id.Raw()}, actionFlags[spec.name]...)...)
				got := failed[id]
				if got == nil {
					t.Fatalf("bulk %s failures = %v, want %s", spec.name, failed, id)
				}
				if want := commandErrorReason(single); reason != want {
					t.Errorf("bulk %s reason = %s, want lit %s's %s", spec.name, reason, spec.name, want)
				}
				if got.Error() != single.Error() || reflect.TypeOf(got) != reflect.TypeOf(single) {
					t.Errorf("bulk %s error = %q (%T), want lit %s's %q (%T)", spec.name, got, got, spec.name, single, single)
				}
			})
		}
	}
}

// Bulk start runs start's takeover gate on every item: a lane another
// checkout holds is refused without --take, the other items still start, and
// --take takes it.
func TestBulkStartRefusesAHeldLaneUnlessTaken(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "bulk-start-sess")
	h := newReadyTestHarness(t)
	held := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("held epic"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "epic"})
	// taken ranks ahead of theirs, so no open lane-mate blocks its start; the
	// lane is held all the same, through theirs.
	taken := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("taken"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: held.ID})
	theirs := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("theirs"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: held.ID})
	free := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("free"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: h.epicFixture(0, 0)})
	h.asCheckout("otherstream01")
	h.transition(theirs.ID, model.Start{Assignee: "other"})
	h.asCheckout(h.ap.Stream.Value())

	var out bytes.Buffer
	failed, _ := bulkFailures(t, h, &out, startSpec, "--ids", taken.ID.Raw()+","+free.ID.Raw())
	var refusal takeoverUnconfirmedError
	if len(failed) != 1 || !errors.As(failed[taken.ID], &refusal) {
		t.Fatalf("failures = %v, want only %s, refused by the takeover gate", failed, taken.ID)
	}
	if !strings.Contains(out.String(), free.ID.Raw()+" ok\n") || strings.Contains(out.String(), taken.ID.Raw()) {
		t.Errorf("stdout = %q, want %s ok and no mention of %s", out.String(), free.ID, taken.ID)
	}
	if got := h.issueDetail(taken.ID).StatusValue(); got != "open" {
		t.Errorf("%s status = %s after a refused takeover, want open", taken.ID, got)
	}

	out.Reset()
	if err := runLeaf(t, bulkTransitionLeaf(startSpec)(), h.ctx, &out, h.ap, []string{"--ids", taken.ID.Raw(), "--take"}); err != nil {
		t.Fatalf("bulk start --take error = %v", err)
	}
	if got := h.issueDetail(taken.ID).StatusValue(); got != "plan" {
		t.Errorf("%s status = %s after --take, want plan", taken.ID, got)
	}
}

// Each bulk item's facts land on its own bulk.items entry, in id order, and
// none of them on the event itself, where the last item would replace the
// others'.
func TestBulkMoveRecordsEachItemsFactsOnItsOwnEntry(t *testing.T) {
	t.Parallel()
	h := newReadyTestHarness(t)
	recorder := telemetry.Begin(telemetry.Event{})
	h.ctx = telemetry.With(h.ctx, recorder)
	epic := h.epicFixture(0, 0)
	planning := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("planning"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: epic}).ID
	building := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("building"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: epic}).ID
	h.transition(planning, model.Start{Assignee: "agent"})
	h.transition(building, model.Start{Assignee: "agent"})
	h.transition(building, model.Move{To: "impl"})
	const missing = "test-missing"

	// runLeaf's phases under this test's own recorder, which runLeaf would
	// replace with a fresh one.
	var out bytes.Buffer
	move := bulkTransitionLeaf(moveSpec)()
	positional, err := parseLeaf(h.ctx, move, []string{"--to", "impl", "--ids", planning.Raw() + "," + building.Raw() + "," + missing}, dirInvocation(t, t.TempDir(), &out, &out, nil))
	if err != nil {
		t.Fatalf("parse bulk move error = %v", err)
	}
	if err := move.work(h.ctx, dirInvocation(t, t.TempDir(), &out, &out, nil), h.ap, positional); err == nil {
		t.Fatalf("bulk move with %s returned nil, want its failure", missing)
	}

	// A move's notice prints as `lit move` prints it, ahead of the item's ok
	// line.
	notice := "status: plan → impl\n"
	if n, ok := strings.Index(out.String(), notice), strings.Index(out.String(), planning.Raw()+" ok\n"); n < 0 || ok < 0 || n > ok {
		t.Errorf("stdout = %q, want %q ahead of %q", out.String(), notice, planning.Raw()+" ok")
	}

	ev := writtenEvent(t, recorder.Finish(telemetry.End{}))
	if _, leaked := ev.Facts["move.from"]; leaked {
		t.Errorf("event facts carry move.from = %v; each item's belongs on its own entry", ev.Facts["move.from"])
	}
	type item struct {
		id     string
		from   any
		failed bool
	}
	var got []item
	for _, raw := range ev.Occurrences["bulk.items"] {
		entry := raw.(map[string]any)
		facts := entry["bulk.item.facts"].(map[string]any)
		got = append(got, item{id: entry["bulk.item.id"].(string), from: facts["move.from"], failed: entry["bulk.item.error"] != nil})
	}
	want := []item{
		{id: planning.Raw(), from: "plan"},
		{id: building.Raw(), from: "impl"},
		{id: missing, from: nil, failed: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bulk.items = %+v, want %+v", got, want)
	}
}

// applyRefusingStore is a store whose every Apply fails with err, for a write
// that passes every gate ahead of it and then does not land.
type applyRefusingStore struct {
	storage.Store
	err error
}

func (s applyRefusingStore) Apply(context.Context, model.ID, storage.ChangePlan) (storage.Applied, error) {
	return storage.Applied{}, s.err
}

// The takeover line is what a landed start owes: a --take whose start then
// fails at Apply prints none, and the same start landing prints it ahead of
// its ok line.
func TestBulkStartTakeAnnouncesOnlyATakeoverThatLanded(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "bulk-start-sess")
	h := newReadyTestHarness(t)
	held := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("held epic"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "epic"})
	// taken ranks ahead of theirs, so no open lane-mate blocks its start; the
	// lane is held all the same, through theirs.
	taken := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("taken"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: held.ID})
	theirs := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("theirs"), Lane: storage.DefaultLane, Topic: "bulk", IssueType: "task", ParentID: held.ID})
	h.asCheckout("otherstream01")
	h.transition(theirs.ID, model.Start{Assignee: "other"})
	h.asCheckout(h.ap.Stream.Value())
	const takeover = " — taking over (--take)\n"

	live := h.ap.Store
	refusal := errors.New("store refused the write")
	h.ap.Store = applyRefusingStore{Store: live, err: refusal}
	var out bytes.Buffer
	failed, _ := bulkFailures(t, h, &out, startSpec, "--ids", taken.ID.Raw(), "--take")
	if !errors.Is(failed[taken.ID], refusal) {
		t.Fatalf("failures = %v, want %s failed with %v", failed, taken.ID, refusal)
	}
	if strings.Contains(out.String(), takeover) {
		t.Errorf("stdout = %q, want no takeover line for a start that did not land", out.String())
	}

	h.ap.Store = live
	out.Reset()
	if err := runLeaf(t, bulkTransitionLeaf(startSpec)(), h.ctx, &out, h.ap, []string{"--ids", taken.ID.Raw(), "--take"}); err != nil {
		t.Fatalf("bulk start --take error = %v", err)
	}
	if line, ok := strings.Index(out.String(), takeover), strings.Index(out.String(), taken.ID.Raw()+" ok\n"); line < 0 || ok < 0 || line > ok {
		t.Errorf("stdout = %q, want the takeover line ahead of %s ok", out.String(), taken.ID)
	}
}

// recordedItemError declares facts and counts about itself, as a store's
// typed errors do.
type recordedItemError struct{}

func (recordedItemError) Error() string { return "refused, with a record" }

func (recordedItemError) EventRecord() (map[string]any, map[string]int) {
	return map[string]any{"item.decision": "refused"}, map[string]int{"item.tries": 2}
}

// A failed item's entry carries what its error declared about itself, as a
// failed single command's event does, wrapped or not.
func TestBulkItemEntryCarriesWhatItsErrorDeclared(t *testing.T) {
	t.Parallel()
	recorder := telemetry.Begin(telemetry.Event{})
	ctx := telemetry.With(context.Background(), recorder)
	err := runBulkOver(ctx, io.Discard, []model.ID{"a"}, func(context.Context, model.ID) (string, error) {
		return "", fmt.Errorf("apply: %w", recordedItemError{})
	})
	var bulk BulkError
	if !errors.As(err, &bulk) {
		t.Fatalf("runBulkOver error = %v (%T), want a BulkError", err, err)
	}
	entry := recorder.Finish(telemetry.End{}).Occurrences["bulk.items"][0].(map[string]any)
	facts, counts := entry["bulk.item.facts"].(map[string]any), entry["bulk.item.counts"].(map[string]int)
	if facts["item.decision"] != "refused" || counts["item.tries"] != 2 {
		t.Errorf("entry facts = %v, counts = %v, want the error's item.decision=refused and item.tries=2", facts, counts)
	}
}

// failingWriter takes the first took bytes of a write and refuses the rest
// with err.
type failingWriter struct {
	took int
	err  error
}

func (w failingWriter) Write(p []byte) (int, error) { return min(w.took, len(p)), w.err }

// A stdout that refuses a landed item's report stops the run there, and the
// run still reports what it collected before it: the item refused ahead of
// the stop, the landed item whose report was lost (never as a failure to
// re-run), and the ids it never reached. It is a partial failure, whose
// remediation forbids re-running what landed, never command_failed's retry.
func TestBulkStoppedByStdoutReportsWhatItCollected(t *testing.T) {
	t.Parallel()
	recorder := telemetry.Begin(telemetry.Event{})
	ctx := telemetry.With(context.Background(), recorder)
	closed := errors.New("stdout closed")
	refused := model.ValidationError{Message: "refused"}
	err := runBulkOver(ctx, failingWriter{err: closed}, []model.ID{"a", "b", "c"}, func(_ context.Context, issueID model.ID) (string, error) {
		if issueID == "a" {
			return "", refused
		}
		return "claim transferred: x -> y\n", nil
	})
	var bulk BulkError
	if !errors.As(err, &bulk) {
		t.Fatalf("runBulkOver error = %v (%T), want a BulkError", err, err)
	}
	if len(bulk.Unlanded) != 1 || bulk.Unlanded[0].IssueID != "a" {
		t.Errorf("Unlanded = %+v, want only a", bulk.Unlanded)
	}
	if bulk.Stopped == nil || bulk.Stopped.IssueID != "b" || !errors.Is(bulk.Stopped.Err, closed) || !slices.Equal(bulk.Stopped.NotRun, []model.ID{"c"}) {
		t.Fatalf("Stopped = %+v, want b's report refused with %v and c not run", bulk.Stopped, closed)
	}
	if reason := commandErrorReason(err); reason != reasonBulkPartialFailure {
		t.Errorf("reason = %s, want %s", reason, reasonBulkPartialFailure)
	}
	for _, want := range []string{"2 of 3 item(s) did not land", "a (validation_refused): refused. b landed", `b landed and stdout did not print "claim transferred: x -> y\nb ok\n" of its report, which stopped the run before c: stdout closed`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message = %q, want it to contain %q", err.Error(), want)
		}
	}
	ev := recorder.Finish(telemetry.End{})
	if notRun, _ := ev.Facts["bulk.not_run"].([]string); !slices.Equal(notRun, []string{"c"}) {
		t.Errorf("bulk.not_run = %#v, want [c]", ev.Facts["bulk.not_run"])
	}
	var reportErrors []any
	for _, raw := range ev.Occurrences["bulk.items"] {
		entry := raw.(map[string]any)
		reportErrors = append(reportErrors, entry["bulk.item.id"], derefText(entry["bulk.item.report_error"]))
	}
	if want := []any{"a", "", "b", "stdout closed"}; !slices.Equal(reportErrors, want) {
		t.Errorf("bulk.items (id, report_error) = %v, want %v", reportErrors, want)
	}
}

// A run whose last report is refused landed every item, and still fails as a
// partial failure: re-running it would apply every item again. Its message
// lists no item as not landed and says where it stopped in a sentence of its
// own, and its event lists no id as not run.
func TestBulkStoppedAtItsLastReportIsAPartialFailure(t *testing.T) {
	t.Parallel()
	recorder := telemetry.Begin(telemetry.Event{})
	ctx := telemetry.With(context.Background(), recorder)
	err := runBulkOver(ctx, failingWriter{err: errors.New("stdout closed")}, []model.ID{"a"}, func(context.Context, model.ID) (string, error) {
		return "", nil
	})
	if reason := commandErrorReason(err); reason != reasonBulkPartialFailure {
		t.Errorf("runBulkOver error = %v, reason %s, want %s", err, reason, reasonBulkPartialFailure)
	}
	if want := `bulk operation: 0 of 1 item(s) did not land. a landed and stdout did not print "a ok\n" of its report, which stopped the run: stdout closed`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if notRun, ok := recorder.Finish(telemetry.End{}).Facts["bulk.not_run"].([]string); !ok || notRun == nil || len(notRun) != 0 {
		t.Errorf("bulk.not_run = %#v (recorded %t), want a recorded []", notRun, ok)
	}
}

// A stdout that takes part of a landed item's report before refusing the
// rest leaves on stderr only the part it did not print: the two together are
// the whole report, and nothing stdout printed is called refused.
func TestBulkStoppedMidReportCarriesOnlyWhatStdoutDidNotPrint(t *testing.T) {
	t.Parallel()
	ctx := telemetry.With(context.Background(), telemetry.Begin(telemetry.Event{}))
	err := runBulkOver(ctx, failingWriter{took: 2, err: errors.New("no space")}, []model.ID{"ab"}, func(context.Context, model.ID) (string, error) {
		return "", nil
	})
	var bulk BulkError
	if !errors.As(err, &bulk) || bulk.Stopped == nil || bulk.Stopped.Unprinted != " ok\n" {
		t.Fatalf("runBulkOver error = %+v, want a stop whose Unprinted is %q", err, " ok\n")
	}
}

// derefText reads a telemetry.ErrorText value, "" for a nil one.
func derefText(v any) string {
	if text, ok := v.(*string); ok && text != nil {
		return *text
	}
	return ""
}

// Start's usage line names --take, singly and in bulk: it is the flag a
// refused takeover tells the caller to pass.
func TestStartUsageNamesTake(t *testing.T) {
	t.Parallel()
	for name, usage := range map[string]string{
		"lit start":      transitionLeaf(startSpec).usage,
		"lit bulk start": bulkTransitionLeaf(startSpec)().usage,
	} {
		if !strings.Contains(usage, "[--take]") {
			t.Errorf("%s usage = %q, want it to name [--take]", name, usage)
		}
	}
}

// runBulkRecorded runs `lit bulk <spec.name>` over ids, resolved through the
// bulk family's own row, under a recorder of the test's own; it requires every
// item to land and returns the run's bulk.items entries as (id, error) pairs.
func runBulkRecorded(t *testing.T, h readyTestHarness, spec transitionSpec, ids []model.ID) [][2]any {
	t.Helper()
	row, err := bulkFamily.resolve(underInvocation(h.ctx), []string{spec.name})
	if err != nil {
		t.Fatalf("lit bulk %s does not resolve: %v", spec.name, err)
	}
	var out bytes.Buffer
	ev, err := recordLeaf(row.declare(), h.ctx, dirInvocation(t, t.TempDir(), &out, &out, nil), h.ap, []string{"--ids", model.JoinIDs(ids, ",")})
	if err != nil {
		t.Fatalf("bulk %s error = %v", spec.name, err)
	}
	if want := model.JoinIDs(ids, " ok\n") + " ok\n"; out.String() != want {
		t.Errorf("bulk %s stdout = %q, want %q", spec.name, out.String(), want)
	}
	var items [][2]any
	for _, raw := range writtenEvent(t, ev).Occurrences["bulk.items"] {
		entry := raw.(map[string]any)
		items = append(items, [2]any{entry["bulk.item.id"], entry["bulk.item.error"]})
	}
	return items
}

// The ticket's acceptance: a batch moved out of the flow by bulk archive or
// bulk delete comes back to its exact prior state through the inverse bulk
// verb, whether each live ticket was open, in progress or done, with its
// labels, edges and comments. Each run leaves one clean bulk.items entry per
// ticket. A live batch only: delete
// drops an archived ticket's archive stamp, so restore lands it live
// (lifecycle.Retain).
func TestBulkRetentionVerbsRoundTripTheirInverse(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		out, back transitionSpec
		away      func(model.Retention) bool
	}{
		{archiveSpec, unarchiveSpec, func(r model.Retention) bool { _, ok := r.(model.Archived); return ok }},
		{deleteSpec, restoreSpec, func(r model.Retention) bool { _, ok := r.(model.Deleted); return ok }},
	} {
		t.Run(pair.out.name+"/"+pair.back.name, func(t *testing.T) {
			t.Parallel()
			h := newReadyTestHarness(t)
			ids := h.bulkTickets(3)
			h.setLabels(ids[0], "keep")
			if _, err := h.ap.Store.AddRelation(h.ctx, storage.AddRelationInput{SrcID: ids[0], DstID: ids[1], Type: model.RelRelatedTo, CreatedBy: "ada"}); err != nil {
				t.Fatalf("AddRelation error = %v", err)
			}
			note, err := model.ParseCommentBody("kept through the round trip")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.ap.Store.AddComment(h.ctx, storage.AddCommentInput{IssueID: ids[2], Body: note, CreatedBy: "ada"}); err != nil {
				t.Fatalf("AddComment error = %v", err)
			}
			h.applyAction(ids[1], model.Start{Assignee: "ada"}, "")
			h.applyAction(ids[2], model.Done{}, "")
			state := func(id model.ID) model.IssueDetail {
				t.Helper()
				d, err := h.ap.Store.GetIssueDetail(h.ctx, id)
				if err != nil {
					t.Fatalf("GetIssueDetail(%q) error = %v", id, err)
				}
				return model.IssueDetail{Issue: d.Issue, Relations: d.Relations, Comments: d.Comments}
			}
			prior := map[model.ID]model.IssueDetail{}
			for _, id := range ids {
				prior[id] = state(id)
			}
			if len(prior[ids[0]].Relations) == 0 || len(prior[ids[2]].Comments) == 0 {
				t.Fatalf("fixture details = %+v; the round trip needs an edge and a comment to keep", prior)
			}
			wantItems := make([][2]any, len(ids))
			for i, id := range ids {
				wantItems[i] = [2]any{id.Raw(), nil}
			}

			if got := runBulkRecorded(t, h, pair.out, ids); !reflect.DeepEqual(got, wantItems) {
				t.Errorf("bulk %s bulk.items = %v, want %v", pair.out.name, got, wantItems)
			}
			for _, id := range ids {
				if r := h.issueDetail(id).Retention(); !pair.away(r) {
					t.Fatalf("after bulk %s, %s retention = %#v", pair.out.name, id, r)
				}
			}
			if got := runBulkRecorded(t, h, pair.back, ids); !reflect.DeepEqual(got, wantItems) {
				t.Errorf("bulk %s bulk.items = %v, want %v", pair.back.name, got, wantItems)
			}
			for _, id := range ids {
				got := state(id)
				// The round trip is two writes, so the write clock moved; every
				// other field is the ticket's state and must be what it was.
				got.Issue.UpdatedAt = prior[id].Issue.UpdatedAt
				if !reflect.DeepEqual(got, prior[id]) {
					t.Errorf("%s after bulk %s then bulk %s = %+v, want %+v", id, pair.out.name, pair.back.name, got, prior[id])
				}
			}
		})
	}
}

// Each retention verb in bulk answers every ticket its single verb will not
// move — one the verb refuses, and one already where the verb would put it —
// with the single verb's error and the ticket untouched, and the other ticket
// in the run still lands. The run, in which the other ticket landed, answers as
// a partial failure, never with the stuck ticket's reason alone: an exit 6
// would claim it changed nothing.
// The rows are every cell of lifecycle.Retain that does not move.
func TestBulkRetentionVerbsAnswerEachTicketTheyCannotMoveAsTheSingleVerbDoes(t *testing.T) {
	t.Parallel()
	type retention struct {
		name string
		via  []model.Action // from a new live ticket
	}
	var (
		live     = retention{"live", nil}
		archived = retention{"archived", []model.Action{model.Archive{}}}
		deleted  = retention{"deleted", []model.Action{model.Delete{}}}
	)
	for _, tc := range []struct {
		spec         transitionSpec
		stuck, moves retention // one ticket where the verb will not move it, the other where it does
	}{
		{archiveSpec, archived, live},
		{archiveSpec, deleted, live},
		{unarchiveSpec, live, archived},
		{unarchiveSpec, deleted, archived},
		{deleteSpec, deleted, live},
		{restoreSpec, live, deleted},
		{restoreSpec, archived, deleted},
	} {
		t.Run(tc.spec.name+"/"+tc.stuck.name, func(t *testing.T) {
			t.Parallel()
			h := newReadyTestHarness(t)
			ids := h.bulkTickets(2)
			stuck, landed := ids[0], ids[1]
			for _, a := range tc.stuck.via {
				h.applyAction(stuck, a, "")
			}
			for _, a := range tc.moves.via {
				h.applyAction(landed, a, "")
			}
			single := h.runTransitionErr(stuck, tc.spec)
			if single == nil {
				t.Fatalf("lit %s on %s succeeded; the test needs a ticket it does not move", tc.spec.name, stuck)
			}
			before := h.issueDetail(stuck)
			var out bytes.Buffer
			failed, reason := bulkFailures(t, h, &out, tc.spec, "--ids", stuck.Raw()+","+landed.Raw())
			if reason != reasonBulkPartialFailure {
				t.Errorf("bulk %s reason = %s (exit %d), want bulk_partial_failure: %s landed", tc.spec.name, reason, reason.exit, landed)
			}
			if after := h.issueDetail(stuck); !reflect.DeepEqual(after, before) {
				t.Errorf("bulk %s wrote %s it did not move: %+v, was %+v", tc.spec.name, stuck, after, before)
			}
			if len(failed) != 1 || failed[stuck] == nil {
				t.Fatalf("bulk %s failures = %v, want exactly %s", tc.spec.name, failed, stuck)
			}
			if got := failed[stuck]; got.Error() != single.Error() || reflect.TypeOf(got) != reflect.TypeOf(single) {
				t.Errorf("bulk %s error = %q (%T), want lit %s's %q (%T)", tc.spec.name, got, got, tc.spec.name, single, single)
			}
			if want := landed.Raw() + " ok\n"; out.String() != want {
				t.Errorf("bulk %s stdout = %q, want %q", tc.spec.name, out.String(), want)
			}
		})
	}
}
