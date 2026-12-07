package storage

import (
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
)

// This file is the vocabulary the checkpoint and repair capabilities speak:
// an interface every engine can implement cannot name a type only one engine
// can spell. [LAW:one-source-of-truth]

// Checkpoint is a named revert point: a labelled anchor to the store's whole
// state at one instant, which the engine that made it can return the store to.
// Not migration-specific — any operation that needs a rollback anchor takes a
// different prefix and reuses this primitive.
//
// [LAW:types-are-the-program] The type encodes the full description of a revert
// point: name, prefix, creation time, and the engine-side identity of the state
// captured. The name encodes the prefix and timestamp so ListCheckpoints can
// reconstruct the set without external metadata storage.
type Checkpoint struct {
	Name      string    // "<prefix>-<unix-nano>"
	Prefix    string    // caller label, e.g. "pre-migrate"
	CreatedAt time.Time // parsed from the unix-nano suffix in Name
	// Anchor identifies the captured state to the engine that captured it.
	// It is opaque to every caller: the contract requires only that handing it
	// back names the same state, never that it is a hash or that it is a commit.
	// [LAW:types-are-the-program] The name claims exactly what the contract
	// promises — an engine that anchors a checkpoint by log offset or generation
	// number is not obliged to invent a hash to fill a field called CommitSHA.
	Anchor string
}

// The names an engine puts in HealthReport.Unchecked are the report's own json
// keys, so a reader maps an entry straight to the field it would have filled.
// They are constants rather than literals at each call site because a parallel
// list of strings drifts silently: rename the field and the literal still reads
// "rank_inversions" with nothing to catch it. TestUncheckedNamesMatchJSONTags
// pins each one to the tag it names. [LAW:one-source-of-truth]
const (
	CheckRankInversions  = "rank_inversions"
	CheckDuplicateRanks  = "duplicate_ranks"
	CheckDependencyCycle = "dependency_cycle"
	CheckRefusedBlocks   = "refused_blocks"
)

// HealthReport is what an engine found when it examined itself: the structural
// faults it can name, plus free-text errors and warnings for what it can only
// describe. An engine reports zeros for the checks it has no analogue for
// rather than omitting them — an absent check and a clean check are different
// facts, and the capability's presence already says which checks it runs.
type HealthReport struct {
	IntegrityCheck     string `json:"integrity_check"`
	ForeignKeyIssues   int    `json:"foreign_key_issues"`
	InvalidRelatedRows int    `json:"invalid_related_rows"`
	OrphanHistoryRows  int    `json:"orphan_history_rows"`
	RankInversions     int    `json:"rank_inversions"`
	// DuplicateRanks counts the rank keys more than one non-deleted issue holds. The
	// order between the holders of one falls to the id tiebreak instead of to
	// anything a caller ranked.
	DuplicateRanks int `json:"duplicate_ranks"`
	// TiedRankKeys counts the pairs of rank keys that tie on the index prefix, so
	// reads return the pair in the wrong order with no error. It is computed from
	// the same rank order as DuplicateRanks, so it is unchecked with it.
	TiedRankKeys    int        `json:"tied_rank_keys"`
	DependencyCycle []model.ID `json:"dependency_cycle"`
	// Interleaved names the groups of frame-mates whose issues wait on one
	// another both ways through no loop of their own edges
	// ([DependencyOrder.Interleaved]): no rank order lists
	// every dependency among them first, so their edges are not counted in
	// RankInversions and the repair does not reorder them for those edges.
	Interleaved [][]model.ID `json:"interleaved"`
	// OutsideEpic counts the tickets that are not an epic and have no parent;
	// UnderNonEpic counts the parent links from a ticket to a parent that is not
	// an epic, the entries the warning line names. Containment is
	// refused at every write, so these are what a rebuild or a pre-v7 source
	// brought in. Each is a column read, so a looped hierarchy does not stop it.
	OutsideEpic  int `json:"outside_epic"`
	UnderNonEpic int `json:"under_non_epic"`
	// UndefinedStatuses counts the tickets holding a status the statuses in
	// force do not define, which read in the category their row's close gives
	// them. Every write settles what
	// it lands, so these are what a rebuild brought in. A column read, so a
	// looped hierarchy does not stop it.
	UndefinedStatuses int `json:"undefined_statuses"`
	// RefusedBlocks lists the blocked-by edges between live issues that
	// RejectBlocksWithinEpic would refuse to write today. They are named, not
	// repaired: readiness reads them correctly, and which edge to drop is a
	// judgment about what the work depends on.
	RefusedBlocks []DependencyEdge `json:"refused_blocks"`
	// ParentCycle names the members of a loop in the hierarchy, which the write
	// boundary refuses but older data can still hold. It is reported rather
	// than repaired because which edge to cut is a judgment about what the
	// hierarchy meant, and every walk up the parent chain fails to terminate
	// until someone makes it.
	ParentCycle []model.ID `json:"parent_cycle"`
	// Unchecked names the checks this report did not run, by the field they
	// would have filled. Without it a zero is ambiguous: a check that found
	// nothing and a check that never happened write the same 0, and a reader —
	// script or human — cannot tell a clean result from an absent one. An engine
	// that runs every check leaves this empty.
	//
	// A check lands here because it is UNRUNNABLE, not because it was passed
	// over: the read it needs is the read that crashes. A looped hierarchy stops
	// the rank and dependency checks, which begin from a status-filtered listing,
	// and that listing hydrates — a walk that recurses forever through the loop's
	// members. Naming the state an impossibility rather than a choice is what
	// tells the operator the ordering is forced. [LAW:no-silent-failure]
	Unchecked []string `json:"unchecked"`
	// Footprint is the store's size on disk against its ceiling. A store over
	// its ceiling is reported among Warnings, naming the part holding the
	// bytes: it costs disk, never correctness.
	Footprint Footprint `json:"footprint"`
	Errors    []string  `json:"errors"`
	Warnings  []string  `json:"warnings"`
}
