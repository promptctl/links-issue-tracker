package cli

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// These tests pin what the reader is owed — each fact said once — not how the
// renderer arranges to say it. [LAW:behavior-not-structure]

// A sequential lane is a chain, and rank order already prints it as one: each
// link sits directly under the sibling it waits for. So the layout says that
// fact — the lane head reads ready, every later link reads queued — and no row
// spells out "earlier sibling X still open" for an X the reader is looking at.
// Spelling it would grow the text by a line per link, restating what the order
// on screen already shows.
func TestBacklogNamesOnlyTheNearestPendingLaneMate(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "seq", IssueType: "epic", Priority: 1})
	var children []model.ID
	for _, title := range []string{"First", "Second", "Third", "Fourth"} {
		children = append(children, h.createIssue(storage.CreateIssueInput{
			Prefix: "test", Title: storage.MustParseTitle(title),
			Lane: storage.SharedLane, Topic: "seq", IssueType: "task", Priority: 1, ParentID: epic,
		}))
	}

	text := h.runBacklogText()

	if got := rowVerdictOf(t, text, children[0]); got != "ready" {
		t.Errorf("lane head %s reads %q, want ready; it is the front of the lane:\n%s", children[0], got, text)
	}
	for _, child := range children[1:] {
		if got := rowVerdictOf(t, text, child); got != "queued" {
			t.Errorf("%s reads %q, want queued; it waits only for the row directly above it:\n%s", child, got, text)
		}
		if got := rowContext(text, child); strings.Contains(got, "earlier sibling") {
			t.Errorf("%s states %q; the row above it is the sibling it waits for, and the layout already says so", child, got)
		}
	}
}

// A sibling the reader cannot see is not stated by the layout, so the row
// names it. --limit cutting the rows between a link and the sibling it waits
// for is the plainest way that happens; focus and interleaved lanes do it too.
func TestBacklogNamesASiblingThatIsNotTheRowAbove(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "seq", IssueType: "epic", Priority: 1})
	var children []model.ID
	for _, title := range []string{"First", "Second", "Third"} {
		children = append(children, h.createIssue(storage.CreateIssueInput{
			Prefix: "test", Title: storage.MustParseTitle(title),
			Lane: storage.SharedLane, Topic: "seq", IssueType: "task", Priority: 1, ParentID: epic,
		}))
	}
	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(t), h.ap, workableFilter{})
	if err != nil {
		t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	// The second link is not printed, so the third sits under the first.
	listed := []annotation.AnnotatedIssue{rowByID(t, gathered.rows, children[0]), rowByID(t, gathered.rows, children[2])}
	text := renderBacklog(t, listed, gathered.details, epicPathsOf(listed, gathered.ancestry.ancestry), claimContext{self: selfAttribution})

	if got := rowVerdictOf(t, text, children[2]); got != "blocked" {
		t.Errorf("%s reads %q, want blocked; the row above it is not the sibling it waits for:\n%s", children[2], got, text)
	}
	if want := "blocked: earlier sibling " + children[1].Raw() + " still open"; !strings.Contains(rowContext(text, children[2]), want) {
		t.Errorf("%s states %q, want it to name the sibling off screen (%q):\n%s", children[2], rowContext(text, children[2]), want, text)
	}
}

// The epic's header describes an epic, not a row. Three siblings share one
// epic and are owed one header.
func TestBacklogNamesAnEpicOncePerRun(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Shared Epic"), Lane: storage.SharedLane, Topic: "run", IssueType: "epic", Priority: 1})
	for _, title := range []string{"First", "Second", "Third"} {
		h.createIssue(storage.CreateIssueInput{
			Prefix: "test", Title: storage.MustParseTitle(title),
			Lane: storage.SharedLane, Topic: "run", IssueType: "task", Priority: 1, ParentID: epic,
		})
	}

	text := h.runBacklogText()
	if got := epicHeaders(text, epic); got != 1 {
		t.Fatalf("header for %s appears %d times, want 1 — its three children share one epic:\n%s", epic, got, text)
	}
}

// The claim line answers "who holds this lane and how is it going". That is one
// fact about the lane.
func TestBacklogDescribesALaneClaimOncePerRun(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epic := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Claimed Epic"), Lane: storage.SharedLane, Topic: "claim", IssueType: "epic", Priority: 1})
	for _, title := range []string{"First", "Second", "Third"} {
		h.createIssue(storage.CreateIssueInput{
			Prefix: "test", Title: storage.MustParseTitle(title),
			Lane: storage.SharedLane, Topic: "claim", IssueType: "task", Priority: 1, ParentID: epic,
		})
	}

	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(t), h.ap, workableFilter{})
	if err != nil {
		t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	rows, details := gathered.rows, gathered.details
	lane := laneOf(t, details, rows[0])
	cc := claimContext{standings: claims.Standings{lane: heldBy(otherAttribution)}, self: selfAttribution}

	text := renderBacklog(t, rows, details, epicPathsOf(rows, gathered.ancestry.ancestry), cc)

	if claimed := claimLines(text); claimed != 1 {
		t.Fatalf("claim line appears %d times, want 1 — the three rows share lane %s:\n%s", claimed, lane, text)
	}
}

// Saying a fact once means once per RUN, not once per list. A run that resumes
// below an interruption states its facts again, because a reader who has
// scrolled past the first mention no longer has it on screen.
//
// This is the case that separates the two plausible implementations: tracking
// the literal row above, and remembering every subject ever seen. They agree on
// a list of contiguous runs and disagree only here, where the seen-once version
// would print epic A's line for the first of its rows and leave the reader to
// guess at the second. The renderer is driven directly because the row ORDER is
// the input under test, and it owes correct output for any order it is handed.
func TestBacklogReopensARunAfterAnInterruption(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "weave", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A one"), Lane: storage.SharedLane, Topic: "weave", IssueType: "task", Priority: 1, ParentID: epicA})
	a2 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A two"), Lane: storage.SharedLane, Topic: "weave", IssueType: "task", Priority: 1, ParentID: epicA})
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "weave", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B one"), Lane: storage.SharedLane, Topic: "weave", IssueType: "task", Priority: 1, ParentID: epicB})

	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(t), h.ap, workableFilter{})
	if err != nil {
		t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	rows, details := gathered.rows, gathered.details
	// Epic A's run is broken by a row from epic B and then resumes.
	woven := []annotation.AnnotatedIssue{
		rowByID(t, rows, a1),
		rowByID(t, rows, b1),
		rowByID(t, rows, a2),
	}
	laneA := laneOf(t, details, woven[0])
	cc := claimContext{standings: claims.Standings{laneA: heldBy(otherAttribution)}, self: selfAttribution}

	text := renderBacklog(t, woven, details, epicPathsOf(woven, gathered.ancestry.ancestry), cc)

	if got := epicHeaders(text, epicA); got != 2 {
		t.Errorf("header for %s appears %d times, want 2 — its run is broken by %s and resumes:\n%s", epicA, got, b1, text)
	}
	if got := epicHeaders(text, epicB); got != 1 {
		t.Errorf("header for %s appears %d times, want 1 — it is one row:\n%s", epicB, got, text)
	}
	if claimed := claimLines(text); claimed != 2 {
		t.Errorf("claim line appears %d times, want 2 — lane %s is held, and its run resumes after %s:\n%s", claimed, laneA, b1, text)
	}
}

// A row sits under its own epic's header, never under the epic whose rows
// came before it: a one-row run directly below another epic's last child is
// routine in rank order, and a standalone row goes back to the margin rather
// than reading as the last child of the epic above it.
func TestBacklogSaysWhichEpicARunOpensUnder(t *testing.T) {
	t.Parallel()
	h := newBacklogTestHarness(t)
	epicA := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic A"), Lane: storage.SharedLane, Topic: "solo", IssueType: "epic", Priority: 1})
	a1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("A one"), Lane: storage.SharedLane, Topic: "solo", IssueType: "task", Priority: 1, ParentID: epicA})
	epicB := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic B"), Lane: storage.SharedLane, Topic: "solo", IssueType: "epic", Priority: 1})
	b1 := h.createIssue(storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("B one, under its epic"), Lane: storage.SharedLane, Topic: "solo", IssueType: "task", Priority: 1, ParentID: epicB})

	gathered, err := gatherWorkableAnnotated(h.ctx, runEnv(t), h.ap, workableFilter{})
	if err != nil {
		t.Fatalf("gatherWorkableAnnotated error = %v", err)
	}
	// The store refuses a new ticket outside an epic, so the row under none is
	// built by hand: one written before that rule, still in the queue.
	loose := openLeaf(t, "loose", "Under no epic", "")
	rows := append(slices.Clone(gathered.rows), annotation.AnnotatedIssue{Issue: loose})
	details := maps.Clone(gathered.details)
	details[loose.ID] = storage.IssueRelations{Issue: loose}
	paths := epicPathsOf(gathered.rows, gathered.ancestry.ancestry)
	paths[loose.ID] = nil
	for _, order := range [][]model.ID{{a1, b1, loose.ID}, {loose.ID, b1, a1}} {
		listed := make([]annotation.AnnotatedIssue, len(order))
		for i, id := range order {
			listed[i] = rowByID(t, rows, id)
		}
		text := renderBacklog(t, listed, details, paths, claimContext{self: selfAttribution})
		for row, want := range map[model.ID]model.ID{a1: epicA, b1: epicB, loose.ID: ""} {
			if got := headerAbove(t, text, row); got != want {
				t.Errorf("order %v: %s sits under %q, want %q:\n%s", order, row, got, want, text)
			}
		}
	}
}

// A lane's identity is the LaneID, never its rendering. LaneID.String exists
// "for logs and test failures" and is lossy — it joins epic and lane with "#",
// so epic "AB" lane "C#D" spells the same as epic "AB#C" lane "D" — and a run
// tracker that compared those spellings would treat the second row as
// continuing the first's run and swallow a claim line the reader is owed.
//
// Built from model.Issue values rather than through the store, because the
// store will not mint an epic id containing "#": the point is that the
// comparison cannot depend on that, not that the ids are reachable.
func TestBacklogTellsApartLanesThatSpellTheSame(t *testing.T) {
	t.Parallel()
	epicOne := model.Issue{ID: "AB", IssueType: model.TypeEpic, Title: "Epic AB"}
	epicTwo := model.Issue{ID: "AB#C", IssueType: model.TypeEpic, Title: "Epic AB#C"}
	rowOne := openLeaf(t, "one", "In lane C#D of AB", "C#D")
	rowTwo := openLeaf(t, "two", "In lane D of AB#C", "D")

	laneOne := model.LaneOf(rowOne, &epicOne)
	laneTwo := model.LaneOf(rowTwo, &epicTwo)
	if laneOne == laneTwo {
		t.Fatalf("fixture is wrong: the two lanes must differ, both are %#v", laneOne)
	}
	if laneOne.String() != laneTwo.String() {
		t.Fatalf("fixture is wrong: the two lanes must spell the same, got %q and %q", laneOne, laneTwo)
	}

	details := map[model.ID]storage.IssueRelations{
		rowOne.ID: {Parent: &epicOne},
		rowTwo.ID: {Parent: &epicTwo},
	}
	rows := []annotation.AnnotatedIssue{
		{Issue: rowOne, ParentEpic: &annotation.ParentEpicRef{ID: epicOne.ID, Title: epicOne.Title}},
		{Issue: rowTwo, ParentEpic: &annotation.ParentEpicRef{ID: epicTwo.ID, Title: epicTwo.Title}},
	}
	cc := claimContext{
		standings: claims.Standings{laneOne: heldBy(otherAttribution), laneTwo: heldBy(otherAttribution)},
		self:      selfAttribution,
	}

	paths := map[model.ID]epicPath{rowOne.ID: {epicOne}, rowTwo.ID: {epicTwo}}
	text := renderBacklog(t, rows, details, paths, cc)

	if claimed := claimLines(text); claimed != 2 {
		t.Fatalf("claim line appears %d times, want 2 — %s and %s are different lanes that spell alike:\n%s", claimed, rowOne.ID, rowTwo.ID, text)
	}
}

// The claim line has the epic line's ambiguity too: a blank would mean both
// "this lane is unclaimed" and "this row continues the claimed lane above". An
// agent routes on who holds a lane, so the blank has to be corrected — but only
// when a claim is actually standing, since nearly every lane is unclaimed and
// every standalone row is a lane of one, and marking them all would put a line
// back under almost every row.
func TestBacklogSaysUnclaimedOnlyWhenAClaimIsStanding(t *testing.T) {
	t.Parallel()
	epic := model.Issue{ID: "E", IssueType: model.TypeEpic, Title: "Two lanes"}
	held := openLeaf(t, "held", "In the claimed lane", "one")
	free := openLeaf(t, "free", "In the unclaimed lane", "two")
	details := map[model.ID]storage.IssueRelations{held.ID: {Parent: &epic}, free.ID: {Parent: &epic}}
	epicRef := &annotation.ParentEpicRef{ID: epic.ID, Title: epic.Title}
	rows := []annotation.AnnotatedIssue{
		{Issue: held, ParentEpic: epicRef},
		{Issue: free, ParentEpic: epicRef},
	}

	// A claim stands over the first row; the second is a different, unclaimed
	// lane under the same epic, so no header separates them either.
	claimed := claimContext{
		standings: claims.Standings{model.LaneOf(held, &epic): heldBy(otherAttribution)},
		self:      selfAttribution,
	}
	paths := map[model.ID]epicPath{held.ID: {epic}, free.ID: {epic}}
	text := renderBacklog(t, rows, details, paths, claimed)
	if got := rowContext(text, free.ID); !strings.Contains(got, "unclaimed") {
		t.Errorf("%s states %q; with a claim standing above it, silence reads as continuing that claim:\n%s", free.ID, got, text)
	}

	// Nothing standing: the same row must stay silent rather than announce a
	// fact no one could have misread.
	text = renderBacklog(t, rows, details, paths, claimContext{self: selfAttribution})
	if got := rowContext(text, free.ID); strings.Contains(got, "unclaimed") {
		t.Errorf("%s states %q with no claim standing anywhere; there is nothing to correct:\n%s", free.ID, got, text)
	}
}

// openLeaf builds an open task in the named lane, hydrated so it can report its
// own state — the store is not involved, so the fixture can spell ids and lanes
// the store would never mint.
func openLeaf(t *testing.T, id model.ID, title, lane string) model.Issue {
	t.Helper()
	issue, err := model.HydrateStatus(
		model.Issue{ID: id, Title: model.Text(title), Lane: model.Text(lane), IssueType: model.TypeTask},
		model.StatusView{Value: "open"},
		model.DefaultStatuses(),
	)
	if err != nil {
		t.Fatalf("HydrateStatus(%q) error = %v", id, err)
	}
	return issue
}

// renderBacklog drives the renderer directly, with the rows in the order under
// test: the renderer owes correct output for any order it is handed.
func renderBacklog(t *testing.T, rows []annotation.AnnotatedIssue, details map[model.ID]storage.IssueRelations, paths map[model.ID]epicPath, cc claimContext) string {
	t.Helper()
	var out bytes.Buffer
	in := viewInput{
		columns: backlogView.columns,
		rows:    rows,
		facts:   deriveQueueFacts(rows),
		details: details,
		cells:   readinessColumnsFor(rows, details),
		paths:   paths,
		cc:      cc,
		now:     time.Now(),
	}
	if _, err := printBacklogOutput(&out, in); err != nil {
		t.Fatalf("printBacklogOutput error = %v", err)
	}
	return out.String()
}

// backlogRowLine matches a backlog row: its margin, rank, verdict and id. An
// epic's header and a context line carry no rank, so neither ever matches, and
// the verdict is one of the three the view prints, never any word.
var backlogRowLine = regexp.MustCompile(`^(\s*)(\d+)\.\s+(ready|queued|blocked)\s+(\S+)`)

// backlogRowIDs is the ids of the rows printed, in order.
func backlogRowIDs(text string) []model.ID {
	var ids []model.ID
	for _, line := range strings.Split(text, "\n") {
		if match := backlogRowLine.FindStringSubmatch(line); match != nil {
			ids = append(ids, model.ID(match[4]))
		}
	}
	return ids
}

// rowVerdictOf is the verdict printed on id's row.
func rowVerdictOf(t *testing.T, text string, id model.ID) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if match := backlogRowLine.FindStringSubmatch(line); match != nil && match[4] == id.Raw() {
			return match[3]
		}
	}
	t.Fatalf("no backlog row for %s in:\n%s", id, text)
	return ""
}

// rowContext returns the lines printed under one row — everything indented
// deeper than the row, up to the next line that is not — joined, for
// assertions about what that row states.
func rowContext(text string, id model.ID) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		match := backlogRowLine.FindStringSubmatch(line)
		if match == nil || match[4] != id.Raw() {
			continue
		}
		var context []string
		for _, next := range lines[i+1:] {
			if next == "" || len(next)-len(strings.TrimLeft(next, " ")) <= len(match[1]) {
				break
			}
			context = append(context, strings.TrimSpace(next))
		}
		return strings.Join(context, " | ")
	}
	return ""
}

// epicHeaders counts the header lines naming epic: lines that lead with the
// epic's id, as a header does and no row or context line can.
func epicHeaders(text string, epic model.ID) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == epic.Raw() {
			count++
		}
	}
	return count
}

// headerAbove is the epic whose header a row sits directly under: the nearest
// line above the row, at a shallower margin, that is not a row. "" is the
// margin, a row under no epic.
func headerAbove(t *testing.T, text string, id model.ID) model.ID {
	t.Helper()
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		match := backlogRowLine.FindStringSubmatch(line)
		if match == nil || match[4] != id.Raw() {
			continue
		}
		// The rank is padded to two columns, so a row's leading space is its
		// depth's indent plus that padding: depth is counted in whole indents.
		margin := len(match[1]) / len(contextIndent) * len(contextIndent)
		for j := i - 1; j >= 0; j-- {
			above := lines[j]
			depth := len(above) - len(strings.TrimLeft(above, " "))
			if above == "" || strings.HasPrefix(above, "─") {
				break
			}
			if depth < margin && backlogRowLine.FindStringSubmatch(above) == nil {
				return model.ID(strings.Fields(above)[0])
			}
		}
		return ""
	}
	t.Fatalf("no backlog row for %s in:\n%s", id, text)
	return ""
}

// claimLines counts the claim lines printed: context lines, which the preamble
// never begins one with.
func claimLines(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "claimed") {
			count++
		}
	}
	return count
}

// Every age on a row reads the one clock the view was handed, so a layout run
// at a fixed instant prints the in-progress age measured from it. And the
// row's "(ORPHANED)" is withdrawn exactly when the claim line beneath it names
// a holder: both read the one hold, so the row cannot call itself abandoned
// above a line saying who holds it.
func TestBacklogReadsTheInProgressLineOffTheViewsClockAndHold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	active, err := model.HydrateStatus(
		model.Issue{ID: "busy", Title: "In flight", IssueType: model.TypeTask, UpdatedAt: now.Add(-2 * time.Hour)},
		model.StatusView{Value: "impl"},
		model.DefaultStatuses(),
	)
	if err != nil {
		t.Fatalf("HydrateStatus error = %v", err)
	}
	rows := []annotation.AnnotatedIssue{{Issue: active, Annotations: []annotation.Annotation{{Kind: annotation.Orphaned, Message: "in_progress for 100h0m0s with no update"}}}}
	details := map[model.ID]storage.IssueRelations{active.ID: {Issue: active}}
	layout := func(standings claims.Standings) string {
		lines, _ := layoutBacklog(viewInput{
			columns: backlogView.columns,
			rows:    rows,
			facts:   deriveQueueFacts(rows),
			details: details,
			cells:   readinessColumnsFor(rows, details),
			paths:   epicPaths{active.ID: nil},
			cc:      claimContext{standings: standings, self: selfAttribution},
			now:     now,
		})
		return strings.Join(lines, "\n")
	}

	unheld := layout(nil)
	if want := "impl: 2h0m0s (ORPHANED)"; !strings.Contains(unheld, want) {
		t.Errorf("with nobody holding its lane, want %q, the age measured from the view's clock:\n%s", want, unheld)
	}
	held := layout(claims.Standings{model.LaneOf(active, nil): heldBy(otherAttribution)})
	if claimLines(held) != 1 {
		t.Fatalf("fixture is wrong: the held lane must print its claim line:\n%s", held)
	}
	if strings.Contains(held, "ORPHANED") {
		t.Errorf("the row calls itself orphaned above the claim line naming its holder:\n%s", held)
	}
}
