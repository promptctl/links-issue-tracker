package storage

import (
	"errors"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/merge"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// RankConflictError names an order a merge would reverse.
type RankConflictError struct {
	Side          string
	Before, After model.ID
}

func (e RankConflictError) Error() string {
	return fmt.Sprintf("unresolved rank ordering conflict: the %s order places %s before %s, but the merge would reverse them. The local branch is unchanged.", e.Side, e.Before, e.After)
}

// ErrPushDiverged marks a refused push whose branch and remote each hold
// commits the other lacks. No plain push lands over that, whatever else the
// remote said: a peer pushed first, and this checkout has to merge the
// remote's commits (the background receive, or `lit sync pull`) before its
// next push can land. Every push method of Syncer returns an unforced push's
// refusal that stands in that state as a PushDivergedError, which matches it.
var ErrPushDiverged = errors.New("the remote and this checkout each hold commits the other lacks; the remote's must be merged before a push can land")

// PushDivergedError is a push refusal that stands while the branch and the
// remote each hold commits the other lacks: ErrPushDiverged, with the remote
// and branch it was judged on, so a caller names them without re-deriving
// them, and the remote's refusal.
type PushDivergedError struct {
	Remote  RemoteName
	Branch  string
	Refusal error
}

func (e PushDivergedError) Error() string {
	return fmt.Sprintf("%v: %v", ErrPushDiverged, e.Refusal)
}

// Unwrap is the sentinel and the refusal, so errors.Is(err, ErrPushDiverged)
// and an errors.As for the refusal's own type both still answer.
func (e PushDivergedError) Unwrap() []error { return []error{ErrPushDiverged, e.Refusal} }

// ForcedPushLeaseError is a forced push refused by its lease. A forced push
// replaces only the head it judged: it sends --force-with-lease on the
// tracking ref's head as of the last fetch, and the remote takes it only
// while its branch still names that head. The error is the lease lost:
// the remote moved since the last fetch (Expected names the head leased on),
// or this checkout holds no head of the branch to lease on (Expected is
// empty: the branch was never fetched here, or does not exist on the remote
// yet). Nothing was written either way. It is not a push the remote refused
// on its history, so no fetch-and-retry follows it: a retry as a plain push
// would misjudge it diverged and tell the user to merge what --force meant to
// overwrite. [LAW:parse-dont-validate] the stale verdict is classified once,
// at the lease, and travels on as this type.
type ForcedPushLeaseError struct {
	Remote RemoteName
	Branch string
	// Expected is the head the lease named: the tracking ref's as of the last
	// fetch. Empty when this checkout holds no head of the branch.
	Expected string
}

func (e ForcedPushLeaseError) Error() string {
	if e.Expected == "" {
		return fmt.Sprintf("refusing to force-push to %s/%s: this checkout holds no head of %s/%s (no tracking ref), so there is nothing a force may replace; fetch first, or push without --force to create the branch", e.Remote, e.Branch, e.Remote, e.Branch)
	}
	return fmt.Sprintf("force-push to %s/%s refused: %s/%s no longer names %s, the head it had when last fetched; fetch, then force again", e.Remote, e.Branch, e.Remote, e.Branch, e.Expected)
}

// This file is the vocabulary the sync and reconcile capabilities speak. It
// lives beside the contract rather than inside an engine because a capability
// interface can only name types every engine can name.
//
// [LAW:one-source-of-truth] There is one declaration of each, not two.

// SyncRemote names one configured peer and where it is reached.
type SyncRemote struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// SyncStatusRow reports one unit of pending local change. What a "table" is
// belongs to the engine that reports it; the contract carries the row through
// to the renderer without interpreting it.
type SyncStatusRow struct {
	TableName string `json:"table_name"`
	Staged    bool   `json:"staged"`
	Status    string `json:"status"`
}

// SyncStatusReport is the whole local-side picture one command renders: which
// engine build is running, where the store's history stands, what is uncommitted,
// and who the peers are.
type SyncStatusReport struct {
	// EngineVersion is the build of whatever engine answered this report.
	// [LAW:types-are-the-program] Singular because the whole report is
	// singular: Branch, HeadCommit and Status describe one engine's local side
	// too, so a report carrying two versions would still be claiming one branch
	// and one head. Where several engines are live, the plurality resolves at
	// the [Syncer] that answers — one report per engine — rather than inside
	// one report's fields.
	EngineVersion string          `json:"engine_version"`
	Branch        string          `json:"branch"`
	HeadCommit    string          `json:"head_commit"`
	HeadMessage   string          `json:"head_message"`
	Status        []SyncStatusRow `json:"status"`
	Remotes       []SyncRemote    `json:"remotes"`
}

// SyncFreshnessState classifies the local data branch's position relative to
// the remote-tracking ref. It is derived solely from whether that ref exists
// and the ahead/behind commit counts (see SyncFreshness.State), so there is one
// mapping from observation to label and no caller re-derives it.
// [LAW:one-source-of-truth]
type SyncFreshnessState string

const (
	SyncNeverSynced SyncFreshnessState = "never_synced"
	SyncUpToDate    SyncFreshnessState = "up_to_date"
	SyncAhead       SyncFreshnessState = "ahead"
	SyncBehind      SyncFreshnessState = "behind"
	SyncDiverged    SyncFreshnessState = "diverged"
)

// SyncFreshness reports the local data branch's position relative to the
// remote-tracking ref `remotes/<Remote>/<Branch>`. That ref reflects the remote
// as of the last fetch or push, so Behind is "as of last fetch" — computing it
// never contacts the network. Synced is false when the ref does not exist yet
// (the remote has never been pushed to or fetched from); Ahead and Behind are
// zero in that state, which is why State, not the raw counts, is the discriminant
// a renderer switches on.
type SyncFreshness struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Synced bool   `json:"synced"`
	Ahead  int64  `json:"ahead"`
	Behind int64  `json:"behind"`
	// OldestDivergedUnix is the Unix time (seconds) of the OLDEST commit in the
	// union of the two divergent ranges — i.e. when this fork first happened. It
	// dates the divergence itself, so an escalation surface can distinguish a
	// fresh divergence from one that has festered for days. Zero when nothing has
	// diverged (both counts are 0) or the branch never synced. It is a raw
	// timestamp, not an age: the clock that turns it into "N hours ago" lives at
	// the rendering boundary, keeping this read a pure function of local refs.
	// [LAW:effects-at-boundaries] [LAW:types-are-the-program] a stored age would
	// let the value contradict "now"; a timestamp cannot.
	OldestDivergedUnix int64 `json:"oldest_diverged_unix"`
	// Base is the divergence's base as the reconcile reads it, and Ahead counts
	// the local commits it would replay: none that the remote head or Base
	// reaches. Under a fork-point base the two heads share no commit, so the
	// local commits below the fork are the remote's history before its cut, not
	// local work. [LAW:one-source-of-truth] Ahead is the folded chain's length.
	Base ReconcileBase `json:"-"`
	// RemoteHead is the commit the tracking ref pointed at when Ahead, Behind
	// and Base were read, "" when the branch never synced. What a settle then
	// reads AS OF the remote head, it reads AS OF this commit, so a judgement
	// of the branch and a judgement of its head are one resolution of the ref.
	// [LAW:one-source-of-truth]
	RemoteHead string `json:"-"`
}

// State derives the classification from the raw observations. Keeping it a
// computed method (rather than a stored field) makes a label that contradicts
// the counts unrepresentable. [LAW:types-are-the-program]
func (f SyncFreshness) State() SyncFreshnessState {
	if !f.Synced {
		return SyncNeverSynced
	}
	switch {
	case f.Ahead == 0 && f.Behind == 0:
		return SyncUpToDate
	case f.Behind == 0:
		return SyncAhead
	case f.Ahead == 0:
		// Behind is local holding nothing the remote lacks, whatever the base:
		// under a fork-point base the remote already holds every ticket and
		// event at the base, so a branch with nothing past it lands on the
		// remote head, as one sharing history does.
		return SyncBehind
	default:
		return SyncDiverged
	}
}

// RemoteCarriesHead and CommitsDiverged answer State's question about commits
// rather than rows. Along shared history the two agree. Under a fork-point base
// with nothing past it they part: the remote holds the local head's rows, so
// State is behind, but not its commit, so each side holds a commit the other
// lacks.
//
// RemoteCarriesHead reports whether the remote head is the local head or a
// descendant of it.
func (f SyncFreshness) RemoteCarriesHead() bool {
	return f.Synced && f.Ahead == 0 && f.Base.Source == ReconcileBaseMergeBase
}

// CommitsDiverged reports whether the remote and the local branch each hold a
// commit the other lacks, so a push cannot land until the remote's is received.
func (f SyncFreshness) CommitsDiverged() bool {
	return f.Behind > 0 && !f.RemoteCarriesHead()
}

// SyncReceiveState classifies what a single background receive did, derived
// from the post-fetch freshness. [LAW:one-source-of-truth] One mapping from
// freshness to outcome; the CLI renders this, it never re-derives it.
type SyncReceiveState string

const (
	// SyncReceiveUpToDate: local already at the remote head; fetch found nothing.
	SyncReceiveUpToDate SyncReceiveState = "up_to_date"
	// SyncReceiveFastForwarded: local was behind and landed on the remote head
	// with no merge commit — the only state that moves the branch. Behind is
	// along shared history, or across a re-root from a fork point no local
	// commit is past; Base says which.
	SyncReceiveFastForwarded SyncReceiveState = "fast_forwarded"
	// SyncReceiveAhead: local has unpushed commits and the remote has nothing
	// new; there is nothing to receive (the push side delivers local commits).
	SyncReceiveAhead SyncReceiveState = "ahead"
	// SyncReceiveDiverged: both sides moved; a fast-forward is impossible and a
	// real merge is required. The background receive deliberately does NOT merge
	// here — that is the foreground, agent-present reconcile (links-multi-machine-ttde.2).
	// Reported, never silently skipped. [LAW:no-silent-failure]
	SyncReceiveDiverged SyncReceiveState = "diverged"
	// SyncReceiveNeverSynced: no remote-tracking ref even after a fetch (the
	// remote has no data on this branch yet); nothing to receive.
	SyncReceiveNeverSynced SyncReceiveState = "never_synced"
)

// SyncReceiveResult reports the receive outcome and the ahead/behind counts it
// was decided from, plus — when diverged — the Unix time the divergence began,
// so the inline reconcile that follows a SyncReceiveDiverged can date the fork
// it is about to heal without a second freshness read. Zero unless diverged.
// Base is the freshness's base, so a landing across a fork point reads apart
// from a fast-forward along shared history.
type SyncReceiveResult struct {
	State              SyncReceiveState
	Ahead              int64
	Behind             int64
	OldestDivergedUnix int64
	Base               ReconcileBaseSource
	// RemoteOperability is what this binary may do with the remote head, as
	// the settle read it AS OF that head, or why it could not be judged. A
	// settle reads it on every run, whatever state the branch is in, so it is
	// a fact the settle established, never one inferred from the state it
	// ended in: a landing adopts a head at any schema, and only this read says
	// whether a reconcile onto that remote would be refused. The zero value is
	// a remote this store holds no head of. [LAW:parse-dont-validate] the
	// verdict the reconcile's guard refuses on, carried as a value.
	RemoteOperability HeadOperability
}

// StrandedWritesCommit is one commit an engine landed over writes a failed
// DOLT_COMMIT left in the working set, before anything that would discard
// them: a sync's read of the freshness that decides whether the branch moves,
// or a batch's taking of the head its scratch branch starts from. Tables
// counts the tables those writes touched.
type StrandedWritesCommit struct {
	Tables int
}

// StrandedWritesReporter is the account an engine gives of the commits it
// landed over stranded writes since it opened, oldest first, and whether it
// looked for any: no commits is "found none" only when it looked. An engine
// with no working set strands nothing, so it never looks. [LAW:nothing-unseen]
type StrandedWritesReporter interface {
	StrandedWritesCommits() (commits []StrandedWritesCommit, looked bool)
}

// EventValue is the commit as one value of the event's stranded_writes.commits
// list.
func (c StrandedWritesCommit) EventValue() map[string]any {
	return map[string]any{"stranded_writes.tables": c.Tables}
}

// ScratchCause is why a scratch branch was deleted: a sweep found it with no
// live run behind it, or the run that made it was done with it.
type ScratchCause string

const (
	// ScratchOrphan is a scratch branch a sweep found: a run that made it was
	// killed before deleting it, since the sweep holds the commit lock no
	// live run can hold.
	ScratchOrphan ScratchCause = "orphan"
	// ScratchFinished is a scratch branch the run that made it deleted.
	ScratchFinished ScratchCause = "finished"
)

// ScratchDelete is one delete of a throwaway branch a batch, a reconcile or a
// history bound wrote on: Err is why the branch is still there, nil when it
// went.
type ScratchDelete struct {
	Branch string
	Cause  ScratchCause
	Err    error
}

// ScratchDeleteReporter is the account an engine gives of the scratch branches
// it deleted since it opened, oldest first, and whether anything looked for
// one: no deletes is "found none" only when it looked. An engine with no
// branches makes no scratch, so it never looks. [LAW:nothing-unseen]
type ScratchDeleteReporter interface {
	ScratchDeletes() (deletes []ScratchDelete, looked bool)
}

// SnapshotPrune is one prune of older recovery snapshots after a reconcile's
// outcome landed: Err is why they could not be removed, or nil. It never fails
// the reconcile: what landed stays landed, and a leftover snapshot is inert.
type SnapshotPrune struct {
	Err error
}

// EventValue is the prune as one value of the event's reconcile.snapshot_prunes
// list.
func (p SnapshotPrune) EventValue() map[string]any {
	return map[string]any{"reconcile.snapshot_prune_error": telemetry.ErrorText(p.Err)}
}

// EventValue is the delete as one value of the event's scratch.deletes list.
func (d ScratchDelete) EventValue() map[string]any {
	return map[string]any{"scratch.branch": d.Branch, "scratch.cause": string(d.Cause), "scratch.error": telemetry.ErrorText(d.Err)}
}

// SettledLastWrite is one settle's write of its settled.last record: Err is
// why the record was not written, empty when it was. The settle itself stands
// either way; the record is this checkout's account of it.
type SettledLastWrite struct {
	Err string
}

// EventValue is the write as one value of the event's settled_last.writes
// list.
func (w SettledLastWrite) EventValue() map[string]any {
	return map[string]any{"settled_last.error": w.Err}
}

// SyncPullState classifies what a single `lit sync pull` did, derived from the
// receive (fetch + fast-forward) and, when the branch diverged, the field-aware
// reconcile. [LAW:one-source-of-truth] one mapping from the underlying
// receive/reconcile outcomes to a pull label; the CLI renders this, it never
// re-derives it.
type SyncPullState string

const (
	// SyncPullUpToDate: local already at the remote head; nothing to pull.
	SyncPullUpToDate SyncPullState = "up_to_date"
	// SyncPullFastForwarded: local was behind and advanced to the remote head
	// with no merge commit, along shared history or across a re-root from a
	// fork point no local commit is past; Base says which.
	SyncPullFastForwarded SyncPullState = "fast_forwarded"
	// SyncPullLinearized: local diverged and the field-aware reconcile merged
	// the divergence into linear history — the same outcome the automatic
	// receive produces, reached explicitly here.
	SyncPullLinearized SyncPullState = "linearized"
	// SyncPullProsePending: local diverged and every code-owned field settled,
	// but a free-text field diverged on both sides. Nothing is committed; the
	// prose conflicts are held for the agent surface. [LAW:no-silent-failure]
	SyncPullProsePending SyncPullState = "prose_pending"
	// SyncPullUnrelated: local diverged from a remote it shares no history with, so
	// the reconcile found no common ancestor and merged nothing. Nothing is
	// committed; the divergence is surfaced for wholesale/union resolution rather
	// than merged through an absent base. [LAW:no-silent-failure]
	SyncPullUnrelated SyncPullState = "unrelated_histories"
	// SyncPullIDCollision: local diverged and at least one id names a DIFFERENT
	// ticket on each side. Nothing is committed; the two rows are surfaced whole,
	// because no text and no side-pick resolves two independently minted tickets
	// wearing one name. [LAW:no-silent-failure]
	SyncPullIDCollision SyncPullState = "id_collision"
	// SyncPullAhead: local has unpushed commits and the remote has nothing new;
	// there is nothing to pull (push delivers local commits).
	SyncPullAhead SyncPullState = "ahead"
	// SyncPullNeverSynced: the remote has no ref for this branch even after a
	// fetch — the branch has never been pushed, so there is nothing to pull.
	SyncPullNeverSynced SyncPullState = "never_synced"
)

// SyncPullResult reports the pull outcome, the ahead/behind counts it was
// decided from, and — for SyncPullProsePending only — the free-text conflicts
// held for the agent surface.
type SyncPullResult struct {
	State  SyncPullState `json:"state"`
	Ahead  int64         `json:"ahead"`
	Behind int64         `json:"behind"`
	// Base is where the settle's base came from, carried from the receive as
	// SyncReceiveResult carries it, so a pull that landed across a fork point
	// reads apart from a fast-forward along shared history.
	Base ReconcileBaseSource `json:"base"`
	// RemoteOperability is carried from the receive that settled, as
	// SyncReceiveResult carries it. It renders through EventRecord, not JSON.
	RemoteOperability HeadOperability      `json:"-"`
	Pending           []merge.ProsePending `json:"pending,omitempty"`
	// OldestDivergedUnix dates the divergence this pull observed (Unix seconds),
	// so a held-conflict surface can escalate by age. Zero unless the pull met a
	// divergence. Carried from the receive that classified the freshness.
	OldestDivergedUnix int64 `json:"oldest_diverged_unix,omitempty"`
	// Unrelated carries the both-sides issue-id partition, non-nil only for
	// SyncPullUnrelated. Carried straight off the reconcile that detected the
	// no-common-ancestor divergence, so the pull surface enumerates the same
	// partition `lit sync reconcile` does. [LAW:one-source-of-truth]
	Unrelated *UnrelatedInventory `json:"unrelated,omitempty"`
	// Collisions carries the ids that name a different ticket on each side, both
	// rows whole, non-empty only for SyncPullIDCollision. Carried straight off the
	// reconcile that refused the merge, so the pull surface prints the same two
	// tickets `lit sync reconcile` does. [LAW:one-source-of-truth]
	Collisions []merge.Collision `json:"collisions,omitempty"`
	// Landing carries what the reconcile that settled the pull changed on the
	// way in, straight off it, so the pull names the same changes `lit sync
	// reconcile` does. [LAW:one-source-of-truth]
	Landing
	// WriterRecord is what that reconcile's marker did with this checkout's
	// writer record entry, straight off it as Landing is; not reached when
	// the pull ran no reconcile.
	WriterRecord WriterRecordOutcome `json:"writer_record"`
	// Replayed and ReplayedRows are what that reconcile's replay landed,
	// straight off it as Landing is; zero and nil when the pull ran no
	// reconcile.
	Replayed     int                  `json:"replayed"`
	ReplayedRows map[string]RowWrites `json:"replayed_rows,omitempty"`
}

// GCMode is how deep a compaction pass collects. The depths nest rather than
// divide: the deeper one reclaims everything the shallower one would and then
// some, so a store owed both wants a single deep pass, never two.
//
// The caller still names the depth, because what separates them is cost, not
// coverage — the deep pass is priced against the whole store while the shallow
// one is priced against recent activity, so which is worth running is a
// judgment about frequency that the engine cannot make alone.
// [LAW:dataflow-not-control-flow]
//
// Reading the depths as disjoint would be the costly mistake here: an engine
// that believed neither subsumed the other would run both to be thorough, and
// pay for the whole store twice.
//
// It is engine-neutral vocabulary: the depths describe what is collected, not
// how any particular engine spells the request. An engine with only one depth
// implements both by doing its one thing.
//
// The depths are numbered from one so that the zero GCMode is not one of them.
// An outcome that never chose a depth — a due-check that failed before it could
// — would otherwise carry GCNewGen by default and report the cheap depth as a
// fact nobody decided; numbering from zero would make "no depth" and "the
// shallow depth" the same value, which is a difference no reader could
// recover. Valid already rejects the zero, so this needs no separate sentinel
// member and no engine gains a third depth to implement.
// [LAW:types-are-the-program] the illegal state stops being representable,
// rather than every reader guarding against it.
type GCMode int

const (
	// GCNewGen collects recent history that has not yet been archived. It is
	// the cheap, routine depth, and it cannot reclaim anything already
	// archived.
	GCNewGen GCMode = iota + 1
	// GCFull additionally rewrites the archived history, and is the only depth
	// that reclaims what earlier passes left behind. It costs proportionally
	// to the whole store rather than to recent activity.
	GCFull
)

// Valid reports whether m is a depth an engine can be asked for. It is the door
// guard a Syncer runs before collecting, so an out-of-range depth is rejected
// loudly rather than silently collapsing to the shallower default — which is
// the wrong work done quietly, not an error anyone would see.
// [LAW:no-silent-failure]
//
// It lives on the type rather than inside one engine because which values are
// legal is a fact about this contract vocabulary, not about how Dolt happens to
// spell the request — a second engine offering Syncer must reject exactly the
// same set, and a re-derived copy is a copy that can drift.
// [LAW:single-enforcer]
func (m GCMode) Valid() bool {
	return m == GCNewGen || m == GCFull
}

// String names the depth for traces and operator-facing output.
func (m GCMode) String() string {
	switch m {
	case GCNewGen:
		return "newgen"
	case GCFull:
		return "full"
	}
	return fmt.Sprintf("unknown(%d)", int(m))
}

// CompactionRotation is how a compaction pass got a usable connection back.
// Empty on a pass that never ran or whose rotation failed.
type CompactionRotation string

const (
	// CompactionRotationConnection replaced the connection on the same engine,
	// so the pass never let go of the store.
	CompactionRotationConnection CompactionRotation = "connection"
	// CompactionRotationEngine closed the engine and opened another, which
	// lets a writer in between the two.
	CompactionRotationEngine CompactionRotation = "engine"
)

// CompactionPass is one compaction an engine attempted, however the work around
// it ended: its depth, whether it ran, and how it rotated. A list, because one
// invocation can compact more than once.
//
// "Did the pass run" is observable only inside the compaction, and a bare error
// cannot carry it. The domain has three outcomes (the pass never ran; it ran and
// the work after it failed; it ran clean) while an error has two.
// [LAW:types-are-the-program] the discriminator is a value handed out by the one
// function that can observe it, not a guess each caller makes from its own
// position in the control flow. [LAW:dataflow-not-control-flow]
type CompactionPass struct {
	// Depth is the depth asked for, set before anything can fail, so a pass that
	// Ran without a depth is not a state this can be in.
	Depth GCMode
	// Ran is whether the collection itself completed. It is set the instant the
	// collection returns and BEFORE the rotation that follows: a rotation failure
	// leaves behind a store that really was rewritten, and the rewrite is what a
	// caller must not lose.
	Ran bool
	// Rotation is how the pass got its connection back, set once it has: empty
	// on a pass that never ran, which poisons nothing, and on one that Ran and
	// could not rotate.
	Rotation CompactionRotation
}

// Plus is this pass followed by a retry of it, which runs the body twice. A
// rewrite the retry could not repeat is still a rewrite, so Ran stays once set.
func (p CompactionPass) Plus(next CompactionPass) CompactionPass {
	next.Ran = next.Ran || p.Ran
	return next
}

// Outcome renders this pass in the contract's terms, given the engine's account
// of what changed.
//
// A pass that did not run reports no detail: there is no reclaim to describe,
// and an empty Detail is reserved for exactly the outcome that did nothing. It
// still reports its depth, because "the deep pass is the one failing" is the
// fact an operator needs and the only place it survives.
func (p CompactionPass) Outcome(detail string) CompactionOutcome {
	if !p.Ran {
		return CompactionOutcome{Depth: p.Depth}
	}
	return CompactionOutcome{Ran: true, Depth: p.Depth, Detail: detail}
}

// EventValue is the pass as one value of the event's compaction.passes list.
func (p CompactionPass) EventValue() map[string]any {
	return map[string]any{
		"compaction.depth":    p.Depth.String(),
		"compaction.ran":      p.Ran,
		"compaction.rotation": string(p.Rotation),
	}
}

// CompactionOutcome reports what a compaction pass did, in terms every engine
// can speak.
type CompactionOutcome struct {
	// Ran is whether a pass was actually performed. A due-check that found
	// nothing owing returns false, which is an ordinary outcome and not a
	// failure — the common case, in fact, since the check is cheap and the
	// pass is not.
	//
	// It is independent of whether the call as a whole succeeded. An engine
	// whose pass completed and whose follow-on work then failed reports Ran
	// alongside its error, because the store was rewritten either way: a caller
	// told otherwise would under-report a durable, possibly expensive side
	// effect, and "the pass never happened" is the one thing it must not
	// conclude from a failure. [LAW:no-silent-failure]
	Ran bool
	// Depth is the depth the pass was performed at — or attempted at, when this
	// outcome accompanies an error.
	//
	// It is the zero GCMode, which Valid rejects, exactly when no depth was ever
	// chosen: a due-check that failed before selecting one. That is why the
	// depths are numbered from one. A reader can therefore tell "the shallow
	// depth" from "no depth at all" instead of being handed the former by
	// default, and needs no companion flag to do it.
	// [LAW:types-are-the-program]
	Depth GCMode
	// Detail is the engine's own account of what the pass changed, already
	// rendered. It is the engine's words because only the engine knows what it
	// stores: journals and generations are one engine's vocabulary, not the
	// contract's.
	//
	// An engine that could not measure its own reclaim says so here, naming
	// what it could not measure. That failure is the account in that case, and
	// blanking the field instead would hide it behind an outcome that still
	// reports Ran — "a pass ran and there is nothing worth reporting" and "a
	// pass ran and I cannot tell you what it reclaimed" are different facts,
	// and one value meaning both is a void the caller can never pull apart.
	// [LAW:no-silent-failure]
	//
	// Empty therefore belongs to the outcome that did nothing — the zero value
	// MaintainIfDue carries when no pass was owed — never to one that ran.
	Detail string
}

// MaintenanceOutcome reports what one maintenance probe did to a store and
// the size it left the store at. Each step's account is here whatever became
// of the others: a compaction that failed does not unprune a snapshot, and a
// prune that failed does not un-run a pass. [LAW:no-silent-failure]
type MaintenanceOutcome struct {
	Compaction CompactionOutcome
	// SnapshotsPruned names the recovery snapshots retired to hold the
	// ceiling; empty when none had to go.
	SnapshotsPruned []string
	// Footprint is the store as the probe left it. It is the zero value
	// exactly when the closing measurement failed, which the error then says:
	// a measured footprint always carries the engine's ceiling, and a ceiling
	// is never zero.
	Footprint Footprint
}

// SyncPushResult reports what the peer said about the delivery.
type SyncPushResult struct {
	Status  int64  `json:"status"`
	Message string `json:"message"`

	// Contract is what the push did about the contract its lit carries
	// pending for the remote. It is set even when the push then fails: a
	// raise the remote took is reported whatever came after it.
	Contract ContractStep `json:"contract"`

	// Head is the commit the push sent as HEAD — the pushing store's HEAD,
	// read under the same lock the push ran under, so it is exactly what the
	// remote now carries. The on-change mirror records it on the live store
	// its clone was taken from. [LAW:one-source-of-truth] the push reports
	// what it sent; nobody re-derives it from a second read afterwards.
	Head string `json:"head"`

	// Superseded is the refusal of a push the re-check found superseded: the
	// remote already carries Head, because a concurrent push from the live
	// store landed a descendant of it. Nil for a push that landed itself. Its
	// own field so Message stays the engine's verbatim push output.
	// [LAW:one-source-of-truth]
	Superseded error `json:"-"`

	// Bound is the history bound the push kept once it landed; zero when
	// none ran, whose Publication is ReRootNotPushed. Any
	// other Publication means the bound's lease push and the fetch after it
	// went through the store's git mirror after the push, so the mirror may
	// hold writes later than this push's, a peer's among them, and
	// Bound.Publication says whether the remote may carry the re-root in
	// Head's place. [LAW:types-are-the-program]
	Bound HistoryBound `json:"-"`

	// Maintenance is what the engine did to reclaim local storage while
	// servicing this push, in the engine's own words, and empty when it found
	// nothing worth reporting — so an ordinary push carries no maintenance line
	// at all. Every state a reader would act on (work performed, work declined,
	// an I/O failure) is non-empty, so nothing actionable reaches the empty
	// value. It is deliberately separate from Message: Message is the
	// engine's verbatim push output and callers render it as `raw`, so folding
	// a second subject into it would make `raw` no longer raw.
	// [LAW:one-source-of-truth] one field, one subject.
	//
	// The vocabulary is engine-neutral on purpose — an engine that keeps no
	// local caches leaves this empty rather than being obliged to describe
	// maintenance it does not perform.
	Maintenance string `json:"maintenance,omitempty"`
}

// SyncReconcileState classifies what a single foreground reconcile did with a
// diverged local branch. [LAW:one-source-of-truth] One mapping from the engine's
// outcome to a label; the CLI renders this, it never re-derives it.
type SyncReconcileState string

const (
	// SyncReconcileNotDiverged: the branch is not diverged (resolved by a push
	// race, or it never diverged). Nothing to reconcile; the caller's other
	// freshness states own those paths.
	SyncReconcileNotDiverged SyncReconcileState = "not_diverged"
	// SyncReconcileLinearized: the field-aware engine resolved every field; the
	// merged result was replayed forward onto the remote head — the folded local
	// commits landing individually with their original messages and timestamps,
	// concluded by the reconcile's marker commit — leaving linear history with no
	// merge commit, so the next push fast-forwards.
	SyncReconcileLinearized SyncReconcileState = "linearized"
	// SyncReconcileProsePending: the engine settled every code-owned field, but at
	// least one free-text field diverged on both sides. Nothing is committed and
	// the local branch is left untouched (still diverged); the prose conflicts are
	// returned for the agent surface to merge. [LAW:no-silent-failure] a divergence
	// the engine cannot resolve alone is surfaced, never auto-committed by picking
	// a side.
	SyncReconcileProsePending SyncReconcileState = "prose_pending"
	// SyncReconcileIDCollision: at least one id names a DIFFERENT ticket on each
	// side — two disconnected stores each minted it for their own job (an id is
	// checked for uniqueness against the local store only, see issueid.Content,
	// and children filed before hash minting were numbered locally). Nothing is
	// committed and the local branch is left untouched, exactly as with held
	// prose, but this is not a divergence anyone can merge: there is no shared
	// intent behind the two rows, so combining their fields would invent a ticket
	// nobody wrote. Both rows are returned whole for the operator to read and
	// re-file. [LAW:no-silent-failure] two tickets never converge into one row
	// with the loser unmentioned.
	SyncReconcileIDCollision SyncReconcileState = "id_collision"
	// SyncReconcileUnrelated: the local branch and the remote-tracking ref share no
	// common ancestor — independently-created stores, or one that was re-inited — so
	// there is no base for a three-way merge. The reconcile DETECTS this before any
	// write and commits nothing: the three-way path assumes a base, and driving an
	// absent one into it fails obscurely (an empty/no-row merge-base, not a clear
	// diagnosis). The divergence is real but unmergeable by the base-assuming engine;
	// it is surfaced for the wholesale/union resolution (SyncResolveUnrelated), never
	// crashed through an empty merge-base. [LAW:no-silent-failure]
	SyncReconcileUnrelated SyncReconcileState = "unrelated_histories"
	// SyncReconcileTookLocal: the operator resolved an unrelated-history divergence by
	// taking the LOCAL side wholesale. The local backlog was replayed forward onto the
	// remote head — its commits landing individually with their original messages and
	// timestamps, concluded by the take's marker commit whose diff is the discard —
	// so it is now a fast-forwardable descendant the next push converges the remote
	// onto; the remote-only issues were discarded by design. Only SyncResolveUnrelated
	// produces this — the autonomous reconcile never picks a side.
	// [LAW:no-silent-failure] a data-dropping resolution is only ever a deliberate
	// choice, never the automatic path.
	SyncReconcileTookLocal SyncReconcileState = "took_local"
	// SyncReconcileTookRemote: the operator resolved an unrelated-history divergence by
	// taking the REMOTE side wholesale. The local branch was reset to the remote head,
	// so local content now equals the remote and sync is clean; the local-only issues
	// were discarded by design. Only SyncResolveUnrelated produces this.
	SyncReconcileTookRemote SyncReconcileState = "took_remote"
	// SyncReconcileCombined: the operator resolved an unrelated-history divergence by
	// COMBINING both sides — the union of every issue, with ids present on both field-merged
	// against an empty base (the two-way degrade of the three-way engine). The unioned
	// backlog was replayed forward onto the remote head — the folded local commits landing
	// individually with their original messages and timestamps, concluded by the combine's
	// marker commit — so local is now a fast-forwardable descendant the next push converges
	// the remote onto; NO side's unique issues were dropped. Only the combine resolution
	// produces this, and only when every
	// prose field settled — an on-both prose divergence lands SyncReconcileProsePending
	// instead, exactly as the shared-history three-way does. [LAW:no-silent-failure] the
	// union never silently drops an issue; a shared-id prose conflict is held, never picked.
	SyncReconcileCombined SyncReconcileState = "combined"
)

// RowWrites counts the rows a replay removed, wrote in place, and added in
// one table.
type RowWrites struct {
	Removed, Changed, Added int
}

// Plus is the two counts summed.
func (n RowWrites) Plus(m RowWrites) RowWrites {
	return RowWrites{Removed: n.Removed + m.Removed, Changed: n.Changed + m.Changed, Added: n.Added + m.Added}
}

// SyncReconcileResult reports the reconcile outcome, the ahead/behind counts it
// was decided from, and the three commit anchors it merged. Pending is non-empty
// only for SyncReconcileProsePending.
type SyncReconcileResult struct {
	State      SyncReconcileState
	Ahead      int64
	Behind     int64
	LocalHead  string
	RemoteHead string
	BaseCommit string
	// RemoteOperability is what this binary may do with the remote head,
	// read when the plan was captured, in every state: a not-diverged answer
	// carries it as a replay does.
	RemoteOperability HeadOperability
	// Pending carries the free-text fields that diverged on both sides, with
	// base/ours/theirs, so the agent surface can merge intent instead of picking a
	// side. Empty unless State is SyncReconcileProsePending.
	Pending []merge.ProsePending
	// Collisions carries the ids that name a different ticket on each side, both
	// rows whole, so the surface can show the operator the two pieces of work that
	// collided rather than a count. Empty unless State is
	// SyncReconcileIDCollision.
	Collisions []merge.Collision
	// Unrelated carries the both-sides issue-id partition (purged, only-local,
	// only-remote, on-both) so the operator can see what each side holds before
	// choosing a wholesale/union resolution, and what the chosen one dropped.
	// Non-nil for SyncReconcileUnrelated and for the outcomes of resolving one —
	// took_remote, took_local, combined; there is no base to diff against, so it
	// is read directly off the LocalHead/RemoteHead anchors.
	Unrelated *UnrelatedInventory
	// Replayed counts the folded side's commits that landed individually — with
	// their original message, timestamp, and author — ahead of the settling marker
	// commit. Zero for every non-mutating outcome, and for a fold whose every
	// per-commit projection was already contained in the spine (only the marker
	// landed). It is read back off the spine after the replay, so it reports what
	// actually landed, not what was attempted. [FRAMING:representation]
	Replayed int
	// ReplayedRows counts, by table, the rows the replay's landings removed,
	// wrote in place and added, every table of every landing included, zero
	// where it touched none: what the replay did to the remote head's rows.
	// Nil for an outcome that replayed nothing.
	ReplayedRows map[string]RowWrites
	// Carried counts, by store-wide collection name, the local records a
	// take-remote carried onto the remote head. A count above zero means local
	// is ahead of the remote by the commit that carries them, and the next push
	// delivers them; nil for every other outcome.
	Carried map[string]int
	// Landing names what the settled backlog had to change on the way in: each
	// ticket it held outside an epic and the epic it now lives in (a purge on one
	// side can drop the epic a ticket on the other side was just filed under),
	// and each ticket that shared its rank key and the key it holds now (two
	// sides that each ranked a different pair can merge two rows onto one key).
	// Empty when the backlog kept both rules, and for every non-mutating outcome.
	Landing
	// WriterRecord is what the marker commit did with this checkout's writer
	// record entry: the head it settled on is this checkout's to push. Not
	// reached for every non-mutating outcome.
	WriterRecord WriterRecordOutcome
	// ProseRecorded counts the change rows the agent's merged text added to
	// history on a resolved finalize: one per resolved field whose merged text
	// differs from the provisional value the replay carried. Zero for every
	// outcome the agent's text took no part in.
	ProseRecorded int
}

// UnrelatedInventory partitions issue ids across the two sides of an
// unrelated-history divergence: ids a purge record on either side names, which
// every resolution drops, and of the rest, ids only the local head carries, ids
// only the remote head carries, and ids both carry. The four slices are sorted and
// mutually disjoint by construction — every id present on either side lands in
// exactly one — so the partition is total and a consumer renders or resolves it
// without re-deriving membership. [LAW:types-are-the-program] the type
// is the "what each side holds" answer; the take-one/union resolutions later in the
// epic read the same partition rather than re-querying both heads.
type UnrelatedInventory struct {
	OnlyLocal  []model.ID `json:"only_local,omitempty"`
	OnlyRemote []model.ID `json:"only_remote,omitempty"`
	OnBoth     []model.ID `json:"on_both,omitempty"`
	Purged     []model.ID `json:"purged,omitempty"`
}

// UnrelatedResolution is the whole-store choice that settles an unrelated-history
// divergence: take the local backlog wholesale, or take the remote backlog
// wholesale. It is the field-level resolve concept (internal/merge, twoTier's Tier-2
// pick between two sides that both moved) lifted from field scope to the whole store:
// with no merge-base every issue is "changed on both sides from empty", so the only
// resolution is which side to take entire. Combining the two is not a side, and
// is its own verb (Reconciler.SyncReconcileCombine).
// [LAW:types-are-the-program] the value carries the whole decision; there is no
// legal take with no side.
type UnrelatedResolution string

const (
	// TakeLocal keeps the local backlog and discards the remote-only issues; the
	// remote-tracking side converges to local on the next push.
	TakeLocal UnrelatedResolution = "local"
	// TakeRemote keeps the remote backlog and discards the local-only issues; local
	// content becomes equal to the remote head.
	TakeRemote UnrelatedResolution = "remote"
)

// Valid reports whether r is a resolution an engine can apply. It is the door
// guard every Reconciler runs before touching the store, so an unknown side is
// rejected loudly rather than silently no-op'd at the dispatch.
// [LAW:no-silent-failure]
//
// It lives on the type rather than inside one engine because which values are
// legal is a fact about this contract vocabulary, not about how Dolt happens to
// apply it — a second engine offering Reconciler must reject exactly the same
// set, and a re-derived copy is a copy that can drift. [LAW:single-enforcer]
func (r UnrelatedResolution) Valid() bool {
	return r == TakeLocal || r == TakeRemote
}
