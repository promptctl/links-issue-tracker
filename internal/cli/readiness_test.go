package cli

import (
	"reflect"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// TestClassifyReadinessPerKind is the contract test for the single
// annotation→readiness enforcer: every annotation kind maps to exactly one
// classification family (blocking, orphaned, rank hygiene) or to none
// (FocusPath — the view-scope fact, deliberately invisible to readiness).
func TestClassifyReadinessPerKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		ann            annotation.Annotation
		wantReady      bool
		wantBlocking   []BlockingReason
		wantOrphaned   bool
		wantInversions []string
	}{
		{
			name:         "missing_field blocks",
			ann:          annotation.Annotation{Kind: annotation.MissingField, Message: "title"},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.MissingField, Detail: "title"}},
		},
		{
			name:         "open_dependency blocks",
			ann:          annotation.Annotation{Kind: annotation.OpenDependency, Message: "dep-1"},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.OpenDependency, Detail: "dep-1"}},
		},
		{
			name:         "inherited_dependency blocks",
			ann:          annotation.Annotation{Kind: annotation.InheritedDependency, Message: "gate-1"},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.InheritedDependency, Detail: "gate-1"}},
		},
		{
			name:         "needs_design blocks",
			ann:          annotation.Annotation{Kind: annotation.NeedsDesign, Message: NeedsDesignLabel},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.NeedsDesign, Detail: NeedsDesignLabel}},
		},
		{
			name:         "external blocks",
			ann:          annotation.Annotation{Kind: annotation.External, Message: ExternalLabel},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.External, Detail: ExternalLabel}},
		},
		{
			name:         "earlier_sibling_pending blocks",
			ann:          annotation.Annotation{Kind: annotation.EarlierSiblingPending, Message: "sib-1"},
			wantReady:    false,
			wantBlocking: []BlockingReason{{Kind: annotation.EarlierSiblingPending, Detail: "sib-1"}},
		},
		{
			name:         "orphaned is staleness, not blocking",
			ann:          annotation.Annotation{Kind: annotation.Orphaned, Message: "in_progress for 7h"},
			wantReady:    true,
			wantOrphaned: true,
		},
		{
			name:           "rank_inversion is hygiene, not blocking",
			ann:            annotation.Annotation{Kind: annotation.RankInversion, Message: "dep-1"},
			wantReady:      true,
			wantInversions: []string{"dep-1"},
		},
		{
			name:      "focus_path is scope, invisible to readiness",
			ann:       annotation.Annotation{Kind: annotation.FocusPath, Message: "goal-1"},
			wantReady: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ClassifyReadiness([]annotation.Annotation{tc.ann})
			if got := r.IsReady(); got != tc.wantReady {
				t.Errorf("IsReady() = %v, want %v", got, tc.wantReady)
			}
			if got := r.BlockingReasons(); !slices.Equal(got, tc.wantBlocking) {
				t.Errorf("BlockingReasons() = %v, want %v", got, tc.wantBlocking)
			}
			if got := r.IsOrphaned(); got != tc.wantOrphaned {
				t.Errorf("IsOrphaned() = %v, want %v", got, tc.wantOrphaned)
			}
			if got := r.RankInversions(); !reflect.DeepEqual(got, tc.wantInversions) {
				t.Errorf("RankInversions() = %v, want %v", got, tc.wantInversions)
			}
		})
	}
}

// TestClassifyReadinessCoversEveryRegisteredKind pins that the readiness gate
// is total over the kind registry: every kind annotation can produce flows
// through ClassifyReadiness routed by its declared role, never falling through
// to a silent "ready". A kind whose role is RoleBlocking must make the issue
// not-ready; only RoleNone/Orphaned/RankInversion kinds classify as ready.
// It guards against a new kind that should block but isn't classified reading
// as pullable.
func TestClassifyReadinessCoversEveryRegisteredKind(t *testing.T) {
	t.Parallel()
	for _, kind := range annotation.Kinds() {
		t.Run(kind.String(), func(t *testing.T) {
			r := ClassifyReadiness([]annotation.Annotation{{Kind: kind, Message: "x"}})
			switch kind.ReadinessRole() {
			case annotation.RoleBlocking:
				if r.IsReady() {
					t.Errorf("blocking kind %q classified as ready", kind.String())
				}
			case annotation.RoleOrphaned:
				if !r.IsOrphaned() || !r.IsReady() {
					t.Errorf("orphaned kind %q: IsOrphaned=%v IsReady=%v, want true/true", kind.String(), r.IsOrphaned(), r.IsReady())
				}
			case annotation.RoleRankInversion:
				if len(r.RankInversions()) != 1 || !r.IsReady() {
					t.Errorf("rank-inversion kind %q: inversions=%d IsReady=%v, want 1/true", kind.String(), len(r.RankInversions()), r.IsReady())
				}
			case annotation.RoleNone:
				if !r.IsReady() || r.IsOrphaned() || len(r.RankInversions()) != 0 {
					t.Errorf("role-none kind %q must be invisible to readiness, got ready=%v orphaned=%v inversions=%d", kind.String(), r.IsReady(), r.IsOrphaned(), len(r.RankInversions()))
				}
			default:
				t.Fatalf("kind %q has an uninterpreted readiness role", kind.String())
			}
		})
	}
}

// TestClassifyReadinessNoAnnotations pins the project invariant: an empty
// annotation set classifies as ready because there are zero blocking reasons —
// readiness is always the typed interpretation, never `len(annotations) == 0`
// used as a proxy.
func TestClassifyReadinessNoAnnotations(t *testing.T) {
	t.Parallel()
	r := ClassifyReadiness(nil)
	if !r.IsReady() {
		t.Fatal("no annotations must classify as ready")
	}
	if r.IsOrphaned() || len(r.RankInversions()) != 0 || len(r.DependencyIDs()) != 0 {
		t.Fatal("no annotations must classify with zero facts in every family")
	}
}

// TestClassifyReadinessComposite exercises one issue carrying facts from every
// family at once: blocking, staleness, hygiene, and ordering coexist without
// masking each other, and DependencyIDs projects only the open dependencies.
func TestClassifyReadinessComposite(t *testing.T) {
	t.Parallel()
	r := ClassifyReadiness([]annotation.Annotation{
		{Kind: annotation.OpenDependency, Message: "dep-1"},
		{Kind: annotation.OpenDependency, Message: "dep-2"},
		{Kind: annotation.MissingField, Message: "title"},
		{Kind: annotation.RankInversion, Message: "dep-2"},
		{Kind: annotation.Orphaned, Message: "in_progress for 7h"},
		{Kind: annotation.FocusPath, Message: "goal-1"},
	})
	if r.IsReady() {
		t.Error("blocking reasons present, must not be ready")
	}
	if got := len(r.BlockingReasons()); got != 3 {
		t.Errorf("BlockingReasons() len = %d, want 3", got)
	}
	if got, want := r.DependencyIDs(), []model.ID{"dep-1", "dep-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DependencyIDs() = %v, want %v", got, want)
	}
	if !r.IsOrphaned() {
		t.Error("orphaned fact lost in composite classification")
	}
	if got, want := r.RankInversions(), []string{"dep-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RankInversions() = %v, want %v", got, want)
	}
}

// A reserved blocking label is phrased from the label table, not from the
// annotation's message, so an annotation that crossed a boundary without its
// message still names the label rather than printing an empty reason.
func TestReservedBlockingLabelsPhraseWithoutAMessage(t *testing.T) {
	t.Parallel()
	for _, reserved := range blockingLabels {
		if got := (BlockingReason{Kind: reserved.kind}).Phrase(); got != reserved.label {
			t.Errorf("BlockingReason{Kind: %s}.Phrase() = %q, want %q", reserved.kind, got, reserved.label)
		}
	}
}
