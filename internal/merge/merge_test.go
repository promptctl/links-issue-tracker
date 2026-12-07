package merge

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func issueWithStatus(t *testing.T, issue model.Issue, status model.StatusName) model.Issue {
	t.Helper()
	hydrated, err := model.HydrateStatus(issue, model.StatusView{Value: status}, model.DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	return hydrated
}

// defaultRule is the status rule of a merge on the default set with no side's
// status history deciding.
var defaultRule = statusRule{set: model.DefaultStatuses()}

// mustThreeWay is ThreeWay, failing the test when the merge cannot run.
func mustThreeWay(t *testing.T, records model.Registry, base, local, remote model.Export) MergeResult {
	t.Helper()
	result, err := ThreeWay(records, base, local, remote)
	if err != nil {
		t.Fatalf("ThreeWay() error = %v", err)
	}
	return result
}

// jsonRoundTripIssue is issue marshaled inside a current export and decoded
// back, the one path an issue decodes by.
func jsonRoundTripIssue(t *testing.T, issue model.Issue) model.Issue {
	t.Helper()
	data, err := json.Marshal(model.Export{Version: model.ExportVersion, Issues: []model.Issue{issue}})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var decoded model.Export
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	return decoded.Issues[0]
}

func TestThreeWayEmitsProsePendingForConcurrentTitleRewrite(t *testing.T) {
	base := model.Export{Issues: []model.Issue{issueWithStatus(t, model.Issue{ID: "i1", Title: "issue", Priority: 0, IssueType: "task", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}, "open")}}
	local := model.Export{Issues: append([]model.Issue(nil), base.Issues...)}
	remote := model.Export{Issues: append([]model.Issue(nil), base.Issues...)}
	local.Issues[0].Title = "local-change"
	remote.Issues[0].Title = "remote-change"

	result := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(result.Pending) != 1 {
		t.Fatalf("pending = %#v", result.Pending)
	}
	got := result.Pending[0]
	if got.IssueID != "i1" || got.Field != ProseTitle {
		t.Fatalf("pending ref = %#v", got)
	}
	if got.Base != "issue" || got.Ours != "local-change" || got.Theirs != "remote-change" {
		t.Fatalf("pending texts = %#v", got)
	}
}

// TestThreeWayEmptyBaseUnionsUnrelatedSides pins the load-bearing insight combine relies
// on: with an EMPTY base (no common ancestor), ThreeWay degrades to a two-way union — every
// id on only one side is taken from it, and an id on BOTH is field-resolved with no base. It
// is the whole mechanism of `lit sync reconcile combine`, proven here at the pure boundary.
func TestThreeWayEmptyBaseUnionsUnrelatedSides(t *testing.T) {
	now := time.Now().UTC()
	mk := func(id model.ID, title string) model.Issue {
		return issueWithStatus(t, model.Issue{ID: id, Title: model.Text(title), IssueType: "task", CreatedAt: now, UpdatedAt: now}, "open")
	}
	local := model.Export{WorkspaceID: "wsB", Issues: []model.Issue{mk("only-local", "L"), mk("shared", "from-B")}}
	remote := model.Export{WorkspaceID: "wsA", Issues: []model.Issue{mk("only-remote", "R"), mk("shared", "from-A")}}

	result := mustThreeWay(t, model.Declared(), model.Export{}, local, remote)
	settled := provisional(t, result)

	// The union carries every unique id AND the shared id — nothing dropped.
	got := map[model.ID]bool{}
	for _, issue := range settled.Issues {
		got[issue.ID] = true
	}
	for _, want := range []model.ID{"only-local", "only-remote", "shared"} {
		if !got[want] {
			t.Errorf("union missing %q: %+v", want, settled.Issues)
		}
	}
	// The shared id's title diverged with no base, so it is held for the agent — never picked.
	if len(result.Pending) != 1 {
		t.Fatalf("pending = %#v, want exactly the shared title held", result.Pending)
	}
	p := result.Pending[0]
	if p.IssueID != "shared" || p.Field != ProseTitle || p.Base != "" || p.Ours != "from-B" || p.Theirs != "from-A" {
		t.Fatalf("held prose = %#v, want shared/title with empty base and both sides' text", p)
	}
}

func TestThreeWayComparesJSONUnmarshaledEpicData(t *testing.T) {
	now := time.Now().UTC()
	hydratedEpic, err := model.HydrateAllOf(model.Issue{
		ID:        "epic-1",
		Title:     "base",
		IssueType: "epic",
		CreatedAt: now,
		UpdatedAt: now,
	}, nil)
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	baseIssue := jsonRoundTripIssue(t, hydratedEpic)
	base := model.Export{Issues: []model.Issue{baseIssue}}
	local := model.Export{Issues: []model.Issue{baseIssue}}
	remote := model.Export{Issues: []model.Issue{baseIssue}}
	remote.Issues[0].Title = "remote"

	result := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(result.Pending) != 0 {
		t.Fatalf("unexpected pending = %#v", result.Pending)
	}
	if len(provisional(t, result).Issues) != 1 || provisional(t, result).Issues[0].Title != "remote" {
		t.Fatalf("merged issues = %#v, want remote title", provisional(t, result).Issues)
	}
}

func TestIssueEqualTreatsNilAndEmptyLabelsAsEquivalent(t *testing.T) {
	now := time.Now().UTC()
	base := issueWithStatus(t, model.Issue{ID: "i1", Title: "label test", Priority: 0, IssueType: "task", CreatedAt: now, UpdatedAt: now}, "open")
	withNil := base
	withNil.Labels = nil
	withEmpty := base
	withEmpty.Labels = model.Texts([]string{})
	if !issueEqual(&withNil, &withEmpty) {
		t.Fatalf("issueEqual(nil, []) = false; nil and empty Labels must compare equal so JSON wire round-trip drift does not synthesize spurious changes")
	}
}

// issueClosedWith builds a closed leaf that is byte-for-byte identical across
// calls except for its resolution — fixed timestamps keep the resolution the
// ONLY varying field, so a detected change can only be the resolution divergence.
func issueClosedWith(t *testing.T, id model.ID, closedAt time.Time, resolution model.Resolution) model.Issue {
	t.Helper()
	fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	res := resolution
	hydrated, err := model.HydrateStatus(
		model.Issue{ID: id, Title: model.Text(id), Priority: 0, IssueType: "task", CreatedAt: fixed, UpdatedAt: fixed},
		model.StatusView{Value: "closed", ClosedAt: &closedAt, Resolution: &res},
		model.DefaultStatuses(),
	)
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	return hydrated
}

// A side that re-closes an already-closed ticket with a DIFFERENT resolution
// (status stays closed, same closed_at) has genuinely moved the row. The
// change-gate must detect it, or ThreeWay routes the side through the
// "unchanged" branch and the new resolution is silently dropped.
func TestIssueChangedDetectsResolutionOnlyDivergence(t *testing.T) {
	closedAt := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	base := issueClosedWith(t, "i1", closedAt, model.ResolutionWontfix)
	reResolved := issueClosedWith(t, "i1", closedAt, model.ResolutionDuplicate)
	if !issueChanged(&base, &reResolved) {
		t.Fatalf("issueChanged = false for a resolution-only re-close (wontfix -> duplicate); the edit would be dropped on sync")
	}
}

func TestThreeWayPreservesResolutionOnlyReClose(t *testing.T) {
	closedAt := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	baseIssue := issueClosedWith(t, "i1", closedAt, model.ResolutionWontfix)
	base := model.Export{WorkspaceID: "ws", Issues: []model.Issue{baseIssue}}
	// remote leaves the ticket exactly as base; local re-closes with a new reason.
	remote := model.Export{WorkspaceID: "ws", Issues: []model.Issue{baseIssue}}
	local := model.Export{WorkspaceID: "ws", Issues: []model.Issue{issueClosedWith(t, "i1", closedAt, model.ResolutionDuplicate)}}

	result := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(result.Pending) != 0 {
		t.Fatalf("unexpected pending = %#v", result.Pending)
	}
	issues := provisional(t, result).Issues
	if len(issues) != 1 {
		t.Fatalf("issues = %#v", issues)
	}
	got := issues[0].ResolutionValue()
	if got == nil || *got != model.ResolutionDuplicate {
		t.Fatalf("merged resolution = %v, want duplicate; the lone-side resolution edit must survive the merge", got)
	}
}

func TestThreeWayMergesNonConflictingIssueChanges(t *testing.T) {
	now := time.Now().UTC()
	base := model.Export{
		WorkspaceID: "ws",
		Issues: []model.Issue{
			issueWithStatus(t, model.Issue{ID: "i1", Title: "one", Priority: 0, IssueType: "task", CreatedAt: now, UpdatedAt: now}, "open"),
			issueWithStatus(t, model.Issue{ID: "i2", Title: "two", Priority: 0, IssueType: "task", CreatedAt: now, UpdatedAt: now}, "open"),
		},
	}
	local := model.Export{WorkspaceID: base.WorkspaceID, Issues: append([]model.Issue(nil), base.Issues...)}
	local.Issues[0].Title = "local i1"
	remote := model.Export{WorkspaceID: base.WorkspaceID, Issues: append([]model.Issue(nil), base.Issues...)}
	remote.Issues[1].Title = "remote i2"

	result := mustThreeWay(t, model.Declared(), base, local, remote)
	if len(result.Pending) != 0 {
		t.Fatalf("unexpected pending = %#v", result.Pending)
	}
	if len(provisional(t, result).Issues) != 2 {
		t.Fatalf("issues = %#v", provisional(t, result).Issues)
	}
	merged := map[model.ID]string{}
	for _, issue := range provisional(t, result).Issues {
		merged[issue.ID] = issue.Title.Raw()
	}
	if merged["i1"] != "local i1" || merged["i2"] != "remote i2" {
		t.Fatalf("merged titles = %#v", merged)
	}
}

// provisional unwraps a merge whose export the test expects to be reachable. A
// merge holding an id collision hands out none, so the unwrap is where a fixture
// that accidentally collided fails loudly instead of asserting on a zero export.
func provisional(t *testing.T, r MergeResult) model.Export {
	t.Helper()
	export, ok := r.Provisional()
	if !ok {
		t.Fatalf("Provisional() ok=false; fixture collided on %#v", r.Collisions)
	}
	return export
}
