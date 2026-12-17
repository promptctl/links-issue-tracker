package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/storage/storagetest"
)

// backlogTestHarness mirrors readyTestHarness so the two surfaces can be
// exercised by the same builder helpers. Keeping a separate type clarifies
// which command is under test in each call site.
type backlogTestHarness struct {
	t   testing.TB
	ctx context.Context
	ap  *app.App
}

func newBacklogTestHarness(t testing.TB) backlogTestHarness {
	t.Helper()
	return backlogTestHarness{
		t:   t,
		ctx: context.Background(),
		ap:  newTestCLIApp(t),
	}
}

func (h backlogTestHarness) createIssue(input storage.CreateIssueInput) (id model.ID) {
	h.t.Helper()
	if input.Prefix == "" {
		prefix, err := h.ap.Workspace.IssuePrefix.Mintable()
		if err != nil {
			h.t.Fatalf("Mintable() error = %v", err)
		}
		input.Prefix = prefix.Value()
	}
	// Fixtures author top-to-bottom in listing order, so append at the bottom
	// to make creation order equal rank order. Stated rather than inherited —
	// this fixture's order is its own premise, not a reading of the product
	// default it happens to agree with.
	input.Placement = storage.RankBottom
	issue, err := h.ap.Store.CreateIssue(h.ctx, input)
	if err != nil {
		h.t.Fatalf("CreateIssue(%q) error = %v", input.Title, err)
	}
	return issue.ID
}

func (h backlogTestHarness) addDependency(dependentID, dependencyID model.ID) {
	h.t.Helper()
	if _, err := h.ap.Store.AddRelation(h.ctx, storage.AddRelationInput{
		SrcID: dependentID, DstID: dependencyID, Type: "blocked-by", CreatedBy: "agent",
	}); err != nil {
		h.t.Fatalf("AddRelation(blocks) error = %v", err)
	}
}

// addDependencyWithinEpic is addDependency for two leaves of one epic, an
// edge only a reparent leaves behind (see storeBlocksWithinEpic).
func (h backlogTestHarness) addDependencyWithinEpic(dependentID, dependencyID model.ID) {
	h.t.Helper()
	prefix, err := h.ap.Workspace.IssuePrefix.Mintable()
	if err != nil {
		h.t.Fatalf("Mintable() error = %v", err)
	}
	storagetest.StoreBlocksWithinEpic(h.t, h.ctx, h.ap.Store, prefix.Value(), dependentID, dependencyID)
}

// runBacklogIDs renders the backlog and extracts the id of each row, in render
// order — the structured probe over the command's logic (which items, in what
// order) read from the one canonical text surface.
func (h backlogTestHarness) runBacklogIDs(args ...string) []model.ID {
	h.t.Helper()
	return backlogRowIDs(h.runBacklogText(args...))
}

func (h backlogTestHarness) runBacklogText(args ...string) string {
	h.t.Helper()
	var stdout bytes.Buffer
	if err := runWorkable(h.t, h.ctx, &stdout, h.ap, args, backlogView); err != nil {
		h.t.Fatalf("runBacklog(%v) error = %v", args, err)
	}
	return stdout.String()
}

// unblocksLineNames reports whether any "unblocks:" line names the id. Scoped to
// that line rather than to the whole text, because an id also appears in
// dependency lines and proves nothing there about the leverage line under test.
func unblocksLineNames(text string, id model.ID) bool {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "unblocks:") && strings.Contains(trimmed, id.Raw()) {
			return true
		}
	}
	return false
}

// rankInversionWarning returns the inversion warning line, or "" when the view
// printed none.
func rankInversionWarning(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "rank inversion(s)") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// A row's "unblocks" line and the rank-inversion count are facts about the whole
// workable set, not about whichever slice of it is on screen. Read off the
// printed rows, either narrowing would delete them silently — and the one
// deleted would belong to the row that SURVIVED: exclude the dependent and its
// prerequisite keeps its place in the list with its leverage line quietly
// shortened, under a preamble still promising "what closing it would unblock".
//
// Two narrowings reach it: the focus scope (a dependent off the focused path),
// and --limit; one population fixes both, which is why they are pinned together
// here.
func TestBacklogUnblocksLinesSurviveTheFocusScope(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	// Creation order is rank order here, and it is load-bearing: offPath is
	// created FIRST so it outranks the prerequisite it depends on, which is what
	// makes the inversion it carries an OFF-path one. Built the other way round
	// every inversion sits on an on-path row, both views count it, and the
	// warning compares equal no matter which population it was counted over —
	// the assertion passes against the defect it was written to catch.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	offPath := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Off-path dependent"), Topic: "noise", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("off")})
	goal := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Goal"), Topic: "goal", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("goal"), Labels: []string{FocusLabel}})
	onPath := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Path work"), Topic: "goal", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("path")})
	h.addDependencyWithinEpic(goal, onPath)
	// Off the focused path, and unblocked by an on-path row all the same.
	h.addDependencyWithinEpic(offPath, onPath)

	text := h.runBacklogText()
	if !unblocksLineNames(text, offPath) {
		t.Fatalf("focused backlog names no unblocks line for %s — it sits off the focus path, but closing %s still unblocks it, and %s's row is on screen making the claim; got:\n%s", offPath, onPath, onPath, text)
	}

	// The count describes the stored ranks, so narrowing the view must not move
	// it: same warning, whether or not the scope is in force.
	if got, want := rankInversionWarning(text), rankInversionWarning(h.runBacklogText("--all")); got != want {
		t.Fatalf("rank inversion warning differs by view:\n  focused: %q\n  --all:   %q\nthe count is a property of the backlog, not of the rows on screen", got, want)
	}
}

func TestBacklogUnblocksLinesSurviveLimit(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocker"), Topic: "lim", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("first")})
	second := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "lim", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("second")})
	h.addDependencyWithinEpic(second, first)

	// --limit 1 cuts the dependent's own row, not the fact that it is a dependent.
	text := h.runBacklogText("--limit", "1")
	if !unblocksLineNames(text, second) {
		t.Fatalf("`--limit 1` names no unblocks line for %s on %s's surviving row — the preamble promises what closing it would unblock, and --limit removed only the dependent's own row; got:\n%s", second, first, text)
	}
}

// Backlog must keep blocked items at their ranked position rather than push
// them to the bottom — that's the whole reason it exists alongside `lit ready`.
func TestBacklogKeepsBlockedItemsInRankOrder(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	a := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A urgent"), Topic: "blk", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("a")})
	b := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B urgent"), Topic: "blk", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("b")})
	c := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C normal"), Topic: "blk", IssueType: "task", Priority: 0, ParentID: epic, Lane: storage.MustParseLane("c")})
	h.addDependencyWithinEpic(b, a) // b is blocked

	got := h.runBacklogIDs()
	wantOrder := []model.ID{a, b, c}
	if len(got) != len(wantOrder) {
		t.Fatalf("len(got) = %d, want %d; got=%v", len(got), len(wantOrder), got)
	}
	for i, want := range wantOrder {
		if got[i] != want {
			t.Fatalf("backlog[%d].ID = %q, want %q; full order=%v", i, got[i], want, got)
		}
	}
}

func TestBacklogTextShowsBlockedReasonsInline(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	// Each in its own lane, so the reason printed is the one the row carries.
	blocker := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocker"), Topic: "blk", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("blocker")})
	blocked := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Blocked"), Topic: "blk", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("blocked")})
	flagged := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Needs design"), Topic: "blk", IssueType: "task", Priority: 0, ParentID: epic, Lane: storage.MustParseLane("flagged"), Labels: []string{annotation.NeedsDesignLabel}})
	outside := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Upstream fix lands"), Topic: "blk", IssueType: "task", Priority: 0, ParentID: epic, Lane: storage.MustParseLane("outside"), Labels: []string{annotation.ExternalLabel}})
	h.addDependencyWithinEpic(blocked, blocker)

	text := h.runBacklogText()
	if !strings.Contains(text, "blocked by: "+blocker.Raw()) {
		t.Fatalf("expected 'blocked by: %s' for blocked item; got:\n%s", blocker, text)
	}
	if !strings.Contains(text, "unblocks: "+blocked.Raw()) {
		t.Fatalf("expected 'unblocks: %s' on blocker; got:\n%s", blocked, text)
	}
	if !strings.Contains(text, "blocked: needs-design") {
		t.Fatalf("expected 'blocked: needs-design' line for %s; got:\n%s", flagged, text)
	}
	if !strings.Contains(text, "blocked: external") {
		t.Fatalf("expected 'blocked: external' line for %s; got:\n%s", outside, text)
	}
}

func TestBacklogTextShowsPreamble(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Anything"), Lane: storage.DefaultLane, Topic: "any", IssueType: "task", Priority: 1, ParentID: epic})

	text := h.runBacklogText()
	if !strings.Contains(text, "Backlog by priority, then rank") {
		t.Fatalf("missing preamble; got:\n%s", text)
	}
	// The completeness claim is in the notice, so that it can say the other
	// thing when the view is scoped instead of asserting "full" over a narrowed
	// list.
	if !strings.Contains(text, "Nothing is hidden: every workable item is listed.") {
		t.Fatalf("missing scope notice; got:\n%s", text)
	}
	if !strings.Contains(text, "─") {
		t.Fatalf("missing separator; got:\n%s", text)
	}
}

// How the project config file stands is a line beside the backlog: when git
// cannot answer for the file, the line says why and the backlog still prints.
// The harness's workspace is a worker's, with no checkout git directory.
func TestBacklogPrintsWhenTheConfigFileCannotBeAnsweredFor(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	text := h.runBacklogText()
	if !strings.Contains(text, "config: could not tell how .lit/config.toml stands against the config in force: ") ||
		!strings.Contains(text, "no checkout git directory") {
		t.Fatalf("missing the line naming why the file's standing is unknown; got:\n%s", text)
	}
	if !strings.Contains(text, "(backlog empty)") {
		t.Fatalf("the backlog did not print beside the line; got:\n%s", text)
	}
}

func TestBacklogEmptyDataShowsMarker(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	text := h.runBacklogText()
	if !strings.Contains(text, "(backlog empty)") {
		t.Fatalf("expected '(backlog empty)'; got:\n%s", text)
	}
}

func TestBacklogRespectsLimit(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	for i := 0; i < 5; i++ {
		h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("T"), Lane: storage.DefaultLane, Topic: "lim", IssueType: "task", Priority: 1, ParentID: epic})
	}

	got := h.runBacklogIDs("--limit", "2")
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2 (limit)", len(got))
	}
}

func TestBacklogIncludesActiveWorkInline(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	a := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A"), Topic: "inp", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("a")})
	b := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B"), Topic: "inp", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("b")})
	c := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("C"), Topic: "inp", IssueType: "task", Priority: 1, ParentID: epic, Lane: storage.MustParseLane("c")})
	if _, err := h.ap.Store.Apply(h.ctx, b, storage.Change{Action: model.Start{Assignee: "tester"}, Actor: "tester"}); err != nil {
		t.Fatalf("start(%s) error = %v", b, err)
	}

	got := h.runBacklogIDs()
	wantOrder := []model.ID{a, b, c}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3; got=%v", len(got), got)
	}
	for i, want := range wantOrder {
		if got[i] != want {
			t.Fatalf("backlog[%d].ID = %q, want %q; full order=%v", i, got[i], want, got)
		}
	}

	text := h.runBacklogText()
	if !strings.Contains(text, "plan: ") {
		t.Fatalf("expected a 'plan:' line naming the started item's status; got:\n%s", text)
	}
	if strings.Contains(text, "phase") {
		t.Fatalf("backlog prints a phase; got:\n%s", text)
	}
}

// issueIDsFromText extracts the issue ID leading each row of a list command's
// text output, in render order. Issue IDs are the first <prefix>-<token>
// identifier on a row; rows without one (preamble, separators, context lines)
// contribute nothing.
func issueIDsFromText(text string) []string {
	var ids []string
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		// A primary list row leads with the issue ID, or with an "N." position
		// number followed by it. Indented context lines (epic:/blocked by:/...)
		// lead with a label token and are intentionally skipped.
		if isIssueIDToken(fields[0]) {
			ids = append(ids, fields[0])
			continue
		}
		if isPositionToken(fields[0]) && len(fields) > 1 && isIssueIDToken(fields[1]) {
			ids = append(ids, fields[1])
		}
	}
	return ids
}

func isPositionToken(s string) bool {
	if len(s) < 2 || s[len(s)-1] != '.' {
		return false
	}
	for i := 0; i < len(s)-1; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isIssueIDToken(s string) bool {
	// An issue ID is <prefix>-<token>, with child IDs appending ".N" segments
	// (e.g. test-ab12, test-ab12.1.3). The leading dash is what separates a real
	// ID from a position number ("1.") or a label ("epic:"); a dot only appears
	// inside child IDs, always after that dash.
	dash := strings.IndexByte(s, '-')
	if dash <= 0 || dash == len(s)-1 {
		return false
	}
	dot := strings.IndexByte(s, '.')
	if dot >= 0 && dot < dash {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// The sibling gate is a blocking annotation like any other, and the backlog
// owes the reader its reason: here the layout gives it, the second link reading
// queued directly under the first. The backlog is the surface that tells an
// agent what `lit next` will serve, so this pins both halves at once, the
// verdicts and the pick they explain.
func TestBacklogNamesTheSiblingGateAndNextAgreesWithIt(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "epic", Priority: 1})
	first := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("First"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", Priority: 1, ParentID: epic})
	second := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Second"), Lane: storage.DefaultLane, Topic: "gate", IssueType: "task", Priority: 1, ParentID: epic})

	text := h.runBacklogText()
	if got := rowVerdictOf(t, text, first); got != "ready" {
		t.Fatalf("%s reads %q, want ready; got:\n%s", first, got, text)
	}
	if got := rowVerdictOf(t, text, second); got != "queued" {
		t.Fatalf("backlog does not say why %s is held back: it reads %q, want queued under %s; got:\n%s", second, got, first, text)
	}

	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(t), h.ap, workableFilter{})
	if err != nil {
		t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	rows, details, epics := gathered.rows, gathered.details, gathered.epics()
	outcome := routeNext(rows, details, epics, claims.Standings{}, evidenceIn(h.t, h.ctx, h.ap), selfAttribution, focusScope{}, storage.IssueCriteria{})
	served, ok := outcome.(ServedFromNewLane)
	if !ok {
		t.Fatalf("routeNext = %#v (%T), want ServedFromNewLane", outcome, outcome)
	}
	if served.Row.ID != first {
		t.Fatalf("served = %q, want %q — the row the backlog ranks first and marks unblocked", served.Row.ID, first)
	}
}

// The gate, driven off the annotation registry rather than a list maintained
// beside it: every kind the registry classifies as blocking must reach the
// reader, whether the reason is the row's own or passed down from an epic — on
// a row or on an epic's header, both of which say reasons through reasonLines.
// A dependency belongs on the "blocked by:" line, named by its id; every other
// kind on the "blocked:" line. Each must produce exactly one line, rather than
// being left to a length check that would pass for a kind nobody phrased.
// [LAW:one-source-of-truth] [LAW:verifiable-goals]
func TestBacklogPhrasesEveryBlockingKind(t *testing.T) {
	t.Parallel()
	for _, kind := range blockingKinds() {
		for _, via := range []model.ID{"", "test-epic"} {
			lines := reasonLines(ClassifyReadiness([]annotation.Annotation{{Kind: kind, Message: "test-detail", Via: via}}).BlockingReasons())
			if len(lines) != 1 {
				t.Errorf("kind %s (via %q) rendered %v, want exactly one line — a blocking kind the backlog cannot phrase is a blocker the reader never sees", kind, via, lines)
				continue
			}
			blocker, _ := kind.Blocker()
			want := "blocked: "
			if _, isDependency := blocker.(annotation.Dependency); isDependency {
				want = "blocked by: test-detail"
			}
			if !strings.HasPrefix(lines[0], want) || lines[0] == "blocked: " {
				t.Errorf("kind %s (via %q) rendered %q, want a non-empty line beginning %q", kind, via, lines[0], want)
			}
			if via != "" && !strings.Contains(lines[0], via.Raw()) {
				t.Errorf("kind %s passed down from %s rendered %q, which does not name the epic it came through", kind, via, lines[0])
			}
		}
	}
}

// start moves an issue to the first active status, for the --status case below.
func (h backlogTestHarness) start(id model.ID) {
	h.t.Helper()
	if _, err := h.ap.Store.Apply(h.ctx, id, storage.Change{Action: model.Start{Assignee: "agent"}, Actor: "agent"}); err != nil {
		h.t.Fatalf("Apply(%s, start) error = %v", id, err)
	}
}

// The narrowings that reach further out than any row list. A narrowing that
// removes the DEPENDENT must not delete the leverage line from the
// PREREQUISITE's surviving row, which is the reading no gap on screen warns
// about.
//
// Four cases, not one parameterized claim over a shared mechanism: each flag is
// a separate assertion that its own narrowing does not reach the fact, and a
// mechanism that stops covering one of them fails by name.
func TestBacklogUnblocksLinesSurviveTheStoreSideNarrowings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// build returns the prerequisite whose row must keep its leverage line,
		// and the dependent the flags remove. The dependent is always created
		// SECOND, so the prerequisite outranks it and stays on screen.
		build func(h backlogTestHarness) (prerequisite, dependent model.ID)
		args  []string
	}{
		{
			name: "--type",
			build: func(h backlogTestHarness) (model.ID, model.ID) {
				e := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic"})
				p := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Prerequisite"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("p")})
				d := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "nar", IssueType: "bug", ParentID: e, Lane: storage.MustParseLane("d")})
				return p, d
			},
			args: []string{"--type", "task"},
		},
		{
			name: "--status",
			build: func(h backlogTestHarness) (model.ID, model.ID) {
				e := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic"})
				p := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Prerequisite"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("p")})
				d := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("d")})
				h.start(p)
				return p, d
			},
			args: []string{"--status", "active"},
		},
		{
			name: "--labels",
			build: func(h backlogTestHarness) (model.ID, model.ID) {
				e := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic"})
				p := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Prerequisite"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("p"), Labels: []string{"keep"}})
				d := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("d")})
				return p, d
			},
			args: []string{"--labels", "keep"},
		},
		{
			name: "--assignee",
			build: func(h backlogTestHarness) (model.ID, model.ID) {
				e := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic"})
				p := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Prerequisite"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("p"), Assignee: "alice"})
				d := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "nar", IssueType: "task", ParentID: e, Lane: storage.MustParseLane("d")})
				return p, d
			},
			args: []string{"--assignee", "alice"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBacklogTestHarness(t)
			prerequisite, dependent := tc.build(h)
			h.addDependencyWithinEpic(dependent, prerequisite)

			// The premise: unnarrowed, the prerequisite's row carries the line.
			// Without this the case below could pass by printing nothing at all.
			if text := h.runBacklogText(); !unblocksLineNames(text, dependent) {
				t.Fatalf("unnarrowed backlog names no unblocks line for %s on %s's row, so this case asserts nothing; got:\n%s", dependent, prerequisite, text)
			}

			text := h.runBacklogText(tc.args...)
			if ids := backlogRowIDs(text); len(ids) != 1 || ids[0] != prerequisite {
				t.Fatalf("`lit backlog %v` printed %v, want exactly [%s] — the case needs the dependent gone and the prerequisite kept", tc.args, ids, prerequisite)
			}
			if !unblocksLineNames(text, dependent) {
				t.Fatalf("`lit backlog %v` names no unblocks line for %s on %s's surviving row — closing %s still unblocks %s, and the narrowing removed only the dependent's own row; got:\n%s", tc.args, dependent, prerequisite, prerequisite, dependent, text)
			}
		})
	}
}

// The rank-inversion count advertises a repair `lit doctor --fix` makes to the
// whole repo, so it must not move with a flag that only decides what is on
// screen.
func TestRankInversionCountIsIndependentOfTheStoreSideNarrowings(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	// The dependent outranks its prerequisite, which is the inversion. It is a
	// bug so --type task removes its row while leaving the inversion in place.
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Home epic"), Lane: storage.DefaultLane, Topic: "home", IssueType: "epic", Priority: 1})
	dependent := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Dependent"), Topic: "inv", IssueType: "bug", ParentID: epic, Lane: storage.MustParseLane("dependent")})
	prerequisite := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Prerequisite"), Topic: "inv", IssueType: "task", ParentID: epic, Lane: storage.MustParseLane("prerequisite")})
	h.addDependencyWithinEpic(dependent, prerequisite)

	whole := rankInversionWarning(h.runBacklogText())
	if whole == "" {
		t.Fatalf("no rank inversion warning over the whole backlog, so this test asserts nothing; got:\n%s", h.runBacklogText())
	}
	if got := rankInversionWarning(h.runBacklogText("--type", "task")); got != whole {
		t.Fatalf("rank inversion warning differs by narrowing:\n  unnarrowed:   %q\n  --type task:  %q\nthe count describes the repo `lit doctor --fix` repairs, not the rows on screen", whole, got)
	}

	// The same narrowing carried to its limit: a view with no rows at all. The
	// repair is still outstanding, so the warning is still true — but a
	// renderer that reads "nothing to list" as "nothing to say" returns before
	// it, and the repo-wide finding disappears behind a flag about the view.
	empty := h.runBacklogText("--type", "epic")
	if ids := backlogRowIDs(empty); len(ids) != 0 {
		t.Fatalf("`lit backlog --type epic` listed %v, want no rows — the case needs an empty view to say anything; got:\n%s", ids, empty)
	}
	if got := rankInversionWarning(empty); got != whole {
		t.Fatalf("rank inversion warning differs when the narrowing empties the view:\n  unnarrowed:   %q\n  --type epic:  %q\nno row survived to carry the loss, so nothing on screen contradicts the silence", whole, got)
	}
}

// The verdicts are the backlog's decisions, so the run's event carries how many
// rows it judged each one — zero included, so "nothing was ready" is a fact the
// event states rather than a key it leaves out.
func TestBacklogEventCountsEachVerdict(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	repo := newInitTestRepo(t)
	epic := newEpicInDir(t, repo, "Epic")
	runCLIInDir(t, repo, "new", "--type", "task", "--parent", epic, "--title", "First", "--topic", "verdicts")
	runCLIInDir(t, repo, "new", "--type", "task", "--parent", epic, "--title", "Second", "--topic", "verdicts")
	flagged := extractTicketID(t, runCLIInDir(t, repo, "new", "--type", "task", "--parent", epic, "--lane", "flagged", "--title", "Flagged", "--topic", "verdicts"))
	runCLIInDir(t, repo, "label", "add", flagged, annotation.NeedsDesignLabel)

	for _, run := range []struct {
		args []string
		want map[string]int
	}{
		{args: []string{"backlog"}, want: map[string]int{"backlog.rows_ready": 1, "backlog.rows_queued": 1, "backlog.rows_blocked": 1}},
		{args: []string{"backlog", "--labels", annotation.NeedsDesignLabel}, want: map[string]int{"backlog.rows_ready": 0, "backlog.rows_queued": 0, "backlog.rows_blocked": 1}},
	} {
		runCLIInDir(t, repo, run.args...)
		ev := lastEvent(t)
		for key, want := range run.want {
			if got, ok := ev.Counts[key]; !ok || got != want {
				t.Errorf("`lit %v` event %s = %v (recorded: %t), want %d", run.args, key, got, ok, want)
			}
		}
	}
}
