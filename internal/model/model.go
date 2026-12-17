package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model/lifecycle"
)

type Progress = lifecycle.Progress
type ActionName = lifecycle.ActionName
type Resolution = lifecycle.Resolution

type Retention = lifecycle.Retention
type Live = lifecycle.Live
type Archived = lifecycle.Archived
type Deleted = lifecycle.Deleted

type Action = lifecycle.Action
type StatusAction = lifecycle.StatusAction
type RetentionAction = lifecycle.RetentionAction
type Start = lifecycle.Start
type Done = lifecycle.Done
type Close = lifecycle.Close
type Reopen = lifecycle.Reopen
type Move = lifecycle.Move
type UnknownStatusError = lifecycle.UnknownStatusError
type CategoryMoveError = lifecycle.CategoryMoveError
type Archive = lifecycle.Archive
type Unarchive = lifecycle.Unarchive
type Delete = lifecycle.Delete
type Restore = lifecycle.Restore

type Outcome = lifecycle.Outcome
type Duplicate = lifecycle.Duplicate
type Superseded = lifecycle.Superseded
type Obsolete = lifecycle.Obsolete
type Wontfix = lifecycle.Wontfix

const (
	ActionStart  = lifecycle.ActionStart
	ActionDone   = lifecycle.ActionDone
	ActionClose  = lifecycle.ActionClose
	ActionReopen = lifecycle.ActionReopen
	ActionMove   = lifecycle.ActionMove

	ActionArchive   = lifecycle.ActionArchive
	ActionUnarchive = lifecycle.ActionUnarchive
	ActionDelete    = lifecycle.ActionDelete
	ActionRestore   = lifecycle.ActionRestore

	ResolutionDuplicate  = lifecycle.ResolutionDuplicate
	ResolutionSuperseded = lifecycle.ResolutionSuperseded
	ResolutionObsolete   = lifecycle.ResolutionObsolete
	ResolutionWontfix    = lifecycle.ResolutionWontfix
)

var (
	ParseAction     = lifecycle.ParseAction
	Actions         = lifecycle.Actions
	ParseResolution = lifecycle.ParseResolution

	RetentionFromTimestamps = lifecycle.RetentionFromTimestamps
	RetentionTimestamps     = lifecycle.RetentionTimestamps
	Retain                  = lifecycle.Retain
	Frozen                  = lifecycle.Frozen
	RetentionName           = lifecycle.RetentionName
)

// [LAW:one-type-per-behavior] Issues and epics are one record type; lifecycle
// capability data carries the behavior distinction without splitting shared
// issue behavior across duplicate types.
type Issue struct {
	ID          ID     `json:"id"`
	Title       Text   `json:"title"`
	Description string `json:"description"`
	Prompt      string `json:"prompt,omitempty"`
	// Plan is how the work will be done, written before it starts so a
	// reviewer can judge it against the laws. Every edit is a new version in
	// the history; a PlanReview names the version it judged.
	Plan      string    `json:"plan,omitempty"`
	Priority  Priority  `json:"priority"`
	IssueType IssueType `json:"issue_type"`
	Topic     Text      `json:"topic"`
	// Assignee is the issue's owner — orthogonal to the status state machine and
	// preserved across every transition. [LAW:one-source-of-truth] One home for
	// ownership; the lifecycle leaf carries no assignee.
	Assignee Text   `json:"assignee,omitempty"`
	Rank     string `json:"rank"`
	// Lane partitions an epic's children into parallel rank-ordered
	// sub-sequences: same lane → sequenced by rank, different lanes → parallel.
	// Empty string is the shared default lane (fully-sequential). Meaningful
	// only within an epic; the readiness gate is what scopes it.
	Lane   Text   `json:"lane"`
	Labels []Text `json:"labels"`
	// Inherited is every label the epics above the issue carry, nearest epic
	// first, each naming its epic. The store derives it on every read and
	// writes it nowhere: the issue has an epic's label only while it sits
	// under that epic. [LAW:one-source-of-truth]
	Inherited []Inheritance `json:"-"`
	// FollowsUp is the id of the ticket this one was filed as a follow-up of
	// (`lit followup --on`), or empty for every ticket that was not. It is a
	// birth fact: written once at creation and absent from UpdateIssueInput, so
	// no later write can move it. The hierarchy no longer carries this link —
	// a follow-up is parented beside the ticket it follows up, not under it —
	// so this field is the one record of it. [LAW:one-source-of-truth]
	FollowsUp ID        `json:"follows_up,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// retention is the sealed retention axis (Live | Archived | Deleted). The
	// wire and storage encodings keep the legacy archived_at/deleted_at pair,
	// projected through lifecycle.RetentionTimestamps/RetentionFromTimestamps at
	// the serialization boundaries. [LAW:types-are-the-program] One value, so
	// the archived+deleted combination is unrepresentable.
	retention lifecycle.Retention

	lifecycle        lifecycle.Lifecycle
	pendingHydration bool
}

// Retention reports the issue's retention state. The zero value of the axis is
// Live — an issue constructed without an explicit retention is in the flow —
// so the nil interface normalizes here rather than forcing every construction
// site to state the origin. SetRetention refuses everything but the sealed
// value variants, so the field is provably either true nil (never set) or a
// legal variant, and this normalization is complete. [LAW:types-are-the-program]
func (i Issue) Retention() lifecycle.Retention {
	if i.retention == nil {
		return lifecycle.Live{}
	}
	return i.retention
}

// SetRetention replaces the retention state.
// [LAW:single-enforcer] Mirrors replaceLifecycle: retention changes flow
// through this one mutator, not ad-hoc field writes.
// [LAW:no-silent-failure] Go admits impostors behind the sealed interface — a
// typed-nil pointer variant, or raw nil — which readers would silently
// misclassify (a live issue reading as dead, retention collapsing on write).
// The one mutator refuses them, so no reader needs a guard.
func (i *Issue) SetRetention(r lifecycle.Retention) {
	switch r.(type) {
	case lifecycle.Live, lifecycle.Archived, lifecycle.Deleted:
		i.retention = r
	default:
		panic(fmt.Sprintf("issue %q: illegal Retention value %T", i.ID, r))
	}
}

// Category and Progress are derived from the issue's children for a container
// and from the leaf primitive otherwise — both genuinely require a hydrated
// lifecycle, so they fail loud on an unhydrated issue rather than returning a
// zero value. An empty Category aliases nothing legitimate and a zero Progress
// aliases an empty container; both would flow into merge ranking, readiness,
// and column formatting as plausible wrong data far from the missing hydration
// call. [LAW:no-silent-failure] The unhydrated condition is surfaced, matching
// lifecycleOrError's own nil-lifecycle panic and MarshalJSON's error.
func (i Issue) Category() Category {
	return i.mustLifecycle().Category()
}

// StatusName is the status a ticket is in, empty for an epic, which holds
// none.
func (i Issue) StatusName() StatusName {
	status := i.Capabilities().Status
	if status == nil {
		return ""
	}
	return status.Value
}

func (i Issue) Progress() Progress {
	return i.mustLifecycle().Progress()
}

// InPlay reports whether the issue is still work anyone might do: not finished,
// and not frozen out of the flow by archival or deletion. It is the one
// definition of "unfinished" the whole program reads — the readiness gate uses
// it to decide which siblings still block, and claim derivation uses it to
// decide whether a lane still exists to be held. Two spellings of that question
// would eventually disagree about whether a lane was finished, which is a claim
// on work that is over. [LAW:one-source-of-truth]
func (i Issue) InPlay() bool {
	return InPlay(i.Retention(), i.Category())
}

// InPlay is Issue.InPlay for a reader that holds an issue's retention and
// category rather than the issue: a state-only read classifies by the same
// rule.
func InPlay(retention Retention, category Category) bool {
	return !lifecycle.Frozen(retention) && category != CategoryFinished
}

// LaneID names a lane: the declared unit of serialization, and therefore the
// unit a checkout can hold (design-docs/work-claims.md). Lane membership is only
// meaningful inside an epic — Issue.Lane is a bare string that two unrelated
// epics may spell identically — so the epic is half of the name and neither half
// identifies a lane alone.
//
// A lane comes in three shapes and LaneID is their discriminated union: a named
// lane inside an epic, a ticket-specific lane inside an epic, and a lane of one
// with no epic. The kind is the tag rather than "epic is empty", because the
// derived encoding would make the shapes collide whenever an epic's id happened
// to be empty — a state the schema permits even though nothing produces it.
// The ticket-specific shape also keeps an Unfiled child's default lane distinct
// from an explicitly named lane with the same text. [LAW:types-are-the-program]
//
// The fields are unexported because a LaneID assembled by hand could name a lane
// that no issue is in, and every consumer of claim derivation looks lanes up by
// this value. LaneOf is the only way to obtain one, which makes "this LaneID came
// from a real issue" a property of the type.
type LaneID struct {
	kind laneKind
	epic ID
	key  string
}

type laneKind uint8

const (
	laneInEpic laneKind = iota
	laneOfOne
	laneOfOneInEpic
)

// UnfiledTopic is the system topic whose epics give laneless children
// independent lanes. The topic is a policy value, so title changes and
// store-specific epic ids do not change the lane rule. [LAW:one-source-of-truth]
const UnfiledTopic = "unfiled"

// LaneOf names the lane an issue belongs to, given the parent the caller already
// resolved (nil for a parentless issue).
//
// A child under an epic with the Unfiled topic and an empty Lane is a lane of
// one within that epic. Its kind tag keeps it distinct from an explicitly named
// lane whose text happens to be the ticket id. Other epic children share their
// lane with every sibling spelling the same Lane string — the empty spelling
// included. An issue with no epic to scope it is a lane of one, keyed by its own
// id.
//
// A non-container parent scopes nothing: lanes partition an epic's children, so
// an issue parented to a leaf is in its own lane exactly as a parentless one is.
// Containment (storage.RejectParentThatIsNotAContainer) means no write produces
// that shape any more — every parent is an epic, and only an epic is parentless
// — so the solo arm is a top-level epic's, and a leaf under a leaf reaches it
// only from restored data. The readiness gate makes the same call on the same
// field; keeping the rule here means "which lane is this in" has one answer for
// both consumers. [LAW:single-enforcer]
//
// Reads no lifecycle, so it answers for an unhydrated issue: lane identity is
// structural, and asking which lane a ticket is in never needs to know how it
// is going.
func LaneOf(issue Issue, parent *Issue) LaneID {
	if parent == nil || !parent.IsContainer() {
		return LaneID{kind: laneOfOne, key: issue.ID.Raw()}
	}
	if parent.Topic == UnfiledTopic && issue.Lane.Raw() == "" {
		return LaneID{kind: laneOfOneInEpic, epic: parent.ID, key: issue.ID.Raw()}
	}
	return LaneID{kind: laneInEpic, epic: parent.ID, key: issue.Lane.Raw()}
}

// LaneFamily is every issue whose history a write on issueID is stamped
// after: issueID itself, and every issue filed under a parent it is filed
// under. A lane is an epic's children under one lane key, and the key is an
// editable field, so the family is the widest set any lane of issueID's could
// hold, which is the scope the lane readers compare events at. The Dolt engine
// states the same family as SQL over its relations table.
func LaneFamily(issueID ID, relations []Relation) map[ID]bool {
	family := FiledUnder(parentsOf(issueID, relations), relations)
	family[issueID] = true
	return family
}

// FiledUnder is every issue filed under one of parents: the family a create
// filed there is stamped after, named before any relation records it.
func FiledUnder(parents []ID, relations []Relation) map[ID]bool {
	filed := map[ID]bool{}
	for _, rel := range relations {
		if rel.Type == RelParentChild && slices.Contains(parents, rel.DstID) {
			filed[rel.SrcID] = true
		}
	}
	return filed
}

// parentsOf is every issue relations file issueID under. Containment leaves
// one; restored data can leave more, and the family takes them all.
func parentsOf(issueID ID, relations []Relation) []ID {
	var parents []ID
	for _, rel := range relations {
		if rel.Type == RelParentChild && rel.SrcID == issueID {
			parents = append(parents, rel.DstID)
		}
	}
	return parents
}

// Epic is the id of the epic that scopes this lane, empty for a top-level lane
// of one. Key is the lane's spelling within that epic, or the ticket id for a
// ticket-specific lane.
func (l LaneID) Epic() ID {
	if l.kind == laneOfOne {
		return ""
	}
	return l.epic
}

func (l LaneID) Key() string { return l.key }

// Kind is the stable tag that distinguishes a lane name from a ticket ID
// with the same spelling. [LAW:one-source-of-truth] LaneOf decides the kind.
func (l LaneID) Kind() string {
	return [...]string{
		laneInEpic:      "epic",
		laneOfOne:       "standalone",
		laneOfOneInEpic: "ticket_in_epic",
	}[l.kind]
}

// String renders each lane kind with its own label, so a ticket-specific lane
// cannot read as a named lane whose text happens to match the ticket id.
func (l LaneID) String() string {
	switch l.kind {
	case laneInEpic:
		return fmt.Sprintf("lane %q of epic %q", l.key, l.epic.Raw())
	case laneOfOne:
		return fmt.Sprintf("ticket %q", l.key)
	case laneOfOneInEpic:
		return fmt.Sprintf("ticket %q of epic %q", l.key, l.epic.Raw())
	default:
		panic(fmt.Sprintf("lane ID has unknown kind %d", l.kind))
	}
}

// Format prints the lane as String does, each part held to its row, so a
// lane key holding a break cannot start a line of its own wherever fmt prints
// a lane. String stays the stored text, for keys and comparison.
func (l LaneID) Format(f fmt.State, verb rune) {
	FormatHeld(f, verb, l.String())
}

// Describe renders the lane for a sentence a person or an agent reads, and
// reports whether the lane is anything the sentence should name at all.
//
// String carries explicit lane-kind tags and quoted fields for logs and test
// failures. Describe translates an epic lane into prose for a sentence; a
// ticket-specific lane holds exactly the ticket already named by that sentence.
//
// A lane of one describes as nothing: it holds exactly the ticket that names
// it, so any phrase for it only repeats what the surrounding sentence has
// already said. What to say in its place is the caller's, because only the
// caller knows whether the ticket was just named. [LAW:composability]
//
// Reading the shape off the tag rather than off an empty epic is the point of
// the tag — see LaneID. [LAW:one-source-of-truth]
func (l LaneID) Describe() (string, bool) {
	if l.kind == laneOfOne || l.kind == laneOfOneInEpic {
		return "", false
	}
	if l.kind != laneInEpic {
		panic(fmt.Sprintf("lane ID has unknown kind %d", l.kind))
	}
	if l.key == "" {
		return fmt.Sprintf("the default lane of epic %s", l.epic), true
	}
	return fmt.Sprintf("lane %s of epic %s", HoldRow(l.key), l.epic), true
}

// Capabilities reports the issue's structural lifecycle capabilities. Whether an
// issue exposes a status capability is fixed by its type — leaves do, containers
// (whose state is derived from children) never do — so a container answers
// empty without a hydrated lifecycle, and that empty is the true answer rather
// than a swallowed error: it cannot alias a leaf, which always carries a Status.
// A leaf, by contrast, must be hydrated to answer, so mustLifecycle fails loud.
// [LAW:types-are-the-program] Container-has-no-status is a structural fact of the
// issue type, not a value that requires reading a possibly-absent lifecycle;
// State/Progress — which ARE child-derived — still demand hydration above.
func (i Issue) Capabilities() Capabilities {
	if i.IsContainer() {
		return Capabilities{}
	}
	return capabilitiesFrom(i.mustLifecycle())
}

// mustLifecycle is the single enforcer for lifecycle reads that have no error
// channel to a caller. An unhydrated read is a programmer error — the store
// boundary hydrates every issue before lifecycle state is read — so it fails
// loud rather than returning a zero value the caller cannot distinguish from a
// real state. [LAW:no-silent-failure] The recoverable callers of lifecycleOrError
// keep its error return; only these no-error-channel accessors route through here.
func (i Issue) mustLifecycle() lifecycle.Lifecycle {
	root, err := i.lifecycleOrError()
	if err != nil {
		panic(fmt.Sprintf("issue %q: lifecycle read on unhydrated issue: %v", i.ID, err))
	}
	return root
}

// ContainerActionError rejects a lifecycle action on a container, whose state
// derives from its children and cannot be set directly. It carries the issue
// ID and the live child-state breakdown so the message can tell the agent what
// to do next — facts the lifecycle leaf has no access to, which is why this
// rejection is owned here at the dispatch boundary.
// [LAW:single-enforcer] Error() is the only source of the container-rejection
// wording; tests and callers discriminate on the type, not the prose.
//
// Target is the category the action asked for and Category is the one the
// children already establish. Both are carried because whether the call asked for
// anything at all is exactly their comparison — a fact the raise site holds.
// Without it, one sentence would serve two opposite situations: `done` on a
// closed epic, whose request is already met, and `start` on that same epic,
// which is refused. [LAW:parse-dont-validate] the discriminator is kept in the
// type rather than re-derived downstream from progress counts.
type ContainerActionError struct {
	ID       ID
	Action   ActionName
	Target   Category
	Category Category
	Progress Progress
}

// Unfinished reports how many children are not yet done — the live count the
// rejection message carries.
func (e ContainerActionError) Unfinished() int {
	return e.Progress.Total - e.Progress.Finished
}

// Satisfied reports whether the children already establish the category the action
// asked for AND have no work left in them, which is the whole difference
// between a call that needs nothing done and one that is refused.
// [LAW:one-source-of-truth] Both the message below and the CLI's reason and
// exit-code mappings read this one predicate.
//
// Matching the target is not enough on its own, because two derived categories
// match one while work remains. AllOf.Category returns Active only when
// Finished < Total, so `start` on a part-done epic would match its own target
// with every child still to do; and it returns NotStarted for a childless epic
// as a fallback carrying no information, so `open` would match there too. Both
// would then report "nothing to do" at the exit code that exists to let a
// caller stop without reading the message — an answer-shaped void aimed at
// exactly the agent with the most work left. Finished is the only derived
// category that means nothing remains, and the two counts say so directly
// rather than by naming it.
func (e ContainerActionError) Satisfied() bool {
	return e.Target == e.Category && e.Progress.Total > 0 && e.Unfinished() == 0
}

// [LAW:dataflow-not-control-flow] The wording varies with the values the error
// carries — the requested action, the two categories, the counts — not with which
// callsite produced it. There are two sentences because there are two
// situations, and the refusal names the category it is refusing from rather
// than a child count: a count would tell `start` on a finished epic "0 of its 1
// children are not done", which is true, unreadable, and never mentions that
// the epic being finished is the actual obstacle.
//
// The backticked word is the action's INVOCATION verb, never its persisted
// event encoding: an agent reads what is inside the backticks as the command
// it just ran and may run again. Those two names diverge for exactly one
// action today, and printing the persisted one would answer `lit open` with
// "cannot `reopen`" -- naming a command that does not exist.
// [LAW:one-source-of-truth] lifecycle owns the pairing; this reads it.
func (e ContainerActionError) Error() string {
	if e.Satisfied() {
		return fmt.Sprintf("epic %s is already %s, so `%s` has nothing to do: an epic's state derives from its children (%d of %d done)", e.ID, e.Category.Display(), e.Action.Verb(), e.Progress.Finished, e.Progress.Total)
	}
	return fmt.Sprintf("cannot `%s` epic %s: it is %s, and an epic's state derives from its children rather than from this command (%s)", e.Action.Verb(), e.ID, e.Category.Display(), e.childClause())
}

// childClause says why the epic sits in the state it does — the one part of a
// refusal that varies, and the part naming what the agent can actually act on.
func (e ContainerActionError) childClause() string {
	switch {
	case e.Progress.Total == 0:
		return "it has no children"
	case e.Unfinished() == 0:
		return fmt.Sprintf("all %d are done", e.Progress.Total)
	default:
		return fmt.Sprintf("%d of %d are not done", e.Unfinished(), e.Progress.Total)
	}
}

// FrozenIssueError refuses a status action on an issue that has left the flow.
// It names the state the issue is in and the command that brings it back,
// never the refused action: a sentence built around the action's verb would
// have to fit every status verb, and `done` is not a bare infinitive.
// [LAW:single-enforcer] Raised only by Issue.Apply, which both storage engines
// call, so there is one refusal and no per-engine copy of its wording.
type FrozenIssueError struct {
	ID        ID
	Retention lifecycle.Retention
	Thaw      lifecycle.RetentionAction
}

func (e FrozenIssueError) Error() string {
	return fmt.Sprintf("issue %s is %s, so its status cannot change: run `lit %s %s` first", e.ID, lifecycle.RetentionName(e.Retention), e.Thaw.Name().Verb(), e.ID)
}

// RefusesCommand marks FrozenIssueError as a Refusal: the same command against
// the same issue is refused the same way until the thaw runs, so no retry helps.
func (FrozenIssueError) RefusesCommand() {}

var _ Refusal = FrozenIssueError{}

// Apply is root-only: it dispatches to the root lifecycle primitive's Apply.
// Multi-leaf composition (AllOf containing multiple actionable members)
// is intentionally unsupported here; that requires a dedicated disambiguation
// design before containers ever become actionable. Containers reject every
// action because their state is derived from children — structurally: AllOf
// does not implement Actionable, and the Container branch here composes the
// epic-aware rejection from the issue ID and child progress that only this
// boundary holds.
// [LAW:types-are-the-program] No idempotent / from-state branching here: the
// leaf's Apply is target-state, so same-state inputs round-trip through the
// leaf and back unchanged; the only rejections that survive are the real
// invariants (unhydrated lifecycle, container, frozen retention, a start whose
// assignee no filter could select) — the leaf itself cannot fail, since
// StatusAction makes an unsupported action unrepresentable.
func (i Issue) Apply(action lifecycle.StatusAction, set StatusSet, at time.Time) (Issue, error) {
	root, err := i.lifecycleOrError()
	if err != nil {
		return Issue{}, err
	}
	target, err := action.Target(set)
	if err != nil {
		return Issue{}, err
	}
	if _, ok := root.(lifecycle.Container); ok {
		// Every status action on a container is refused, including one whose
		// target the children already establish: a container has no transition
		// to make, so "already there" is a fact about the request rather than a
		// licence to treat the call as a no-op. Letting it through would reach
		// the engines' no-op rule, which compares StatusValue — vacuously "" for
		// a container — and so would decide on the claimant alone, silently
		// writing a claim onto an epic for a `start` that changed nothing.
		// The refusal stays; what the caller is TOLD is what Satisfied decides.
		// Action is always set, and Error() depends on that: it renders the
		// action's invocation verb, and Verb panics on a name outside the sealed
		// set -- including the zero value. This is the only place the type is
		// built, action is a sealed StatusAction, and the value is never decoded
		// from storage, so there is no path to an unset Action. The panic is
		// deliberately not softened to a fallback here: a fallback is the silent
		// wrong answer, and it would trade a loud programmer error for a quiet
		// one. [LAW:no-silent-failure]
		return Issue{}, ContainerActionError{
			ID:       i.ID,
			Action:   action.Name(),
			Target:   target,
			Category: root.Category(),
			Progress: root.Progress(),
		}
	}
	// After the container refusal, not before: FrozenIssueError tells the
	// caller the thaw makes the command legal, which is false for a container
	// whatever its retention.
	if thaw, frozen := lifecycle.Thaw(i.Retention()); frozen {
		return Issue{}, FrozenIssueError{ID: i.ID, Retention: i.Retention(), Thaw: thaw}
	}
	// A start assigns the issue to whoever starts it, so the start is refused
	// here, the check `lit start` runs before its takeover gate and both
	// engines run before writing. [LAW:single-enforcer]
	if start, ok := action.(lifecycle.Start); ok {
		if _, err := NormalizeAssignee(start.Assignee); err != nil {
			return Issue{}, fmt.Errorf("a start assigns the issue to whoever starts it: %w", err)
		}
	}
	actionable, ok := root.(lifecycle.Actionable)
	if !ok {
		return Issue{}, fmt.Errorf("no %s action available on this issue", action.Name().Verb())
	}
	next, err := actionable.Apply(action, set, at)
	if err != nil {
		return Issue{}, err
	}
	i.replaceLifecycle(next)
	return i, nil
}

func (i Issue) StatusValue() string {
	status := i.Capabilities().Status
	if status == nil {
		return ""
	}
	return string(status.Value)
}

func (i Issue) AssigneeValue() Text {
	return i.Assignee
}

func (i Issue) ClosedAtValue() *time.Time {
	status := i.Capabilities().Status
	if status == nil {
		return nil
	}
	return cloneTime(status.ClosedAt)
}

// ResolutionValue is the close reason projected to the issue level, nil unless
// the issue is closed with a recorded resolution. Read through the capability
// seam so the accessor stays oblivious to which leaf variant backs the issue.
func (i Issue) ResolutionValue() *lifecycle.Resolution {
	status := i.Capabilities().Status
	if status == nil {
		return nil
	}
	return cloneResolution(status.Resolution)
}

// RedirectTargetValue is the canonical ticket a redirecting close points to,
// projected to the issue level; nil unless the issue is closed with a
// redirecting resolution that carries its target. Read through the capability
// seam like ResolutionValue — the target is that resolution's payload.
func (i Issue) RedirectTargetValue() *string {
	status := i.Capabilities().Status
	if status == nil {
		return nil
	}
	return cloneString(status.RedirectTarget)
}

func (i Issue) IsContainer() bool {
	return i.IssueType.IsContainer()
}

// IsHydrated reports whether this issue carries a fully-hydrated lifecycle.
// Returns false for issues constructed without HydrateStatus/HydrateAllOf
// and for JSON-decoded containers that have not yet passed through store
// hydration.
func (i Issue) IsHydrated() bool {
	if i.pendingHydration {
		return false
	}
	return i.lifecycle != nil
}

// HydrateStatus is the model-owned boundary that turns a persisted row's status
// fields into the leaf lifecycle expression stored inside Issue, under the
// status set in force, which says the category the row's status is in.
// Assignee is not a lifecycle field, so it is carried on Issue.Assignee, not
// through here.
// [LAW:single-enforcer] Row status fields become lifecycle state only through this model API.
func HydrateStatus(issue Issue, view StatusView, set StatusSet) (Issue, error) {
	issue.replaceLifecycle(leafLifecycle(view, set))
	return issue, nil
}

func (i *Issue) replaceLifecycle(next lifecycle.Lifecycle) {
	// [LAW:single-enforcer] Lifecycle replacement is centralized inside model so callers cannot grow parallel mutation paths.
	i.lifecycle = next
	i.pendingHydration = false
}

// HydrateRow is the single shape-dispatch entry point: it picks AllOf vs the
// leaf status primitive based on issue type and applies the matching hydrator. Callers
// that have already loaded both the row's status view and (for containers) the
// states of its children should route through this function instead of
// repeating the container discriminator.
// [LAW:single-enforcer] Container-vs-leaf hydration dispatch lives here so
// read paths don't grow parallel branches that drift apart.
func HydrateRow(issue Issue, view StatusView, children []State, set StatusSet) (Issue, error) {
	lifecycle, err := rowLifecycle(issue.IssueType, view, children, set)
	if err != nil {
		return Issue{}, fmt.Errorf("issue %s: %w", issue.ID, err)
	}
	issue.replaceLifecycle(lifecycle)
	return issue, nil
}

// HydrateAllOf composes its children's states into a non-actionable container.
// [LAW:one-source-of-truth] Container state is derived from child lifecycles, never copied into another persisted field.
func HydrateAllOf(issue Issue, children []State) (Issue, error) {
	composed, err := allOf(children)
	if err != nil {
		return Issue{}, fmt.Errorf("issue %s: %w", issue.ID, err)
	}
	issue.replaceLifecycle(composed)
	return issue, nil
}

// State is an issue's lifecycle state and nothing else of it: what a
// container composes from each of its children, since a container's state
// derives from their lifecycles and from nothing else of theirs, and what a
// reader that only classifies issues needs of them. A read that wants only
// states loads no title, description or labels. [LAW:types-are-the-program]
type State struct{ lifecycle lifecycle.Lifecycle }

// StateOf is the state of an issue whose row has issueType and view, and whose
// children, if it is a container, have the given states. It applies the same
// container-or-leaf dispatch HydrateRow does, and refuses the same way.
func StateOf(issueType IssueType, view StatusView, children []State, set StatusSet) (State, error) {
	lifecycle, err := rowLifecycle(issueType, view, children, set)
	if err != nil {
		return State{}, err
	}
	return State{lifecycle: lifecycle}, nil
}

// Category is the category the state is in, as Issue.Category reads it of a
// hydrated issue.
func (s State) Category() Category {
	return s.lifecycle.Category()
}

// StatesOf is the states of hydrated issues: each one's own lifecycle, which
// an issue still awaiting store hydration does not yet have. A caller holding
// the issues derives their states from them, so the two cannot disagree.
func StatesOf(issues ...Issue) ([]State, error) {
	states := make([]State, 0, len(issues))
	for _, issue := range issues {
		lifecycle, err := issue.lifecycleOrError()
		if err != nil {
			return nil, err
		}
		states = append(states, State{lifecycle: lifecycle})
	}
	return states, nil
}

// rowLifecycle is the one container-or-leaf dispatch: a container is AllOf its
// children's states, and a leaf is its own status. [LAW:single-enforcer]
func rowLifecycle(issueType IssueType, view StatusView, children []State, set StatusSet) (lifecycle.Lifecycle, error) {
	if issueType.IsContainer() {
		return allOf(children)
	}
	return leafLifecycle(view, set), nil
}

func leafLifecycle(view StatusView, set StatusSet) lifecycle.Lifecycle {
	return lifecycle.NewStatus(view.Value, set, view.ClosedAt, view.Resolution, view.RedirectTarget)
}

// allOf composes children's states. A zero State carries no lifecycle, and
// composing one would count nothing for that child without a word, so it is
// refused. [LAW:no-silent-failure]
func allOf(children []State) (lifecycle.AllOf, error) {
	members := make([]lifecycle.Lifecycle, 0, len(children))
	for _, child := range children {
		if child.lifecycle == nil {
			return lifecycle.AllOf{}, errors.New("a State was composed that StateOf did not build: it carries no lifecycle")
		}
		members = append(members, child.lifecycle)
	}
	return lifecycle.AllOf{Members: members}, nil
}

func (i Issue) lifecycleOrError() (lifecycle.Lifecycle, error) {
	if i.pendingHydration {
		return nil, fmt.Errorf("issue %s requires store hydration", i.ID)
	}
	if i.lifecycle == nil {
		panic(fmt.Sprintf("issue %q has no lifecycle (constructed without HydrateStatus/HydrateAllOf)", i.ID))
	}
	return i.lifecycle, nil
}

type issueJSON struct {
	ID          ID          `json:"id"`
	Title       Text        `json:"title"`
	Description string      `json:"description"`
	Prompt      string      `json:"prompt,omitempty"`
	Plan        string      `json:"plan,omitempty"`
	Status      *StatusName `json:"status,omitempty" writtenBy:"status"`
	// Category is what the status means, derived from the status set in force
	// for a ticket and from the children for an epic; decoding ignores it.
	Category  *Category `json:"category,omitempty"`
	Priority  Priority  `json:"priority"`
	IssueType IssueType `json:"issue_type"`
	Topic     Text      `json:"topic"`
	Assignee  Text      `json:"assignee,omitempty"`
	Rank      string    `json:"rank"`
	Lane      Text      `json:"lane"`
	Labels    []Text    `json:"labels"`
	// Inherited is derived on read, like Category; decoding ignores it, and
	// an export never writes it (Export.MarshalJSON).
	Inherited  []Inheritance         `json:"inherited_labels,omitempty" inheritanceOf:"labels"`
	FollowsUp  ID                    `json:"follows_up,omitempty"`
	CreatedAt  time.Time             `json:"created_at"`
	UpdatedAt  time.Time             `json:"updated_at"`
	ClosedAt   *time.Time            `json:"closed_at,omitempty" writtenBy:"status"`
	Resolution *lifecycle.Resolution `json:"resolution,omitempty" writtenBy:"status"`
	// RedirectTarget rides beside Resolution on the wire exactly as it does in
	// the closed leaf and the issues row: the redirecting resolution's payload.
	RedirectTarget *string    `json:"redirect_target,omitempty" writtenBy:"status"`
	ArchivedAt     *time.Time `json:"archived_at,omitempty"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`
}

// IssueWireFields lists the JSON keys of the serialized issue object, derived
// from the one wire struct MarshalJSON emits. Issue's struct fields are the
// in-memory shape, not the wire shape — status, closed_at, resolution, and the
// retention pair exist only on the wire — so consumers validating field names
// against the serialized form must read this set, never reflect over Issue.
// [LAW:one-source-of-truth] Derived from issueJSON itself, so the set cannot
// drift from what MarshalJSON writes.
func IssueWireFields() []string {
	return issueWireFields(func(reflect.StructField) bool { return true })
}

// issueWireFields is the JSON keys of the issueJSON fields keep accepts.
func issueWireFields(keep func(reflect.StructField) bool) []string {
	wire := reflect.TypeOf(issueJSON{})
	names := make([]string, 0, wire.NumField())
	for i := 0; i < wire.NumField(); i++ {
		field := wire.Field(i)
		if name, onWire := wireName(field); onWire && keep(field) {
			names = append(names, name)
		}
	}
	return names
}

// wireName is the JSON key field marshals under, by encoding/json's tag
// contract: "-" excludes the field from the wire, and an absent tag or empty
// tag name marshals under the Go field name.
func wireName(field reflect.StructField) (string, bool) {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "-" {
		return "", false
	}
	if name == "" {
		return field.Name, true
	}
	return name, true
}

// RequirableWireFields maps each wire field a ready policy may require to the
// wire fields that satisfy it, any one of them holding a value: the field
// itself, and the field holding what the issue inherits of it, tagged
// inheritanceOf on issueJSON. An issue has the labels of the epics above it,
// so inherited labels satisfy a policy requiring labels; and a field that is
// only an inheritance is not one a policy can require, since no edit to the
// issue sets it. [LAW:one-source-of-truth]
func RequirableWireFields() map[string][]string {
	wire := reflect.TypeOf(issueJSON{})
	requirable := make(map[string][]string, wire.NumField())
	for _, name := range issueWireFields(func(field reflect.StructField) bool { return field.Tag.Get("inheritanceOf") == "" }) {
		requirable[name] = []string{name}
	}
	for i := 0; i < wire.NumField(); i++ {
		field := wire.Field(i)
		if of := field.Tag.Get("inheritanceOf"); of != "" {
			name, _ := wireName(field)
			requirable[of] = append(requirable[of], name)
		}
	}
	return requirable
}

func (i Issue) MarshalJSON() ([]byte, error) {
	if i.pendingHydration {
		return nil, fmt.Errorf("issue %s requires store hydration", i.ID)
	}
	if i.lifecycle == nil {
		// [LAW:single-enforcer] JSON serialization is the boundary that turns
		// unhydrated issue values into errors instead of process panics.
		return nil, fmt.Errorf("issue %s has no hydrated lifecycle", i.ID)
	}
	caps := capabilitiesFrom(i.lifecycle)
	if _, err := i.lifecycleOrError(); err != nil {
		return nil, err
	}
	var statusValue *StatusName
	category := i.lifecycle.Category()
	var closedAt *time.Time
	var resolution *lifecycle.Resolution
	var redirectTarget *string
	if caps.Status != nil {
		value := caps.Status.Value
		statusValue = &value
		closedAt = cloneTime(caps.Status.ClosedAt)
		resolution = cloneResolution(caps.Status.Resolution)
		redirectTarget = cloneString(caps.Status.RedirectTarget)
	}
	archivedAt, deletedAt := lifecycle.RetentionTimestamps(i.Retention())
	return json.Marshal(issueJSON{
		ID:             i.ID,
		Title:          i.Title,
		Description:    i.Description,
		Prompt:         i.Prompt,
		Plan:           i.Plan,
		Status:         statusValue,
		Category:       &category,
		Priority:       i.Priority,
		IssueType:      i.IssueType,
		Topic:          i.Topic,
		Assignee:       i.Assignee,
		Rank:           i.Rank,
		Lane:           i.Lane,
		Labels:         i.Labels,
		Inherited:      i.Inherited,
		FollowsUp:      i.FollowsUp,
		CreatedAt:      i.CreatedAt,
		UpdatedAt:      i.UpdatedAt,
		ClosedAt:       closedAt,
		Resolution:     resolution,
		RedirectTarget: redirectTarget,
		ArchivedAt:     archivedAt,
		DeletedAt:      deletedAt,
	})
}

// statusWireFields are the wire fields a status writes (MarshalJSON fills
// them from the Status capability alone), so only a leaf holds them. Each is
// tagged writtenBy:"status" on issueJSON, beside its json name.
// [LAW:one-source-of-truth]
var statusWireFields = issueWireFields(func(field reflect.StructField) bool { return field.Tag.Get("writtenBy") == "status" })

// HoldsWireField reports whether an issue of this kind can hold the wire
// field: every field but those a status writes, which an epic, deriving its
// state from its children, never holds. A field the issue cannot hold is not
// one it can be missing. [LAW:types-are-the-program]
func (i Issue) HoldsWireField(name string) bool {
	return !i.IssueType.IsContainer() || !slices.Contains(statusWireFields, name)
}

// UnmarshalJSON refuses: a ticket's category is the status set its export's
// config applies put in force, which one issue's JSON does not carry, so an
// issue decodes only inside an Export (Export.UnmarshalJSON).
// [LAW:no-silent-failure] decoding by field tags would leave a leaf with no
// lifecycle for a later read to trip over.
func (i *Issue) UnmarshalJSON([]byte) error {
	return errors.New("an issue decodes only inside an export, whose config applies decide its status's category")
}

// IssueRow is one ticket of an export as a reader read it, before the
// export's own config applies decide what its status means: an epic, whose
// lifecycle needs no status set, or a leaf with the status its row holds.
// Only Export.SetIssues makes an Issue of it, so no caller holds a leaf
// before its category is known. [LAW:no-ambient-temporal-coupling]
type IssueRow struct {
	issue  Issue
	status *StatusView
}

// EpicRow is an epic as a reader read it, its lifecycle already attached
// (HydrateAllOf) or awaiting store hydration (a JSON decode).
func EpicRow(epic Issue) IssueRow { return IssueRow{issue: epic} }

// LeafRow is a leaf and the status its row holds.
func LeafRow(leaf Issue, status StatusView) IssueRow { return IssueRow{issue: leaf, status: &status} }

// row is the ticket payload carries, its status name parsed: a leaf without
// one, or with a name no status could have, is a damaged record.
func (payload issueJSON) row() (IssueRow, error) {
	issue := Issue{
		ID:          payload.ID,
		Title:       payload.Title,
		Description: payload.Description,
		Prompt:      payload.Prompt,
		Plan:        payload.Plan,
		Priority:    payload.Priority,
		IssueType:   payload.IssueType,
		Topic:       payload.Topic,
		Assignee:    payload.Assignee,
		Rank:        payload.Rank,
		Lane:        payload.Lane,
		Labels:      payload.Labels,
		FollowsUp:   payload.FollowsUp,
		CreatedAt:   payload.CreatedAt,
		UpdatedAt:   payload.UpdatedAt,
		retention:   lifecycle.RetentionFromTimestamps(payload.ArchivedAt, payload.DeletedAt),
	}
	if payload.IssueType.IsContainer() {
		// [LAW:single-enforcer] JSON cannot synthesize derived container lifecycle; store hydration is the only boundary that may attach child state.
		issue.pendingHydration = true
		return EpicRow(issue), nil
	}
	if payload.Status == nil {
		// [LAW:no-silent-failure] every leaf holds a status, so a leaf without
		// one is a damaged record, not a ticket that has not started.
		return IssueRow{}, fmt.Errorf("issue %s: a leaf without a status field", payload.ID)
	}
	name, err := ParseStatusName(string(*payload.Status))
	if err != nil {
		return IssueRow{}, fmt.Errorf("issue %s: %w", payload.ID, err)
	}
	return LeafRow(issue, StatusView{
		Value:          name,
		ClosedAt:       cloneTime(payload.ClosedAt),
		Resolution:     cloneResolution(payload.Resolution),
		RedirectTarget: cloneString(payload.RedirectTarget),
	}), nil
}

// Carried is the issue with its status carried by carry onto set: the ticket
// keeps its category, so its close fields stay as they are, and only its name
// moves where carry puts it (StatusPrimitive.CarriedBy). An epic is returned
// as it is.
func (i Issue) Carried(carry StatusCarrier, set StatusSet) (Issue, error) {
	if i.IsContainer() {
		return i, nil
	}
	leaf := i.mustLifecycle().(lifecycle.StatusPrimitive)
	view := *capabilitiesFrom(leaf).Status
	view.Value = leaf.CarriedBy(carry)
	return HydrateStatus(i, view, set)
}

type Relation struct {
	SrcID     ID           `json:"src_id"`
	DstID     ID           `json:"dst_id"`
	Type      RelationType `json:"type"`
	CreatedAt time.Time    `json:"created_at"`
	CreatedBy Text         `json:"created_by"`
}

type Comment struct {
	ID        ID        `json:"id"`
	IssueID   ID        `json:"issue_id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy Text      `json:"created_by"`
}

type Label struct {
	IssueID   ID        `json:"issue_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy Text      `json:"created_by"`
}

// FieldChange describes a single field's transition within an IssueEvent.
// Both From and To are stringified (TEXT in the database) so the schema is
// field-agnostic — every issue field, regardless of its native type, lands
// in the same shape.
type FieldChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// Attribution answers "which checkout produced this work event": an opaque
// per-checkout stream token plus the opaque per-store workspace id it was
// produced under. It is the entire shared-data footprint of work claims —
// claims themselves are derived from these stamps at read time and stored
// nowhere (design-docs/work-claims.md).
//
// The two halves are one type because no consumer wants one alone: a stream
// token is only meaningful within the workspace that scopes it, and two
// checkouts of different clones may hold the same token without collision.
// [LAW:types-are-the-program] the pair is the unit the domain reasons about,
// so it is the unit the type system carries.
//
// Both halves are opaque by mandate. The database syncs to shared remotes, so
// nothing user-, host-, or path-shaped may ever be carried here; resolving a
// token to a physical checkout happens only on the machine that owns it.
// The halves are unexported so that NewAttribution is the only way to build a
// populated pair, exactly as Issue.retention is sealed behind SetRetention above
// and for the same reason: an invariant that a struct literal or a JSON decode
// can walk around is a claim in a comment, not a property of the type.
type Attribution struct {
	stream    string
	workspace string
}

// NewAttribution is the only way an Attribution with content is built, and it
// admits exactly two results: the complete pair, or the zero value. A stream
// with no workspace to scope it, or a workspace with no stream that produced
// the work, is not a weaker stamp — it is a half-fact that claim derivation
// could only misread, so it collapses to "unattributed" here rather than
// travelling as one.
//
// The collapse is deliberately quiet rather than an error. A half pair cannot be
// produced by any writer, so the only thing that can present one is a corrupted
// or hand-edited export, and reading corrupt attribution as unattributed lands
// on a state that is already legal and meaningful everywhere. Nothing is skipped
// and no operation is abandoned, so there is no failure here to be loud about —
// claim derivation simply reads the event as the public checkout's (see
// Present), which is a holder it can route, not a hole it has to work around.
//
// [LAW:parse-dont-validate] Two loose strings go in and a value whose
// complete-or-zero invariant already holds comes out, which is why nothing
// downstream re-checks the halves: every route into a populated Attribution —
// the write path, the read path, and JSON decoding — passes through here, and
// the unexported fields are what make that list exhaustive rather than merely
// current. [LAW:single-enforcer] one home for the invariant, so it cannot drift.
func NewAttribution(stream, workspace string) Attribution {
	if stream == "" || workspace == "" {
		return Attribution{}
	}
	return Attribution{stream: stream, workspace: workspace}
}

// Stream is the opaque token of the checkout that produced the work; Workspace
// is the opaque id of the store it was produced under. Both are empty exactly
// when the pair is absent, never independently.
func (a Attribution) Stream() Text      { return Text(a.stream) }
func (a Attribution) Workspace() string { return a.workspace }

// IsZero reports the absent pair. encoding/json consults it for `omitzero`, so
// this is also what keeps an unattributed event off the wire entirely rather
// than writing an empty object into every historical record.
func (a Attribution) IsZero() bool { return a == Attribution{} }

// Present reports whether this event names an identified checkout: one with a
// stream token that can be addressed, voided by a liveness prune, and matched as
// this checkout.
//
// An unattributed event is work by THE PUBLIC CHECKOUT, the one holder every
// unattributed write in a workspace shares. Events older than attribution carry
// none and never will, because attribution is never backfilled. The public
// checkout holds lanes like any holder, but it is never the checkout reading it:
// only a mutating command records events, and it mints a token first, so a
// checkout with no token has recorded nothing (relationOf). Two unattributed
// writers are indistinguishable, so they read as one holder.
//
// Defined against IsZero rather than repeating the comparison: "present" and
// "not zero" are one fact, and two spellings of it could later disagree.
// [LAW:one-source-of-truth]
func (a Attribution) Present() bool { return !a.IsZero() }

// attributionWire is the serialized shape, kept as a separate type so that
// sealing the domain type costs nothing at the boundary.
type attributionWire struct {
	Stream    string `json:"stream,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

func (a Attribution) MarshalJSON() ([]byte, error) {
	return json.Marshal(attributionWire{Stream: a.stream, Workspace: a.workspace})
}

// UnmarshalJSON is the boundary that makes the complete-or-zero invariant hold
// for data this program did not write. A sync file or backup carrying
// `{"stream":"x"}` with no workspace decodes to the absent pair rather than to a
// half one, so a corrupted or hand-edited export cannot put a stream id with no
// workspace into issue_events by way of a restore.
//
// [LAW:single-enforcer] The check lives here, at the one place untrusted bytes
// become an Attribution, rather than in each consumer that persists one — a
// per-consumer check would guard whichever call sites someone remembered and
// drift from this one.
func (a *Attribution) UnmarshalJSON(data []byte) error {
	var wire attributionWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*a = NewAttribution(wire.Stream, wire.Workspace)
	return nil
}

// IssueEvent is the field-agnostic history record. Every mutation to an
// issue — status transitions, archive/delete flips, plain field updates —
// produces one event with the actor + reason and N field-change rows for
// the fields that actually moved. Action is optional intent metadata
// populated by named status transitions (start/done/close/reopen/etc.) and
// left empty for plain field updates; per-field actions do not exist.
//
// Attribution is append-only historical fact: written once when the event is
// recorded, never rewritten, and absent on every event older than the feature.
type IssueEvent struct {
	ID          ID            `json:"id"`
	IssueID     ID            `json:"issue_id"`
	Action      string        `json:"action,omitempty"`
	Reason      Text          `json:"reason"`
	Actor       Text          `json:"actor"`
	CreatedAt   time.Time     `json:"created_at"`
	Attribution Attribution   `json:"attribution,omitzero"`
	Changes     []FieldChange `json:"changes"`
}

// ActionCreated is the Action of the event an issue's creation records, whose
// actor is the issue's creator. Both engines record it under this name.
// [LAW:one-source-of-truth]
const ActionCreated = "created"

// ActionSettle is the action of an event recording a ticket carried onto a
// changed status set: a config apply that renamed or removed its status, or a
// sync landing a status another clone wrote under an older config. No command
// drives it, and it takes no lane.
const ActionSettle = "settle"

// Decided reports whether someone chose the event. A settle is nobody's
// choice: an apply or a sync carried the ticket onto a config's statuses at
// whatever instant it happened to run, so it never outranks a move a person
// made. [LAW:single-enforcer] every reader that weighs events as decisions
// asks here.
func (e IssueEvent) Decided() bool { return e.Action != ActionSettle }

type IssueDetail struct {
	Issue     Issue      `json:"issue"`
	Relations []Relation `json:"relations"`
	Comments  []Comment  `json:"comments"`
	Children  []Issue    `json:"children"`
	Siblings  []Issue    `json:"siblings"`
	BlockedBy []Issue    `json:"blocked_by"`
	Related   []Issue    `json:"related"`
	Blocks    []Issue    `json:"blocks"`
	Parent    *Issue     `json:"parent,omitempty"`
	// RedirectTarget is the canonical ticket a duplicate/superseded close
	// redirects to — the load-bearing "where did this work go" relationship,
	// hydrated from the issue's own redirect target, never from the relations
	// graph. Related carries only manual peer links, so the two render
	// independently: a redirect and a manual edge to the same ticket are two
	// facts, shown as two groups. [LAW:one-source-of-truth]
	RedirectTarget *Issue `json:"redirect_target,omitempty"`
	// FollowsUp is the ticket this one was filed as a follow-up of, hydrated
	// from the issue's own FollowsUp id; FollowUps are the tickets filed as
	// follow-ups of this one, the reverse reading of the same column. Neither
	// is read from the relations graph: the link is a birth fact on the row,
	// and the hierarchy places a follow-up beside its ticket, not under it.
	// A followed-up ticket whose row has since been purged hydrates as absent.
	// [LAW:one-source-of-truth]
	FollowsUp *Issue       `json:"follows_up,omitempty"`
	FollowUps []Issue      `json:"follow_ups"`
	Events    []IssueEvent `json:"events"`
	// PlanReviews is every law review recorded against any version of the
	// issue's plan, oldest first.
	PlanReviews []PlanReview `json:"plan_reviews"`
}

// ExportVersion is the export format every store writes. Version 7 names each
// ticket's status in the workspace's status set, with no phase in history;
// UnmarshalJSON carries an older file onto it (upgradeNamedStatuses). Version 6
// carries the config applies, version 5 the plan reviews and version 4 the purge
// records; an export from an earlier
// version does not carry them (Export.Carries). Version 3
// spells the blocked-by edge "blocked-by"; versions 1 and 2 spelled it
// "blocks", and UnmarshalJSON reads them through RelationTypeFromStored.
const ExportVersion = 7

type Export struct {
	Version     int          `json:"version"`
	WorkspaceID string       `json:"workspace_id"`
	ExportedAt  time.Time    `json:"exported_at"`
	Issues      []Issue      `json:"issues"`
	Relations   []Relation   `json:"relations"`
	Comments    []Comment    `json:"comments"`
	Labels      []Label      `json:"labels"`
	Events      []IssueEvent `json:"events"`
	Purges      []Purge      `json:"purges"`
	PlanReviews []PlanReview `json:"plan_reviews"`
	// ConfigApplies is every apply of a project config into the store.
	ConfigApplies []ConfigApply `json:"config_applies"`
	// versionsBehind is how many export versions older than ExportVersion
	// the file this export was decoded from is; zero for every export a
	// store builds. It is what Carries reads, and only decode sets it, so
	// "not carried" is a fact of the file and never of a nil slice.
	// [LAW:types-are-the-program]
	versionsBehind int
}

// MarshalJSON writes the export as the stored record of the workspace: each
// issue without the labels a read derives for it from the epics above, which
// no row holds. Every way an export is written (the sync file, a backup,
// `lit export`) encodes through here, so a derived label can reach none of
// them, and an epic's label change rewrites no child's row.
// [LAW:single-enforcer]
func (e Export) MarshalJSON() ([]byte, error) {
	type stored Export
	out := stored(e)
	out.Issues = slices.Clone(e.Issues)
	for i := range out.Issues {
		out.Issues[i].Inherited = nil
	}
	return json.Marshal(out)
}

// Carries reports whether this export carries the collection: an export
// decoded from a version older than the collection's Since does not, which is
// a different fact from carrying no rows of it.
func (e Export) Carries(c Collection) bool {
	return ExportVersion-e.versionsBehind >= c.Since()
}

// v1ExportHistory is the legacy history row produced by Version 1 exports.
// Version 2 replaces the "history" array with the richer "events" schema.
type v1ExportHistory struct {
	IssueID    ID        `json:"issue_id"`
	Action     string    `json:"action"`
	FromStatus string    `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Reason     string    `json:"reason"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
}

// v1EventID derives a deterministic, collision-resistant ID from a v1 history
// row's content so that merging two v1 exports never produces duplicate IDs
// for different events. Identical rows produce the same ID (safe dedup); rows
// with any differing field produce a distinct ID (safe merge).
func v1EventID(issueID ID, action, fromStatus, toStatus, createdBy string, createdAt time.Time) ID {
	key := strings.Join([]string{issueID.Raw(), action, fromStatus, toStatus, createdBy, createdAt.Format(time.RFC3339Nano)}, "|")
	sum := sha256.Sum256([]byte(key))
	return ID("evt-v1-" + hex.EncodeToString(sum[:8]))
}

// UnmarshalJSON handles v1 (history array), v2 (events array, blocked-by edges
// spelled "blocks"), v3, v4 (purge records), v5 (plan reviews) and v6 (config applies) export formats so old sync files and backup
// restores remain readable after each format change. The decoded value is in
// the current format whatever version it was read from, so it carries
// ExportVersion; how far behind the file was is kept for Carries, since an
// older file does not carry the collections declared after it.
// [LAW:single-enforcer] Version dispatch lives here; every JSON decode path
// (syncfile, backup, store tests) inherits it through json.Unmarshal.
func (e *Export) UnmarshalJSON(data []byte) error {
	// current is Export without its methods, so decoding into it reads every
	// field by its tag, a field added later included, with no list here to
	// keep in step. [LAW:one-source-of-truth]
	type current Export
	var raw struct {
		current
		// Issues shadows current's: a ticket is read as a row until the
		// applies below decide its status's category (SetIssues).
		Issues  []issueJSON       `json:"issues"`
		History []v1ExportHistory `json:"history"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// A newer lit's file may carry collections this one does not declare, and
	// reading it as current would drop them without a word.
	// [LAW:no-silent-failure]
	if raw.Version > ExportVersion {
		return fmt.Errorf("export format version %d is newer than this lit reads (%d): upgrade lit to read it", raw.Version, ExportVersion)
	}
	*e = Export(raw.current)
	e.Version = ExportVersion
	e.versionsBehind = ExportVersion - raw.Version
	if raw.Version < 3 {
		for i := range e.Relations {
			e.Relations[i].Type = RelationTypeFromStored(string(e.Relations[i].Type))
		}
	}
	// v1 exports carry "history" rows instead of "events". Convert each row to
	// an IssueEvent with a single status field-change so ReplaceFromExport and
	// merging work without special-casing the version downstream.
	if raw.Version < 2 && len(raw.History) > 0 {
		for _, h := range raw.History {
			e.Events = append(e.Events, IssueEvent{
				ID:        v1EventID(h.IssueID, h.Action, h.FromStatus, h.ToStatus, h.CreatedBy, h.CreatedAt),
				IssueID:   h.IssueID,
				Action:    h.Action,
				Reason:    Text(h.Reason),
				Actor:     Text(h.CreatedBy),
				CreatedAt: h.CreatedAt,
				Changes:   []FieldChange{{Field: "status", From: h.FromStatus, To: h.ToStatus}},
			})
		}
	}
	var rows []IssueRow
	if raw.Issues != nil {
		rows = make([]IssueRow, len(raw.Issues))
	}
	for i, payload := range raw.Issues {
		var err error
		if rows[i], err = payload.row(); err != nil {
			return err
		}
	}
	return e.SetIssues(rows, raw.Version < 7)
}

// SetIssues is the export holding rows as its issues, in their order, each
// leaf hydrated under the status set the export's own applies put in force:
// a ticket's category is that set's to say. legacy is a source written before
// statuses were named, whose rows and history are carried onto them first
// (upgradeNamedStatuses). [LAW:single-enforcer] every reader that assembles
// an export from rows (a JSON decode, a dump) mints its issues here.
func (e *Export) SetIssues(rows []IssueRow, legacy bool) error {
	if legacy {
		e.upgradeNamedStatuses(rows)
	}
	held, err := InForce(e.ConfigApplies)
	if err != nil {
		return err
	}
	set, err := held.Statuses()
	if err != nil {
		return fmt.Errorf("the export's config in force: %w", err)
	}
	e.Issues = nil
	if rows != nil {
		// A decoded export whose issues were null keeps them nil, as it was
		// written.
		e.Issues = make([]Issue, len(rows))
	}
	for i, row := range rows {
		if row.status == nil {
			e.Issues[i] = row.issue
			continue
		}
		if e.Issues[i], err = HydrateStatus(row.issue, *row.status, set); err != nil {
			return err
		}
	}
	return nil
}
