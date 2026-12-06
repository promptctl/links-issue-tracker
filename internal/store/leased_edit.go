package store

import (
	"context"
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A leased edit changes a remote's head itself, not this store's backlog: the
// edit is committed on a scratch branch off this store's head, which holds
// the remote's fetched head, and pushed with a lease on that head, so it
// lands only on the head it was judged against. A reconcile replays backlog
// content alone, so an edit to the remote's meta made any other way is
// dropped by the next reconcile. The contract gate's raise and forget-writer
// are leased edits. [LAW:single-enforcer] the one sequence for both.

// leasedScratchPrefix names the branch a leased edit is committed on before
// its push, so the data branch moves only once the remote took it.
const leasedScratchPrefix = "lit-leased/"

// takenHead is remote/branch's fetched head, which this store's head holds,
// or the fact that the branch has none: the premise every leased edit of it
// stands on. [LAW:parse-dont-validate] only takenHeadAt builds one.
type takenHead struct {
	remote storage.RemoteName
	branch string
	// hash is the remote head as of the last fetch, the commit the lease
	// names, or "" for a branch with no head, whose push creates it (a lease
	// on its absence, pushLeasedWithinLock); local is this store's head, a
	// fast-forward of hash.
	hash, local string
}

// RemoteHeadNotTakenError is a leased edit's premise not holding: this store
// holds no head of remote/branch, or its head does not hold the fetched one.
type RemoteHeadNotTakenError struct {
	Remote storage.RemoteName
	Branch string
	// Unfetched is true when this store holds no head of the branch at all.
	Unfetched bool
}

func (e *RemoteHeadNotTakenError) Error() string {
	if e.Unfetched {
		return fmt.Sprintf("%s has no %s branch here; `lit sync fetch --remote %s` fetches it", e.Remote, e.Branch, e.Remote)
	}
	return fmt.Sprintf("this backlog has not taken %s/%s's head; `lit sync pull --remote %s` takes it", e.Remote, e.Branch, e.Remote)
}

// readTakenHead reads remote/branch's fetched head and this store's head
// under the commit lock the caller holds, refusing unless the store's head
// is a fast-forward of the fetched one.
func (s *Store) readTakenHead(ctx context.Context, remote storage.RemoteName, branch string) (takenHead, error) {
	hash, synced, err := s.trackingHeadHash(ctx, remote, branch)
	if err != nil {
		return takenHead{}, err
	}
	if !synced {
		return takenHead{}, &RemoteHeadNotTakenError{Remote: remote, Branch: branch, Unfetched: true}
	}
	return s.takenHeadAt(ctx, remote, branch, hash)
}

// takenHeadAt is remote/branch's fetched head hash, which the caller read, as
// a taken head: refused unless this store's head is a fast-forward of it
// (headHolds, the one test the plain push runs too). A caller that judged
// the remote at hash takes it here, so the lease names the head it judged.
// [LAW:one-source-of-truth] A leased edit lands by a hard reset of the data
// branch, so the stranded writes are versioned before head.local is read:
// the head every leased edit is cut from, judged on, and pushed holds them.
// [LAW:single-enforcer] [LAW:composability] no caller carries the step.
func (s *Store) takenHeadAt(ctx context.Context, remote storage.RemoteName, branch, hash string) (takenHead, error) {
	if err := s.commitStrandedWrites(ctx, strandedWritesCommitMessage); err != nil {
		return takenHead{}, err
	}
	local, err := s.headCommitWithinLock(ctx)
	if err != nil {
		return takenHead{}, err
	}
	holds, err := s.headHolds(ctx, local, hash)
	if err != nil {
		return takenHead{}, err
	}
	if !holds {
		return takenHead{}, &RemoteHeadNotTakenError{Remote: remote, Branch: branch}
	}
	return takenHead{remote: remote, branch: branch, hash: hash, local: local}, nil
}

// leasedEdit runs edit on a scratch branch off head.local, commits it as
// message (nothing, for an edit that changed nothing), pushes it to head's remote with a lease on head.hash, which may
// carry the remote to raise, and on a held lease lands the data branch on
// what it pushed. It reports the lease and the push beside any error: a held
// lease means the remote took the edit, so a landing that failed after it
// still reports what landed. A stale lease is no error: the caller decides
// what losing the race means. setUpstream (`lit sync push --set-upstream`)
// gives the data branch head's remote branch as its upstream once the lease
// holds, ahead of the landing: the push sends the scratch branch, whose
// upstream would go with it.
func (s *Store) leasedEdit(ctx context.Context, head takenHead, setUpstream bool, raise contractRaise, message string, edit func() error) (storage.LeaseOutcome, storage.SyncPushResult, error) {
	home, err := activeBranch(ctx, s.db)
	if err != nil {
		return "", storage.SyncPushResult{}, err
	}
	scratch := leasedScratchPrefix + head.branch
	var lease storage.LeaseOutcome
	var pushed storage.SyncPushResult
	err = s.runOnScratch(ctx, home, []string{scratch}, head.local, attemptOnce, func() error {
		if err := edit(); err != nil {
			return err
		}
		if err := s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: message}); err != nil {
			return fmt.Errorf("commit %q: %w", message, err)
		}
		var err error
		lease, pushed, err = s.pushLeasedWithinLock(ctx, head.remote, scratch, head.branch, head.hash, false, raise)
		if err != nil || lease != storage.LeaseHeld {
			return err
		}
		if setUpstream {
			if _, err := callIntProcedure(ctx, s.db, "DOLT_BRANCH", "--set-upstream-to", head.remote.String()+"/"+head.branch, home); err != nil {
				return fmt.Errorf("set %s's upstream to %s/%s: %w", home, head.remote, head.branch, err)
			}
		}
		return s.landScratch(ctx, home, pushed.Head, attemptOnce)
	})
	if lease == storage.LeaseUnsettled {
		// The remote may have taken the edit, so the caller reports it as
		// one it may have, never a retry's judgment over it.
		// [LAW:no-silent-failure]
		err = nonRetryableError{err: err}
	}
	return lease, pushed, err
}

// landLeased moves the data branch onto head, the edit a held lease landed on
// the remote, when a landing that failed left it below: a retry after a held
// lease lands it, and never judges the remote again, whose tracking ref
// already names head.
func (s *Store) landLeased(ctx context.Context, head string) error {
	local, err := s.headCommitWithinLock(ctx)
	if err != nil || local == head {
		return err
	}
	home, err := activeBranch(ctx, s.db)
	if err != nil {
		return err
	}
	return s.landScratch(ctx, home, head, attemptOnce)
}
