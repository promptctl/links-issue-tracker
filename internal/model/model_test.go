package model

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// hydratedIssue is issue as a leaf in status under the default set.
func hydratedIssue(t *testing.T, issue Issue, status StatusName) Issue {
	t.Helper()
	hydrated, err := HydrateStatus(issue, StatusView{Value: status}, DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	return hydrated
}

func mustStatesOf(t *testing.T, children ...Issue) []State {
	t.Helper()
	states, err := StatesOf(children...)
	if err != nil {
		t.Fatalf("StatesOf() error = %v", err)
	}
	return states
}

func TestApplyRefusesContainerForEveryAction(t *testing.T) {
	childA := hydratedIssue(t, Issue{ID: "a", IssueType: "task"}, "open")
	childB := hydratedIssue(t, Issue{ID: "b", IssueType: "task"}, "open")
	container, err := HydrateAllOf(Issue{ID: "epic", IssueType: "epic"}, mustStatesOf(t, childA, childB))
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	for _, tc := range []struct {
		action StatusAction
		target Category
	}{
		{Start{}, CategoryActive},
		{Done{}, CategoryFinished},
		{Close{Outcome: Wontfix{}}, CategoryFinished},
		{Reopen{}, CategoryNotStarted},
		{Move{To: "review"}, CategoryActive},
	} {
		_, err := container.Apply(tc.action, DefaultStatuses(), testAt)
		var refused ContainerActionError
		if !errors.As(err, &refused) {
			t.Fatalf("Apply(%s on epic) error = %v, want ContainerActionError", tc.action.Name(), err)
		}
		want := ContainerActionError{ID: "epic", Action: tc.action.Name(), Target: tc.target, Category: CategoryNotStarted, Progress: Progress{NotStarted: 2, Total: 2}}
		if refused != want {
			t.Errorf("Apply(%s on epic) = %#v, want %#v", tc.action.Name(), refused, want)
		}
	}
}

// A frozen leaf refuses every status action with one sentence that names its
// state and the thaw, and no action's verb: the sentence is compared whole
// across all four actions, so a verb spliced back in fails here.
func TestApplyRefusesFrozenLeafNamingTheThaw(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		retention Retention
		thaw      RetentionAction
		want      string
	}{
		{Archived{At: at}, Unarchive{}, "issue leaf is archived, so its status cannot change: run `lit unarchive leaf` first"},
		{Deleted{At: at}, Restore{}, "issue leaf is deleted, so its status cannot change: run `lit restore leaf` first"},
	} {
		for _, action := range []StatusAction{Start{}, Done{}, Close{Outcome: Wontfix{}}, Reopen{}} {
			leaf := hydratedIssue(t, Issue{ID: "leaf", IssueType: "task"}, "open")
			leaf.SetRetention(tc.retention)
			_, err := leaf.Apply(action, DefaultStatuses(), testAt)
			var frozen FrozenIssueError
			if !errors.As(err, &frozen) {
				t.Fatalf("Apply(%s on %T) error = %v, want FrozenIssueError", action.Name(), tc.retention, err)
			}
			if frozen.Thaw != tc.thaw {
				t.Errorf("Apply(%s on %T).Thaw = %#v, want %#v", action.Name(), tc.retention, frozen.Thaw, tc.thaw)
			}
			if err.Error() != tc.want {
				t.Errorf("Apply(%s on %T) error = %q, want %q", action.Name(), tc.retention, err.Error(), tc.want)
			}
			var refusal Refusal
			if !errors.As(err, &refusal) {
				t.Errorf("FrozenIssueError is not a Refusal, so the CLI would advise a retry that cannot succeed")
			}
		}
	}
}

// Unarchiving a container would not make any status action legal, so the
// container refusal must win: a frozen refusal there names a thaw that leads
// only to the next refusal.
func TestApplyOnFrozenContainerRefusesAsContainer(t *testing.T) {
	child := hydratedIssue(t, Issue{ID: "a", IssueType: "task"}, "open")
	container, err := HydrateAllOf(Issue{ID: "epic", IssueType: "epic"}, mustStatesOf(t, child))
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	container.SetRetention(Archived{At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	var containerErr ContainerActionError
	if _, err := container.Apply(Done{}, DefaultStatuses(), testAt); !errors.As(err, &containerErr) {
		t.Fatalf("Apply(done on archived epic) error = %v, want ContainerActionError", err)
	}
}

// TestApplyOnLeafLandsInTheVerbsCategory exercises (from, action) pairs on a
// hydrated leaf to confirm Issue.Apply obeys the category contract: the action
// decides the category the leaf lands in whatever it was in, a leaf already in
// that category keeps its status, and the set in force names the status
// entered. The custom set proves the verbs read categories, not default names.
func TestApplyOnLeafLandsInTheVerbsCategory(t *testing.T) {
	custom, err := NewStatusSet([]string{"todo", "icebox"}, []string{"doing", "qa"}, []string{"shipped", "dropped"}, nil)
	if err != nil {
		t.Fatalf("NewStatusSet() error = %v", err)
	}
	start, done, closeIt, reopen := Start{}, Done{}, Close{Outcome: Wontfix{}}, Reopen{}
	cases := []struct {
		set          StatusSet
		from         StatusName
		action       StatusAction
		wantStatus   StatusName
		wantCategory Category
	}{
		{DefaultStatuses(), "open", start, "plan", CategoryActive},
		{DefaultStatuses(), "open", done, "closed", CategoryFinished},
		{DefaultStatuses(), "open", reopen, "open", CategoryNotStarted},
		{DefaultStatuses(), "impl", start, "impl", CategoryActive},
		{DefaultStatuses(), "impl", closeIt, "closed", CategoryFinished},
		{DefaultStatuses(), "impl", reopen, "open", CategoryNotStarted},
		{DefaultStatuses(), "closed", start, "plan", CategoryActive},
		{DefaultStatuses(), "closed", done, "closed", CategoryFinished},
		{DefaultStatuses(), "closed", reopen, "open", CategoryNotStarted},
		{custom, "icebox", start, "doing", CategoryActive},
		{custom, "icebox", reopen, "icebox", CategoryNotStarted},
		{custom, "qa", done, "shipped", CategoryFinished},
		{custom, "dropped", reopen, "todo", CategoryNotStarted},
	}
	for _, tc := range cases {
		leaf, err := HydrateStatus(Issue{ID: "leaf", IssueType: "task"}, StatusView{Value: tc.from}, tc.set)
		if err != nil {
			t.Fatalf("HydrateStatus() error = %v", err)
		}
		next, err := leaf.Apply(tc.action, tc.set, testAt)
		if err != nil {
			t.Fatalf("Apply(%s on %q) error = %v, want success", tc.action.Name(), tc.from, err)
		}
		if next.StatusName() != tc.wantStatus || next.Category() != tc.wantCategory {
			t.Errorf("Apply(%s on %q) = %q (%s), want %q (%s)", tc.action.Name(), tc.from, next.StatusName(), next.Category(), tc.wantStatus, tc.wantCategory)
		}
	}
}

// TestApplyMoveOnLeafStaysInItsCategory pins Issue.Apply's move: inside the
// category it renames the status; across categories, or to a name the set
// lacks, it is refused with the error that says which.
func TestApplyMoveOnLeafStaysInItsCategory(t *testing.T) {
	leaf := hydratedIssue(t, Issue{ID: "leaf", IssueType: "task"}, "plan")
	moved, err := leaf.Apply(Move{To: "merge"}, DefaultStatuses(), testAt)
	if err != nil {
		t.Fatalf("Apply(move plan->merge) error = %v", err)
	}
	if moved.StatusName() != "merge" || moved.Category() != CategoryActive {
		t.Fatalf("Apply(move plan->merge) = %q (%s), want merge (active)", moved.StatusName(), moved.Category())
	}
	var across CategoryMoveError
	if _, err := leaf.Apply(Move{To: "closed"}, DefaultStatuses(), testAt); !errors.As(err, &across) {
		t.Fatalf("Apply(move plan->closed) error = %v, want CategoryMoveError", err)
	}
	var unknown UnknownStatusError
	if _, err := leaf.Apply(Move{To: "qa"}, DefaultStatuses(), testAt); !errors.As(err, &unknown) {
		t.Fatalf("Apply(move plan->qa) error = %v, want UnknownStatusError", err)
	}
}

// TestApplyRefusesAStartWhoseAssigneeNoFilterCanSelect: every assignee filter
// splits on commas, so a start by "Doe, J" is refused as a ValidationError
// (exit 3) naming the start, while the same name without the comma starts.
func TestApplyRefusesAStartWhoseAssigneeNoFilterCanSelect(t *testing.T) {
	leaf := hydratedIssue(t, Issue{ID: "leaf", IssueType: "task"}, "open")

	_, err := leaf.Apply(Start{Assignee: "Doe, J"}, DefaultStatuses(), testAt)
	var refused ValidationError
	if !errors.As(err, &refused) {
		t.Fatalf("Apply(start by %q) error = %v; want a ValidationError", "Doe, J", err)
	}
	if !strings.Contains(err.Error(), "a start assigns the issue to whoever starts it") {
		t.Errorf("Apply(start by %q) error = %q; want it to say the start is what assigns", "Doe, J", err)
	}
	if _, err := leaf.Apply(Start{Assignee: "Doe J"}, DefaultStatuses(), testAt); err != nil {
		t.Errorf("Apply(start by %q) error = %v; want success", "Doe J", err)
	}
}

// TestApplyCloseOutcomeSurfacesThroughResolutionValue pins the issue-level
// accessor chain for the payload threading: a Close's outcome, having traveled
// through the state machine into the closed leaf, must surface through
// Issue.ResolutionValue(); the neutral Done records none.
func TestApplyCloseOutcomeSurfacesThroughResolutionValue(t *testing.T) {
	leaf := hydratedIssue(t, Issue{ID: "leaf", IssueType: "task"}, "open")
	closed, err := leaf.Apply(Close{Outcome: Duplicate{Of: "links-abc1"}}, DefaultStatuses(), testAt)
	if err != nil {
		t.Fatalf("Apply(close duplicate) error = %v", err)
	}
	got := closed.ResolutionValue()
	if got == nil || *got != ResolutionDuplicate {
		t.Fatalf("ResolutionValue() after duplicate close = %v, want %q", got, ResolutionDuplicate)
	}

	done, err := hydratedIssue(t, Issue{ID: "leaf2", IssueType: "task"}, "plan").Apply(Done{}, DefaultStatuses(), testAt)
	if err != nil {
		t.Fatalf("Apply(done) error = %v", err)
	}
	if got := done.ResolutionValue(); got != nil {
		t.Fatalf("ResolutionValue() after done = %v, want nil — done records no resolution", got)
	}
}

func TestIssueJSONRoundTripEpicRequiresStoreHydration(t *testing.T) {
	epic, err := HydrateAllOf(Issue{
		ID:        "epic-1",
		Title:     "Container",
		IssueType: "epic",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, nil)
	if err != nil {
		t.Fatalf("HydrateAllOf() error = %v", err)
	}
	decoded := roundTripIssue(t, epic)
	if decoded.IssueType != "epic" {
		t.Fatalf("IssueType = %q, want epic", decoded.IssueType)
	}
	if !decoded.pendingHydration {
		t.Fatalf("decoded epic pendingHydration = false, want true")
	}
	if _, err := json.Marshal(decoded); err == nil || !strings.Contains(err.Error(), "requires store hydration") {
		t.Fatalf("Marshal(decoded epic) error = %v, want hydration error", err)
	}
}

func TestIssueJSONRoundTripLeafPreservesStatusFields(t *testing.T) {
	closedAt := time.Now().UTC()
	leaf, err := HydrateStatus(Issue{
		ID:        "task-1",
		Title:     "Leaf",
		IssueType: "task",
		Assignee:  "dev",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, StatusView{Value: "closed", ClosedAt: &closedAt}, DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	decoded := roundTripIssue(t, leaf)
	if decoded.StatusName() != "closed" || decoded.Category() != CategoryFinished {
		t.Fatalf("decoded status = %q (%s), want closed (finished)", decoded.StatusName(), decoded.Category())
	}
	if decoded.AssigneeValue() != "dev" {
		t.Fatalf("AssigneeValue() = %q, want dev", decoded.AssigneeValue())
	}
	if decoded.ClosedAtValue() == nil || !decoded.ClosedAtValue().Equal(closedAt) {
		t.Fatalf("ClosedAtValue() = %#v, want %s", decoded.ClosedAtValue(), closedAt)
	}
}

func TestIssueJSONRoundTripPreservesPrompt(t *testing.T) {
	leaf, err := HydrateStatus(Issue{
		ID:        "task-1",
		Title:     "Leaf with prompt",
		IssueType: "task",
		Prompt:    "Run the renderer headless and assert no NaNs.",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, StatusView{Value: "open"}, DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus() error = %v", err)
	}
	if decoded := roundTripIssue(t, leaf); decoded.Prompt != leaf.Prompt {
		t.Fatalf("decoded.Prompt = %q, want %q", decoded.Prompt, leaf.Prompt)
	}

	// Empty prompt should be omitted from the JSON wire shape entirely.
	bare, err := HydrateStatus(Issue{
		ID:        "task-2",
		Title:     "Leaf without prompt",
		IssueType: "task",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, StatusView{Value: "open"}, DefaultStatuses())
	if err != nil {
		t.Fatalf("HydrateStatus(bare) error = %v", err)
	}
	bareData, err := json.Marshal(bare)
	if err != nil {
		t.Fatalf("Marshal(bare) error = %v", err)
	}
	if strings.Contains(string(bareData), "\"prompt\"") {
		t.Fatalf("empty prompt leaked into JSON: %s", bareData)
	}
}

// roundTripIssue is issue marshaled inside a current export and decoded back,
// the one path an issue decodes by: a leaf reaches the status set it is
// resolved under there.
func roundTripIssue(t *testing.T, issue Issue) Issue {
	t.Helper()
	data, err := json.Marshal(Export{Version: ExportVersion, Issues: []Issue{issue}})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var decoded Export
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if len(decoded.Issues) != 1 {
		t.Fatalf("decoded export holds %d issues, want 1", len(decoded.Issues))
	}
	return decoded.Issues[0]
}

// One issue's JSON does not carry the config that decides its status's
// category, so decoding an issue alone is refused, and the same issue inside
// an export decodes under the export's statuses.
func TestIssueJSONDecodesOnlyInsideAnExport(t *testing.T) {
	payload := `{"id":"task-1","title":"Leaf","issue_type":"task","status":"review","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`
	var issue Issue
	if err := json.Unmarshal([]byte(payload), &issue); err == nil || !strings.Contains(err.Error(), "decodes only inside an export") {
		t.Fatalf("Unmarshal(issue alone) error = %v, want the refusal naming the export", err)
	}
	var export Export
	if err := json.Unmarshal([]byte(`{"version":7,"issues":[`+payload+`]}`), &export); err != nil {
		t.Fatalf("Unmarshal(export) error = %v", err)
	}
	if got := export.Issues[0]; got.StatusName() != "review" || got.Category() != CategoryActive {
		t.Fatalf("decoded leaf = %q (%s), want review (active)", got.StatusName(), got.Category())
	}
}

// Every leaf holds a status, and only a name a status could have: a leaf
// whose JSON carries none, an empty one, or one no status could be named is a
// damaged record, and decoding refuses it.
func TestIssueJSONRejectsLeafWithoutAStatusName(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{``, "a leaf without a status field"},
		{`"status":"",`, "must be lowercase"},
		{`"status":"Open",`, "must be lowercase"},
		{`"status":"in progress",`, "must be lowercase"},
		{`"status":"finished",`, "is a category"},
	} {
		payload := `{"version":7,"issues":[{"id":"task-1","title":"Leaf","issue_type":"task",` + tc.status + `"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]}`
		var export Export
		if err := json.Unmarshal([]byte(payload), &export); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Unmarshal(%s) error = %v, want %q", tc.status, err, tc.want)
		}
	}
}

// The status set a leaf resolves under is the one its export's applies put in
// force: `qa` is active under a config that defines it, and a name the set
// lacks keeps its name and reads in the category its row's close gives it:
// finished, with that close.
func TestExportResolvesLeavesUnderItsOwnConfig(t *testing.T) {
	content := "[statuses]\nnot_started = [\"todo\"]\nactive = [\"doing\", \"qa\"]\nfinished = [\"shipped\"]\n"
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	closedAt := at.Add(time.Hour)
	resolution := Resolution("wontfix")
	export := Export{ConfigApplies: []ConfigApply{{ID: "apply-1", Content: content, CreatedAt: at, CreatedBy: "applier"}}}
	if err := export.SetIssues([]IssueRow{
		LeafRow(Issue{ID: "a", IssueType: "task"}, StatusView{Value: "qa"}),
		LeafRow(Issue{ID: "b", IssueType: "task"}, StatusView{Value: "review", ClosedAt: &closedAt, Resolution: &resolution}),
	}, false); err != nil {
		t.Fatalf("SetIssues() error = %v", err)
	}
	if got := export.Issues[0]; got.StatusName() != "qa" || got.Category() != CategoryActive {
		t.Errorf("qa under its config = %q (%s), want qa (active)", got.StatusName(), got.Category())
	}
	got := export.Issues[1]
	if got.StatusName() != "review" || got.Category() != CategoryFinished {
		t.Errorf("review under a config without it = %q (%s), want review (finished)", got.StatusName(), got.Category())
	}
	if got.ClosedAtValue() == nil || !got.ClosedAtValue().Equal(closedAt) || got.ResolutionValue() == nil || *got.ResolutionValue() != resolution {
		t.Errorf("review's close = %v %v, want the row's %s %s", got.ClosedAtValue(), got.ResolutionValue(), closedAt, resolution)
	}
}

func TestNilLifecycleIssueLifecycleMethodsPanic(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Category() on nil-lifecycle Issue did not panic")
		}
	}()
	_ = Issue{ID: "task-1", IssueType: "task"}.Category()
}

func TestNeedsStoreHydrationChildDerivedReadsPanic(t *testing.T) {
	// Category and Progress are derived from a container's children, so they cannot
	// be answered on a pendingHydration issue (a JSON-decoded container awaiting
	// store hydration). They must fail loud, not return a zero value that aliases
	// a legitimately open / empty issue downstream in merge, readiness, and column
	// formatting.
	newPending := func() Issue {
		var issue Issue
		issue.ID = "epic-1"
		issue.IssueType = "epic"
		issue.pendingHydration = true
		return issue
	}
	for _, tc := range []struct {
		name string
		read func(Issue)
	}{
		{"Category", func(i Issue) { _ = i.Category() }},
		{"Progress", func(i Issue) { _ = i.Progress() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("%s() on pendingHydration issue did not panic", tc.name)
				}
			}()
			tc.read(newPending())
		})
	}
}

func TestContainerCapabilitiesAreEmptyWithoutHydration(t *testing.T) {
	// A container exposes no status capability regardless of hydration — its state
	// is derived from children. So Capabilities() on a pendingHydration container
	// answers empty by type, the true answer, not a swallowed error: empty cannot
	// alias a leaf, which always carries a non-nil Status. This is what lets the
	// merge change-gate and the import path read a JSON-decoded container without
	// either a spurious panic or a wrong value.
	var issue Issue
	issue.ID = "epic-1"
	issue.IssueType = "epic"
	issue.pendingHydration = true
	if caps := issue.Capabilities(); caps != (Capabilities{}) {
		t.Fatalf("Capabilities() = %#v on unhydrated container, want empty", caps)
	}
}

func TestNilLifecycleLeafCapabilitiesPanic(t *testing.T) {
	// A leaf (non-container) must be hydrated to answer Capabilities(): its status
	// capability lives in the lifecycle, so an unhydrated leaf has no answer and
	// must fail loud rather than return an empty Capabilities indistinguishable
	// from the legitimately-empty container case.
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Capabilities() on nil-lifecycle leaf did not panic")
		}
	}()
	_ = Issue{ID: "task-1", IssueType: "task"}.Capabilities()
}

func TestNilLifecycleIssueMarshalJSONErrors(t *testing.T) {
	_, err := json.Marshal(Issue{ID: "task-1", IssueType: "task"})
	if err == nil || !strings.Contains(err.Error(), "has no hydrated lifecycle") {
		t.Fatalf("Marshal() error = %v, want no hydrated lifecycle error", err)
	}
}

func TestIssueJSONOmitsProgress(t *testing.T) {
	issue := hydratedIssue(t, Issue{ID: "task-1", IssueType: "task"}, "open")
	data, err := json.Marshal(issue)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if _, ok := payload["progress"]; ok {
		t.Fatalf("Marshal() included progress field: %s", data)
	}
}

func TestIsContainerUsesIssueTypeNotLifecycle(t *testing.T) {
	leaf := Issue{ID: "task-1", IssueType: "task"}
	if leaf.IsContainer() {
		t.Fatalf("unhydrated leaf reports IsContainer() = true; want false")
	}
	epic := Issue{ID: "epic-1", IssueType: "epic"}
	if !epic.IsContainer() {
		t.Fatalf("unhydrated epic reports IsContainer() = false; want true")
	}
}

// The container⊆valid invariant is structural: ContainerTypes() filters
// IssueTypes through the IsContainer predicate, so a container outside the
// vocabulary is unrepresentable. What remains testable is the parse gate's
// contract. [LAW:behavior-not-structure]
func TestParseIssueType(t *testing.T) {
	for _, valid := range IssueTypes() {
		got, err := ParseIssueType(string(valid))
		if err != nil || got != valid {
			t.Fatalf("ParseIssueType(%q) = %q, %v; want %q, nil", valid, got, err, valid)
		}
	}
	canonicalized, err := ParseIssueType("  Epic ")
	if err != nil || canonicalized != TypeEpic {
		t.Fatalf("ParseIssueType(\"  Epic \") = %q, %v; want %q, nil", canonicalized, err, TypeEpic)
	}
	for _, invalid := range []string{"", "bogus", "epics", "task,bug"} {
		if got, err := ParseIssueType(invalid); err == nil {
			t.Fatalf("ParseIssueType(%q) = %q, nil; want error naming the valid set", invalid, got)
		}
	}
}

// ParseIssueTypes is the one place a type set is spelled out, shared by the
// `--type` flag and the `type:` query term; a comma-joined argument and
// repeated arguments must land on the same slice.
func TestParseIssueTypesAcceptsBothSpellingsOfASet(t *testing.T) {
	tests := []struct {
		name   string
		inputs []string
		want   []IssueType
	}{
		{"absent", nil, nil},
		{"one value", []string{"bug"}, []IssueType{TypeBug}},
		{"comma-joined", []string{"bug,task"}, []IssueType{TypeBug, TypeTask}},
		{"repeated", []string{"bug", "task"}, []IssueType{TypeBug, TypeTask}},
		{"repeated and comma-joined together", []string{"bug,task", "epic"}, []IssueType{TypeBug, TypeTask, TypeEpic}},
		{"normalizing per fragment", []string{" BUG , Task "}, []IssueType{TypeBug, TypeTask}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseIssueTypes(tt.inputs...)
			if err != nil {
				t.Fatalf("ParseIssueTypes(%q) error = %v", tt.inputs, err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("ParseIssueTypes(%q) = %#v, want %#v", tt.inputs, got, tt.want)
			}
		})
	}
}

// A good member must not launder a bad one, in either order or across
// repeated arguments, and a blank member is a dropped value rather than "no
// type filter". The refusal names the member that failed. [LAW:no-silent-failure]
func TestParseIssueTypesRejectsAnyBadFragment(t *testing.T) {
	for _, inputs := range [][]string{
		{"bogus"},
		{"bug,bogus"},
		{"bogus,bug"},
		{"bug", "bogus"},
		{""},
		{"bug,"},
		{","},
		{"bug,,task"},
	} {
		_, err := ParseIssueTypes(inputs...)
		if err == nil {
			t.Fatalf("ParseIssueTypes(%q) expected error, got none", inputs)
		}
		if !errors.Is(err, errInvalidIssueType) {
			t.Fatalf("ParseIssueTypes(%q) error = %v; want it to wrap the vocabulary refusal", inputs, err)
		}
	}
	if _, err := ParseIssueTypes("bug,bogus"); err == nil || !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("ParseIssueTypes(bug,bogus) error = %v; want it to name the bad member", err)
	}
}

// The one mutator is the gate that keeps impostors — values satisfying the
// sealed interface without being one of the three value variants — out of the
// retention field, so readers can trust every stored value without guards.
func TestSetRetentionRefusesImpostors(t *testing.T) {
	for name, impostor := range map[string]Retention{
		"typed-nil pointer variant": (*Archived)(nil),
		"raw nil":                   nil,
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("SetRetention(%s) did not panic", name)
				}
			}()
			issue := Issue{ID: "i1"}
			issue.SetRetention(impostor)
		}()
	}
}

// Every key MarshalJSON emits must be a valid wire-field name, so required-field
// validation (which consumes IssueWireFields) can never reject a field that the
// serialized form carries.
func TestIssueWireFieldsCoverMarshalOutput(t *testing.T) {
	now := time.Now().UTC()
	issue := Issue{ID: "i1", IssueType: "task", Labels: Texts([]string{})}
	issue.SetRetention(Archived{At: now})
	hydrated := hydratedIssue(t, issue, "open")
	payload, err := json.Marshal(hydrated)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	valid := map[string]struct{}{}
	for _, name := range IssueWireFields() {
		valid[name] = struct{}{}
	}
	for key := range wire {
		if _, ok := valid[key]; !ok {
			t.Fatalf("MarshalJSON emits %q but IssueWireFields does not name it", key)
		}
	}
	for _, name := range []string{"archived_at", "deleted_at", "resolution", "status", "closed_at"} {
		if _, ok := valid[name]; !ok {
			t.Fatalf("IssueWireFields missing wire-only field %q", name)
		}
	}
}

// testAt is the instant a test transition lands at, which a close stamps.
var testAt = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
