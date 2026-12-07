package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/issueid"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/rank"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Export is the whole store: issues, relations and labels read by hand, then
// every record collection the store declares, so none can be left out.
func (s *Store) Export(ctx context.Context) (model.Export, error) {
	issues, err := s.ListIssues(ctx, storage.ListIssuesFilter{Limit: 0, IncludeArchived: true, IncludeDeleted: true})
	if err != nil {
		return model.Export{}, err
	}
	rels, err := queryRelations(ctx, s.db, `relations`)
	if err != nil {
		return model.Export{}, err
	}
	labels, err := s.listAllLabels(ctx)
	if err != nil {
		return model.Export{}, err
	}
	// hydrateIssues guarantees every Issue it returns is fully hydrated
	// (post-condition in store.go), so Export does not re-check. Issue.MarshalJSON
	// remains the boundary that rejects partial values from any other source.
	export := model.Export{Version: model.ExportVersion, WorkspaceID: s.workspaceID, ExportedAt: s.clock.Now(), Issues: issues, Relations: rels, Labels: labels}
	return putRecords(ctx, s.db, s.records.All(), export)
}

// auditLogTables are the issue event log's tables, whose orphan rows Doctor
// reports as the orphan-history warning and FixIntegrity deletes, not as a
// constraint error. [LAW:one-source-of-truth] the events declaration names
// them.
var auditLogTables = shapeTableNames(model.Events().Shape())

// shapeTableNames are the names of every table of shape, its main table first.
func shapeTableNames(shape model.TableShape) []string {
	names := []string{shape.Main.Table}
	for _, nested := range shape.Nested {
		names = append(names, nested.Table)
	}
	return names
}

func (s *Store) Doctor(ctx context.Context) (storage.HealthReport, error) {
	report := storage.HealthReport{
		DependencyCycle: []model.ID{},
		ParentCycle:     []model.ID{},
		Unchecked:       []string{},
		Errors:          []string{},
		Warnings:        []string{},
	}
	report.IntegrityCheck = "ok"
	// First, because it reads the filesystem and nothing else, so every report
	// carries it — including one a looped hierarchy cuts short below. A size
	// that cannot be read is a warning beside the checks, never their end: the
	// footprint costs disk, never correctness. The report keeps the zero
	// Footprint, which reads as unmeasured. [LAW:no-silent-failure]
	footprint, err := s.footprint()
	if err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("store footprint not measured: %v", err))
	}
	report.Footprint = footprint
	if warning, over := overCeilingWarning(footprint); over {
		report.Warnings = append(report.Warnings, warning)
	}
	// '--all' verifies every row; bare, Dolt verifies only the working set's
	// changes against HEAD, and every lit write is committed, so the bare call
	// answers 0 on any lit store. '--output-only' keeps the verification from
	// recording what it finds in the working set: that write is one a
	// JournalReadOnly engine refuses, and it would leave a store opened for
	// read dirty. The procedure answers 1 or 0, never a count.
	//
	// The audit log is left out: an orphan row in it is the warning below, one
	// verdict for the fact, and a faithful rebuild of a source that holds some
	// must not be refused (healthFindings). Every other table is verified, so a
	// table added later is covered without being listed here.
	// [LAW:single-enforcer]
	tables, err := listTables(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("verify constraints: %w", err)
	}
	args := append([]string{"--all", "--output-only"}, slices.DeleteFunc(tables, func(name string) bool {
		return slices.Contains(auditLogTables, name)
	})...)
	var violated int
	if err := s.db.QueryRowContext(ctx, buildProcedureCall("DOLT_VERIFY_CONSTRAINTS", len(args)), stringArgsToAny(args)...).Scan(&violated); err != nil {
		return report, fmt.Errorf("verify constraints: %w", err)
	}
	if violated > 0 {
		report.IntegrityCheck = "constraint_violations"
		report.Errors = append(report.Errors, "constraint violations: the store holds rows that break a declared constraint")
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM relations r LEFT JOIN issues s ON s.id = r.src_id LEFT JOIN issues d ON d.id = r.dst_id WHERE s.id IS NULL OR d.id IS NULL`,
		`SELECT COUNT(*) FROM comments c LEFT JOIN issues i ON i.id = c.issue_id WHERE i.id IS NULL`,
		`SELECT COUNT(*) FROM labels l LEFT JOIN issues i ON i.id = l.issue_id WHERE i.id IS NULL`,
	} {
		var count int
		if err := s.db.QueryRowContext(ctx, query).Scan(&count); err != nil {
			return report, fmt.Errorf("count foreign key issues: %w", err)
		}
		report.ForeignKeyIssues += count
	}
	if report.ForeignKeyIssues > 0 {
		report.Errors = append(report.Errors, fmt.Sprintf("foreign key violations: %d", report.ForeignKeyIssues))
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM relations WHERE type='related-to' AND src_id >= dst_id`).Scan(&report.InvalidRelatedRows); err != nil {
		return report, fmt.Errorf("count invalid related rows: %w", err)
	}
	if report.InvalidRelatedRows > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("invalid related-to ordering rows: %d", report.InvalidRelatedRows))
	}
	if err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM issue_events e LEFT JOIN issues i ON i.id = e.issue_id WHERE i.id IS NULL) +
		(SELECT COUNT(*) FROM issue_event_changes c LEFT JOIN issue_events e ON e.id = c.event_id WHERE e.id IS NULL)`).Scan(&report.OrphanHistoryRows); err != nil {
		return report, fmt.Errorf("count orphan event rows: %w", err)
	}
	if report.OrphanHistoryRows > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("orphan issue event rows: %d", report.OrphanHistoryRows))
	}
	// Containment is refused at every write, and a sync or a restore homes
	// what it lands (storage.HomeStranded), so a ticket outside an epic is what
	// neither was there to refuse: a recovery rebuild writes its source as it
	// was (rebuildFromExport), and a pre-v7 source holds them. It is a column
	// read, no hydration, so it runs on a hierarchy holding a loop. A warning,
	// not an error: every read still answers over it, and the faithful rebuild
	// reproduces it, which the recovery gate must not refuse (healthFindings).
	// [LAW:single-enforcer]
	containment, err := containmentFindings(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("containment check: %w", err)
	}
	report.OutsideEpic, report.UnderNonEpic = containment.loose, containment.underLeaf
	report.Warnings = append(report.Warnings, containment.warnings...)
	// Every write settles what it lands onto the statuses in force, so a ticket
	// holding a name the set does not define is what no write was there to
	// settle: a rebuild writes its source as it was. It reads in the category
	// its row's close gives it (lifecycle's rowCategory), and the next apply
	// carries it onto a status of that category.
	// A column read, so a looped hierarchy does not stop it, and a warning for
	// the reason containment's is. [LAW:single-enforcer]
	set, err := storage.StatusesInForce(ctx, s)
	if err != nil {
		return report, fmt.Errorf("status check: %w", err)
	}
	undefined, err := undefinedStatusFindings(ctx, s.db, set)
	if err != nil {
		return report, fmt.Errorf("status check: %w", err)
	}
	report.UndefinedStatuses = len(undefined)
	if len(undefined) > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("tickets in a status the statuses in force do not define: %s (each reads as finished if its row records a close and as not started otherwise; the next 'lit config apply' carries each onto a status of that category, the one [statuses] renames it to or that category's first, and 'lit move <id> --to <status>' moves one to a status of that category now)", strings.Join(undefined, ", ")))
	}
	// ORDERING IS LOAD-BEARING: this check must precede every hydrating read in
	// Doctor, and the rank and dependency checks below are hydrating reads. Do
	// not move it down for readability and do not hoist a shared listing above
	// it — a hydrating read refuses a hierarchy holding a loop
	// (storage.ParentCycleError), so the result would be no report at all, from
	// the one command that can explain why the workspace is unreadable.
	// TestDoctorNamesAStoredParentCycle is what catches it.
	//
	// A parent cycle is checked before everything below it, because it is the
	// one finding that makes the rest unobtainable rather than merely worse. A
	// hierarchy with a loop has no root, so nothing built on walking it has an
	// answer. The liveness classification the rank checks start from is
	// s.ListIssues, which hydrates, and hydration derives container state by
	// descending into each epic's children — the descent, not an ancestor walk,
	// is what meets the loop. Reading the edges straight from the relations
	// table is the only question that can still be answered on that data, so it
	// is asked first and answered alone.
	//
	// The write boundary refuses the edge that closes a loop (rejectParentCycle)
	// and a landing cuts every loop an export holds (storage.BreakParentCycles),
	// so this reports only what was stored before those rules: refuse at the
	// boundary, report what the boundary was not there to refuse — the same
	// division the blocks cycle already uses. [LAW:single-enforcer]
	parentOf, err := loadParentEdges(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("parent cycle check: %w", err)
	}
	if cycle := storage.ParentCycle(parentOf); len(cycle) > 0 {
		report.ParentCycle = cycle
		// The checks below never run, and the report says so rather than leaving
		// their zero values to be read as findings of nothing.
		// [LAW:no-silent-failure]
		report.Unchecked = []string{storage.CheckRankInversions, storage.CheckDuplicateRanks, storage.CheckDependencyCycle, storage.CheckRefusedBlocks}
		// An error, not a warning: this is reported through the arm that makes
		// `lit doctor` exit nonzero, so the zeros left on the unrun checks below
		// can never be read as a clean bill of health. [LAW:no-silent-failure]
		// [LAW:one-source-of-truth] The line is the read refusal's own text.
		report.Errors = append(report.Errors, storage.ParentCycleError{Cycle: cycle}.Error())
		return report, nil
	}
	// A child more than one framing edge claims still lists — under its lowest
	// parent id, which is where tree order and the frame lookup both put it —
	// so this is the one place the fault is said out loud, and the checks
	// below it still run. [LAW:no-silent-failure] [LAW:single-enforcer]
	ancestry, err := loadRankAncestry(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("rank ancestry: %w", err)
	}
	for _, conflict := range ancestry.Conflicts() {
		report.Errors = append(report.Errors, conflict.Finding())
	}
	// Rank inversions, duplicate keys and a blocked-by dependency cycle are
	// questions about one snapshot — the rank order and the blocked-by edges —
	// so it is read once.
	// Liveness is the lifecycle's classification, never a SQL filter; see
	// liveIssueIDs.
	liveIDs, err := s.liveIssueIDs(ctx)
	if err != nil {
		return report, fmt.Errorf("rank checks: %w", err)
	}
	order, err := loadRankOrder(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("rank checks: %w", err)
	}
	edges, err := loadBlocksEdges(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("rank checks: %w", err)
	}
	// [LAW:single-enforcer] This number and what `--fix` leaves behind read the
	// same live edges (store.liveEdges) through one storage.DependencyOrder, the
	// one definition of "inverted". TestRepairRankOrderProperties asserts the
	// join: the order the repair returns leaves invertedEdges empty, so this
	// count going to zero is a property of the repair rather than a second
	// opinion about it.
	live := liveEdges(edges, liveIDs)
	dependencies := storage.NewDependencyOrder(ancestry, live)
	report.RankInversions = len(invertedEdges(order, dependencies, live))
	if report.RankInversions > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("rank inversions: %d (dependencies ranked below dependents)", report.RankInversions))
	}
	// An interleaved plan is workable, so it is named rather than refused; the
	// warning says why a dependency it lists below its dependent is not counted
	// above. [LAW:nothing-unseen]
	report.Interleaved = dependencies.Interleaved()
	for _, group := range report.Interleaved {
		report.Warnings = append(report.Warnings, fmt.Sprintf("interleaved: %s — work in each waits on work in another, so no rank order lists every dependency among them first; 'lit doctor --fix=rank' does not reorder them for those edges", model.JoinIDs(group, ", ")))
	}
	// No rank verb places a key one placed issue holds onto another, and a
	// landing separates the keys it brings in, so this names what neither stood
	// in front of: data stored before either did. [LAW:single-enforcer]
	// rankCollisions is the one definition of a duplicate, and the rank repair
	// leaves none behind among the issues this order holds.
	duplicates := rankCollisions(order)
	report.DuplicateRanks = len(duplicates)
	if report.DuplicateRanks > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("duplicate rank keys: %d (%s; each key's holders list by id instead of by rank — 'lit doctor --fix=rank' gives each its own key without changing the order)", report.DuplicateRanks, describeRankCollisions(duplicates)))
	}
	// rank mints no key past rank.MaxLength, so a tie is a key a store
	// inherited: no type can forbid it in data already held, and reads return
	// its pair in the wrong order with no error. [LAW:no-silent-failure]
	keys := make([]string, len(order))
	for i, issue := range order {
		keys[i] = issue.rank
	}
	report.TiedRankKeys = rank.PrefixTied(keys)
	if report.TiedRankKeys > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("rank keys tied on the index prefix: %d (reads return these pairs in the wrong order — 'lit doctor --fix=rank' separates them without changing the order)", report.TiedRankKeys))
	}
	// A blocked-by dependency cycle is work none of which can start, and it
	// refuses the rank repair as a whole. Surface the members so the operator
	// knows exactly which edge to remove.
	// [LAW:single-enforcer] blocksCycle is what FixRankInversions refuses on,
	// so this reports a cycle exactly when the repair refuses.
	if cycle := blocksCycle(order, live); len(cycle) > 0 {
		report.DependencyCycle = cycle
		report.Warnings = append(report.Warnings, fmt.Sprintf("blocked-by dependency cycle: %s (no rank order exists; remove one edge with 'lit dep rm' to break it)", model.JoinIDs(cycle, " -> ")))
	}
	// A blocked-by edge the same-epic rule now refuses is one the store came to
	// hold without that rule's write boundary standing in front of it: a
	// reparent moved an endpoint under the other's epic, or an import wrote it
	// before the rule. A warning, not an error: an older lit's store holds
	// these legitimately, and an error also fails the recovery gate.
	// [LAW:single-enforcer] storage.RefusedBlocks asks the write boundary's own
	// rule, so this names exactly the edges `lit dep add` would refuse.
	tree, err := loadEpicTree(ctx, s.db)
	if err != nil {
		return report, fmt.Errorf("blocks hierarchy check: %w", err)
	}
	report.RefusedBlocks = storage.RefusedBlocks(tree, live)
	for _, edge := range report.RefusedBlocks {
		report.Warnings = append(report.Warnings, fmt.Sprintf("blocked-by edge within one epic's work: %s blocked by %s (%s; remove it with 'lit dep rm %s --blocked-by %s')", edge.Dependent, edge.Dependency, storage.SameEpicBlocksRejectionMessage, edge.Dependent, edge.Dependency))
	}
	return report, nil
}

// FixIntegrity repairs what this engine can be structurally wrong about, then
// re-examines. The repair always runs — the caller that only wanted a look
// called Doctor. [LAW:dataflow-not-control-flow]
func (s *Store) FixIntegrity(ctx context.Context) (storage.HealthReport, error) {
	if err := s.withMutation(ctx, "fix integrity", func(ctx context.Context, tx *sql.Tx) error {
		// The `NOT IN` here carries a SUBQUERY, not a placeholder list, and
		// that is what keeps it off the quadratic path idSet describes:
		// the engine plans one anti-join against a table, where a list of N
		// literals would become N index ranges to merge pairwise. It scales
		// with the backlog, and linearly.
		if _, err := tx.ExecContext(ctx, `DELETE FROM issue_events WHERE issue_id NOT IN (SELECT id FROM issues)`); err != nil {
			return fmt.Errorf("repair orphan events: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM issue_event_changes WHERE event_id NOT IN (SELECT id FROM issue_events)`); err != nil {
			return fmt.Errorf("repair orphan event changes: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM relations WHERE type='related-to' AND src_id = dst_id`); err != nil {
			return fmt.Errorf("repair self related rows: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE relations SET src_id = dst_id, dst_id = src_id WHERE type='related-to' AND src_id > dst_id`); err != nil {
			return fmt.Errorf("repair related ordering: %w", err)
		}
		return nil
	}); err != nil {
		return storage.HealthReport{}, err
	}
	// The post-repair examination IS Doctor, not a copy of it, so what a repair
	// reports and what an examination reports cannot drift.
	// [LAW:one-source-of-truth]
	return s.Doctor(ctx)
}

// containment is what containmentFindings found: how many tickets each fault
// holds, and the warning lines that name them. The count and the line come from
// the same lists, so the event's count and the printed warning cannot disagree.
type containment struct {
	loose, underLeaf int
	warnings         []string
}

// containmentFindings names every ticket the containment rule does not hold
// for (storage.RejectLeafWithoutParent, storage.RejectParentThatIsNotAContainer):
// a task, bug, feature or chore with no parent, and a ticket under a parent
// that is not an epic. Each finding names the one repair that fixes both, the
// `lit parent set` that replaces every parent of its child.
func containmentFindings(ctx context.Context, q rowQueryer) (containment, error) {
	rows, err := q.QueryContext(ctx, `
SELECT i.id, i.issue_type, '' FROM issues i
WHERE i.issue_type <> 'epic'
  AND NOT EXISTS (SELECT 1 FROM relations r WHERE r.src_id = i.id AND r.type = 'parent-child')
UNION ALL
SELECT r.src_id, p.issue_type, r.dst_id FROM relations r JOIN issues p ON p.id = r.dst_id
WHERE r.type = 'parent-child' AND p.issue_type <> 'epic'
ORDER BY 1, 3`)
	if err != nil {
		return containment{}, err
	}
	defer rows.Close()
	var loose, underLeaf []string
	for rows.Next() {
		var id, parentID model.ID
		var issueType string
		if err := rows.Scan(&id, &issueType, &parentID); err != nil {
			return containment{}, err
		}
		if parentID == "" {
			loose = append(loose, fmt.Sprintf("%s (%s)", id, issueType))
			continue
		}
		underLeaf = append(underLeaf, fmt.Sprintf("%s under %s (%s)", id, parentID, issueType))
	}
	if err := rows.Err(); err != nil {
		return containment{}, err
	}
	const repair = "move each into the epic it belongs to with 'lit parent set --child <id> --parent <epic-id>'"
	found := containment{loose: len(loose), underLeaf: len(underLeaf)}
	if len(loose) > 0 {
		found.warnings = append(found.warnings, fmt.Sprintf("tickets outside an epic: %s (every ticket except an epic lives inside one; %s)", strings.Join(loose, ", "), repair))
	}
	if len(underLeaf) > 0 {
		found.warnings = append(found.warnings, fmt.Sprintf("tickets under a parent that is not an epic: %s (only an epic contains tickets; %s)", strings.Join(underLeaf, ", "), repair))
	}
	return found, nil
}

// undefinedStatusFindings is every ticket whose status set does not define,
// as "<id> (<status>)", in id order.
func undefinedStatusFindings(ctx context.Context, q rowQueryer, set model.StatusSet) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, status_name FROM issues WHERE issue_type <> 'epic' AND status_name IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var undefined []string
	for rows.Next() {
		var id model.ID
		var status model.StatusName
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		if !set.Defines(status) {
			undefined = append(undefined, fmt.Sprintf("%s (%s)", id, status))
		}
	}
	return undefined, rows.Err()
}

// ReplaceFromExport is the restore: it clears the live tables and rewrites them
// from export as the store's rules stand now, under the ordinary self-retrying
// mutation pipeline, and says what landing it changed. Three rules apply that
// the backup itself cannot know: a restore never un-purges, every ticket lives
// inside an epic — a backup taken before v7 holds top-level leaves, and one
// taken before a purge can hold a child of the purged epic, which the cut
// leaves with no parent — and every rank key orders one issue. What it removed
// is read in the same transaction as the clear, so a write that landed after
// the caller's last read is counted with the rest.
// [LAW:single-enforcer] the records are restoreRecords' and the rest is
// landExport, the same a sync landing applies.
func (s *Store) ReplaceFromExport(ctx context.Context, export model.Export) (storage.Replacement, error) {
	var replacement storage.Replacement
	err := s.withStampedMutation(ctx, commitStamp{Message: "replace from export"}, func(ctx context.Context, tx *sql.Tx) error {
		held, err := heldTicketsTx(ctx, tx)
		if err != nil {
			return err
		}
		restored, kept, err := s.restoreRecords(ctx, tx, export)
		if err != nil {
			return err
		}
		landed, landing, err := landExport(restored)
		if err != nil {
			return err
		}
		// Assigned on every attempt, so a retried mutation reports the changes
		// of the attempt that committed.
		replacement = storage.Replacement{Removed: removedBy(held, landed), Landing: landing, Kept: kept}
		return writeWholeExportTx(ctx, tx, s.records, landed)
	})
	if err != nil {
		return storage.Replacement{}, err
	}
	return replacement, nil
}

// restoreRecords is export as a whole-store write lands it over the store-wide
// rows the store holds: each store-wide collection follows its restore rule,
// so a restore never un-purges, and the purges landed cut every row they name.
// kept names the collections export predates, whose rows the store kept. A
// key held with different content that a collection's tie does not settle
// refuses the write. [LAW:single-enforcer] the rules are the registry's, the
// same a merge and a take follow.
func (s *Store) restoreRecords(ctx context.Context, tx *sql.Tx, export model.Export) (model.Export, []model.Collection, error) {
	held, err := putRecords(ctx, tx, s.records.StoreWide(), model.Export{})
	if err != nil {
		return model.Export{}, nil, err
	}
	return s.records.Restore(export, held)
}

// heldTicket is the identity and title of one ticket the store holds: what a
// replace needs to name the tickets it removes.
type heldTicket struct {
	id    model.ID
	title string
	born  time.Time
}

// heldTicketsTx reads every ticket the store holds, archived and deleted
// included, in id order.
func heldTicketsTx(ctx context.Context, tx *sql.Tx) ([]heldTicket, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, title, created_at FROM issues ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list held tickets: %w", err)
	}
	defer rows.Close()
	var held []heldTicket
	for rows.Next() {
		var ticket heldTicket
		var born string
		if err := rows.Scan(&ticket.id, &ticket.title, &born); err != nil {
			return nil, err
		}
		if ticket.born, err = scanTime(born); err != nil {
			return nil, err
		}
		held = append(held, ticket)
	}
	return held, rows.Err()
}

// removedBy is every held ticket the landed export does not hold: no row under
// its id, or a row under its id born at another instant — a different ticket,
// which the replace writes over this one. [LAW:one-source-of-truth] a ticket's
// identity is its id and birth, as Purge.Names reads it.
func removedBy(held []heldTicket, landed model.Export) []storage.Removed {
	bornOf := make(map[model.ID]time.Time, len(landed.Issues))
	for _, issue := range landed.Issues {
		bornOf[issue.ID] = issue.CreatedAt
	}
	var removed []storage.Removed
	for _, ticket := range held {
		if born, ok := bornOf[ticket.id]; !ok || !born.Equal(ticket.born) {
			removed = append(removed, storage.Removed{IssueID: ticket.id, Title: model.Text(ticket.title)})
		}
	}
	return removed
}

// rebuildFromExport writes export as it stands, cut only by purges, for the
// recovery candidate. A rebuild is trusted only when it conserves its source —
// the verify gate counts its rows and compares its ids against the dump's — so
// it must not add the edges and the epic a restore's homing would; a ticket the
// source held outside an epic is left there for `lit doctor` to name. It keeps
// no collection: a rebuild's export is assembled in memory, so it carries
// every one.
func (s *Store) rebuildFromExport(ctx context.Context, export model.Export, stamp commitStamp) error {
	return s.withStampedMutation(ctx, stamp, func(ctx context.Context, tx *sql.Tx) error {
		restored, _, err := s.restoreRecords(ctx, tx, export)
		if err != nil {
			return err
		}
		return writeWholeExportTx(ctx, tx, s.records, restored)
	})
}

// writeWholeExportTx clears the live tables and rewrites them from an export
// inside one transaction — the path for a caller who does NOT know what the
// tables currently hold (a restore, a rebuild) and so must establish the state
// wholesale.
//
// It is the degenerate case of applyExportDelta, not a second import body: the
// clear makes the live state provably empty, and the transition from empty to
// export is a delta with nothing to remove and everything to add. The whole-row
// INSERTs therefore still live in exactly one place each, shared with the
// reconcile's incremental replay. [LAW:single-enforcer] [LAW:one-source-of-truth]
//
// The clear names every record table except the audit log's: those cascade
// from issues, and a history row whose issue is gone is the orphan history
// Doctor reports and a rebuild must reproduce, so the cascade alone clears
// them. Every other record table is cleared by name, so a row whose issue is
// gone cannot outlive the restore. Children are cleared before the tables
// they reference.
func writeWholeExportTx(ctx context.Context, tx *sql.Tx, records model.Registry, export model.Export) error {
	var tables []string
	for _, c := range records.All() {
		shape := c.Shape()
		for _, table := range append(slices.Clone(shape.Nested), shape.Main) {
			if !slices.Contains(auditLogTables, table.Table) {
				tables = append(tables, table.Table)
			}
		}
	}
	for _, table := range append(tables, "labels", "relations", "issues") {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	delta, err := diffExports(records, model.Export{}, export)
	if err != nil {
		return err
	}
	return applyExportDelta(ctx, tx, delta)
}

// issueWriteColumns are the columns the whole-row writers name, each with the
// expression its value binds through, in issueRowValues' order, id first. The
// insert and the in-place write are both built from it, beside
// issueRowValues, so the column list and the value tuple that fills it are
// read and edited together: they must agree positionally, and separating them
// is how they stop agreeing. [LAW:one-source-of-truth]
//
// These are the whole-row writers, used by a restore and by the reconcile
// replay. They are NOT the only writes of issues: CreateIssue (store.go)
// writes a creation-time row with a narrower column list of its own. A schema
// change that adds a column has to be carried to both.
var issueWriteColumns = []struct{ name, bind string }{
	{"id", "?"}, {"title", "?"}, {"description", "?"}, {"agent_prompt", "?"}, {"work_plan", "?"},
	{"status_name", "?"}, {"priority", "?"}, {"issue_type", "?"}, {"topic", "COALESCE(NULLIF(?, ''), 'misc')"},
	{"assignee", "?"}, {"item_rank", "?"}, {"lane", "?"}, {"follows_up", "?"}, {"created_at", "?"},
	{"updated_at", "?"}, {"closed_at", "?"}, {"resolution", "?"}, {"redirect_target", "?"},
	{"archived_at", "?"}, {"deleted_at", "?"},
}

// insertIssueStmt writes a whole issues row; updateIssueStmt writes every
// column but id of the row id names, leaving any column it does not name (one
// a newer schema added) as it stands.
var insertIssueStmt, updateIssueStmt = issueWriteStmts()

func issueWriteStmts() (insert, update string) {
	names := make([]string, len(issueWriteColumns))
	binds := make([]string, len(issueWriteColumns))
	sets := make([]string, 0, len(issueWriteColumns)-1)
	for i, c := range issueWriteColumns {
		names[i], binds[i] = c.name, c.bind
		if i > 0 {
			sets = append(sets, c.name+" = "+c.bind)
		}
	}
	insert = "INSERT INTO issues(" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(binds, ", ") + ")"
	update = "UPDATE issues SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	return insert, update
}

// issueRowValues is the issues row an export issue becomes: every persisted
// column, in issueWriteColumns' order, with the three normalizations the storage
// layer owns rather than the caller — the container-vs-leaf status, the
// priority domain, and the topic slug.
//
// It exists as its own function because it has two consumers, and the second
// one is why the first is written this way. insertIssueTx binds it. The
// reconcile's delta COMPARES it, to decide whether an issue's row actually
// changed — and comparing this tuple is not the same as comparing the
// model.Issue it came from. A hydrated Issue carries `Labels`, denormalized
// from the labels table, and for a container a lifecycle composed from every
// child; neither is an issues column. Diffing whole Issue values therefore
// would call a row "changed" whenever a label moved or any child of an epic
// did, and rewrite that issue and everything ON DELETE CASCADE takes with it.
//
// Deriving the comparison from the writer keeps the property that comparing
// whole values has — nothing is compared by a hand-maintained field list that
// a new column could fall out of — while making the subject the row rather
// than the view of it. Add a column and it enters the write and the diff in the
// same edit, because they are the same tuple. [LAW:one-source-of-truth]
//
// Each normalization is a PURE function of the issue, which is what lets a
// comparison over export values stay faithful to the normalized rows on disk:
// equal inputs normalize equally, so an unchanged row is never missed.
func issueRowValues(issue model.Issue) []any {
	closedAt, resolution, redirectTarget := closeColumns(issue)
	// [LAW:single-enforcer] statusForStorage owns the container-vs-leaf
	// decision; the import path inherits it instead of inventing its own
	// default for containers.
	status := statusForStorage(issue)
	// Legacy exports may carry priorities outside the canonical
	// {normal, urgent} range. model.CanonicalPriority — the same
	// authority the live parse gate rejects against — coerces any such
	// value so the CHECK constraint can never reject a restore, without
	// the import path inventing its own notion of the domain.
	// [LAW:single-enforcer]
	priority := model.CanonicalPriority(int(issue.Priority))
	archivedCol, deletedCol := retentionColumns(issue)
	return []any{
		issue.ID, issue.Title, issue.Description, nullableString(issue.Prompt), issue.Plan, status, priority,
		issue.IssueType, issueid.NormalizeSlug(issue.Topic.Raw()), issue.AssigneeValue(), issue.Rank, issue.Lane, nullableString(issue.FollowsUp.Raw()),
		issue.CreatedAt.Format(time.RFC3339Nano), issue.UpdatedAt.Format(time.RFC3339Nano), closedAt,
		resolution, redirectTarget, archivedCol, deletedCol,
	}
}

func insertIssueTx(ctx context.Context, tx *sql.Tx, issue model.Issue) error {
	if _, err := tx.ExecContext(ctx, insertIssueStmt, issueRowValues(issue)...); err != nil {
		return fmt.Errorf("restore issue %s: %w", issue.ID, err)
	}
	return nil
}

// updateIssueTx writes a changed issue's row in place: its values but the id
// in the SET, the id last for the WHERE.
func updateIssueTx(ctx context.Context, tx *sql.Tx, change rowChange[model.Issue]) error {
	values := issueRowValues(change.now)
	if _, err := tx.ExecContext(ctx, updateIssueStmt, append(values[1:], values[0])...); err != nil {
		return fmt.Errorf("write issue %s: %w", change.now.ID, err)
	}
	return nil
}

// updateLabelTx writes a label's non-key columns in place.
func updateLabelTx(ctx context.Context, tx *sql.Tx, change rowChange[model.Label]) error {
	label := change.now
	if _, err := tx.ExecContext(ctx, `UPDATE labels SET created_at = ?, created_by = ? WHERE issue_id = ? AND label = ?`,
		label.CreatedAt.Format(time.RFC3339Nano), label.CreatedBy, label.IssueID, label.Name); err != nil {
		return fmt.Errorf("write label %s:%s: %w", label.IssueID, label.Name, err)
	}
	return nil
}

func insertLabelTx(ctx context.Context, tx *sql.Tx, label model.Label) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO labels(issue_id, label, created_at, created_by) VALUES (?, ?, ?, ?)`,
		label.IssueID, label.Name, label.CreatedAt.Format(time.RFC3339Nano), label.CreatedBy); err != nil {
		return fmt.Errorf("insert label %s:%s: %w", label.IssueID, label.Name, err)
	}
	return nil
}
