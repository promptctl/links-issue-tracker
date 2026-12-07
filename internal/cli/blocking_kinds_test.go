package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// blockingKinds is every kind the registry declares blocking, in declaration
// order: the set each test that must cover every blocking kind ranges over.
func blockingKinds() []annotation.Kind {
	var blocking []annotation.Kind
	for _, kind := range annotation.Kinds() {
		if kind.ReadinessRole() == annotation.RoleBlocking {
			blocking = append(blocking, kind)
		}
	}
	return blocking
}

// pinnedBlocking is how one blocking kind reads and routes, written out by
// hand: what every surface that reports or enforces a block reads off a reason
// of that kind.
type pinnedBlocking struct {
	dependencies  string // DependencyLabels, formatted and comma-joined
	prerequisite  bool
	inWaitersLane bool
	heldByItself  bool
	awaitsOutside bool
	phrase        string
	clearing      string
}

// Every blocking kind phrases, clears and routes exactly as pinned here, both
// as a reason about the issue itself and as one an epic passes down. The
// table's keys are the registry's blocking kinds, so a kind added to the
// registry fails here until someone writes down how it reads and routes. The
// issue blocked is gate-1; a reason passed down is held by its epic, epic-1.
func TestBlockingKindRoutingIsPinned(t *testing.T) {
	t.Parallel()
	const moved = "; or when gate-1 moves out from under epic-1 (`lit parent set --child gate-1 --parent <epic>`)"
	// detail is the annotation message each kind is classified from.
	detail := map[annotation.Kind]string{
		annotation.MissingField:          "title",
		annotation.OpenDependency:        "gate-2",
		annotation.EarlierSiblingPending: "gate-2",
	}
	type origins struct{ own, passed pinnedBlocking }
	pinned := map[annotation.Kind]origins{
		annotation.MissingField: {
			own: pinnedBlocking{
				heldByItself: true,
				phrase:       "missing title",
				clearing:     "missing title: clears when gate-1's title is set",
			},
			passed: pinnedBlocking{
				heldByItself: true,
				phrase:       "missing title (via epic epic-1)",
				clearing:     "missing title (via epic epic-1): clears when epic-1's title is set" + moved,
			},
		},
		annotation.OpenDependency: {
			own: pinnedBlocking{
				dependencies: "gate-2",
				prerequisite: true,
				phrase:       "blocker gate-2 still open",
				clearing:     "blocker gate-2 still open: clears when gate-2 is done or closed, or when `lit dep rm gate-1 --blocked-by gate-2` drops the edge",
			},
			passed: pinnedBlocking{
				dependencies: "gate-2 (via epic epic-1)",
				prerequisite: true,
				phrase:       "blocker gate-2 still open (via epic epic-1)",
				clearing:     "blocker gate-2 still open (via epic epic-1): clears when gate-2 is done or closed, or when `lit dep rm epic-1 --blocked-by gate-2` drops the edge" + moved,
			},
		},
		annotation.NeedsDesign: {
			own: pinnedBlocking{
				heldByItself: true,
				phrase:       "needs-design",
				clearing:     "needs-design: clears when `lit label rm gate-1 needs-design` removes the label, once the work it marks is settled",
			},
			passed: pinnedBlocking{
				heldByItself: true,
				phrase:       "needs-design (via epic epic-1)",
				clearing:     "needs-design (via epic epic-1): clears when `lit label rm epic-1 needs-design` removes the label, once the work it marks is settled" + moved,
			},
		},
		annotation.External: {
			own: pinnedBlocking{
				heldByItself:  true,
				awaitsOutside: true,
				phrase:        "external",
				clearing:      "external: clears when `lit label rm gate-1 external` removes the label, once the work it marks is settled",
			},
			passed: pinnedBlocking{
				heldByItself:  true,
				awaitsOutside: true,
				phrase:        "external (via epic epic-1)",
				clearing:      "external (via epic epic-1): clears when `lit label rm epic-1 external` removes the label, once the work it marks is settled" + moved,
			},
		},
		annotation.EarlierSiblingPending: {
			own: pinnedBlocking{
				prerequisite:  true,
				inWaitersLane: true,
				phrase:        "earlier sibling gate-2 still open",
				clearing:      "earlier sibling gate-2 still open: clears when gate-2 is done or closed, or when gate-1 leaves that lane (`lit update gate-1 --lane <key>`) or is ranked ahead of it (`lit rank gate-1 --above gate-2`)",
			},
			passed: pinnedBlocking{
				prerequisite: true,
				phrase:       "earlier sibling gate-2 still open (via epic epic-1)",
				clearing:     "earlier sibling gate-2 still open (via epic epic-1): clears when gate-2 is done or closed, or when epic-1 leaves that lane (`lit update epic-1 --lane <key>`) or is ranked ahead of it (`lit rank epic-1 --above gate-2`)" + moved,
			},
		},
	}

	blocking := blockingKinds()
	if len(pinned) != len(blocking) {
		t.Errorf("pinned %d kinds, the registry has %d blocking kinds", len(pinned), len(blocking))
	}

	for _, kind := range blocking {
		want, ok := pinned[kind]
		if !ok {
			t.Errorf("blocking kind %s is not pinned", kind)
			continue
		}
		for _, origin := range []struct {
			name string
			via  model.ID
			want pinnedBlocking
		}{{"own", "", want.own}, {"passed down", "epic-1", want.passed}} {
			t.Run(kind.String()+"/"+origin.name, func(t *testing.T) {
				t.Parallel()
				readiness := ClassifyReadiness([]annotation.Annotation{{Kind: kind, Message: detail[kind], Via: origin.via}})
				reasons, isBlocked := readiness.Blocked()
				if !isBlocked {
					t.Fatalf("a %s annotation classified as ready", kind)
				}
				reason := reasons.first
				var dependencies []string
				for _, label := range readiness.DependencyLabels() {
					dependencies = append(dependencies, fmt.Sprint(label))
				}
				got := pinnedBlocking{
					dependencies:  strings.Join(dependencies, ", "),
					prerequisite:  len(readiness.Prerequisites()) == 1,
					inWaitersLane: reason.inWaitersLane(),
					heldByItself:  readiness.HeldByItself(),
					awaitsOutside: readiness.AwaitsOutside(),
					phrase:        reason.Phrase(),
					clearing:      reason.clearing("gate-1"),
				}
				if got != origin.want {
					t.Errorf("%s (%s) reads and routes as\n  %+v\nwant\n  %+v", kind, origin.name, got, origin.want)
				}
			})
		}
	}
}

// The label annotator raises the reserved labels' kinds in declaration order,
// whatever order the issue lists its labels in, so every surface prints them
// in one order.
func TestReservedLabelsRaiseTheirKindsInDeclarationOrder(t *testing.T) {
	t.Parallel()
	got, err := newBlockingLabelAnnotator()(context.Background(), model.Issue{Labels: []model.Text{annotation.ExternalLabel, "plain", annotation.NeedsDesignLabel}})
	if err != nil {
		t.Fatal(err)
	}
	want := []annotation.Annotation{
		{Kind: annotation.NeedsDesign, Message: annotation.NeedsDesignLabel},
		{Kind: annotation.External, Message: annotation.ExternalLabel},
	}
	if !slices.Equal(got, want) {
		t.Errorf("annotations = %v, want %v", got, want)
	}
}
