package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// childStatus is the display state of one epic child. The variants defined in
// this file (standing/ready/blocked) each render their own marker, so the render
// loop never branches on which state a child is in. Go interfaces aren't sealed
// — exhaustiveness here rests on locality (all variants live in this file), not
// the compiler.
// [LAW:types-are-the-program] What the compiler *does* enforce is the per-variant
// payload: a "blocked" child carries at least one blocking reason in the type,
// and no other variant can hold a reason at all — standing carries a word and
// ready carries nothing — so the blocked-with-no-reason state is
// unrepresentable and no callsite defends against it.
type childStatus interface {
	marker() string
	// clearing is what makes each reason holding the child back stop holding
	// it, one line per reason: none for a child nothing holds back.
	clearing(child model.ID) []string
}

// statusStanding is a child whose lifecycle already answers the reader: it has
// left the flow (archived, deleted), or it is closed — with the close's reason
// when one was recorded — or somebody is working it. The payload is the word
// issueStanding composed, never a literal spelled here, so this marker cannot
// name a variant that composer did not produce.
//
// [LAW:one-source-of-truth] The standing words are issueStanding's to own; the
// epic plan spells none of them, so it cannot fall behind the one that does. A
// literal "[closed]" here would hide a wontfix declination behind the same
// marker finished work gets.
// [LAW:one-type-per-behavior] One variant carries every standing, since nothing
// differs between them but the word — all render one word in brackets.
type statusStanding struct{ standing string }

func (s statusStanding) marker() string { return "[" + s.standing + "]" }

func (statusStanding) clearing(model.ID) []string { return nil }

type statusReady struct{}

func (statusReady) marker() string { return "[ready]" }

func (statusReady) clearing(model.ID) []string { return nil }

// statusBlocked is a child the readiness gate holds back, carrying every reason
// it holds it back FOR (blockedBy, which cannot be empty).
//
// Some of the registry's blocking kinds have no id to name — a missing field,
// a reserved blocking label — so one phrasing (BlockingReason.Phrase) covers
// every kind, and the renderer never asks which kind it holds.
// [LAW:dataflow-not-control-flow]
type statusBlocked struct {
	reasons blockedBy
}

func (s statusBlocked) marker() string {
	var phrases []string
	for _, reason := range s.reasons.all() {
		phrases = append(phrases, reason.Phrase())
	}
	// Every reason, not the first: naming one of three invites closing it and
	// finding the child still unservable. The backlog names them all too, so
	// the two surfaces read alike.
	return "[blocked: " + strings.Join(phrases, "; ") + "]"
}

func (s statusBlocked) clearing(child model.ID) []string {
	var lines []string
	for _, reason := range s.reasons.all() {
		lines = append(lines, reason.Phrase()+": "+reason.clears(child))
	}
	return lines
}

// epicChild pairs a child issue with its already-classified display status, so
// rendering is pure formatting over resolved values.
type epicChild struct {
	Issue  model.Issue
	Status childStatus
}

// EpicContext is the fully-resolved plan slice for one epic: the epic itself
// plus its children in rank order, each pre-classified, the id of the focused
// child (empty when none), and the open blocked-by edges that cross the epic
// boundary. It is the seam between data resolution (buildEpicContext) and
// rendering (renderEpicContext); siblings extend this value rather than the
// renderer.
type EpicContext struct {
	Epic      model.Issue
	Children  []epicChild
	Focused   model.ID
	CrossEpic crossEpicEdges
}

// crossEpicEdge is one direct blocked-by edge that crosses the epic boundary.
// Blocked is the id that is blocked; Blocker is the id that blocks. Rendering
// is identical regardless of which endpoint is inside the epic — the inside
// endpoint decides only which subsection the edge lands in, never the line
// format.
type crossEpicEdge struct {
	Blocked model.ID
	Blocker model.ID
}

// crossEpicEdges partitions the boundary-crossing edges by which side is
// internal. The partition is the direction: an edge's membership in a slice is
// the only discriminator the renderer needs, so the render loop never branches
// on direction.
// [LAW:types-are-the-program] Two slices rather than one slice tagged with a
// direction enum: the partition lives in the value, so the renderer cannot
// misclassify an edge and no callsite re-derives a side it was already told.
type crossEpicEdges struct {
	BlocksOutside      []crossEpicEdge // ticket outside the epic blocked by one inside it
	BlockedFromOutside []crossEpicEdge // ticket inside the epic blocked by one outside it
}

// statusMarkerWidth pads the short markers ([closed]/[review]/[ready]) to a
// common column so child titles align. A status a workspace names longer than
// the default set's longest overflows it like the markers below. Markers wider than the column — a
// blocked child's reasons, which are of unbounded width, and a close carrying
// its reason ([closed:superseded]) — intentionally overflow it rather than
// pushing every title rightward to accommodate the longest one. So the row that
// overflows is in each case the rare loud one, and the common rows stay aligned.
const statusMarkerWidth = len("[closed]")

// classifyChildStatus maps a child issue and the readiness verdict for it to a
// display status.
// [LAW:dataflow-not-control-flow] The match is over the child's discriminated
// lifecycle state; ready vs blocked is decided by the verdict value, not by
// whether some branch runs.
//
// The readiness verdict describes exactly one child — live and not started. Every
// other child's own lifecycle already names where it stands, and reporting such
// a child as ready or blocked answers a question the reader did not ask: an
// archived child's status describes work nobody may do, and a closed one's work
// is over. So the lifecycle arm is read first, and a state added to the enum
// later lands there — carrying the composer's word — instead of falling through
// to a gate that would call it [ready].
// [LAW:one-source-of-truth] The word comes from issueStanding, the one composer
// of retention, status, and the close's reason; this file spells none of them.
//
// [LAW:single-enforcer] readiness is the gate's verdict, read here, never
// recomputed here. A display deriving its own blocker list from `blocks` edges
// alone would draw [ready] a child held back by any of the registry's other
// blocking kinds — a missing required field, a reserved blocking label, an
// earlier same-lane sibling — while `lit next` refuses to serve it.
func classifyChildStatus(child model.Issue, readiness IssueReadiness) childStatus {
	if model.Frozen(child.Retention()) || child.Category() != model.CategoryNotStarted {
		return statusStanding{standing: issueStanding(child)}
	}
	reasons, blocked := readiness.Blocked()
	if !blocked {
		return statusReady{}
	}
	return statusBlocked{reasons: reasons}
}

// buildEpicContext resolves an epic and its children into an EpicContext.
// focusedChildID is the child the caller is "at" ("" for none, e.g. an
// epic-level call). requiredFields is the repo's ready-policy, passed as a
// value exactly as classifyWorkable takes it, so the annotation that a required
// field is missing reaches this slice too.
//
// Each child is annotated once and its relations fetched once, and the epic's
// relations are fetched once; they feed the status classification and the
// cross-epic edge collection, so there is one resolved source per issue rather
// than a separate fetch per concern.
func buildEpicContext(ctx context.Context, st storage.Store, requiredFields []string, epicID, focusedChildID model.ID) (EpicContext, error) {
	epic, err := issueRelationsOf(ctx, st, epicID)
	if err != nil {
		return EpicContext{}, err
	}
	internal := epicMemberIDs(epic.Issue.ID, epic.Children)
	// The children go through the SAME annotator set `lit next` and `lit backlog`
	// route on, so all three surfaces answer "can this be started" from one
	// verdict. [LAW:single-enforcer] Annotate preserves input order, so the rows
	// come back in the epic-rank order epic.Children arrived in, and the batch
	// fetch inside makes the loop below pure map lookups rather than a fetch per
	// child. [LAW:dataflow-not-control-flow]
	// The epic's relations go in as a seed: the readiness pass climbs from each
	// child to the epics above it, and the first of those is the epic just read.
	// The plan is never narrowed to a focus path — it is the epic's own child
	// list, and a partial plan would still read as the whole one — so it asks
	// for no focus walk at all.
	annotated, err := annotateIssues(ctx, st, requiredFields, epic.Children, map[model.ID]storage.IssueRelations{epicID: epic})
	if err != nil {
		return EpicContext{}, err
	}
	children := make([]epicChild, 0, len(annotated.rows))
	var cross crossEpicEdges
	// [LAW:one-source-of-truth] "Inside the epic" is one boundary used two ways:
	// epicMemberIDs excludes intra-epic edges, and collect gathers the crossing
	// ones. The epic node is a member, so its own external edges cross the
	// boundary exactly as a child's do — collect from the epic too, or the two
	// uses of "inside" would disagree.
	cross.collect(epic, internal)
	for _, row := range annotated.rows {
		// A child listed as an epic member but absent from the batch is a data
		// inconsistency, not a row to fabricate — fail loudly rather than append
		// a zero-value Issue. [LAW:no-defensive-null-guards]
		childRel, ok := annotated.details[row.ID]
		if !ok {
			return EpicContext{}, storage.NotFoundError{Entity: "issue", ID: row.ID}
		}
		// The lifecycle marker and the readiness verdict describe row.Issue, the
		// one value the annotators read, so the two halves of a child's status
		// can never be drawn from two different snapshots of it.
		// [LAW:one-source-of-truth]
		children = append(children, epicChild{
			Issue:  row.Issue,
			Status: classifyChildStatus(row.Issue, ClassifyReadiness(row.Annotations)),
		})
		cross.collect(childRel, internal)
	}
	cross.sortByEndpoints()
	return EpicContext{Epic: epic.Issue, Children: children, Focused: focusedChildID, CrossEpic: cross}, nil
}

// epicTarget names the epic whose plan context `lit show` appends for an issue,
// and the child to mark focused within it ("" for none). It is the resolved
// answer to "which plan slice does this issue belong to" — a value, so the show
// path renders unconditionally on its presence rather than re-deriving the
// cases at the callsite.
type epicTarget struct {
	EpicID  model.ID
	Focused model.ID
}

// epicViewFor classifies an issue into the epic plan it belongs to. A container
// (epic) shows its own children with no focus; a leaf under an epic shows that
// epic's plan with itself focused; an issue in no epic returns nil — the genuine
// "no plan slice" case, encoded as absence rather than an empty value.
// [LAW:types-are-the-program] The optionality is the value: nil means no block,
// so the show path never re-tests the three cases. The container-parent test is
// the same predicate enrichWithParentEpic uses, so "what counts as an epic
// parent" has one definition. [LAW:one-source-of-truth]
func epicViewFor(issue model.Issue, parent *model.Issue) *epicTarget {
	if issue.IsContainer() {
		return &epicTarget{EpicID: issue.ID}
	}
	if parent != nil && parent.IsContainer() {
		return &epicTarget{EpicID: parent.ID, Focused: issue.ID}
	}
	return nil
}

// resolveEpicContext resolves the plan slice one shown issue belongs to, or nil
// when it belongs to none. It is the show path's entire store-and-config stage,
// which is what lets the config read be conditional on need: epicViewFor is pure
// over the detail already in hand, so the required-fields policy — a config.Load
// off disk that also validates unrelated settings — is read only once a real
// plan slice is known to want it. An issue in no epic reads no repo config at
// all, so a plain `lit show` keeps its independence from config it never uses.
// [LAW:effects-at-boundaries]
//
// The policy still reaches buildEpicContext as a value rather than as an
// *app.App it could load from, for the reason classifyWorkable states: the
// policy is repo config, the rest of that path is store data, and keeping them
// apart is what lets a plain store drive the builder. [LAW:locality-or-seam]
func resolveEpicContext(ctx context.Context, env environ.Env, ap *app.App, detail model.IssueDetail) (*EpicContext, error) {
	// [LAW:no-defensive-null-guards] target is an explicit optional: nil is the
	// real "no epic membership" case, not a defended-against bug.
	target := epicViewFor(detail.Issue, detail.Parent)
	if target == nil {
		return nil, nil
	}
	requiredFields, err := readyRequiredFields(ctx, env, ap)
	if err != nil {
		return nil, err
	}
	ec, err := buildEpicContext(ctx, ap.Store, requiredFields, target.EpicID, target.Focused)
	if err != nil {
		return nil, err
	}
	return &ec, nil
}

// writeEpicContext appends the epic plan block for one shown issue. A leading
// blank line separates the block from the issue body; an issue in no epic — a
// nil context — writes nothing.
//
// Rendering is split from resolution so the show path can fail before printing
// the body. A body written ahead of a resolution error is shaped exactly like
// the legitimate "this ticket has no epic" output, so a reader holding only
// stdout cannot tell an absent plan slice from one that could not be computed.
// [LAW:parse-dont-validate]
func writeEpicContext(w io.Writer, ec *EpicContext) error {
	if ec == nil {
		return nil
	}
	_, err := fmt.Fprintf(w, "\n%s", renderEpicContext(*ec))
	return err
}

// epicMemberIDs is the set of ids inside the epic — the epic node itself plus
// its children — which is the membership test that decides whether a blocks
// edge crosses the boundary. The epic id is included so an edge between a child
// and its own epic is intra-epic, never surfaced as a cross-epic dependency.
func epicMemberIDs(epicID model.ID, children []model.Issue) map[model.ID]struct{} {
	set := make(map[model.ID]struct{}, len(children)+1)
	set[epicID] = struct{}{}
	for _, child := range children {
		set[child.ID] = struct{}{}
	}
	return set
}

// collect appends the boundary-crossing blocked-by edges incident to one epic
// member — the epic node or any of its children. A member that has left the
// flow carries no live plan context, so it contributes nothing; same-epic
// counterparts are excluded because their ordering is already conveyed by rank
// in the children list, and out-of-flow counterparts are dropped by
// inPlayExcluding.
// [LAW:one-source-of-truth] Both the member test and the counterpart filter ask
// InPlay, so the two ends of an edge answer "still live" the same way.
func (x *crossEpicEdges) collect(member storage.IssueRelations, internal map[model.ID]struct{}) {
	if !member.Issue.InPlay() {
		return
	}
	id := member.Issue.ID
	for _, blocker := range inPlayExcluding(member.BlockedBy, internal) {
		x.BlockedFromOutside = append(x.BlockedFromOutside, crossEpicEdge{Blocked: id, Blocker: blocker.ID})
	}
	for _, dependent := range inPlayExcluding(member.Blocks, internal) {
		x.BlocksOutside = append(x.BlocksOutside, crossEpicEdge{Blocked: dependent.ID, Blocker: id})
	}
}

// inPlayExcluding keeps the issues that are still in play and whose ids are not
// in excluded. A nil excluded set drops nothing by membership, leaving the plain
// in-play filter; passing the epic member ids (epic plus children) drops
// same-epic counterparts so only boundary-crossing ones remain.
// [LAW:one-source-of-truth] InPlay, not State() != StateClosed: an archived or
// deleted counterpart has left the flow exactly as a closed one has, and the
// name says which question is asked.
func inPlayExcluding(others []model.Issue, excluded map[model.ID]struct{}) []model.Issue {
	var out []model.Issue
	for _, other := range others {
		if _, skip := excluded[other.ID]; skip {
			continue
		}
		if other.InPlay() {
			out = append(out, other)
		}
	}
	return out
}

// sortByEndpoints orders each subsection by (blocked, blocker) so render output
// is deterministic regardless of child iteration order. (blocked, blocker) is a
// total order over distinct edges — no two compare equal — so determinism comes
// from the comparator, not from sort stability.
func (x *crossEpicEdges) sortByEndpoints() {
	byEndpoints := func(edges []crossEpicEdge) {
		sort.Slice(edges, func(i, j int) bool {
			if edges[i].Blocked != edges[j].Blocked {
				return edges[i].Blocked < edges[j].Blocked
			}
			return edges[i].Blocker < edges[j].Blocker
		})
	}
	byEndpoints(x.BlocksOutside)
	byEndpoints(x.BlockedFromOutside)
}

// empty reports whether no boundary-crossing edges exist in either direction —
// the single value test that decides whether the section renders at all.
func (x crossEpicEdges) empty() bool {
	return len(x.BlocksOutside) == 0 && len(x.BlockedFromOutside) == 0
}

// renderEpicContext renders an EpicContext as a plain-text block: the epic id,
// title, and "why" (first line of its description), followed by each child in
// rank order with its status marker. The focused child is marked "▶ ... (you
// are here)".
func renderEpicContext(ec EpicContext) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Epic: %s — %s\n", ec.Epic.ID, ec.Epic.Title)
	fmt.Fprintf(&b, "Why: %s\n", firstLine(ec.Epic.Description))
	b.WriteString("\nChildren:\n")
	b.WriteString(renderChildren(ec.Children, ec.Focused))
	b.WriteString(renderCrossEpic(ec.CrossEpic))
	return b.String()
}

// renderChildren renders the children block: the rank-ordered rows, or
// "(none)" when the epic has none. The empty case is a property of the list,
// not a branch the caller has to remember.
func renderChildren(children []epicChild, focused model.ID) string {
	if len(children) == 0 {
		return "  (none)\n"
	}
	var b strings.Builder
	for _, child := range children {
		b.WriteString(renderChildLine(child, child.Issue.ID == focused))
	}
	return b.String()
}

// renderCrossEpic renders the "Cross-epic dependencies" section: the two
// direction subsections, each omitted when its slice is empty, and the whole
// section omitted when no edges cross in either direction. Both subsections
// share one line format, so the only thing that varies per subsection is its
// header and which slice it lists — never the rendering of a line.
func renderCrossEpic(x crossEpicEdges) string {
	if x.empty() {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nCross-epic dependencies:\n")
	b.WriteString(renderCrossSubsection("Blocks outside the epic", x.BlocksOutside))
	b.WriteString(renderCrossSubsection("Blocked from outside the epic", x.BlockedFromOutside))
	return b.String()
}

// renderCrossSubsection renders one direction's edges under a header, or
// nothing when the slice is empty. The line format is identical for both
// directions because a cross-epic edge always reads "<blocked> blocked by
// <blocker>" — the direction lives in which slice supplied the edges.
func renderCrossSubsection(header string, edges []crossEpicEdge) string {
	if len(edges) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  %s:\n", header)
	for _, e := range edges {
		fmt.Fprintf(&b, "    %s blocked by %s\n", e.Blocked, e.Blocker)
	}
	return b.String()
}

// renderChildLine renders one child row. The focused row gets a "▶" gutter and
// a trailing "(you are here)"; both gutters occupy the same width so titles stay
// aligned. Under the focused row, each reason holding it back says what clears
// it, as the refusal of its start would.
func renderChildLine(child epicChild, focused bool) string {
	prefix, suffix := "    ", ""
	var clearing []string
	if focused {
		prefix, suffix = "  ▶ ", "   (you are here)"
		clearing = child.Status.clearing(child.Issue.ID)
	}
	line := fmt.Sprintf("%s%-*s %s  %s%s%s", prefix, statusMarkerWidth, child.Status.marker(), child.Issue.ID, child.Issue.Title, laneTag(child.Issue.Lane), suffix) + "\n"
	for _, clears := range clearing {
		line += "        " + clears + "\n"
	}
	return line
}

// laneTag renders a child's lane as an inline tag so the epic plan shows which
// sub-sequence each child belongs to (shared lane = serialized; distinct lane =
// parallel). The empty lane — the fully-sequential default — renders as nothing.
// [LAW:dataflow-not-control-flow] The tag is a pure function of the lane value;
// the empty case is data rendering to empty, not a branch the caller manages.
func laneTag(lane model.Text) string {
	if lane == "" {
		return ""
	}
	return "  [lane: " + fmt.Sprint(lane) + "]"
}

// firstLine returns the first non-blank line of s as prose: surrounding
// whitespace and any leading markdown heading hashes are stripped, because epic
// descriptions conventionally open with a "# Heading" the "why" should read
// past.
func firstLine(s string) string {
	for _, line := range model.TextLines(s) {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}
