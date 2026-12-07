package storage

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func storedIssue(id model.ID, issueType model.IssueType, retention model.Retention, status model.StatusView) StoredIssue {
	issue := model.Issue{ID: id, Title: model.Text(id), IssueType: issueType, Topic: "core", Labels: model.Texts([]string{})}
	issue.SetRetention(retention)
	return StoredIssue{Issue: issue, Status: status}
}

// A container's state reads the children visible under it: a live container
// only its live children, a container out of the flow every child it had.
// The child is in implementation, so an epic that counts it is active, and
// one that does not is an empty container, not started.
func TestAContainerCountsOnlyTheChildrenVisibleUnderIt(t *testing.T) {
	archived := model.Archived{At: time.Unix(1, 0)}
	for _, tc := range []struct {
		name        string
		epic, child model.Retention
		want        model.Category
	}{
		{"live epic, live child", model.Live{}, model.Live{}, model.CategoryActive},
		{"live epic, archived child", model.Live{}, archived, model.CategoryNotStarted},
		{"archived epic, live child", archived, model.Live{}, model.CategoryActive},
		{"archived epic, archived child", archived, archived, model.CategoryActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []StoredIssue{
				storedIssue("epic", model.TypeEpic, tc.epic, model.StatusView{}),
				storedIssue("child", model.TypeTask, tc.child, model.StatusView{Value: "impl"}),
			}
			graph, err := NewIssueGraph(rows, []model.Relation{{SrcID: "child", DstID: "epic", Type: model.RelParentChild}}, model.DefaultStatuses(), func(int, AncestryShape) {})
			if err != nil {
				t.Fatalf("NewIssueGraph error = %v", err)
			}
			at := slices.IndexFunc(graph.Issues(), func(issue model.Issue) bool { return issue.ID == "epic" })
			if got := graph.Issues()[at].Category(); got != tc.want {
				t.Errorf("epic category = %v, want %v", got, tc.want)
			}
		})
	}
}

// Two epics each the other's child have no root, so neither has a state to
// derive: the graph refuses them by name rather than descending forever, and
// what its tree order read and met is reported before the refusal.
func TestTheGraphRefusesAParentLoopByName(t *testing.T) {
	rows := []StoredIssue{
		storedIssue("one", model.TypeEpic, model.Live{}, model.StatusView{}),
		storedIssue("two", model.TypeEpic, model.Live{}, model.StatusView{}),
	}
	relations := []model.Relation{
		{SrcID: "one", DstID: "two", Type: model.RelParentChild},
		{SrcID: "two", DstID: "one", Type: model.RelParentChild},
	}
	var reported []int
	_, err := NewIssueGraph(rows, relations, model.DefaultStatuses(), func(framingEdges int, shape AncestryShape) {
		reported = append(reported, framingEdges, len(shape.Loops))
	})
	if !slices.Equal(reported, []int{2, 2}) {
		t.Errorf("ancestry report = %v, want 2 framing edges and both epics on a loop", reported)
	}
	var cycle ParentCycleError
	if !errors.As(err, &cycle) {
		t.Fatalf("NewIssueGraph error = %v, want ParentCycleError", err)
	}
	if got := slices.Sorted(slices.Values(cycle.Cycle)); !slices.Equal(got, []model.ID{"one", "two"}) {
		t.Errorf("cycle = %v, want the two epics", cycle.Cycle)
	}
}
