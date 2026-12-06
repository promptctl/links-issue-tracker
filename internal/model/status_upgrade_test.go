package model_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

func legacyEvent(id, issue, action string, at time.Time, changes ...model.FieldChange) model.IssueEvent {
	return model.IssueEvent{ID: model.ID(id), IssueID: model.ID(issue), Action: action, Actor: "dev", CreatedAt: at, Changes: changes}
}

func change(field, from, to string) model.FieldChange {
	return model.FieldChange{Field: field, From: from, To: to}
}

func pendingLeaf(id string, status model.StatusName) model.IssueRow {
	return model.LeafRow(model.Issue{ID: model.ID(id), IssueType: "task"}, model.StatusView{Value: status})
}

// upgraded is export holding rows, carried onto named statuses and resolved
// under its config, as decoding an older file does.
func upgraded(t *testing.T, export model.Export, rows ...model.IssueRow) model.Export {
	t.Helper()
	if err := export.SetIssues(rows, true); err != nil {
		t.Fatalf("SetIssues() error = %v", err)
	}
	return export
}

func statusesByID(issues []model.Issue) map[model.ID]model.StatusName {
	out := map[model.ID]model.StatusName{}
	for _, issue := range issues {
		out[issue.ID] = issue.StatusName()
	}
	return out
}

// A ticket in progress takes the status its newest phase-setting event put it
// in: a phase event enters the phase it names, a move into in_progress enters
// plan, and a phase outside the four that existed reads as plan. A ticket that
// was open or closed keeps its status.
func TestUpgradeNamedStatusesPlacesInProgressByTheNewestPhaseSetter(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	rows := []model.IssueRow{
			pendingLeaf("phased", "in_progress"),
			pendingLeaf("restarted", "in_progress"),
			pendingLeaf("started", "in_progress"),
			pendingLeaf("unknown-phase", "in_progress"),
			pendingLeaf("waiting", "open"),
			pendingLeaf("finished", "closed"),
		}
	export := model.Export{
		Events: []model.IssueEvent{
			// phased: start, then two phase moves; review is newest.
			legacyEvent("p1", "phased", "start", at(1), change("status", "open", "in_progress")),
			legacyEvent("p2", "phased", "phase", at(2), change("phase", "plan", "impl")),
			legacyEvent("p3", "phased", "phase", at(3), change("phase", "impl", "review")),
			// restarted: reached merge, finished, reopened and started again,
			// so the newest setter is the second start: plan.
			legacyEvent("r1", "restarted", "start", at(1), change("status", "open", "in_progress")),
			legacyEvent("r2", "restarted", "phase", at(2), change("phase", "plan", "merge")),
			legacyEvent("r3", "restarted", "done", at(3), change("status", "in_progress", "closed")),
			legacyEvent("r4", "restarted", "reopen", at(4), change("status", "closed", "open")),
			legacyEvent("r5", "restarted", "start", at(5), change("status", "open", "in_progress")),
			// started: a start and nothing else.
			legacyEvent("s1", "started", "start", at(1), change("status", "open", "in_progress")),
			// unknown-phase: a phase no lit ever offered.
			legacyEvent("u1", "unknown-phase", "start", at(1), change("status", "open", "in_progress")),
			legacyEvent("u2", "unknown-phase", "phase", at(2), change("phase", "plan", "triage")),
		},
	}
	got := statusesByID(upgraded(t, export, rows...).Issues)
	want := map[model.ID]model.StatusName{
		"phased":        "review",
		"restarted":     "plan",
		"started":       "plan",
		"unknown-phase": "plan",
		"waiting":       "open",
		"finished":      "closed",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("upgraded statuses = %v, want %v", got, want)
	}
}

// "Newest" is lit's recency order, by instant and then id, never the order the
// events sit in: here the slice holds them newest first, and two setters share
// an instant, the higher id being the newer.
func TestUpgradeNamedStatusesOrdersSettersByInstantThenID(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []model.IssueRow{pendingLeaf("a", "in_progress"), pendingLeaf("b", "in_progress")}
	export := model.Export{
		Events: []model.IssueEvent{
			legacyEvent("a3", "a", "phase", t0.Add(2*time.Minute), change("phase", "impl", "merge")),
			legacyEvent("a2", "a", "phase", t0.Add(time.Minute), change("phase", "plan", "impl")),
			legacyEvent("a1", "a", "start", t0, change("status", "open", "in_progress")),
			// b: evt-y and evt-x share an instant; evt-y sorts after evt-x.
			legacyEvent("evt-y", "b", "phase", t0.Add(time.Minute), change("phase", "plan", "review")),
			legacyEvent("evt-x", "b", "phase", t0.Add(time.Minute), change("phase", "plan", "impl")),
			legacyEvent("evt-z", "b", "start", t0, change("status", "open", "in_progress")),
		},
	}
	got := statusesByID(upgraded(t, export, rows...).Issues)
	if want := (map[model.ID]model.StatusName{"a": "merge", "b": "review"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("upgraded statuses = %v, want %v", got, want)
	}
}

// History is rewritten to hold one status and no phase: a move into
// in_progress becomes a move into plan, a move out of it starts from the phase
// in force just before it, and a phase event becomes a move of the status.
// Every other event is untouched.
func TestUpgradeNamedStatusesRewritesHistory(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	rows := []model.IssueRow{pendingLeaf("a", "in_progress")}
	export := model.Export{
		Events: []model.IssueEvent{
			legacyEvent("e0", "a", "created", at(0), change("status", "", "open")),
			legacyEvent("e1", "a", "start", at(1), change("status", "open", "in_progress"), change("assignee", "", "dev")),
			legacyEvent("e2", "a", "phase", at(2), change("phase", "plan", "review")),
			legacyEvent("e3", "a", "done", at(3), change("status", "in_progress", "closed")),
			legacyEvent("e4", "a", "reopen", at(4), change("status", "closed", "open")),
			legacyEvent("e5", "a", "start", at(5), change("status", "open", "in_progress")),
			legacyEvent("e6", "a", "update", at(6), change("title", "in_progress", "in_progress")),
		},
	}
	want := []model.IssueEvent{
		legacyEvent("e0", "a", "created", at(0), change("status", "", "open")),
		legacyEvent("e1", "a", "start", at(1), change("status", "open", "plan"), change("assignee", "", "dev")),
		legacyEvent("e2", "a", "move", at(2), change("status", "plan", "review")),
		legacyEvent("e3", "a", "done", at(3), change("status", "review", "closed")),
		legacyEvent("e4", "a", "reopen", at(4), change("status", "closed", "open")),
		legacyEvent("e5", "a", "start", at(5), change("status", "open", "plan")),
		legacyEvent("e6", "a", "update", at(6), change("title", "in_progress", "in_progress")),
	}
	got := upgraded(t, export, rows...)
	if !reflect.DeepEqual(got.Events, want) {
		t.Fatalf("rewritten history:\n got %+v\nwant %+v", got.Events, want)
	}
	if status := got.Issues[0].StatusName(); status != "plan" {
		t.Fatalf("status = %q, want plan", status)
	}
}

// The upgrade runs on decode for a file written before statuses were named,
// so a version 6 export reads with each ticket in progress in its phase.
func TestDecodingAVersion6ExportNamesItsStatuses(t *testing.T) {
	file := `{"version":6,"issues":[{"id":"a","title":"A","issue_type":"task","status":"in_progress","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}],
"events":[
 {"id":"e1","issue_id":"a","action":"start","actor":"dev","created_at":"2026-01-01T00:01:00Z","changes":[{"field":"status","from":"open","to":"in_progress"}]},
 {"id":"e2","issue_id":"a","action":"phase","actor":"dev","created_at":"2026-01-01T00:02:00Z","changes":[{"field":"phase","from":"plan","to":"impl"}]}
]}`
	var export model.Export
	if err := json.Unmarshal([]byte(file), &export); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if got := export.Issues[0]; got.StatusName() != "impl" || got.Category() != model.CategoryActive {
		t.Fatalf("decoded status = %q (%s), want impl (active)", got.StatusName(), got.Category())
	}
	if got := export.Events[1]; got.Action != "move" || !reflect.DeepEqual(got.Changes, []model.FieldChange{change("status", "plan", "impl")}) {
		t.Fatalf("decoded phase event = %+v, want a move of the status plan -> impl", got)
	}
}
