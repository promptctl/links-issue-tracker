package store

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/rank"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// The verify gate is the trust boundary the recovery loop cannot talk its way
// past: a rebuilt candidate is promoted only when it is both internally healthy
// AND conserves the source dump. The LLM (or a deterministic mapper) proposes a
// ShapeMapping; the applier builds a candidate; this gate decides whether to
// trust it. The LLM expands what is RECOVERABLE without expanding what is
// TRUSTED — it has no influence here.
//
// [LAW:single-enforcer] The health half IS Doctor(): the candidate is healthy
// exactly when it passes the same invariant suite (constraint integrity, foreign
// keys, dependency cycles) every live workspace must pass. This gate calls
// Doctor rather than recomputing those checks, so the two cannot drift. Foreign
// keys ARE the "every relation endpoint resolves" conservation law — owned there,
// not duplicated here.
//
// Layered on top, the conservation half answers the question Doctor structurally
// cannot — "did we lose or silently mis-map data VERSUS the source?" — through
// laws of increasing depth (count, id stability, rank permutation).
//
// [LAW:types-are-the-program] A conservation law can only be a TRUE theorem if it
// is non-circular: comparing the dump re-derived through the mapping against a
// candidate built through that same mapping is a tautology that passes any
// mis-map, because the mapping is the shared input to both sides. So every law
// here compares against something the mapping cannot corrupt — either the dump's
// RAW shape (row counts, raw id cells, read end-to-end through the write path) or
// an INTRINSIC invariant any faithful rebuild must satisfy regardless of
// provenance (ranks forming a valid permutation). This is the honest ceiling: a
// swap between two same-typed free-text fields is undetectable without guessing,
// and the gate does not guess. A mis-map is caught precisely when it makes the
// data violate one of these theorems — e.g. priority values landing in rank
// collide, breaking distinctness.

// ConservationLaw names which invariant a finding violates. It is the
// machine-checkable discriminator of a discrepancy; the closed set is the verify
// suite — the Doctor health half plus the conservation laws layered on it.
type ConservationLaw string

const (
	// LawHealth: a Doctor error (the health half). Doctor owns the wording.
	LawHealth ConservationLaw = "health"
	// LawCount: per-collection count conservation — a source table mapped into a
	// collection contributed a different number of records than it had rows.
	LawCount ConservationLaw = "count"
	// LawIDStability: the set of issue ids changed across the rebuild.
	LawIDStability ConservationLaw = "id_stability"
	// LawRank: the rebuilt ranks are not a valid permutation (a strict total
	// order requires one well-formed, distinct rank per ranked issue).
	LawRank ConservationLaw = "rank_permutation"
)

// VerifyFinding is one discrepancy. [LAW:types-are-the-program] It is dual-purpose by
// construction: Law is the machine-checkable discriminator a caller branches on,
// and Detail is the localized human/LLM sentence — it names the exact ids, ranks
// or collections unaccounted for, so the same value drives both an assertion and
// the next repair prompt. The locus lives inside Detail rather than in a union of
// per-law optional fields, because each law localizes differently (counts name a
// collection, id stability names ids, rank names colliding ranks) and a shared
// bag-of-optionals would be mostly empty for every finding.
type VerifyFinding struct {
	Law    ConservationLaw `json:"law"`
	Detail string          `json:"detail"`
}

// VerifyReport is the gate's verdict. [LAW:types-are-the-program] Emptiness IS
// the accept state — Reconciled is not a separate flag that could disagree with
// the findings, it is derived from them — so "accepted but with discrepancies"
// is unrepresentable. A non-conserved candidate is NOT an error: it is the normal
// reject path whose findings become the loop's next guidance. An error is
// returned only when the gate itself could not run (Doctor or Export failed).
type VerifyReport struct {
	Findings []VerifyFinding `json:"findings"`
}

// Reconciled reports the autonomous-success exit: Doctor-clean and every
// conservation law holds.
func (r VerifyReport) Reconciled() bool { return len(r.Findings) == 0 }

// String renders the report as the loop's repair prompt: a reconciled report
// states success; otherwise every finding is listed with its law tag so the
// reader (LLM or human) sees exactly what is unaccounted for.
func (r VerifyReport) String() string {
	if r.Reconciled() {
		return "verify: reconciled — Doctor-clean and all conservation laws hold"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "verify: %d discrepancy(ies) — the rebuild does not conserve the source and cannot be trusted:\n", len(r.Findings))
	for i, f := range r.Findings {
		fmt.Fprintf(&b, "  %d. [%s] %s\n", i+1, f.Law, f.Detail)
	}
	return b.String()
}

// VerifyCandidate is the gate. It reads the candidate store read-only (Doctor +
// Export) and judges it against the immutable source dump under the mapping that
// built it.
//
// [LAW:single-enforcer] Precondition: mapping is the well-formed mapping that
// built st — RebuildCandidate routes every mapping through Validate (via Apply)
// before any candidate exists, so a candidate is itself proof its mapping is
// total and well-formed. The gate therefore does NOT re-validate: re-checking
// here would be a second well-formedness enforcer that drifts from Validate, and
// would guard a state — a built candidate from a malformed mapping — that the
// applier makes unrepresentable. The gate's job is conservation, not
// well-formedness.
//
// [LAW:dataflow-not-control-flow] Every law runs on every call; whether each
// produces a finding is decided by the data (a count delta, a missing id, a
// duplicate rank), never by branching around the check. The findings accumulate
// into one report so a single feedback artifact carries every reason at once.
func VerifyCandidate(ctx context.Context, dump RawDump, mapping ShapeMapping, st *Store) (VerifyReport, error) {
	health, err := st.Doctor(ctx)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("verify health gate (doctor): %w", err)
	}
	// A parent cycle is the one health finding that stops the remaining gates
	// rather than joining them. They all read through Export, which hydrates
	// every container, and hydration refuses a loop (storage.ParentCycleError)
	// — so continuing here would fail the gate on exactly the untrusted
	// candidate it exists to reject, instead of rejecting it. The report is
	// returned with the finding that can be made, which is the honest answer:
	// the rest was not checked, and saying so beats failing.
	// [LAW:no-silent-failure]
	//
	// This is not a gate branching around itself: the health gate has run and
	// produced its verdict. What is skipped is the conservation gates, whose
	// input cannot be built. Doctor makes the same call internally, one level
	// down, for the same reason.
	if len(health.ParentCycle) > 0 {
		return VerifyReport{Findings: healthFindings(health)}, nil
	}
	export, err := st.Export(ctx)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("verify conservation gate (export): %w", err)
	}

	var findings []VerifyFinding
	findings = append(findings, healthFindings(health)...)
	findings = append(findings, countFindings(dump, mapping, export)...)
	findings = append(findings, idStabilityFindings(dump, mapping, export)...)
	findings = append(findings, rankFindings(export)...)
	return VerifyReport{Findings: findings}, nil
}

// healthFindings folds Doctor's verdict into the report. [LAW:single-enforcer]
// Doctor already classifies severity: its Errors are integrity/foreign-key
// failures that make a workspace untrustworthy, its Warnings (rank inversions,
// related-ordering) are conditions a faithful rebuild of slightly-messy source
// legitimately reproduces. Rejecting on warnings would make recovering such a
// source impossible, so only Errors become findings — and the classification is
// Doctor's, not a second opinion here.
func healthFindings(h storage.HealthReport) []VerifyFinding {
	out := make([]VerifyFinding, 0, len(h.Errors))
	for _, e := range h.Errors {
		out = append(out, VerifyFinding{Law: LawHealth, Detail: e})
	}
	return out
}

// conservationCollections is the fixed order findings are reported in, so a
// report is deterministic regardless of map iteration order: the collections
// the lifeboat names by hand, then every declared record table.
var conservationCollections = func() []collection {
	out := []collection{collIssues, collRelations, collLabels}
	for _, table := range recordTables() {
		out = append(out, collection(table.Collection))
	}
	return out
}()

// countFindings checks count conservation per collection. [LAW:types-are-the-program]
// The reference is the RAW dump — len(table.Rows) — never the mapping re-applied,
// so this measures the end-to-end round trip (apply, write, read back) for row
// loss or duplication, which no value-via-mapping comparison could (that would be
// circular). An Always emitter contributes one record per source row, so its
// collection's expected count is the sum of contributing tables' row counts. A
// fully-dropped table has no emitter and so contributes nothing — the
// "modulo explicitly-dropped fields" clause needs no special case.
//
// [LAW:types-are-the-program] A CONDITIONAL emitter (one whose When is not
// Always) has no raw row-count it must equal: the count of records it produces is
// a function of the mapping's own condition, so comparing it to a mapping-derived
// expectation would be the exact circular tautology this gate forbids. Such a
// collection is therefore excluded from exact count conservation — the honest
// ceiling, the same class as a free-text field mis-map. Its endpoints are still
// guarded structurally: every event_changes row must nest under a real event
// (Doctor's foreign-key check owns that), and the synthesized child is correct by
// construction (the applier emits it only when its from/to actually differ).
func countFindings(dump RawDump, m ShapeMapping, export model.Export) []VerifyFinding {
	mapTables := tablesByName(m)
	expected := map[collection]int{}
	exact := map[collection]bool{}
	for _, c := range conservationCollections {
		exact[c] = true
	}
	for _, table := range dump.Tables {
		for _, em := range mapTables[table.Name].Emitters {
			if _, unconditional := em.When.(Always); unconditional {
				expected[em.Collection] += len(table.Rows)
				continue
			}
			exact[em.Collection] = false
		}
	}

	actual := map[collection]int{
		collIssues:    len(export.Issues),
		collRelations: len(export.Relations),
		collLabels:    len(export.Labels),
	}
	var out []VerifyFinding
	// A record table's count is its stored rows, a nested table's summed over
	// the records it nests under.
	for _, c := range lifeboatRecords.All() {
		shape := c.Shape()
		rows, err := c.Rows(export)
		if err != nil {
			out = append(out, VerifyFinding{
				Law:    LawCount,
				Detail: fmt.Sprintf("collection %q: rebuild's rows cannot be stored: %v", shape.Main.Collection, err),
			})
			for _, table := range append([]model.Shape{shape.Main}, shape.Nested...) {
				exact[collection(table.Collection)] = false
			}
			continue
		}
		actual[collection(shape.Main.Collection)] = len(rows)
		for _, row := range rows {
			for i, table := range shape.Nested {
				actual[collection(table.Collection)] += len(row.Nested[i])
			}
		}
	}

	for _, coll := range conservationCollections {
		if !exact[coll] {
			continue
		}
		if expected[coll] != actual[coll] {
			out = append(out, VerifyFinding{
				Law:    LawCount,
				Detail: fmt.Sprintf("collection %q: source dump carries %d row(s) mapped here, rebuild has %d", coll, expected[coll], actual[coll]),
			})
		}
	}
	return out
}

// idStabilityFindings checks that issue ids survive the rebuild unchanged.
// [LAW:types-are-the-program] The reference is the RAW cells of every source
// column mapping onto issues.id — not the candidate re-derived through the
// mapping — so comparing that raw set to the ids read back catches identity loss
// in the write path (a collision silently merging two rows, a value the write
// path rewrote). It cannot catch the id column itself being mis-identified,
// because no deterministic check knows which source column "should" be the id
// without guessing; that is the honest ceiling, and count conservation guards the
// adjacent row-loss case.
func idStabilityFindings(dump RawDump, m ShapeMapping, export model.Export) []VerifyFinding {
	sourceIDs, mapped := sourceValuesFor(dump, m, "issues.id")
	if !mapped {
		// No source column maps to issues.id: the dump carries no issues to
		// conserve. Count conservation owns the (empty) issues collection.
		return nil
	}

	source := map[string]bool{}
	for _, id := range sourceIDs {
		source[id] = true
	}
	rebuilt := map[string]bool{}
	for _, issue := range export.Issues {
		rebuilt[issue.ID.Raw()] = true
	}

	missing := setDifference(source, rebuilt)
	extra := setDifference(rebuilt, source)

	var out []VerifyFinding
	if len(missing) > 0 {
		out = append(out, VerifyFinding{
			Law:    LawIDStability,
			Detail: fmt.Sprintf("%d issue id(s) present in the source dump but absent from the rebuild: %s", len(missing), strings.Join(missing, ", ")),
		})
	}
	if len(extra) > 0 {
		out = append(out, VerifyFinding{
			Law:    LawIDStability,
			Detail: fmt.Sprintf("%d issue id(s) present in the rebuild but absent from the source dump: %s", len(extra), strings.Join(extra, ", ")),
		})
	}
	return out
}

// rankFindings checks that the rebuilt ranks form a valid permutation: among
// ranked issues, every rank is a well-formed lexorank value, and among the
// issues a rank verb places, all are distinct, which is exactly a strict total
// order over those issues. A deleted issue's key may be minted again
// (placedIssues), so a source that holds one twice is one the verbs wrote.
//
// [LAW:types-are-the-program] This is the intrinsic, mapping-independent law, and
// it is what catches a value mis-map the round-trip laws cannot: priority values
// landing in rank ("0", "1", ...) collide, so distinctness fails. Empty ranks are
// unranked issues — legitimately many — so only non-empty ranks are checked.
func rankFindings(export model.Export) []VerifyFinding {
	var malformed []string
	for _, issue := range export.Issues {
		if issue.Rank != "" && !rank.Valid(issue.Rank) {
			malformed = append(malformed, fmt.Sprintf("%s=%q", issue.ID, issue.Rank))
		}
	}
	sort.Strings(malformed)

	var out []VerifyFinding
	if collisions := rankCollisions(placedIssues(export)); len(collisions) > 0 {
		out = append(out, VerifyFinding{
			Law:    LawRank,
			Detail: fmt.Sprintf("ranks are not distinct (a valid order needs one rank per issue): %s", describeRankCollisions(collisions)),
		})
	}
	if len(malformed) > 0 {
		out = append(out, VerifyFinding{
			Law:    LawRank,
			Detail: fmt.Sprintf("%d issue(s) carry a value that is not a well-formed rank: %s", len(malformed), strings.Join(malformed, ", ")),
		})
	}
	return out
}

// sourceValuesFor returns the raw cell values of EVERY source column mapped onto
// target, across all tables, as strings, and whether any such column exists. It
// is the raw-dump reference the round-trip conservation laws compare against.
//
// [LAW:one-source-of-truth] Multiple tables may legally map into one collection —
// Validate's duplicate-target check is per-table, and countFindings already sums
// row counts across the contributing tables — so the conserved value set for a
// target is the UNION over every contributing column, not the first match.
// Aggregating here keeps id stability consistent with count conservation; an
// early return would wrongly flag a second table's ids as "extra".
func sourceValuesFor(dump RawDump, m ShapeMapping, target TargetKey) ([]string, bool) {
	mapTables := tablesByName(m)
	var values []string
	found := false
	for _, table := range dump.Tables {
		colIndex := rowColumnIndex(table)
		for _, em := range mapTables[table.Name].Emitters {
			for field, src := range em.Fields {
				fc, ok := src.(FromColumn)
				if !ok || TargetKey(string(em.Collection)+"."+field) != target {
					continue
				}
				found = true
				for _, row := range table.Rows {
					values = append(values, cellString(row[colIndex[fc.Column]]))
				}
			}
		}
	}
	return values, found
}

// setDifference returns the sorted members of a not present in b.
func setDifference[K ~string](a, b map[K]bool) []K {
	var out []K
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// setIntersection returns the sorted members present in both a and b. It is the
// sibling of setDifference: together the two differences and this intersection
// partition the union of two id sets into three disjoint, sorted slices.
func setIntersection[K ~string](a, b map[K]bool) []K {
	var out []K
	for k := range a {
		if b[k] {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
