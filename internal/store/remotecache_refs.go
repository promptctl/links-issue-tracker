package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/promptctl/links-issue-tracker/internal/environ"
)

// Dolt's git blobstore gives each instance it opens on a mirror two refs named
// with the instance's own UUID — a tracking ref under refs/dolt/remotes/ and a
// local ref under refs/dolt/blobstore/ (RemoteTrackingRef and OwnedLocalRef in
// Dolt's store/blobstore/git_refs.go) — and deletes both when the process's
// last hold on the mirror's store is released (Teardown), after recording the
// remote head its cache last took, fetched or pushed, in one shared anchor per
// remote ref: refs/dolt/remotes/<remote>/<ref>/last. Teardown moves the anchor
// only from the value it read at open, so a store whose anchor moved since
// keeps the newer one. So between operations a mirror holds exactly its
// anchors, and an instance ref on disk is one whose store was never torn down:
// left by a lit whose fetches never closed their blobstore, or by a process
// that died holding one. A mirror an older lit used also holds that lit's
// anchor for each remote ref, under refs/dolt/last-known/.
//
// Each such ref pins the remote snapshot it last saw, so git gc can never
// release it. The sweep below is what collects them.

const (
	// anchorLeaf ends the anchor a mirror keeps per remote ref between
	// operations, `<trackingRefNamespace><remote>/<ref>/last`: the name Dolt's
	// Teardown gives it (RemoteTrackingRef with "last" for the instance id).
	anchorLeaf = "last"
	// trackingRefNamespace holds each instance's view of the remote
	// (RemoteTrackingRef): a state the remote really held.
	trackingRefNamespace = "refs/dolt/remotes/"
	// localRefNamespace holds each instance's local working ref
	// (OwnedLocalRef), which can name a commit the remote never received — a
	// push the remote refused, or a writer that died before pushing.
	localRefNamespace = "refs/dolt/blobstore/"
	// legacyAnchorNamespace is where an older lit kept each remote ref's
	// anchor, followed by `<remote>/<ref>`. lit v0.29.0 and earlier write it
	// into the same mirror root, so it is read for as long as such a lit may
	// open one; after that it and refLegacyAnchor can go.
	legacyAnchorNamespace = "refs/dolt/last-known/"
)

// anchorRef is the anchor of remoteRef, a `<remote>/<ref>` name.
func anchorRef(remoteRef string) string {
	return trackingRefNamespace + remoteRef + "/" + anchorLeaf
}

// mirrorRefKind is what a ref under refs/dolt/ in a mirror is, read off its
// name.
type mirrorRefKind uint8

const (
	// refUnknown is a name none of the shapes below matches. It is not a ref
	// this code is unsure about; it is not one lit or the blobstore writes, so
	// nothing here copies or deletes it.
	refUnknown mirrorRefKind = iota
	// refAnchor is the one ref a mirror keeps per remote ref between
	// operations.
	refAnchor
	// refTrackingInstance is the view of the remote of an instance whose store
	// was never torn down.
	refTrackingInstance
	// refLocalInstance is the local working ref of such an instance, which can
	// name a commit the remote never received.
	refLocalInstance
	// refLegacyAnchor is the anchor an older lit kept per remote ref,
	// `<legacyAnchorNamespace><remote>/<ref>`, which the anchor replaced.
	refLegacyAnchor
)

// mirrorRefFacts are what the sweep and the landing do with a ref of one kind.
type mirrorRefFacts struct {
	// orphaned: the sweep deletes the ref once no blobstore is open on its
	// mirror.
	orphaned bool
	// heldByRemote: the ref names a state the remote really held, so it can
	// stand as its remote ref's anchor.
	heldByRemote bool
	// landed: a landing copies the ref from a receive clone's mirror into
	// the live one.
	landed bool
}

// facts are what every consumer of a mirror ref acts on, for kind k.
// [LAW:types-are-the-program] each kind states all of its facts in one place,
// and a kind added without a case fails the first classification that meets
// it rather than taking a default.
func (k mirrorRefKind) facts() mirrorRefFacts {
	switch k {
	case refUnknown:
		return mirrorRefFacts{}
	case refAnchor:
		return mirrorRefFacts{landed: true}
	case refTrackingInstance:
		return mirrorRefFacts{orphaned: true, heldByRemote: true}
	case refLocalInstance:
		return mirrorRefFacts{orphaned: true}
	case refLegacyAnchor:
		return mirrorRefFacts{orphaned: true, heldByRemote: true}
	}
	panic(fmt.Sprintf("mirror ref kind %d states no facts", k))
}

// classifiedRef is a mirror ref with what its name says it is.
type classifiedRef struct {
	mirrorRef
	kind mirrorRefKind
	// anchor is the anchor of the remote ref this ref is about: itself for an
	// anchor, and "" for refUnknown.
	anchor string
}

// instanceNamespaces are the two namespaces Dolt names per-instance refs in,
// each followed by `<remote>/<ref>/<uuid>`, with the kind each holds.
var instanceNamespaces = [...]struct {
	prefix string
	kind   mirrorRefKind
}{{trackingRefNamespace, refTrackingInstance}, {localRefNamespace, refLocalInstance}}

// classifyMirrorRef reads what a mirror ref is off its name.
// [LAW:one-source-of-truth] it is the one reading of the names in a mirror:
// the sweep and the landing both classify through it. [LAW:parse-dont-validate]
// An instance's UUID must be in exactly the canonical form uuid.NewString
// writes — uuid.Parse also accepts braced, URN and undashed spellings Dolt
// never produces — so the round trip is the test.
func classifyMirrorRef(ref mirrorRef) classifiedRef {
	if remoteRef, found := strings.CutPrefix(ref.name, legacyAnchorNamespace); found && remoteRef != "" {
		return classifiedRef{mirrorRef: ref, kind: refLegacyAnchor, anchor: anchorRef(remoteRef)}
	}
	for _, namespace := range instanceNamespaces {
		rest, found := strings.CutPrefix(ref.name, namespace.prefix)
		slash := strings.LastIndexByte(rest, '/')
		if !found || slash <= 0 {
			continue
		}
		remoteRef, leaf := rest[:slash], rest[slash+1:]
		if namespace.kind == refTrackingInstance && leaf == anchorLeaf {
			return classifiedRef{mirrorRef: ref, kind: refAnchor, anchor: ref.name}
		}
		if id, err := uuid.Parse(leaf); err == nil && id.String() == leaf {
			return classifiedRef{mirrorRef: ref, kind: namespace.kind, anchor: anchorRef(remoteRef)}
		}
	}
	return classifiedRef{mirrorRef: ref, kind: refUnknown}
}

// refSweepOutcome is what one sweep of orphaned refs has to say for itself.
type refSweepOutcome remoteCacheCollection

// Report renders the sweep's line; see remoteCacheCollection.report.
func (o refSweepOutcome) Report() string {
	return remoteCacheCollection(o).report("remote-cache ref sweep", "orphaned ref", "orphaned refs")
}

// plus is this outcome followed by a later run's. SyncCompactAndPush's body can
// run twice under the GC-contention retry, and the second sweep finds nothing
// the first did not already remove, so replacing one outcome with the next
// would erase the refs that were really removed. [LAW:no-silent-failure]
func (o refSweepOutcome) plus(next refSweepOutcome) refSweepOutcome {
	problems := slices.DeleteFunc([]string{o.Problem, next.Problem}, func(p string) bool { return p == "" })
	return refSweepOutcome{
		Removed:   o.Removed + next.Removed,
		Reclaimed: o.Reclaimed + next.Reclaimed,
		Problem:   strings.Join(problems, "; "),
	}
}

// sweepOrphanedRefs removes every orphaned ref (mirrorRefFacts.orphaned) from
// the mirrors of this store's configured remotes and collects what they alone
// kept alive.
//
// It is safe only where no git blobstore is open on those mirrors in any
// process, and it owns no lock that makes that true — its caller does. Two facts
// do: every blobstore on a mirror belongs to an engine on this store, and a
// write engine holds Dolt's LOCK, which no second write engine shares; and
// within this process no remote database is open, because the engine has either
// reached no remote or just been rotated (rotateAfterGC). So at the one call
// site, between compaction's rotation and the push, every instance ref on disk
// is an orphan, and so is every older lit's anchor. [LAW:no-ambient-temporal-coupling] the precondition is that call
// site's, and it is stated there too.
//
// A mirror of a remote that is no longer configured is left to the prune, which
// removes it whole after the push; collecting it first would repack a directory
// about to be deleted.
func (s *Store) sweepOrphanedRefs(ctx context.Context) refSweepOutcome {
	keys, err := s.remoteMirrorKeys(ctx)
	if err != nil {
		return refSweepOutcome{Problem: err.Error()}
	}
	base := s.remoteCacheBase()
	onDisk, err := listRemoteCacheKeys(base)
	if err != nil {
		return refSweepOutcome{Problem: err.Error()}
	}
	configured, _ := splitMirrors(keys, onDisk)

	var outcome refSweepOutcome
	var problems []string
	// Every mirror is attempted and a failure records itself, so one mirror
	// that cannot be swept does not keep the rest from being collected.
	// [LAW:dataflow-not-control-flow]
	for _, key := range configured {
		removed, reclaimed, err := sweepMirror(ctx, s.env, mirrorRepo(base, key))
		outcome.Removed += removed
		outcome.Reclaimed += reclaimed
		if err != nil {
			problems = append(problems, fmt.Sprintf("mirror %s: %v", key, err))
		}
	}
	outcome.Problem = strings.Join(problems, "; ")
	return outcome
}

// sweepMirror deletes every orphaned ref in one mirror and collects the
// objects only they reached, returning how many refs it removed and the bytes
// that freed.
//
// Before deleting, it makes sure the mirror keeps one ref per remote ref: one
// whose anchor is absent gets the newest of its orphans the remote held
// (mirrorRefFacts.heldByRemote) recorded there. That is the state of a mirror
// no store was ever torn down on — instance refs and nothing else — and of one
// an older lit left holding its own anchors. Deleting them all would leave it
// negotiating its next fetch with no haves, which downloads the whole remote
// snapshot again. An anchor already present is kept as it is: a torn-down
// store recorded it, which is the same standing any orphan would have.
//
// The record and the deletes are one `git update-ref --stdin` transaction, each
// conditioned on the value just listed, so the mirror is never seen with the
// orphans gone and no anchor in their place.
func sweepMirror(ctx context.Context, env environ.Env, gitDir string) (removed int, reclaimed int64, err error) {
	// Newest first, so the first tracking ref seen for a remote ref is the one
	// to record if it has no anchor.
	refs, err := listMirrorRefs(ctx, env, gitDir)
	if err != nil {
		return 0, 0, err
	}
	present := map[string]bool{}
	var orphans []classifiedRef
	for _, listed := range refs {
		present[listed.name] = true
		if ref := classifyMirrorRef(listed); ref.kind.facts().orphaned {
			orphans = append(orphans, ref)
		}
	}
	if len(orphans) == 0 {
		return 0, 0, nil
	}

	var transaction strings.Builder
	for _, ref := range orphans {
		if ref.kind.facts().heldByRemote && !present[ref.anchor] {
			// `create` fails if the ref exists, and the whole transaction
			// with it, so nothing is deleted. An anchor appearing since the
			// listing means a store was torn down on this mirror mid-sweep,
			// which the precondition rules out; when it is broken, the
			// orphans are no longer known to be orphans.
			fmt.Fprintf(&transaction, "create %s %s\n", ref.anchor, ref.object)
			present[ref.anchor] = true
		}
	}
	for _, ref := range orphans {
		fmt.Fprintf(&transaction, "delete %s %s\n", ref.name, ref.object)
	}

	before, err := bytesUnder(gitDir)
	if err != nil {
		return 0, 0, fmt.Errorf("measure: %w", err)
	}
	if out, err := mirrorGit(ctx, env, gitDir, strings.NewReader(transaction.String()), "update-ref", "--stdin").CombinedOutput(); err != nil {
		return 0, 0, fmt.Errorf("delete %d orphaned ref(s): %w: %s", len(orphans), err, strings.TrimSpace(string(out)))
	}
	// The refs are gone from here on, so what follows can fail without
	// un-removing them; the count goes out with any error. --prune=now because
	// nothing else is writing this mirror (sweepOrphanedRefs says why),
	// so no object can be in flight toward a ref that does not exist yet.
	if out, err := mirrorGit(ctx, env, gitDir, nil, "gc", "--prune=now", "--quiet").CombinedOutput(); err != nil {
		return len(orphans), 0, fmt.Errorf("git gc after removing %d orphaned ref(s): %w: %s", len(orphans), err, strings.TrimSpace(string(out)))
	}
	after, err := bytesUnder(gitDir)
	if err != nil {
		return len(orphans), 0, fmt.Errorf("measure after git gc: %w", err)
	}
	return len(orphans), before - after, nil
}
