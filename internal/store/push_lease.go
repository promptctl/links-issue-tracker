package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/dolthub/dolt/go/store/datas"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// pushLeasedWithinLock pushes the local branch source to remote's branch,
// landing only while that branch still names expected, and otherwise leaving
// it where it is: DOLT_PUSH --force-with-lease, git's way to publish a
// rewritten history without overwriting a push that landed after the pusher
// last read the remote. A stale lease is an outcome,
// not an error — it is the one answer a lease exists to give — so the error
// is reserved for a push that reached no verdict. Where it stopped is the
// outcome beside it: none for a push refused before it reached the remote,
// LeaseUnsettled for one whose transport ran, since an attempt before the
// last may have landed. The transient retry may run an unsettled push again
// where the re-run sends the same commit, as the plain and forced pushes do:
// a remote that took it already holds it, and pushing a commit the remote
// holds lands as a no-op whatever the lease names. A leased edit commits its
// edit afresh on every attempt, so a re-run would push another commit over
// one the remote may hold and judge the remote again; it returns its error as
// nonRetryableError. The caller holds the commit lock (via
// runSyncMutation), as it does for pushWithinLock. setUpstream is `lit sync
// push --set-upstream`, passed through as DOLT_PUSH's flag; the history
// bound's re-root never sets one. raise is the contract the push may carry
// the remote to: the gate's, and none for every other leased push.
//
// Beside the outcome is the push as the engine reported it, with Head the
// source's commit read under the lock: the plain and the forced push are each
// this lease (pushWithinLock), and their callers read the result it gives.
// The result is zero for a push that reached no verdict.
//
// An expected of "" is a lease on the branch's absence: the push creates it.
// Dolt's lease names a commit, so this one is the plain push, whose
// fast-forward check refuses a branch created since unless the source holds
// its head. That refusal is the stale lease. [LAW:one-type-per-behavior] one
// lease, whatever the remote held. [LAW:single-enforcer] exception: a branch
// created since whose head the source holds is fast-forwarded, judged as the
// absent branch the verdicts read, until Dolt's lease can name a branch's
// absence (git's `--force-with-lease=<branch>:`).
//
// A transport retry that finds its own earlier attempt landed reports it
// held: a remote branch already at the pushed commit satisfies the lease
// (Patch 9 in FORKS.md). The verdict is the last attempt's, so a peer that
// built on a landed attempt before the retry reached the remote makes it
// stale (see storage.LeaseStale).
func (s *Store) pushLeasedWithinLock(ctx context.Context, remote storage.RemoteName, source string, branch string, expected string, setUpstream bool, raise contractRaise) (storage.LeaseOutcome, storage.SyncPushResult, error) {
	none := storage.SyncPushResult{}
	trimmedSource, err := requireSyncArg("source", source)
	if err != nil {
		return "", none, err
	}
	trimmedBranch, err := requireSyncArg("branch", branch)
	if err != nil {
		return "", none, err
	}
	// [LAW:single-enforcer] the same schema refusals every push runs, with R
	// read from the one commit a held lease can replace: expected. The
	// tracking ref may lag it, and a lease over a head at a newer schema than
	// the source's would lower the shared remote, which the lowering verdict
	// refuses unless the source is held.
	remoteHead, lease, err := s.leaseOn(ctx, remote, trimmedBranch, strings.TrimSpace(expected))
	if err != nil {
		return "", none, err
	}
	sourceHead, err := commitHashOfRef(ctx, s.db, trimmedSource)
	if err != nil {
		return "", none, err
	}
	if err := s.refuseSchemaSend(ctx, remote, trimmedBranch, remoteHead, sourceHead, raise); err != nil {
		return "", none, err
	}
	args := lease
	if setUpstream {
		args = append(args, "--set-upstream")
	}
	args = append(args, remote.String(), trimmedSource+":"+trimmedBranch)
	query := buildProcedureCall("DOLT_PUSH", len(args))
	result := storage.SyncPushResult{Head: sourceHead}
	var message sql.NullString
	pushErr := s.runRemoteIO(ctx, func(ctx context.Context) error {
		return s.db.QueryRowContext(ctx, query, stringArgsToAny(args)...).Scan(&result.Status, &message)
	})
	result.Message = nullStringValue(message)
	if hook := s.pushAnswerHookForTest; hook != nil {
		pushErr = hook(pushErr)
	}
	outcome, err := leaseOutcome(remote, pushErr)
	if outcome != storage.LeaseHeld {
		return outcome, none, err
	}
	return outcome, result, nil
}

// leaseOutcome is the verdict DOLT_PUSH's error gives a leased push: held on
// no error, stale on a lease the remote refused, and unsettled, with the
// failure, on any other error, since an attempt before the last may have
// landed. DOLT_PUSH wraps datas.ErrStaleInfo for a stale target, and the
// driver's error unwraps to it; a lease on absence is stale on the
// fast-forward check's refusal (pushRefusals), which a lease on a commit
// skips. An unreachable remote is unsettled whatever its cause wraps: it is
// already a parsed type, the transport's verdict, never the remote's.
// [LAW:parse-dont-validate] the stale verdict is classified once, here, and
// travels on as the outcome.
func leaseOutcome(remote storage.RemoteName, pushErr error) (storage.LeaseOutcome, error) {
	refused := errors.Is(pushErr, datas.ErrStaleInfo) || isPushRefusal(pushErr)
	switch {
	case pushErr == nil:
		return storage.LeaseHeld, nil
	case refused && !errors.As(pushErr, new(RemoteUnreachableError)):
		return storage.LeaseStale, nil
	default:
		return storage.LeaseUnsettled, fmt.Errorf("push remote %q: %w", remote, pushErr)
	}
}

// leaseOn is the lease a push to remote/branch holds on expected: the remote
// head the verdicts judge, read at expected, and DOLT_PUSH's lease argument,
// none for a lease on absence ("", a branch with no head), whose remote head
// is unknown.
func (s *Store) leaseOn(ctx context.Context, remote storage.RemoteName, branch, expected string) (remoteSchema, []string, error) {
	if expected == "" {
		return unknownRemoteSchema(), nil, nil
	}
	if !isDoltCommitHash(expected) {
		return remoteSchema{}, nil, fmt.Errorf("leased push to %s/%s: %q is not a Dolt commit hash", remote, branch, expected)
	}
	remoteHead, err := s.remoteHeadAt(ctx, expected, remote, branch)
	return remoteHead, []string{"--force-with-lease=" + branch + ":" + expected}, err
}
