package cli

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// pinnedBlocking is how one blocking kind reads and routes, written out by
// hand: what every surface that reports or enforces a block reads off a reason
// of that kind.
type pinnedBlocking struct {
	detail        string
	dependencies  []string // DependencyLabels, formatted
	prerequisite  bool
	inWaitersLane bool
	heldByItself  bool
	awaitsOutside bool
	phrase        string
	clears        string
}

// Every blocking kind phrases, clears and routes exactly as pinned here. The
// table's keys are the registry's blocking kinds, so a kind added to the
// registry fails here until someone writes down how it reads and routes.
// The issue it blocks, gate-1, sits under epic-1, which also gates on gate-2,
// so a dependency's clearing act names the epic's edge as well as its own.
func TestBlockingKindRoutingIsPinned(t *testing.T) {
	t.Parallel()
	pinned := map[annotation.Kind]pinnedBlocking{
		annotation.MissingField: {
			detail:       "title",
			heldByItself: true,
			phrase:       "missing title",
			clears:       "clears when the ticket's title is set",
		},
		annotation.OpenDependency: {
			detail:       "gate-2",
			dependencies: []string{"gate-2"},
			prerequisite: true,
			phrase:       "blocker gate-2 still open",
			clears:       "clears when gate-2 is done or closed, or when `lit dep rm gate-1 --blocked-by gate-2` and `lit dep rm epic-1 --blocked-by gate-2` drops every edge that holds it",
		},
		annotation.InheritedDependency: {
			detail:       "gate-2",
			dependencies: []string{"gate-2 (via epic)"},
			prerequisite: true,
			phrase:       "blocker gate-2 (via epic) still open",
			clears:       "clears when gate-2 is done or closed, or when `lit dep rm epic-1 --blocked-by gate-2` drops every edge that holds it",
		},
		annotation.NeedsDesign: {
			heldByItself: true,
			phrase:       "needs-design",
			clears:       "clears when `lit label rm gate-1 needs-design` removes the label, once the work it marks is settled",
		},
		annotation.External: {
			heldByItself:  true,
			awaitsOutside: true,
			phrase:        "external",
			clears:        "clears when `lit label rm gate-1 external` removes the label, once the work it marks is settled",
		},
		annotation.EarlierSiblingPending: {
			detail:        "gate-2",
			prerequisite:  true,
			inWaitersLane: true,
			phrase:        "earlier sibling gate-2 still open",
			clears:        "clears when gate-2 is done or closed, or when gate-1 leaves that lane (`lit update gate-1 --lane <key>`) or is ranked ahead of it (`lit rank gate-1 --above gate-2`)",
		},
	}

	var blocking []annotation.Kind
	for _, kind := range annotation.Kinds() {
		if kind.ReadinessRole() == annotation.RoleBlocking {
			blocking = append(blocking, kind)
		}
	}
	if len(pinned) != len(blocking) {
		t.Errorf("pinned %d kinds, the registry has %d blocking kinds", len(pinned), len(blocking))
	}

	epic := model.Issue{ID: "epic-1", IssueType: model.TypeEpic}
	blocked := blockedIssue{
		relations: storage.IssueRelations{Issue: model.Issue{ID: "gate-1"}, Parent: &epic},
		ancestry: heldAncestry{ancestry: epicAncestry{
			relations: map[model.ID]storage.IssueRelations{epic.ID: {Issue: epic}},
			gates:     map[model.ID][]model.Issue{epic.ID: {{ID: "gate-2"}}},
		}},
	}
	for _, kind := range blocking {
		t.Run(kind.String(), func(t *testing.T) {
			t.Parallel()
			want, ok := pinned[kind]
			if !ok {
				t.Fatalf("blocking kind %s is not pinned", kind)
			}
			readiness := ClassifyReadiness([]annotation.Annotation{{Kind: kind, Message: want.detail}})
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
				detail:        want.detail,
				dependencies:  dependencies,
				prerequisite:  len(readiness.Prerequisites()) == 1,
				inWaitersLane: reason.inWaitersLane(),
				heldByItself:  readiness.HeldByItself(),
				awaitsOutside: readiness.AwaitsOutside(),
				phrase:        reason.Phrase(),
				clears:        reason.clears(blocked),
			}
			if !slices.Equal(got.dependencies, want.dependencies) || got.prerequisite != want.prerequisite ||
				got.inWaitersLane != want.inWaitersLane || got.heldByItself != want.heldByItself ||
				got.awaitsOutside != want.awaitsOutside || got.phrase != want.phrase || got.clears != want.clears {
				t.Errorf("%s reads and routes as\n  %+v\nwant\n  %+v", kind, got, want)
			}
		})
	}
}

// Every kind the registry calls blocking is declared exactly once, completely,
// and nothing else is declared, so no blocking kind reaches a surface without
// a phrase, a clearing act and an answer to every routing question.
func TestEveryBlockingKindIsDeclared(t *testing.T) {
	t.Parallel()
	declared := map[annotation.Kind]int{}
	for _, d := range blockingKinds {
		declared[d.kind]++
		if d.kind.ReadinessRole() != annotation.RoleBlocking {
			t.Errorf("%s is declared but its role is not blocking", d.kind)
		}
		switch holds := d.holds.(type) {
		case raisedByLabel:
			if holds.label == "" || holds.settles == settlementInvalid {
				t.Errorf("%s is raised by label %q, settled %d", d.kind, holds.label, holds.settles)
			}
		case dependsOn, earlierInLane, missingField:
		default:
			t.Errorf("%s is held by %T", d.kind, d.holds)
		}
	}
	for _, kind := range annotation.Kinds() {
		want := 0
		if kind.ReadinessRole() == annotation.RoleBlocking {
			want = 1
		}
		if declared[kind] != want {
			t.Errorf("%s is declared %d times, want %d", kind, declared[kind], want)
		}
	}
}

// The label annotator raises the reserved labels' kinds in declaration order,
// whatever order the issue lists its labels in, so every surface prints them
// in one order.
func TestReservedLabelsRaiseTheirKindsInDeclarationOrder(t *testing.T) {
	t.Parallel()
	got, err := newBlockingLabelAnnotator()(context.Background(), model.Issue{Labels: []model.Text{ExternalLabel, "plain", NeedsDesignLabel}})
	if err != nil {
		t.Fatal(err)
	}
	want := []annotation.Annotation{
		{Kind: annotation.NeedsDesign, Message: NeedsDesignLabel},
		{Kind: annotation.External, Message: ExternalLabel},
	}
	if !slices.Equal(got, want) {
		t.Errorf("annotations = %v, want %v", got, want)
	}
}
