package annotation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

type kindDef struct {
	key         string
	disposition disposition
	// passedDown is the kind a blocking kind is raised as on the issues under
	// an epic it holds back: the kind's ViaEpic twin, minted with it. The zero
	// Kind for a kind that does not block, and for a twin itself.
	passedDown Kind
}

// disposition is how a kind disposes toward readiness, declared where the kind
// is minted: a Blocker for a kind that blocks pulling an issue, a signal for
// one that does not. Both are sealed in this package by the unexported
// method.
type disposition interface{ disposition() }

// signal is the disposition of a kind that informs readiness without blocking
// it. Its arms are the three non-blocking roles and nothing else, so a signal
// can name neither RoleBlocking nor an invalid role.
// [LAW:types-are-the-program]
type signal interface {
	disposition
	role() ReadinessRole
}

type (
	stalenessSignal   struct{}
	rankHygieneSignal struct{}
	noSignal          struct{}
)

func (stalenessSignal) disposition()   {}
func (rankHygieneSignal) disposition() {}
func (noSignal) disposition()          {}

func (stalenessSignal) role() ReadinessRole   { return RoleOrphaned }
func (rankHygieneSignal) role() ReadinessRole { return RoleRankInversion }
func (noSignal) role() ReadinessRole          { return RoleNone }

// ReadinessRole is the readiness family a kind belongs to, read off the
// disposition the kind was minted with: RoleBlocking exactly when that
// disposition is a Blocker, and the signal's role otherwise. Whether a kind
// blocks is a property carried by the kind itself — not a side-list a
// consumer maintains in parallel.
// [LAW:one-source-of-truth] "Does it block" is the Blocker check itself, so
// it cannot disagree with how the kind blocks.
// [LAW:types-are-the-program] The disposition a switch would otherwise infer
// from a maintained slice is encoded where the kind is defined; a new kind
// cannot be added without classifying it (register requires this argument).
type ReadinessRole int

const (
	roleInvalid       ReadinessRole = iota // zero value: never a valid classification
	RoleBlocking                           // prevents pulling the issue now
	RoleOrphaned                           // staleness signal, not a blocker
	RoleRankInversion                      // rank-hygiene signal, not a blocker
	RoleNone                               // ordering/advisory only, invisible to readiness
)

// Kind identifies a category of annotation.
// The zero value is invalid; only the package registry produces valid kinds.
// [LAW:single-enforcer] New annotation types and kind validity are enforced here.
type Kind struct {
	def *kindDef
}

// Blocker is how the kind holds an issue back, as it was minted, and false
// for a kind that does not block and for the zero Kind.
func (k Kind) Blocker() (Blocker, bool) {
	if k.def == nil {
		return nil, false
	}
	by, blocks := k.def.disposition.(Blocker)
	return by, blocks
}

// ReadinessRole reports the readiness family this kind belongs to. The zero
// Kind has no role; ClassifyReadiness fails loudly rather than treating it as
// ready, so a corrupt or unclassified kind can never silently pass the gate.
func (k Kind) ReadinessRole() ReadinessRole {
	if k.def == nil {
		return roleInvalid
	}
	return roleOf(k.def.key, k.def.disposition)
}

// roleOf reads a disposition's readiness role: RoleBlocking for a Blocker,
// the signal's own role otherwise. register calls it on every kind it mints,
// so a disposition that is neither — nil included — fails at its declaration
// line, not where a reader first meets the kind.
func roleOf(key string, d disposition) ReadinessRole {
	switch d := d.(type) {
	case Blocker:
		return RoleBlocking
	case signal:
		return d.role()
	}
	panic("annotation: kind " + key + " has a disposition that is neither a Blocker nor a signal")
}

// PassedDown is the kind a reason of this kind is raised as on an issue under
// an epic it holds back: its ViaEpic twin, which register mints beside every
// blocking kind, so no blocking kind can hold an epic back without holding back
// what is under it. The zero Kind for a kind that does not block.
// [LAW:single-enforcer]
func (k Kind) PassedDown() Kind {
	if k.def == nil {
		return Kind{}
	}
	return k.def.passedDown
}

// String returns the serialization key for this kind.
func (k Kind) String() string {
	if k.def == nil {
		return ""
	}
	return k.def.key
}

// MarshalJSON serializes the kind as a JSON string.
func (k Kind) MarshalJSON() ([]byte, error) {
	if k.def == nil {
		return nil, fmt.Errorf("marshal annotation kind: invalid kind")
	}
	return json.Marshal(k.def.key)
}

// UnmarshalJSON deserializes a JSON string into a Kind.
func (k *Kind) UnmarshalJSON(data []byte) error {
	var key string
	if err := json.Unmarshal(data, &key); err != nil {
		return err
	}
	parsed, ok := parseKind(key)
	if !ok {
		return fmt.Errorf("unknown annotation kind %q", key)
	}
	*k = parsed
	return nil
}

// [LAW:single-enforcer] The registry is the single authority for valid kinds,
// populated only by register — there is no second hand-maintained list to drift.
var (
	kindRegistry    = map[string]Kind{}
	registeredKinds []Kind // canonical kinds in declaration order, for stable enumeration
)

// register mints a kind with its disposition and records it as the single
// authority for kind validity. Requiring the disposition at the one birth site
// is the compile-time gate: a new kind line cannot be written without saying
// how it disposes toward readiness, and a blocking kind cannot be written
// without saying how it blocks — its phrase, its clearing act and how routing
// treats it are all read off its Blocker, so adding one is this one line.
// [LAW:one-source-of-truth] One birth site for every kind.
// [LAW:single-enforcer] Keys are unique here, and so are reserved labels: a
// label is what the label annotator matches, so it raises one kind.
func register(key string, d disposition) Kind {
	roleOf(key, d)
	if _, exists := kindRegistry[key]; exists {
		panic("annotation: duplicate kind key " + key)
	}
	if label, ok := d.(ReservedLabel); ok {
		for _, other := range registeredKinds {
			if taken, ok := other.def.disposition.(ReservedLabel); ok && taken.Label == label.Label {
				panic("annotation: reserved label " + label.Label + " raises both " + other.def.key + " and " + key)
			}
		}
	}
	k := Kind{def: &kindDef{key: key, disposition: d}}
	kindRegistry[key] = k
	registeredKinds = append(registeredKinds, k)
	if by, blocks := d.(Blocker); blocks {
		if _, passed := by.(ViaEpic); !passed {
			k.def.passedDown = register("inherited_"+key, ViaEpic{Of: by})
		}
	}
	return k
}

var (
	MissingField          = register("missing_field", RequiredField{})                                      // a required field is empty or unset
	OpenDependency        = register("open_dependency", Dependency{})                                       // issue depends on an open ticket
	RankInversion         = register("rank_inversion", rankHygieneSignal{})                                 // dependency is ranked below the dependent
	Orphaned              = register("orphaned", stalenessSignal{})                                         // in_progress with no update past the orphaned threshold
	NeedsDesign           = register("needs_design", ReservedLabel{Label: NeedsDesignLabel})                // carries the needs-design label
	External              = register("external", ReservedLabel{Label: ExternalLabel, SettledOutside: true}) // carries the external label: the issue waits on an event outside this repo
	EarlierSiblingPending = register("earlier_sibling_pending", EarlierSibling{})                           // an earlier same-lane sibling under the parent epic is still open
	FocusPath             = register("focus_path", noSignal{})                                              // a focused goal or a derived prerequisite of one; the backlog/next focus-scope membership fact
)

func init() {
	// "blocked_by" is a deserialization alias for data written before the rename
	// to "open_dependency"; it resolves to the same kind, not a new one — so it
	// is registered as an alias here, never minted as its own kind.
	kindRegistry["blocked_by"] = OpenDependency
	// "inherited_dependency" is the key an epic's open dependency was read
	// under before every blocking kind was passed down by one rule; it resolves
	// to that kind's twin.
	kindRegistry["inherited_dependency"] = OpenDependency.PassedDown()
}

// Kinds returns all registered kinds in declaration order. Aliases are not
// included — only the canonical kinds register mints.
func Kinds() []Kind {
	return append([]Kind(nil), registeredKinds...)
}

func parseKind(key string) (Kind, bool) {
	kind, ok := kindRegistry[key]
	return kind, ok
}

// Annotation is a computed fact about an issue.
type Annotation struct {
	Kind    Kind   `json:"kind"`
	Message string `json:"message"`
	// Via is the epic a reason was passed down from: set on a PassedDown
	// kind, and on no other. [LAW:parse-dont-validate] ClassifyReadiness is
	// where a mismatch is refused.
	Via model.ID `json:"via,omitempty"`
}

// ParentEpicRef identifies an issue's containing epic by id and title.
// Present only when the issue has a parent AND the parent is type=epic —
// the single most important context for an agent deciding which leaf to
// claim.
type ParentEpicRef struct {
	ID    model.ID   `json:"id"`
	Title model.Text `json:"title"`
}

// AnnotatedIssue pairs an issue with its computed annotations.
// [LAW:one-type-per-behavior] All issues flow through this single type regardless
// of what annotations they carry. Consumers interpret annotations via predicates.
type AnnotatedIssue struct {
	model.Issue
	Annotations []Annotation   `json:"annotations"`
	ParentEpic  *ParentEpicRef `json:"parent_epic,omitempty"`
}

func (a AnnotatedIssue) MarshalJSON() ([]byte, error) {
	var payload map[string]any
	issueData, err := json.Marshal(a.Issue)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(issueData, &payload); err != nil {
		return nil, err
	}
	payload["annotations"] = a.Annotations
	if a.ParentEpic != nil {
		payload["parent_epic"] = a.ParentEpic
	}
	return json.Marshal(payload)
}

func (a *AnnotatedIssue) UnmarshalJSON(data []byte) error {
	var issue model.Issue
	if err := json.Unmarshal(data, &issue); err != nil {
		return err
	}
	var payload struct {
		Annotations []Annotation   `json:"annotations"`
		ParentEpic  *ParentEpicRef `json:"parent_epic"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	a.Issue = issue
	a.Annotations = payload.Annotations
	a.ParentEpic = payload.ParentEpic
	return nil
}

// Annotator computes annotations for a single issue.
type Annotator func(ctx context.Context, issue model.Issue) ([]Annotation, error)

// Annotate applies all annotators to every issue unconditionally.
// [LAW:dataflow-not-control-flow] Every issue flows through every annotator.
// Variability is in the annotation values, not in whether annotators execute.
func Annotate(ctx context.Context, issues []model.Issue, annotators ...Annotator) ([]AnnotatedIssue, error) {
	result := make([]AnnotatedIssue, len(issues))
	for i, issue := range issues {
		var all []Annotation
		for _, annotator := range annotators {
			annotations, err := annotator(ctx, issue)
			if err != nil {
				return nil, err
			}
			all = append(all, annotations...)
		}
		if all == nil {
			all = []Annotation{}
		}
		result[i] = AnnotatedIssue{
			Issue:       issue,
			Annotations: all,
		}
	}
	return result, nil
}

// HasAny returns true if any annotation has a kind matching one of the given kinds.
// This is a neutral utility — the caller decides which kinds matter and why.
func HasAny(annotations []Annotation, kinds ...Kind) bool {
	for _, a := range annotations {
		for _, k := range kinds {
			if a.Kind == k {
				return true
			}
		}
	}
	return false
}
