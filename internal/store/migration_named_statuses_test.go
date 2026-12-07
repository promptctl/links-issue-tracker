package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// namedStatusesVersion is the migration that names every ticket's status.
const namedStatusesVersion = 13

// phaseTicket is one v12 ticket of the phase-history fixture: its status and
// lifecycle columns, and the events of its history, oldest written first.
type phaseTicket struct {
	id, issueType, status         string
	closedAt, archivedAt, deleted string
	events                        []phaseEvent
}

// phaseEvent is one v12 event with its one change row.
type phaseEvent struct {
	id, action, at, field, from, to string
}

func start(id, at string) phaseEvent {
	return phaseEvent{id, "start", at, "status", "open", "in_progress"}
}

func phase(id, at, from, to string) phaseEvent { return phaseEvent{id, "phase", at, "phase", from, to} }

// phaseHistory is a v12 store's worth of tickets in every shape v13's Up
// places, written the way lit wrote them below v13.
var phaseHistory = []phaseTicket{
	{id: "open-t", issueType: "task", status: "open"},
	{id: "closed-t", issueType: "task", status: "closed", closedAt: "2026-03-01T00:00:00Z"},
	{id: "an-epic", issueType: "epic"},
	{id: "bare", issueType: "task", status: "in_progress"},
	{id: "to-impl", issueType: "task", status: "in_progress", events: []phaseEvent{
		start("to-impl-1", "2026-03-01T10:00:00Z"),
		phase("to-impl-2", "2026-03-01T10:05:00Z", "plan", "impl"),
	}},
	{id: "restarted", issueType: "task", status: "in_progress", events: []phaseEvent{
		start("restarted-1", "2026-03-01T10:00:00Z"),
		phase("restarted-2", "2026-03-01T10:01:00Z", "plan", "review"),
		{"restarted-3", "reopen", "2026-03-01T10:02:00Z", "status", "in_progress", "open"},
		start("restarted-4", "2026-03-01T10:03:00Z"),
	}},
	// Text sorts '...05.5Z' before '...05Z'; the phase is half a second later.
	{id: "half-second", issueType: "task", status: "in_progress", events: []phaseEvent{
		start("half-second-1", "2026-03-01T10:00:05Z"),
		phase("half-second-2", "2026-03-01T10:00:05.5Z", "plan", "impl"),
	}},
	// Text sorts '.1Z' after '.15Z'; review came first.
	{id: "tenths", issueType: "task", status: "in_progress", events: []phaseEvent{
		phase("tenths-1", "2026-03-01T10:00:01.15Z", "review", "impl"),
		phase("tenths-2", "2026-03-01T10:00:01.1Z", "plan", "review"),
	}},
	// One instant: the higher id is the newer, though written first.
	{id: "tie", issueType: "task", status: "in_progress", events: []phaseEvent{
		phase("tie-b", "2026-03-01T09:00:00Z", "review", "merge"),
		phase("tie-a", "2026-03-01T09:00:00Z", "plan", "review"),
	}},
	// 12:00+02:00 is 10:00Z, an hour before the impl phase, though it is the
	// later text.
	{id: "offset", issueType: "task", status: "in_progress", events: []phaseEvent{
		phase("offset-1", "2026-03-01T12:00:00+02:00", "plan", "merge"),
		phase("offset-2", "2026-03-01T11:00:00Z", "merge", "impl"),
	}},
	// 12:00+02:00 and 10:00Z are one instant spelled two ways, so the newer is
	// the greater id, as model.EventOrdering breaks a tie.
	{id: "offset-tie", issueType: "task", status: "in_progress", events: []phaseEvent{
		phase("offset-tie-b", "2026-03-01T12:00:00+02:00", "plan", "merge"),
		phase("offset-tie-a", "2026-03-01T10:00:00Z", "merge", "review"),
	}},
	{id: "deleted", issueType: "task", status: "in_progress", deleted: "2026-03-02T00:00:00Z", events: []phaseEvent{
		phase("deleted-1", "2026-03-01T10:00:00Z", "plan", "review"),
	}},
	{id: "archived", issueType: "bug", status: "in_progress", archivedAt: "2026-03-02T00:00:00Z", events: []phaseEvent{
		phase("archived-1", "2026-03-01T10:00:00Z", "plan", "merge"),
	}},
	{id: "unknown-phase", issueType: "task", status: "in_progress", events: []phaseEvent{
		phase("unknown-phase-1", "2026-03-01T10:00:00Z", "plan", "qa"),
	}},
	{id: "closed-from-impl", issueType: "task", status: "closed", closedAt: "2026-03-01T10:10:00Z", events: []phaseEvent{
		start("closed-from-impl-1", "2026-03-01T10:00:00Z"),
		phase("closed-from-impl-2", "2026-03-01T10:05:00Z", "plan", "impl"),
		{"closed-from-impl-3", "close", "2026-03-01T10:10:00Z", "status", "in_progress", "closed"},
	}},
	{id: "closed-from-plan", issueType: "task", status: "closed", closedAt: "2026-03-01T10:10:00Z", events: []phaseEvent{
		start("closed-from-plan-1", "2026-03-01T10:00:00Z"),
		{"closed-from-plan-2", "done", "2026-03-01T10:10:00Z", "status", "in_progress", "closed"},
	}},
}

// seedPhaseHistory writes phaseHistory into db, a store at v12.
func seedPhaseHistory(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	for _, ticket := range phaseHistory {
		if _, err := db.ExecContext(ctx, `INSERT INTO issues (id, title, description, status, priority, issue_type, topic, assignee, created_at, updated_at, closed_at, archived_at, deleted_at)
			VALUES (?, ?, '', ?, 0, ?, 'core', '', '2026-03-01T00:00:00Z', '2026-03-01T00:00:00Z', ?, ?, ?)`,
			ticket.id, "ticket "+ticket.id, null(ticket.status), ticket.issueType, null(ticket.closedAt), null(ticket.archivedAt), null(ticket.deleted)); err != nil {
			t.Fatalf("insert %s: %v", ticket.id, err)
		}
		for _, e := range ticket.events {
			if _, err := db.ExecContext(ctx, `INSERT INTO issue_events (id, issue_id, action, reason, actor, created_at) VALUES (?, ?, ?, '', 'alice', ?)`,
				e.id, ticket.id, e.action, e.at); err != nil {
				t.Fatalf("insert event %s: %v", e.id, err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES (?, ?, ?, ?)`,
				e.id, e.field, e.from, e.to); err != nil {
				t.Fatalf("insert change of %s: %v", e.id, err)
			}
		}
	}
}

// phaseHistoryStore is a store at v12 holding phaseHistory.
func phaseHistoryStore(t *testing.T) (*Store, func(t *testing.T)) {
	t.Helper()
	st, provider := storeAtVersion(t, migrations.FS, namedStatusesVersion-1)
	seedPhaseHistory(t, st.db)
	migrate := func(t *testing.T) {
		t.Helper()
		if err := upReplaying(context.Background(), provider, st.db, namedStatusesVersion); err != nil {
			t.Fatalf("Up to v%d: %v", namedStatusesVersion, err)
		}
	}
	return st, migrate
}

// statusNames is every issue's status_name, NULL as "(none)".
func statusNames(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT id, status_name FROM issues`)
	if err != nil {
		t.Fatalf("read status names: %v", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var name sql.NullString
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatalf("scan status name: %v", err)
		}
		out[id] = name.String
		if !name.Valid {
			out[id] = "(none)"
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read status names: %v", err)
	}
	return out
}

// historyRows is every event's action and its change rows, as
// "action field from->to" per change, NULL read as the empty text.
func historyRows(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT e.id, COALESCE(e.action, ''), c.field, COALESCE(c.from_value, ''), COALESCE(c.to_value, '')
		FROM issue_events e JOIN issue_event_changes c ON c.event_id = e.id ORDER BY e.id, c.field`)
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, action, field, from, to string
		if err := rows.Scan(&id, &action, &field, &from, &to); err != nil {
			t.Fatalf("scan history: %v", err)
		}
		out[id] = append(out[id], fmt.Sprintf("%s %s %s->%s", action, field, from, to))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read history: %v", err)
	}
	return out
}

func TestNamedStatusesPlaceEachTicketByItsPhaseHistory(t *testing.T) {
	t.Parallel()
	st, migrate := phaseHistoryStore(t)
	migrate(t)
	want := map[string]string{
		"open-t":           "open",
		"closed-t":         "closed",
		"an-epic":          "(none)",
		"bare":             "plan",
		"to-impl":          "impl",
		"restarted":        "plan",
		"half-second":      "impl",
		"tenths":           "impl",
		"tie":              "merge",
		"offset":           "impl",
		"offset-tie":       "merge",
		"deleted":          "review",
		"archived":         "merge",
		"unknown-phase":    "plan",
		"closed-from-impl": "closed",
		"closed-from-plan": "closed",
	}
	if got := statusNames(t, st.db); !maps.Equal(got, want) {
		for _, id := range slices.Sorted(maps.Keys(want)) {
			if got[id] != want[id] {
				t.Errorf("%s: status_name = %q, want %q", id, got[id], want[id])
			}
		}
		t.Fatalf("status names = %v", got)
	}
}

func TestNamedStatusesRewriteHistoryOntoOneStatus(t *testing.T) {
	t.Parallel()
	st, migrate := phaseHistoryStore(t)
	migrate(t)
	got := historyRows(t, st.db)
	want := map[string][]string{
		"to-impl-1":          {"start status open->plan"},
		"to-impl-2":          {"move status plan->impl"},
		"restarted-1":        {"start status open->plan"},
		"restarted-2":        {"move status plan->review"},
		"restarted-3":        {"reopen status review->open"},
		"restarted-4":        {"start status open->plan"},
		"half-second-1":      {"start status open->plan"},
		"half-second-2":      {"move status plan->impl"},
		"tenths-1":           {"move status review->impl"},
		"tenths-2":           {"move status plan->review"},
		"tie-a":              {"move status plan->review"},
		"tie-b":              {"move status review->merge"},
		"offset-1":           {"move status plan->merge"},
		"offset-2":           {"move status merge->impl"},
		"offset-tie-a":       {"move status merge->review"},
		"offset-tie-b":       {"move status plan->merge"},
		"deleted-1":          {"move status plan->review"},
		"archived-1":         {"move status plan->merge"},
		"unknown-phase-1":    {"move status plan->qa"},
		"closed-from-impl-1": {"start status open->plan"},
		"closed-from-impl-2": {"move status plan->impl"},
		"closed-from-impl-3": {"close status impl->closed"},
		"closed-from-plan-1": {"start status open->plan"},
		"closed-from-plan-2": {"done status plan->closed"},
	}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if !slices.Equal(got[id], want[id]) {
			t.Errorf("%s: history = %v, want %v", id, got[id], want[id])
		}
	}
	if len(got) != len(want) {
		t.Errorf("history holds %d events, want %d: %v", len(got), len(want), got)
	}
	var left int
	if err := st.db.QueryRowContext(context.Background(), `SELECT
		(SELECT COUNT(*) FROM issue_event_changes WHERE from_value = 'in_progress' OR to_value = 'in_progress')
		+ (SELECT COUNT(*) FROM issue_event_changes WHERE field = 'phase')
		+ (SELECT COUNT(*) FROM issue_events WHERE action = 'phase')`).Scan(&left); err != nil {
		t.Fatalf("count legacy history: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d in_progress values, phase changes and phase events remain, want none", left)
	}
}

// TestNamedStatusUpgradeAgreesWithTheMigration holds the two statements of
// the named-status carry to one answer: model.Export.UpgradeNamedStatuses,
// run on a v6 export of a v12 store, and migration 00013, run on the store.
func TestNamedStatusUpgradeAgreesWithTheMigration(t *testing.T) {
	t.Parallel()
	st, migrate := phaseHistoryStore(t)
	var export model.Export
	if err := json.Unmarshal(v6Export(t, st.db), &export); err != nil {
		t.Fatalf("decode the v6 export: %v", err)
	}
	migrate(t)

	upgraded := map[string]string{}
	for _, issue := range export.Issues {
		upgraded[issue.ID.Raw()] = string(issue.StatusName())
		if upgraded[issue.ID.Raw()] == "" {
			upgraded[issue.ID.Raw()] = "(none)"
		}
	}
	if migrated := statusNames(t, st.db); !maps.Equal(upgraded, migrated) {
		t.Errorf("statuses: export upgrade = %v, migration = %v", upgraded, migrated)
	}
	upgradedHistory := map[string][]string{}
	for _, event := range export.Events {
		for _, c := range event.Changes {
			upgradedHistory[event.ID.Raw()] = append(upgradedHistory[event.ID.Raw()], fmt.Sprintf("%s %s %s->%s", event.Action, c.Field, c.From, c.To))
		}
	}
	if migrated := historyRows(t, st.db); !maps.EqualFunc(upgradedHistory, migrated, slices.Equal) {
		t.Errorf("history: export upgrade = %v, migration = %v", upgradedHistory, migrated)
	}
}

// v6Export is db, a store at v12, in the v6 export format: what a lit before
// named statuses wrote to a sync file or backup. Changes are in field order,
// the order an export carries them.
func v6Export(t *testing.T, db *sql.DB) []byte {
	t.Helper()
	ctx := context.Background()
	type issueV6 struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		Status     *string    `json:"status,omitempty"`
		IssueType  string     `json:"issue_type"`
		Topic      string     `json:"topic"`
		Labels     []string   `json:"labels"`
		CreatedAt  time.Time  `json:"created_at"`
		UpdatedAt  time.Time  `json:"updated_at"`
		ClosedAt   *time.Time `json:"closed_at,omitempty"`
		ArchivedAt *time.Time `json:"archived_at,omitempty"`
		DeletedAt  *time.Time `json:"deleted_at,omitempty"`
	}
	type eventV6 struct {
		ID        string              `json:"id"`
		IssueID   string              `json:"issue_id"`
		Action    string              `json:"action"`
		Actor     string              `json:"actor"`
		CreatedAt time.Time           `json:"created_at"`
		Changes   []model.FieldChange `json:"changes"`
	}
	instant := func(s sql.NullString) *time.Time {
		if !s.Valid {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, s.String)
		if err != nil {
			t.Fatalf("parse %q: %v", s.String, err)
		}
		return &at
	}
	var issues []issueV6
	rows, err := db.QueryContext(ctx, `SELECT id, title, status, issue_type, topic, created_at, updated_at, closed_at, archived_at, deleted_at FROM issues ORDER BY id`)
	if err != nil {
		t.Fatalf("read issues: %v", err)
	}
	for rows.Next() {
		var i issueV6
		var status, created, updated, closed, archived, deleted sql.NullString
		if err := rows.Scan(&i.ID, &i.Title, &status, &i.IssueType, &i.Topic, &created, &updated, &closed, &archived, &deleted); err != nil {
			t.Fatalf("scan issue: %v", err)
		}
		if status.Valid {
			i.Status = &status.String
		}
		i.CreatedAt, i.UpdatedAt = *instant(created), *instant(updated)
		i.ClosedAt, i.ArchivedAt, i.DeletedAt = instant(closed), instant(archived), instant(deleted)
		issues = append(issues, i)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read issues: %v", err)
	}
	rows.Close()
	var events []eventV6
	byID := map[string]int{}
	rows, err = db.QueryContext(ctx, `SELECT e.id, e.issue_id, e.action, e.created_at, c.field, COALESCE(c.from_value, ''), COALESCE(c.to_value, '')
		FROM issue_events e JOIN issue_event_changes c ON c.event_id = e.id ORDER BY e.id, c.field`)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	for rows.Next() {
		var id, issueID, action, field, from, to string
		var created sql.NullString
		if err := rows.Scan(&id, &issueID, &action, &created, &field, &from, &to); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		at, ok := byID[id]
		if !ok {
			at = len(events)
			byID[id] = at
			events = append(events, eventV6{ID: id, IssueID: issueID, Action: action, Actor: "alice", CreatedAt: *instant(created)})
		}
		events[at].Changes = append(events[at].Changes, model.FieldChange{Field: field, From: from, To: to})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read events: %v", err)
	}
	rows.Close()
	b, err := json.Marshal(map[string]any{
		"version":      6,
		"workspace_id": "ws",
		"exported_at":  time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC),
		"issues":       issues,
		"events":       events,
	})
	if err != nil {
		t.Fatalf("encode the v6 export: %v", err)
	}
	return b
}

// TestAReleasedLitRefusesANamedStatusStore: a lit released before v13 checks
// a store for every baseline column before it opens it, and a store at v13
// lacks exactly one, the status it renamed.
func TestAReleasedLitRefusesANamedStatusStore(t *testing.T) {
	t.Parallel()
	st, _ := storeAtVersion(t, migrations.FS, namedStatusesVersion)
	_, missing, err := st.verifyBaselineShape(context.Background())
	if err != nil {
		t.Fatalf("verifyBaselineShape: %v", err)
	}
	if want := []string{"issues.status"}; !slices.Equal(missing, want) {
		t.Fatalf("baseline columns missing = %v, want %v", missing, want)
	}
}
