package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/engine"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
	"github.com/promptctl/links-issue-tracker/internal/workspace/workspacetest"
)

// scriptedSyncEngines is the sync engine opener of a cli test whose subject
// is what a command or worker does with a sync's answers, not how the store
// reaches them: every engine it opens is the real embedded store for issues,
// config and its close, with sync and reconcile answered by a script, so no
// answer waits on a real fetch or push. The workspace's live store answers
// live's script and a clone the mirror or the receive took answers clone's;
// an open of any other store fails the test. The compaction backstop's
// maintenance open is no sync, and opens the real engine as it does after
// any command. [LAW:one-source-of-truth] the store the script stands beside
// is the one the run opened, so the issues it reads are the workspace's.
type scriptedSyncEngines struct {
	t           testing.TB
	ws          workspace.Info
	live, clone syncScript

	mu     sync.Mutex
	opened []*scriptedEngine
}

// scriptedEnginesIn scripts the syncs of the workspace at dir.
func scriptedEnginesIn(t testing.TB, dir string, live, clone syncScript) *scriptedSyncEngines {
	t.Helper()
	return &scriptedSyncEngines{t: t, ws: workspacetest.Resolved(t, runEnv(t), dir), live: live, clone: clone}
}

func (s *scriptedSyncEngines) open(ctx context.Context, env environ.Env, stderr io.Writer, mode engine.Mode, databasePath, workspaceID string) (storage.Store, error) {
	st, err := EmbeddedSyncEngines().open(ctx, env, stderr, mode, databasePath, workspaceID)
	if err != nil || mode == engine.Maintenance {
		return st, err
	}
	script, ok := s.scriptFor(databasePath)
	if !ok {
		err := fmt.Errorf("the scripted engines open the live store %s and its clones, not %s", s.ws.DatabasePath, databasePath)
		s.t.Errorf("%v", err)
		return nil, errors.Join(err, st.Close())
	}
	opened := &scriptedEngine{Store: st, script: script, path: databasePath}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened = append(s.opened, opened)
	return opened, nil
}

// scriptFor is the script the store at databasePath answers.
func (s *scriptedSyncEngines) scriptFor(databasePath string) (syncScript, bool) {
	switch {
	case databasePath == s.ws.DatabasePath:
		return s.live, true
	case under(databasePath, mirrorCloneBase(s.ws)), under(databasePath, receiveCloneBase(s.ws)):
		return s.clone, true
	default:
		return syncScript{}, false
	}
}

func under(path, base string) bool {
	return strings.HasPrefix(path, base+string(filepath.Separator))
}

// calls is every sync verb the run's engines answered, in the order the
// engines were opened.
func (s *scriptedSyncEngines) calls() []syncCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var calls []syncCall
	for _, e := range s.opened {
		calls = append(calls, e.answered()...)
	}
	return calls
}

// syncScript is what one engine's sync answers. reRoot is the re-root the
// first follow-bearing verb an engine answers follows, as a store does once
// it has moved onto the re-root: the zero value follows nothing. A push
// follows under bound when its own bound published the re-root, as the
// store's bound follows its own, and under push otherwise. collects is
// whether the follow collects below the cut, as a live store's does and a
// clone's never does.
type syncScript struct {
	reRoot   storage.ReRooted
	collects bool

	pull        storage.SyncPullResult
	settle      storage.SyncReceiveResult
	reconcile   storage.SyncReconcileResult
	push        storage.SyncPushResult
	pushErr     error
	mirrorHolds bool
}

// syncCall is one verb an engine answered, with what it was asked for.
type syncCall struct {
	verb   string
	remote string
	branch string
	window storage.BoundWindow
}

// scriptedEngine is one open engine: the real store, with sync and reconcile
// scripted. The embedded Syncer and Reconciler are nil, so a verb the script
// does not answer panics in the test that reached it rather than answering
// something nobody scripted. [LAW:no-silent-failure]
type scriptedEngine struct {
	storage.Store
	storage.Syncer
	storage.Reconciler

	script syncScript
	path   string

	mu          sync.Mutex
	calls       []syncCall
	remotes     []storage.SyncRemote
	followed    []storage.FollowedReRoot
	collections []storage.Collection
	bounds      []storage.HistoryBound
}

func (e *scriptedEngine) answered() []syncCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (e *scriptedEngine) record(call syncCall) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
}

// follow records the script's re-root under entry, once per engine.
func (e *scriptedEngine) follow(entry storage.SyncEntry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.script.reRoot.Root == "" || len(e.followed) > 0 {
		return
	}
	e.followed = append(e.followed, storage.FollowedReRoot{Entry: entry, ReRooted: e.script.reRoot})
	if e.script.collects {
		e.collections = append(e.collections, storage.Collection{Entry: entry, Ran: true, BytesBefore: 2 << 20, BytesAfter: 1 << 20})
	}
}

func (e *scriptedEngine) SyncListRemotes(context.Context) ([]storage.SyncRemote, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.remotes), nil
}

func (e *scriptedEngine) SyncAddRemote(_ context.Context, name storage.RemoteName, url string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.remotes = append(e.remotes, storage.SyncRemote{Name: name.String(), URL: url})
	return nil
}

func (e *scriptedEngine) SyncSetRemoteURL(_ context.Context, name storage.RemoteName, url string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.remotes {
		if e.remotes[i].Name == name.String() {
			e.remotes[i].URL = url
		}
	}
	return nil
}

func (e *scriptedEngine) SyncRemoveRemote(_ context.Context, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.remotes = slices.DeleteFunc(e.remotes, func(r storage.SyncRemote) bool { return r.Name == name })
	return nil
}

func (e *scriptedEngine) SyncFetch(_ context.Context, remote storage.RemoteName) error {
	e.record(syncCall{verb: "fetch", remote: remote.String()})
	return nil
}

func (e *scriptedEngine) SyncRemoteMirrorHolds(context.Context, storage.RemoteName, []string) (bool, error) {
	return e.script.mirrorHolds, nil
}

func (e *scriptedEngine) SyncPull(_ context.Context, remote storage.RemoteName, branch string) (storage.SyncPullResult, error) {
	e.record(syncCall{verb: "pull", remote: remote.String(), branch: branch})
	e.follow(storage.SyncEntryPull)
	return e.script.pull, nil
}

func (e *scriptedEngine) SyncSettleReceived(_ context.Context, remote storage.RemoteName, branch string) (storage.SyncReceiveResult, error) {
	e.record(syncCall{verb: "settle", remote: remote.String(), branch: branch})
	e.follow(storage.SyncEntryReceive)
	return e.script.settle, nil
}

func (e *scriptedEngine) SyncReconcile(_ context.Context, remote storage.RemoteName, branch string) (storage.SyncReconcileResult, error) {
	e.record(syncCall{verb: "reconcile", remote: remote.String(), branch: branch})
	e.follow(storage.SyncEntryReconcile)
	return e.script.reconcile, nil
}

func (e *scriptedEngine) SyncFollowReRoot(_ context.Context, remote storage.RemoteName, branch string, entry storage.SyncEntry) error {
	e.record(syncCall{verb: "follow", remote: remote.String(), branch: branch})
	e.follow(entry)
	return nil
}

func (e *scriptedEngine) SyncCompactAndPush(_, _ context.Context, remote storage.RemoteName, branch string, window storage.BoundWindow, _ bool, _ bool) (storage.SyncPushResult, error) {
	return e.pushed(syncCall{verb: "compact-and-push", remote: remote.String(), branch: branch, window: window})
}

func (e *scriptedEngine) SyncPushFromClone(_, _ context.Context, remote storage.RemoteName, branch string, window storage.BoundWindow, _ bool, _ bool) (storage.SyncPushResult, error) {
	return e.pushed(syncCall{verb: "push-from-clone", remote: remote.String(), branch: branch, window: window})
}

// pushed answers a push: its follow, and the bound a landed push kept. The
// bound is the script's, kept for the remote, branch and window the push was
// asked for, as a store's bound is: a window the push could not read is the
// bound's error.
func (e *scriptedEngine) pushed(call syncCall) (storage.SyncPushResult, error) {
	e.record(call)
	entry := storage.SyncEntryPush
	if e.script.push.Bound.Publication == storage.ReRootPublished {
		entry = storage.SyncEntryBound
	}
	e.follow(entry)
	if e.script.pushErr != nil {
		return storage.SyncPushResult{}, e.script.pushErr
	}
	result := e.script.push
	result.Bound.Remote, result.Bound.Branch = call.remote, call.branch
	result.Bound.Window, result.Bound.Err = call.window.Window()
	e.mu.Lock()
	e.bounds = append(e.bounds, result.Bound)
	e.mu.Unlock()
	return result, nil
}

func (e *scriptedEngine) PrunedRefs() []storage.PrunedRef { return nil }

func (e *scriptedEngine) FollowedReRoots() []storage.FollowedReRoot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.followed)
}

func (e *scriptedEngine) Collections() []storage.Collection {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.collections)
}

func (e *scriptedEngine) HistoryBounds() []storage.HistoryBound {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.bounds)
}

func (e *scriptedEngine) CompactionPasses() ([]storage.CompactionPass, bool) { return nil, false }
func (e *scriptedEngine) DeclinedReRoots() []storage.DeclinedReRoot          { return nil }
func (e *scriptedEngine) CutsNotFound() []storage.CutNotFound                { return nil }
func (e *scriptedEngine) ForkPointRecords() []storage.ForkPointRecord        { return nil }
func (e *scriptedEngine) RemoteRemovals() []storage.RemoteRemovalRecord      { return nil }
func (e *scriptedEngine) ReconcileBases() []storage.ReconcileBase            { return nil }
func (e *scriptedEngine) SnapshotPrunes() []storage.SnapshotPrune            { return nil }
func (e *scriptedEngine) SettledLastWrites() []storage.SettledLastWrite      { return nil }

// runCLIOn runs args in dir with stdin as its standard input, opening every
// sync engine through engines, and returns what it wrote to stdout and
// stderr together.
func runCLIOn(t *testing.T, dir string, engines SyncEngineOpener, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	inv := dirInvocation(t, dir, &out, &out, args)
	inv.Stdin = strings.NewReader(stdin)
	inv.SyncEngines = engines
	runErr := Run(context.Background(), inv)
	return out.String(), runErr
}

// runWorkerOn runs the detached worker subcommand in-process against the
// workspace at dir, as runWorkerInDirAllowError does, opening every sync
// engine through engines.
func runWorkerOn(t *testing.T, dir string, engines SyncEngineOpener, subcommand string) (string, error) {
	t.Helper()
	return runCLIOn(t, dir, engines, workerHandoffStdin(t, dir), workerArgv(t, dir, subcommand)...)
}
