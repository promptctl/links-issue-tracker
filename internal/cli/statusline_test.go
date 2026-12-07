package cli

import (
	"reflect"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/statusline"
)

// Each `lit next` outcome tells the file what it holds: the pick when the
// question was the plain one, and the checkout's own work in flight, with its
// rollup progress and its status, whatever narrowed it.
func TestNextOutcomesBecomeStatuslineFacts(t *testing.T) {
	t.Parallel()
	epic := model.Issue{ID: "t-epic", IssueType: model.TypeEpic}
	inFlight := hydratedIssue(t, "t-1", nil, "review")
	inFlight.Title = "One"
	lanemates := []model.Issue{inFlight, hydratedIssue(t, "t-2", nil, "closed"), hydratedIssue(t, "t-3", nil, "merge")}
	parents := map[model.ID]model.ID{}
	for _, issue := range lanemates {
		parents[issue.ID] = epic.ID
	}
	// The in-flight ticket is in review; a lanemate in another status lends
	// the in-flight ticket nothing.
	evidence, err := claims.NewEvidence(append(lanemates, epic), parents, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := annotation.AnnotatedIssue{Issue: inFlight}
	resumed := ResumedOwnWork{Row: row}
	ticket := statusline.Ticket{ID: "t-1", Title: "One"}
	started := statusline.NewStarted(ticket, statusline.RollupProgress{CompletedCount: 1, TotalCount: 3})
	status := statusline.StatusRead{ID: "t-1", Status: "review"}
	cases := []struct {
		name    string
		outcome NextOutcome
		plain   bool
		want    statusline.Facts
	}{
		{"a fresh pick", ServedFromNewLane{poolPick{Row: row}}, true, statusline.Facts{statusline.Picked{Ticket: &ticket}}},
		{"a narrowed fresh pick", ServedFromNewLane{poolPick{Row: row}}, false, nil},
		{"own work handed back", resumed, true, statusline.Facts{started, status, statusline.Picked{Ticket: &ticket}}},
		{"own work handed back to a narrowed question", resumed, false, statusline.Facts{started, status}},
		{"nothing to pick", NoWork{}, true, statusline.Facts{statusline.Picked{}}},
		{"a scope with nothing left", Exhausted{}, true, statusline.Facts{statusline.Picked{}}},
		{"nothing to pick for a narrowed question", NoWork{}, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextStatuslineFacts(tc.outcome, tc.plain, evidence); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("nextStatuslineFacts(%T, plain=%v) = %#v, want %#v", tc.outcome, tc.plain, got, tc.want)
			}
		})
	}
}
