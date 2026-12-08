package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// TestAPushRecordsTheAdvertisementItLeft drives the real CLI over a real git
// remote: a push this checkout makes (the explicit `lit sync push`, then the
// on-change mirror, run in-process) records what it left the remote
// advertising, so the next lapsed
// receive answers "unmoved" and fetches nothing. A push from the other clone
// still makes the next receive fetch. And the race the proof exists for (a
// peer pushing after this checkout's push, before the proof asks) yields no
// proof, because this checkout's git mirror has never seen the peer's head.
// [LAW:behavior-not-structure] every assertion reads a trace or a record on
// disk.
func TestAPushRecordsTheAdvertisementItLeft(t *testing.T) {
	t.Parallel()
	remote, producer, consumer, ws, epicID := twoClonesOverOneDoltRemote(t)
	advertised := func() string {
		return "origin " + remote + "\n" + remoteDoltHead(t, remote) + "\trefs/dolt/data\n"
	}
	// Receives run only where a step asks for one; a write here must not
	// start a detached mirror of its own.
	receive := func() syncTraceRecord {
		t.Helper()
		receiveNow(t, consumer)
		return lastReceiveTrace(t, ws)
	}
	receiveNow(t, consumer)

	// (a) The explicit push: it proves and records what it left, and the next
	// receive is answered without a fetch.
	runCLIInDir(t, consumer, "new", "--title", "pushed-by-hand", "--topic", "demo", "--type", "task", "--parent", epicID)
	runCLIInDir(t, consumer, "sync", "push")
	if got, want := string(readReceivedRefs(testStderr(t), ws)), advertised(); got != want {
		t.Fatalf("received-refs record after `lit sync push` = %q, want the remote's advertisement %q", got, want)
	}
	if got := lastPushTrace(t, ws).Metadata["advertisement"]; got != "proven" {
		t.Fatalf("push trace advertisement = %q, want proven", got)
	}
	if got := receive(); got.Decision != receiveDecisionRemoteUnmoved {
		t.Fatalf("receive after this checkout's own push decision = %q, want %q", got.Decision, receiveDecisionRemoteUnmoved)
	}

	// (b) The on-change mirror: it pushes from a clone and records on the
	// live store, with the same effect. The record (a) left is removed, so
	// only the mirror's proof can write it again. Its clone's push is the
	// up-to-date push a mirror makes once (a) pushed everything: it lands
	// the consumer's head, which the consumer's git mirror holds.
	if err := os.Remove(store.ReceivedRefsPath(ws.DatabasePath)); err != nil {
		t.Fatalf("remove the received-refs record (a) left: %v", err)
	}
	head, _ := syncHeadAndBranch(t, consumer)
	upToDate := syncScript{push: storage.SyncPushResult{Head: head}, mirrorHolds: true}
	if out, err := runWorkerOn(t, consumer, scriptedEnginesIn(t, consumer, syncScript{}, upToDate), backgroundMirrorSubcommand); err != nil {
		t.Fatalf("the consumer's mirror error = %v\noutput:\n%s", err, out)
	}
	if got, want := string(readReceivedRefs(testStderr(t), ws)), advertised(); got != want {
		t.Fatalf("received-refs record after the mirror = %q, want the remote's advertisement %q", got, want)
	}
	if got := receive(); got.Decision != receiveDecisionRemoteUnmoved {
		t.Fatalf("receive after the mirror's push decision = %q, want %q", got.Decision, receiveDecisionRemoteUnmoved)
	}

	// (c) The race: the peer pushes after this checkout's push landed. Asked
	// now, the proof finds a head the consumer's mirror has never seen and
	// proves nothing, so the peer's push can never be recorded as received.
	runCLIInDir(t, producer, "sync", "pull")
	runCLIInDir(t, producer, "new", "--title", "pushed-by-the-peer", "--topic", "demo", "--type", "task", "--parent", epicID)
	runCLIInDir(t, producer, "sync", "push")
	resolved := workspacetest.Resolved(t, runEnv(t), consumer)
	session, closeStore, err := openSyncSession(underInvocation(context.Background()), runEnv(t), EmbeddedSyncEngines(), testStderr(t), resolved)
	if err != nil {
		t.Fatalf("open consumer sync session: %v", err)
	}
	proven, unproven := provePushedAdvertisement(underInvocation(context.Background()), runEnv(t), session.syncer, resolved, remoteName(t, "origin"))
	// A push to a remote the receive never asks proves nothing either: its
	// record would replace one the receive can match with one it cannot.
	_, otherRemote := provePushedAdvertisement(underInvocation(context.Background()), runEnv(t), session.syncer, resolved, remoteName(t, "backup"))
	if closeErr := closeStore(); closeErr != nil {
		t.Fatalf("close consumer sync session: %v", closeErr)
	}
	if proven != (remoteAdvertisement{}) || !strings.Contains(unproven, "does not hold") {
		t.Fatalf("provePushedAdvertisement() after a peer's push = %q, %q; want nothing proven because the mirror lacks the peer's head", proven.refs, unproven)
	}
	if !strings.Contains(otherRemote, "not the remote the automatic receive asks") {
		t.Fatalf("provePushedAdvertisement() for a remote the receive does not ask: unproven = %q", otherRemote)
	}

	// (d) So the peer's push still reaches this checkout on the next receive.
	if got := receive(); got.Decision != string(storage.SyncReceiveFastForwarded) {
		t.Fatalf("receive after the peer's push decision = %q, want %q", got.Decision, storage.SyncReceiveFastForwarded)
	}
	if backlog := runCLIInDir(t, consumer, "backlog"); !strings.Contains(backlog, "pushed-by-the-peer") {
		t.Fatalf("consumer backlog missing the peer's ticket after the receive:\n%s", backlog)
	}

	// (e) A superseded push proves nothing, even though its mirror holds the
	// remote's head: the rejection's re-check fetched, so the mirror can hold
	// a peer's head the store never took in. The consumer's mirror holds the
	// head now (it just fetched), so a landed push step proves and a
	// superseded one, identical in every other respect, must not.
	pushStep := func(superseded error) syncPushStep {
		return func(context.Context, context.Context, storage.RemoteName, string, storage.BoundWindow, bool, bool) (storage.SyncPushResult, error) {
			return storage.SyncPushResult{Head: "unused", Superseded: superseded}, nil
		}
	}
	for _, tc := range []struct {
		superseded error
		wantProven bool
	}{{nil, true}, {errors.New("rejected, remote already carries HEAD"), false}} {
		session, closeStore, err := openSyncSession(underInvocation(context.Background()), runEnv(t), EmbeddedSyncEngines(), testStderr(t), resolved)
		if err != nil {
			t.Fatalf("open consumer sync session: %v", err)
		}
		ctx := underInvocation(context.Background())
		outcome, err := performSyncPush(ctx, ctx, testStderr(t), runEnv(t), session, resolved, "", syncPushCommand, false, false, pushStep(tc.superseded))
		if closeErr := closeStore(); closeErr != nil {
			t.Fatalf("close consumer sync session: %v", closeErr)
		}
		if err != nil {
			t.Fatalf("performSyncPush(superseded=%v) error = %v", tc.superseded, err)
		}
		if got := outcome.proven != (remoteAdvertisement{}); got != tc.wantProven {
			t.Fatalf("performSyncPush(superseded=%v) proven = %t, want %t", tc.superseded, got, tc.wantProven)
		}
	}
}

// lastPushTrace is the newest durable trace a push attempt recorded.
func lastPushTrace(t *testing.T, ws workspace.Info) syncTraceRecord {
	t.Helper()
	records := readSyncTraceRecords(t, ws)
	for i := len(records) - 1; i >= 0; i-- {
		if strings.HasPrefix(records[i].Command, "lit sync push") {
			return records[i]
		}
	}
	t.Fatalf("no push trace recorded")
	return syncTraceRecord{}
}
