package storage

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/merge"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// Capabilities are what an engine may offer beyond [Store], and the line
// between the two is the whole point of this file.
//
// [Store] is what lit needs from storage; everything here is machinery one
// particular engine happens to have. The Dolt store offers all seven because
// Dolt is a versioned SQL database with remotes, branches, a schema, and a raw
// query surface. The event store planned in design-docs/event-store/ offers
// sync and not reconcile: its arrival "needs no merge — new events simply
// exist locally" (design.md §sync), so it has no diverged state, no base to
// merge through, and no side to take. An engine cannot honestly implement what
// it has no meaning for, which is why the split runs where it does.
//
// The granularity rule, applied to every family below: two operations share a
// capability only when no engine could plausibly offer one without the other.
// That is why reconcile is not folded into sync, and why checkpoints, repair,
// and schema migration are three answers rather than one "maintenance" answer
// an engine would have to give as a whole or not at all. [LAW:decomposition]
//
// Absence is answered, never guessed and never faked. A caller asks with
// [capability.Of], which hands back the interface or an [UnsupportedError]
// naming what was missing — so "this engine does not do that" is a value that
// flows, rather than a panic, a nil check, or a stub that lies about having
// done the work. [LAW:no-silent-failure]

// Syncer exchanges the store's contents with peers, and reclaims what those
// exchanges leave behind.
//
// Transport and observation are most of it: configure remotes, send, receive,
// and report where local stands. Compaction sits here rather than in a
// capability of its own because SyncCompactAndPush compacts and pushes under a
// single commit-lock acquisition — one atomic operation, so the push reflects
// exactly the compacted state, and not something a caller could assemble from
// SyncCompact plus a push. Any engine offering this interface therefore
// already owes compaction, so splitting the two explicit compaction methods out
// would not let an engine decline one and keep the other; it would only move
// them. Nor could SyncCompactAndPush follow them out, since it pushes and would
// then owe both capabilities — that it fits on neither side of such a line is
// what says the two concerns are genuinely joined here, at the store's write
// path and its commit lock. [LAW:decomposition]
//
// Nothing here resolves a divergence — that is [Reconciler], and keeping the
// two apart is what lets an engine whose arrivals cannot conflict offer this
// and stop.
type Syncer interface {
	SyncAddRemote(ctx context.Context, name RemoteName, url string) error
	// SyncRemoveRemote takes any name the engine holds, as SyncListRemotes
	// lists it, not only a RemoteName: an older lit wrote names a RemoteName
	// refuses, and removing them is how the reconcile clears them. A name the
	// engine no longer holds is already removed.
	SyncRemoveRemote(ctx context.Context, name string) error
	// SyncSetRemoteURL points the remote name at url. The remote stays the
	// same remote: unlike a removal, it keeps its fork points.
	SyncSetRemoteURL(ctx context.Context, name RemoteName, url string) error
	SyncListRemotes(ctx context.Context) ([]SyncRemote, error)

	// SyncStatus reports the local side only — build, position, pending
	// changes, peers — and contacts no network.
	SyncStatus(ctx context.Context) (SyncStatusReport, error)

	// SyncFreshness reports the local branch's position against a peer as of
	// the last fetch or push. It reads local refs; it never contacts the
	// network, which is what lets a read-only command call it.
	SyncFreshness(ctx context.Context, remote RemoteName, branch string) (SyncFreshness, error)

	// SyncFetch fetches remote and prunes: every tracking ref of a branch the
	// remote no longer has goes, with its fork point, so nothing keeps a
	// deleted branch's history reachable. PrunedRefs says what went.
	SyncFetch(ctx context.Context, remote RemoteName) error

	// PrunedRefs is every branch a fetch since the engine opened found gone
	// from its remote, oldest first.
	PrunedRefs() []PrunedRef

	// SyncPushFromClone is the push of a store that is a frozen clone of a
	// live one — the on-change mirror's push. Nothing serializes it against
	// the live store's own network traffic, so a push the remote rejects is
	// re-checked before it is reported: when the remote already carries this
	// store's HEAD (a concurrent push from the live store landed a descendant
	// of it), the result is Superseded rather than an error, because the goal
	// state holds. A rejection the re-check does not explain is the error.
	// A push that lands keeps the history bound, as SyncCompactAndPush's does.
	SyncPushFromClone(ctx, boundLifetime context.Context, remote RemoteName, branch string, window BoundWindow, setUpstream bool, force bool) (SyncPushResult, error)

	// SyncRemoteMirrorHolds reports whether this store's local mirror of the
	// remote's data holds every one of commits — git commit ids as the remote
	// advertises them. It contacts no network. After a push this store made
	// that landed without being superseded, the mirror holds exactly what this
	// store wrote or had already read, so an advertised commit the mirror holds
	// is this store's own push and not a peer's later one: that is what lets
	// the push record what it left the remote advertising without a fetch.
	SyncRemoteMirrorHolds(ctx context.Context, remote RemoteName, commits []string) (bool, error)
	SyncPull(ctx context.Context, remote RemoteName, branch string) (SyncPullResult, error)

	// SyncReceive fetches and fast-forwards when — and only when — local is
	// strictly behind. It never merges: a divergence it meets is reported for
	// the foreground reconcile, never healed here. [LAW:no-silent-failure]
	SyncReceive(ctx context.Context, remote RemoteName, branch string) (SyncReceiveResult, error)

	// SyncSettleReceived is SyncReceive's second half alone: it reads the
	// tracking ref as it stands — a fetch that ran on a clone and was landed
	// here — and fast-forwards on the same terms. It contacts no network.
	// A nonempty landedHead must still be tracked when settling.
	SyncSettleReceived(ctx context.Context, remote RemoteName, branch, landedHead string) (SyncReceiveResult, error)

	// SyncCompact reclaims local storage at the requested depth, with no
	// remote involved — the entrypoint a workspace that never pushes needs.
	SyncCompact(ctx context.Context, mode GCMode) (CompactionOutcome, error)

	// MaintainIfDue does what the engine's own accounting says is owed:
	// it compacts when a pass is due, and it holds the store under its size
	// ceiling by retiring what the engine may reclaim. It reports both, and
	// the footprint it left. The engine owns these judgments because what
	// makes a pass due and what a store may shed are facts about how it
	// stores data — a caller that re-derived them would have to know the
	// engine's on-disk shape, which is exactly what this contract exists to
	// keep it from needing. [LAW:decomposition]
	MaintainIfDue(ctx context.Context) (MaintenanceOutcome, error)

	// SyncCompactAndPush compacts and pushes under one commit-lock
	// acquisition. Like SyncPushFromClone, a push that lands keeps the sync
	// branch's history inside window before it returns, whichever of the two
	// landed it, so no push leaves the remote past the bound with nobody
	// asked to keep it. [LAW:no-ambient-temporal-coupling] The push runs on
	// ctx; the bound runs on a deadline of its own, the history bound of the
	// deadlines the store's environment carries, taken from boundLifetime, so
	// a push deadline the push nearly spent never cuts the bound, and a caller
	// with one lifetime passes it twice. Result.Bound is the bound
	// kept and its account joins Result.Maintenance. Below the bound it
	// reads the remote head's height and nothing else; once the height
	// reaches it, it publishes a re-root of that head, runs the remote's GC,
	// and follows the re-root. The push landed whatever the bound did, so the
	// bound fails nothing: where it stopped is on its record (HistoryBounds)
	// and in the account, and a window config left unread is in the account.
	// Once the push and the bound have followed whatever they followed, it
	// collects below the cut once, on ctx (Collections), and that account
	// joins Result.Maintenance too.
	SyncCompactAndPush(ctx, boundLifetime context.Context, remote RemoteName, branch string, window BoundWindow, setUpstream bool, force bool) (SyncPushResult, error)
	// SyncForgetWriter drops writer, a checkout that is gone, from the writer
	// record of remote/branch: the delete lands on the remote's head through
	// a leased push, since a reconcile replays backlog content only and would
	// drop a delete made here. This store must hold the remote's head. A lost
	// lease is an error; the command runs again on a fresh fetch.
	SyncForgetWriter(ctx context.Context, remote RemoteName, branch string, writer string) (SyncPushResult, error)

	// SyncFollowReRoot brings the local branch into the remote's history when
	// another checkout re-rooted it, reading the tracking ref as the last fetch
	// left it; it contacts no network. Every sync verb that settles or pushes
	// follows on its own; this is for a caller that fetched and settles
	// nothing, so the freshness a later read reports never shows a re-root it
	// could follow as a divergence. entry names that caller.
	SyncFollowReRoot(ctx context.Context, remote RemoteName, branch string, entry SyncEntry) error

	// FollowedReRoots is every re-root the engine applied to its own branch,
	// since it opened, to follow a remote another checkout re-rooted: the sync
	// verbs follow before they settle, so none of them meets such a remote as
	// unrelated histories. An engine whose history is never re-rooted follows
	// nothing and returns none.
	FollowedReRoots() []FollowedReRoot

	// Collections is every collection below a re-root's cut the engine ran
	// since it opened, oldest first. A follow leaves the store across the
	// cut, and only a verb on a store that outlives the sync collects what
	// is below it; the mirror's clone, deleted when its cycle ends, never
	// does.
	Collections() []Collection

	// CompactionPasses is every compaction the engine attempted since it
	// opened, oldest first, and whether anything looked to see if one was owed:
	// a look that owed nothing returns none and true.
	CompactionPasses() ([]CompactionPass, bool)

	// DeclinedReRoots is every re-root of the remote the engine recognized
	// since it opened and did not follow, oldest first, with the cut and why
	// no re-root at it reproduces the remote's history.
	DeclinedReRoots() []DeclinedReRoot

	// CutsNotFound is every follow since the engine opened whose probe read
	// the remote as unrelated and whose hold found no cut, oldest first, with
	// what the hold read instead.
	CutsNotFound() []CutNotFound

	// HistoryBounds is what every push's history bound since the engine
	// opened did, oldest first: the remote head's height every time, and the
	// re-root it published once that height reached the bound. An engine
	// whose history has no bound to keep returns none.
	HistoryBounds() []HistoryBound

	// ForkPointRecords is what the engine did to each fork point since it
	// opened, oldest first: every fetch before it moved the tracking ref,
	// every follow of a re-root, and every removal of a remote. A
	// fork point is the remote head this checkout last knew while the two
	// still shared history: the base a reconcile merges against once the
	// remote re-roots above every commit this checkout holds.
	ForkPointRecords() []ForkPointRecord

	// RemoteRemovals is every SyncRemoveRemote attempt since the engine
	// opened, oldest first.
	RemoteRemovals() []RemoteRemovalRecord

	// ReconcileBases is the base every reconcile since the engine opened
	// decided on, and where it came from, oldest first.
	ReconcileBases() []ReconcileBase

	// SnapshotPrunes is every prune of older recovery snapshots a reconcile
	// ran after its outcome landed since the engine opened, oldest first.
	SnapshotPrunes() []SnapshotPrune

	// SettledLastWrites is every settle's write of its settled.last record
	// since the engine opened, oldest first.
	SettledLastWrites() []SettledLastWrite
}

// Reconciler settles a divergence — the state in which local and remote have
// both moved and neither contains the other.
//
// A divergence is not a fact about storage; it is a fact about how an engine
// records history. An engine whose events are independently valid wherever
// they arrive never reaches this state, and offering these verbs would mean
// either panicking or reporting a reconciliation it did not perform. Absence
// here is the honest answer, and [Reconcile] is how a caller gets it.
type Reconciler interface {
	// SyncReconcile merges a divergence field-aware and replays it into linear
	// history, or — when a free-text field moved on both sides — holds the
	// conflict and commits nothing.
	SyncReconcile(ctx context.Context, remote RemoteName, branch string) (SyncReconcileResult, error)

	// SyncReconcileCombine settles an unrelated-history divergence by union,
	// keeping every issue from both sides.
	SyncReconcileCombine(ctx context.Context, remote RemoteName, branch string) (SyncReconcileResult, error)

	// SyncReconcileResolved finishes a reconcile that was held for prose,
	// landing the text a judge merged as actor's edit, recorded in history.
	SyncReconcileResolved(ctx context.Context, remote RemoteName, branch string, resolutions []merge.ProseResolution, actor string) (SyncReconcileResult, error)

	// SyncResolveUnrelated settles an unrelated-history divergence by taking
	// one side wholesale. It destroys the other side's unique issues, which is
	// why it takes an owner approval bound to this exact fork rather than a
	// bare confirmation flag.
	SyncResolveUnrelated(ctx context.Context, remote RemoteName, branch string, choice UnrelatedResolution, ownerApproval string) (SyncReconcileResult, error)

	// SyncResetToRemoteHead abandons local history for the peer's.
	SyncResetToRemoteHead(ctx context.Context, remote RemoteName, branch string) error
}

// Checkpointer names revert points and returns the store to them.
//
// It is separable from repair because a snapshot is a property of how an
// engine stores history, while repair is a property of what its data can get
// wrong: an append-only log can rewind to any position without owning a single
// consistency check, and a store with no history at all can still check itself.
type Checkpointer interface {
	CreateCheckpoint(ctx context.Context, prefix string) (Checkpoint, error)
	ListCheckpoints(ctx context.Context, prefix string) ([]Checkpoint, error)

	// PruneCheckpoints keeps the newest retain checkpoints under prefix and
	// drops the rest.
	PruneCheckpoints(ctx context.Context, prefix string, retain int) error
	ResetToCheckpoint(ctx context.Context, name string) error
}

// Repairer examines the store for faults of its own making and, where it can,
// fixes them.
//
// What counts as a fault is engine-specific — dangling references, orphaned
// history rows, and inverted rank positions are things a mutable relational
// store can be wrong about, and an engine that derives its state by folding an
// immutable log cannot be wrong about them in the same way. That is why this is
// a capability and not a duty every engine owes.
type Repairer interface {
	// Doctor examines and reports; it changes nothing.
	Doctor(ctx context.Context) (HealthReport, error)

	// FixIntegrity repairs the structural faults Doctor can name — dangling
	// rows, self-referential edges, edges stored in the wrong order — and
	// reports the state it left behind.
	//
	// [LAW:no-mode-explosion] It takes no "actually repair" flag. The
	// examine-only arm of such a flag is Doctor, so a bool here would be a
	// second spelling of a method that already exists, and the two would be
	// free to drift.
	FixIntegrity(ctx context.Context) (HealthReport, error)

	// FixRankInversions repairs orderings that contradict themselves and
	// reports how many issues it moved. It exists only because rank is stored
	// as a fractional position that concurrent writers can invert; an engine
	// that derives order from rank intents has nothing to fix.
	//
	// The repair keeps the existing order wherever the edges allow: an issue
	// falls behind one that stood after it only while it waits on a
	// dependency, and a second run over a repaired store writes nothing.
	FixRankInversions(ctx context.Context) (int, error)
}

// SchemaMigrator reports and moves the engine's stored shape.
//
// An engine offers this when its data has a shape that is versioned apart from
// the data itself. That is not universal: an engine that stores events as
// self-describing values has nothing to migrate and nothing to downgrade, and
// answering AppliedSchemaVersion with 0 would be a number pretending to be an
// answer.
type SchemaMigrator interface {
	// AppliedSchemaVersion reports the shape version the store is currently at.
	AppliedSchemaVersion(ctx context.Context) (int64, error)

	// Downgrade moves the store back to an older shape, so a binary that
	// predates the current one can open it. It reports what it did on every
	// return once it has read the applied version — a success, a refusal, and
	// a failure part-way alike — and nil only when it failed before that read.
	Downgrade(ctx context.Context, targetSchemaVersion int64) (*Downgraded, error)

	// DowngradeAndHold is Downgrade with the store then held at the target:
	// its schema hold is set in the same commit as the last reversed
	// migration, so no binary that reads the hold raises the store, or a
	// remote it is pushed to, past the target again until LiftSchemaHold.
	// While remote/branch's fetched head, or the store, holds contracts above
	// the target, it steps back only those and holds them off instead.
	DowngradeAndHold(ctx context.Context, remote RemoteName, branch string, targetSchemaVersion int64) (*Downgraded, error)

	// LiftSchemaHold removes the store's schema hold in one commit and reports
	// the hold it lifted; a store with no hold lifts nothing and commits
	// nothing.
	LiftSchemaHold(ctx context.Context) (SchemaHoldLifted, error)

	// Migrated reports what opening this handle did to the store on disk.
	Migrated() Migrated
}

// SchemaHoldLifted is what a LiftSchemaHold did: the hold it removed, or 0
// when the store carried none and nothing was committed.
type SchemaHoldLifted struct {
	Lifted int64
	// ContractHoldLifted is the contract hold the lift removed, 0 for none.
	ContractHoldLifted int64
	// Malformed is why each hold row the lift removed was no schema version,
	// for a row no push could read.
	Malformed []string
	// WriterRecord is what the lift's commit did with this checkout's writer
	// record entry; not reached when it lifted nothing.
	WriterRecord WriterRecordOutcome
}

// EventRecord is the lift as event facts: the hold lifted, 0 for none, and
// what its commit did with the writer record.
func (l SchemaHoldLifted) EventRecord() (map[string]any, map[string]int) {
	return map[string]any{"schema_hold.lifted": l.Lifted, "contract_hold.lifted": l.ContractHoldLifted, "writer_record": l.WriterRecord.String()}, map[string]int{"hold.malformed_lifted": len(l.Malformed)}
}

// WriterRecordOutcome is what a commit that carries this checkout's writer
// record entry did with it. The zero value is that nothing which records ran,
// so an outcome nobody set reads as not reached, never as current.
// [LAW:nothing-unseen] not reached, current and written are three facts.
type WriterRecordOutcome int

const (
	// WriterRecordNotReached: nothing that records ran (a read or sync open,
	// a pull that fast-forwarded, a lift that lifted nothing).
	WriterRecordNotReached WriterRecordOutcome = iota
	// WriterRecordCurrent: the entry held already said this run's lit and
	// schema, dated within the week, so nothing was set.
	WriterRecordCurrent
	// WriterRecordWritten: the entry was set over no row or over an entry
	// that was not current.
	WriterRecordWritten
	// WriterRecordReplaced: the entry was set over a row that was not an
	// entry; the row it replaced stays in the history before the commit.
	WriterRecordReplaced
)

// String is the outcome as events and traces spell it.
func (o WriterRecordOutcome) String() string {
	switch o {
	case WriterRecordCurrent:
		return "current"
	case WriterRecordWritten:
		return "written"
	case WriterRecordReplaced:
		return "replaced_malformed"
	default:
		return "not_reached"
	}
}

// MarshalText is the outcome as JSON spells it: its String.
func (o WriterRecordOutcome) MarshalText() ([]byte, error) { return []byte(o.String()), nil }

// Migrated is what an open did to the store on disk: whether it had to build
// the database first; the recovery snapshot it took before migrating, nil
// when it found nothing to migrate; why rolling older migration snapshots or
// checkpoints off after its work committed failed, if it did; the newer
// schema it served, if it did; and the temp table files it collected, nil
// when the open did not look.
// [LAW:types-are-the-program] PruneErr is a field, not the open's error: each
// prune runs after the work it trails has committed, so its failure leaves the
// store at the shape this binary reads. An open that failed on it would stop
// the command over a leftover snapshot or checkpoint, and the next open,
// finding nothing to migrate, would succeed without retrying the prune. The
// collection's error is a field for the same reason.
type Migrated struct {
	Bootstrap Bootstrap
	Snapshot  *RecoverySnapshot
	PruneErr  error
	// Operability is what this lit may do with the workspace the open served.
	Operability Operability
	// SchemaHold is the schema version the store's hold keeps it at, as the
	// open read it, or 0 when the store holds none: a schema version starts
	// at the baseline, so 0 is not a hold.
	SchemaHold     int64
	TempTableFiles *TempTableFilesCollection
	// Probed is what the migrations the open committed read before they ran,
	// as event facts under their own keys; empty when none had a probe.
	Probed map[string]any
	// WriterRecord is what the open did with this checkout's writer record
	// entry; a read or sync open does not reach it.
	WriterRecord WriterRecordOutcome
}

// Failures is every failure the open survived, each saying what the open
// could not do: the prune's and the collection's. It is the one list of them;
// every reader that carries or prints an open's failures ranges over it, so
// none can carry one and drop the other. [LAW:one-source-of-truth]
func (m Migrated) Failures() []error {
	var failures []error
	if m.PruneErr != nil {
		failures = append(failures, fmt.Errorf("old migration snapshots or checkpoints were not removed: %w", m.PruneErr))
	}
	if m.TempTableFiles != nil && m.TempTableFiles.Err != nil {
		failures = append(failures, fmt.Errorf("temp table files a dead writer left were not all removed: %w", m.TempTableFiles.Err))
	}
	return failures
}

// TempTableFilesCollection is what an open's collection of temp table files a
// dead writer left behind removed: how many, how many bytes, and why it could
// not remove the rest, if it could not. An engine that stages no such files
// leaves Migrated.TempTableFiles nil, as does an open that did not look, so
// "never looked" is never read as "found none". [LAW:types-are-the-program]
type TempTableFilesCollection struct {
	Files int
	Bytes int64
	Err   error
}

// EventRecord is the collection as event facts, all null when the open did
// not look.
func (c *TempTableFilesCollection) EventRecord() map[string]any {
	if c == nil {
		return map[string]any{"temp_table_files.files": nil, "temp_table_files.bytes": nil, "temp_table_files.error": nil}
	}
	return map[string]any{
		"temp_table_files.files": c.Files,
		"temp_table_files.bytes": c.Bytes,
		"temp_table_files.error": telemetry.ErrorText(c.Err),
	}
}

// RecoverySnapshot is a recovery snapshot an operation took before changing
// the store: its name, and what its copy left out, as paths relative to the
// store's Dolt directory ([] when it left out nothing). An operation that took
// none holds a nil *RecoverySnapshot, so a name without what its copy left
// out cannot be stated. [LAW:types-are-the-program]
type RecoverySnapshot struct {
	Name    string
	LeftOut []string
}

// recoveryFacts is snapshot as the event facts <prefix>.snapshot (its name,
// "" when none was taken) and <prefix>.snapshot_left_out (what its copy left
// out, null when none was taken). Every operation that takes a recovery
// snapshot records it through this one encoding. [LAW:one-source-of-truth]
func recoveryFacts(prefix string, snapshot *RecoverySnapshot) map[string]any {
	name, leftOut := "", []string(nil)
	if snapshot != nil {
		name, leftOut = snapshot.Name, snapshot.LeftOut
	}
	return map[string]any{
		prefix + ".snapshot":          name,
		prefix + ".snapshot_left_out": leftOut,
	}
}

// Operability is what a lit whose registry tops out at MaxSupported may do with
// a store at Schema: a workspace an open served, or a remote head a settle
// read AS OF its commit. A schema at or below MaxSupported is one the lit's
// own registry produced, so nothing restricts it. One ahead of it is readable
// while it still holds every table and column the lit reads, and writable
// while the lit also supports the store's minimum writer schema: the
// read-only compatible feature of ext4, where a kernel that lacks the feature
// may mount the filesystem read-only. The zero value is a store this lit
// never read, which is not ahead.
//
// [LAW:one-source-of-truth] the open's report, the settle's, and both
// refusals (a workspace this lit may not use, a remote head it may not write)
// carry this one value, so the verdict, its reasons and its event facts
// cannot disagree between them.
type Operability struct {
	Schema, MaxSupported int64
	// MissingShape names the tables and columns the lit reads that the
	// store's schema lacks: a newer migration renamed or dropped them.
	MissingShape []string
	// MinWriterSchema is the store's meta.min_writer_schema, 0 when no
	// migration set it. It is read only from a schema ahead of the lit that
	// it can read: below that, no migration the lit lacks could have set it.
	MinWriterSchema int64
	// MinWriterSchemaErr is why the row is not a schema version. The minimum
	// is then unknown, so the lit may not write. Reading obeys no write rule,
	// so it may still read, and `lit upgrade` can still read the store's
	// schema version to fetch a lit that writes it.
	MinWriterSchemaErr error
	// LockingContract is the lowest contract the store holds above
	// MaxSupported, 0 for none: the contract a refused writer's remote owner
	// steps back below. A contract at or below MaxSupported declares an
	// expand below it, which this lit carries, so stepping back below
	// LockingContract clears every contract that can lock this lit out. Read
	// beside MinWriterSchema, on the same terms.
	LockingContract int64
}

// Ahead reports whether the store's schema is above the lit's support.
func (o Operability) Ahead() bool { return o.Schema > o.MaxSupported }

// Readable reports whether the lit may read the store.
func (o Operability) Readable() bool { return len(o.MissingShape) == 0 }

// writeRulesAhead reports whether a migration the lit lacks changed a write
// rule: the store's minimum writer schema is above the lit's support.
func (o Operability) writeRulesAhead() bool { return o.MinWriterSchema > o.MaxSupported }

// Writable reports whether the lit may write the store: no reason forbids it.
// [LAW:one-source-of-truth] each write rule is stated once, in Reasons.
func (o Operability) Writable() bool { return len(o.Reasons()) == 0 }

// SchemaAhead is the store's schema when it is above the lit's support, and 0
// when it is not.
func (o Operability) SchemaAhead() int64 {
	if !o.Ahead() {
		return 0
	}
	return o.Schema
}

// Reasons are every reason the lit may not write the store, none for a store
// it may write. Both refusals render their reasons through them.
// [LAW:one-source-of-truth] one wording for one fact.
func (o Operability) Reasons() []string {
	var reasons []string
	if !o.Readable() {
		reasons = append(reasons, "its schema lacks tables or columns this binary reads: "+strings.Join(o.MissingShape, ", "))
	}
	if o.writeRulesAhead() {
		reasons = append(reasons, fmt.Sprintf("its minimum writer schema is %d, a write rule this binary predates", o.MinWriterSchema))
	}
	if o.MinWriterSchemaErr != nil {
		reasons = append(reasons, fmt.Sprintf("its minimum writer schema cannot be read (%v)", o.MinWriterSchemaErr))
	}
	return reasons
}

// Why is the Reasons as one clause, joined by "; ".
func (o Operability) Why() string { return strings.Join(o.Reasons(), "; ") }

// StepBack is the contract whoever owns the shared remote steps it back
// below, with `lit downgrade --schema <contract-1>`, so the lit writes to it
// again: ok only when a contract's minimum writer schema is what locks the lit
// out.
func (o Operability) StepBack() (contract int64, ok bool) {
	return o.LockingContract, o.writeRulesAhead() && o.LockingContract > 0
}

// EventRecord is why the lit may or may not write the store, as event facts
// under prefix: its minimum writer schema, why that could not be read, the
// shape it lacks, and whether the lit may not write it. Each surface names the
// store's schema under a key of its own.
func (o Operability) EventRecord(prefix string) map[string]any {
	return map[string]any{
		prefix + "min_writer_schema":       o.MinWriterSchema,
		prefix + "min_writer_schema_error": telemetry.ErrorText(o.MinWriterSchemaErr),
		prefix + "missing_shape":           append([]string{}, o.MissingShape...),
		prefix + "read_only":               !o.Writable(),
	}
}

// HeadOperability is what a settle learned this lit may do with the remote
// head it read: the head's Operability, judged as an open judges a
// workspace, or why that judgement could not be read (its shape, minimum
// writer or contract read failed). A head not judged is neither writable nor
// read-only: nothing is known of its write rules, and a reconcile onto it
// fails with the read's error, which a retry can clear, never with a refusal
// of its schema. A landing adopts the head either way, as it does at any
// schema. The zero value is a remote this store holds no head of, which is
// judged within support.
// [LAW:types-are-the-program] a failed read is a fact about the settle, not
// about the store, so it lives here and never in an Operability the open
// and both refusals share; and a head's verdict is reached only through
// Verdict, which answers with the read's error for a head not judged.
type HeadOperability struct {
	// verdict holds only Schema and MaxSupported when readErr is set.
	verdict Operability
	readErr error
}

// JudgedHead is a head whose verdict was read.
func JudgedHead(verdict Operability) HeadOperability { return HeadOperability{verdict: verdict} }

// UnjudgedHead is a head at schema, for a lit supporting up to
// maxSupported, whose verdict could not be read, for err.
func UnjudgedHead(schema, maxSupported int64, err error) HeadOperability {
	return HeadOperability{verdict: Operability{Schema: schema, MaxSupported: maxSupported}, readErr: err}
}

// Verdict is the head's verdict, or why it could not be judged.
func (h HeadOperability) Verdict() (Operability, error) {
	if h.readErr != nil {
		return Operability{}, h.readErr
	}
	return h.verdict, nil
}

// SchemaAhead is the head's schema when it is above the lit's support, and 0
// when it is not. The schema is read before the judgement, so it is known
// whether or not the head was judged.
func (h HeadOperability) SchemaAhead() int64 { return h.verdict.SchemaAhead() }

// Writable reports whether the head was judged and the lit may write it.
func (h HeadOperability) Writable() bool {
	verdict, err := h.Verdict()
	return err == nil && verdict.Writable()
}

// EventRecord is the head's schema when ahead, its verdict, and why it could
// not be judged, as event facts under prefix. Every verdict key of a head not
// judged is null: no verdict was read.
func (h HeadOperability) EventRecord(prefix string) map[string]any {
	facts := h.verdict.EventRecord(prefix)
	if h.readErr != nil {
		for key := range facts {
			facts[key] = nil
		}
	}
	facts[prefix+"schema_ahead"] = h.SchemaAhead()
	facts[prefix+"read_error"] = telemetry.ErrorText(h.readErr)
	return facts
}

// Bootstrap is what an open did to make its database exist. Its zero value
// is "none": the database was already there, or the open is one that never
// builds. Every other value is made by BuiltDatabase, so the facts about a
// build exist only on a build.
// [LAW:types-are-the-program] one value, not a built flag beside a discarded
// flag and a path: "discarded but built nothing" and "set aside but built
// nothing" have no value to be.
type Bootstrap struct {
	built                bool
	discardedDeadStaging bool
	setAside             string
}

// BuiltDatabase is a build: discardedDeadStaging when it first removed a staging
// root a builder that died mid-build left, and setAside the path it moved a
// database directory holding no .dolt to, "" when none stood there.
func BuiltDatabase(discardedDeadStaging bool, setAside string) Bootstrap {
	return Bootstrap{built: true, discardedDeadStaging: discardedDeadStaging, setAside: setAside}
}

// Built reports whether the open built the database.
func (b Bootstrap) Built() bool {
	return b.built
}

// SetAside is where the build moved a database directory that held no .dolt,
// or "" when it moved none.
func (b Bootstrap) SetAside() string {
	return b.setAside
}

// String is the bootstrap as its event fact value.
func (b Bootstrap) String() string {
	switch {
	case !b.built:
		return "none"
	case b.discardedDeadStaging:
		return "built_over_dead_build"
	default:
		return "built"
	}
}

// EventRecord is the bootstrap as event facts.
func (b Bootstrap) EventRecord() map[string]any {
	return map[string]any{"bootstrap": b.String(), "bootstrap.set_aside": b.setAside}
}

// OpenMigration is what opening st did to its stored shape. An engine whose
// data has no versioned shape has nothing to migrate, so it migrated nothing.
func OpenMigration(st Store) Migrated {
	migrator, err := SchemaMigration.Of(st)
	if err != nil {
		return Migrated{}
	}
	return migrator.Migrated()
}

// EventRecord is the open's migration as event facts.
func (m Migrated) EventRecord() map[string]any {
	facts := m.Bootstrap.EventRecord()
	maps.Copy(facts, MigrationRecoveryFacts(m.Snapshot, m.PruneErr))
	maps.Copy(facts, m.Operability.EventRecord("migration."))
	facts["migration.schema_ahead"] = m.Operability.SchemaAhead()
	facts["migration.schema_hold"] = m.SchemaHold
	facts["writer_record"] = m.WriterRecord.String()
	maps.Copy(facts, m.TempTableFiles.EventRecord())
	maps.Copy(facts, m.Probed)
	return facts
}

// MigrationRecoveryFacts is the recovery snapshot an open took, nil when
// none, and why its prunes failed, as event facts. A successful open and a
// failed one record them under these same keys. [LAW:one-source-of-truth]
func MigrationRecoveryFacts(snapshot *RecoverySnapshot, pruneErr error) map[string]any {
	facts := recoveryFacts("migration", snapshot)
	facts["migration.prune_error"] = telemetry.ErrorText(pruneErr)
	return facts
}

// Downgraded is what a Downgrade did: the shape version it read under the lock
// and decided from, how many down-migrations it applied, the recovery snapshot
// it took first, and why rolling older recovery snapshots off afterwards
// failed, if it did. A Downgrade that stops before a step leaves that step's
// field zero: a refusal or a target equal to the applied version reverses
// nothing and takes no snapshot.
// [LAW:one-source-of-truth] the read that made the decision is the one
// reported; a caller never reads the version again to describe it.
// [LAW:types-are-the-program] PruneErr is a field, not Downgrade's error: the
// prune runs after the reverse has committed, so its failure leaves the
// workspace at the target shape. Downgrade's error means the shape is not
// where the caller asked for it; a caller that stops on that error must not
// stop on a leftover snapshot.
type Downgraded struct {
	From     int64
	Reversed int
	Snapshot *RecoverySnapshot
	PruneErr error
	// Hold is the schema hold the downgrade leaves the store with: the target
	// under DowngradeAndHold; under Downgrade, the hold the store already
	// carried, now at the target, or 0 for none, as Migrated.SchemaHold reads
	// a store with none.
	Hold int64
	// ContractsReverted is how many contracts the downgrade stepped back.
	ContractsReverted int
	// ContractHold is the contract hold the downgrade left (no contract above
	// it lands until `lit upgrade --remote` lifts it), 0 for none: set when
	// the remote form stepped contracts back, which then lowered no forward
	// migration.
	ContractHold int64
}

// EventRecord is the downgrade as event facts and counts, so the success and
// every failure after the read name the same facts under the same keys.
func (d Downgraded) EventRecord() (map[string]any, map[string]int) {
	facts := recoveryFacts("downgrade", d.Snapshot)
	facts["downgrade.workspace_schema"] = d.From
	facts["downgrade.schema_hold"] = d.Hold
	facts["downgrade.snapshot_prune_error"] = telemetry.ErrorText(d.PruneErr)
	facts["downgrade.contract_hold"] = d.ContractHold
	return facts, map[string]int{"downgrade.reversed": d.Reversed, "downgrade.contracts_reverted": d.ContractsReverted}
}

// Importer replaces the store's entire contents with an export, and says what
// it removed and what it changed on the way in to land it under the store's
// rules (Replacement).
//
// Its counterpart, Export, is core rather than a capability: the campaign's
// differential oracle compares two engines through it, so every engine must
// serialize itself. Only the import half is optional — an engine may be
// readable-out without being replaceable-in.
// (design-docs/event-store/design.md §migration)
type Importer interface {
	ReplaceFromExport(ctx context.Context, export model.Export) (Replacement, error)
}

// RawExecutor runs an engine-native statement against the store.
//
// It exists so tests can plant states the contract cannot express — a
// corrupted row, a stale schema — and it is a capability rather than a
// contract method because the statement is written in the engine's own
// language. A test that needs it asks for it and skips when the engine does
// not offer it, which is the difference between a test that does not apply and
// a test that fails.
type RawExecutor interface {
	ExecRawForTest(ctx context.Context, query string, args ...any) error
}

// UnsupportedError is what an engine's silence about a capability sounds like.
//
// It is a typed value rather than a message so a caller can dispatch on it —
// skip a test, choose another path, render "not available on this engine" —
// without matching on text. [LAW:types-are-the-program]
type UnsupportedError struct {
	// Capability is the capability's name, as [Capability.Name] reports it.
	Capability string
	// Engine names the concrete engine that was asked, so a message says which
	// one came up short rather than blaming storage in the abstract.
	Engine string
}

func (e UnsupportedError) Error() string {
	return fmt.Sprintf("%s engine does not offer the %s capability", e.Engine, e.Capability)
}

// Capability is one optional engine capability, seen without its interface:
// enough to enumerate and render, not enough to call. Obtaining the interface
// itself needs the type, which is what the package-level capability values
// carry.
//
// The type is closed on purpose — only this package can mint one — so the set
// of things an engine may be asked for is fixed by the contract rather than
// grown by whoever is asking. [LAW:one-source-of-truth]
type Capability interface {
	// Name is the capability's stable identifier, used in messages and in
	// anything that renders which capabilities an engine has.
	Name() string

	// OfferedBy reports whether engine implements this capability. It answers
	// the enumeration question; a caller that intends to USE the capability
	// asks Of instead, and gets the interface with the answer.
	OfferedBy(engine Store) bool

	// unexported seals the interface to this package's implementation.
	unexported()
}

// capability binds a capability's name to the interface that defines it, so the
// name and the type it stands for cannot drift apart. [LAW:one-source-of-truth]
type capability[C any] struct{ name string }

func (c capability[C]) Name() string { return c.name }

func (c capability[C]) unexported() {}

// OfferedBy is derived from Of rather than repeating its type assertion, so
// the two can never disagree about what this engine offers.
// [LAW:single-enforcer]
func (c capability[C]) OfferedBy(engine Store) bool {
	_, err := c.Of(engine)
	return err == nil
}

// Of returns the engine's implementation of this capability, or an
// [UnsupportedError] naming both the capability and the engine that lacks it.
//
// This is the discovery mechanism, and it is a parser rather than a predicate:
// what comes back is a type that could not have existed before the check, so
// nothing downstream re-asks and nothing downstream can hold an unusable
// value. A bare "does it support sync" boolean would throw that proof away and
// leave every call site to assert the interface again and to invent its own
// wording for the absence. [LAW:parse-dont-validate] [LAW:single-enforcer]
func (c capability[C]) Of(engine Store) (C, error) {
	impl, ok := any(engine).(C)
	if !ok {
		var zero C
		return zero, UnsupportedError{Capability: c.name, Engine: fmt.Sprintf("%T", engine)}
	}
	return impl, nil
}

// The capabilities themselves. Each is the one place its name and its
// interface are tied together; ask for one with e.g.
//
//	syncer, err := storage.Sync.Of(engine)
var (
	Sync            = capability[Syncer]{name: "sync"}
	Reconcile       = capability[Reconciler]{name: "reconcile"}
	Checkpoints     = capability[Checkpointer]{name: "checkpoints"}
	Repair          = capability[Repairer]{name: "repair"}
	SchemaMigration = capability[SchemaMigrator]{name: "schema-migration"}
	Import          = capability[Importer]{name: "import"}
	Undo            = capability[Reverter]{name: "undo"}
	TestSupport     = capability[RawExecutor]{name: "test-support"}
)

// all is the enumeration every listing derives from. A capability declared
// above and missing here would be invisible to Capabilities and Offered, so
// TestEveryCapabilityIsEnumerated checks the two against each other.
var all = []Capability{
	Sync,
	Reconcile,
	Checkpoints,
	Repair,
	SchemaMigration,
	Import,
	Undo,
	TestSupport,
}

// Capabilities returns every capability the contract defines, in a stable
// order. The slice is the caller's own — the enumeration behind it is not
// reachable from outside this package. [LAW:no-shared-mutable-globals]
func Capabilities() []Capability { return slices.Clone(all) }

// Offered returns the capabilities engine implements, in Capabilities order.
// It is derived from that one enumeration rather than declared beside it, so
// an engine cannot be described as offering something no caller can ask for.
// [LAW:one-source-of-truth]
func Offered(engine Store) []Capability {
	offered := make([]Capability, 0, len(all))
	for _, c := range all {
		if c.OfferedBy(engine) {
			offered = append(offered, c)
		}
	}
	return offered
}
