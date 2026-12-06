package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	doltenv "github.com/dolthub/dolt/go/libraries/doltcore/env"
	"github.com/dolthub/dolt/go/libraries/doltcore/env/actions"
	"github.com/dolthub/dolt/go/store/datas"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A leased push's verdict is read off the error DOLT_PUSH returned: a lease
// the remote refused is stale, whether as a stale target or, for a lease on a
// branch's absence, as the fast-forward check's refusal, and every other
// failure is unsettled and kept as it came: the transport giving out, a
// remote that never opened, a write the remote's storage failed, the caller's
// context ending. The refusals are built as DOLT_PUSH wraps them; the other
// failures' texts are the ones DOLT_PUSH returned for each, measured. Only a
// plain push's stale lease is a refusal (pushRefusedError), so only it is
// fetched, followed and retried; every other failure passes through
// retryPushAfterFollow untouched, with nothing fetched: the zero Store here
// has no engine, so a fetch would panic.
func TestOnlyARefusedPushIsFollowedAndRetried(t *testing.T) {
	live := context.Background()
	noAncestor := fmt.Errorf("%w; %w", actions.ErrUnknownPushErr, doltdb.ErrNoCommonAncestor)
	rejected := func(cause error) error {
		return fmt.Errorf("To file:///r\n ! [rejected]            HEAD -> master\n%w", fmt.Errorf("%w: %w", doltenv.ErrFailedToPush.New("file:///r"), cause))
	}
	for _, tc := range []struct {
		name    string
		pushErr error
		want    storage.LeaseOutcome
	}{
		{"pushed", nil, storage.LeaseHeld},
		{"refused, no common ancestor", noAncestor, storage.LeaseStale},
		{"refused, can't fast-forward", rejected(actions.ErrCantFF), storage.LeaseStale},
		{"refused, remote is ahead", rejected(doltdb.ErrIsAhead), storage.LeaseStale},
		{"refused, merge needed", rejected(datas.ErrMergeNeeded), storage.LeaseStale},
		{"stale lease", rejected(datas.ErrStaleInfo), storage.LeaseStale},
		{"transport gave out", RemoteUnreachableError{Attempts: 3, Symptom: "connection refused", Cause: noAncestor}, storage.LeaseUnsettled},
		{"remote never opened", errors.New("Error 1105: failed to get remote db; the remote: gone 'file:///r' could not be accessed; operation not valid on a file"), storage.LeaseUnsettled},
		{"remote not configured", errors.New("Error 1105: fatal: remote 'no-such-remote' not found.\nPlease make sure the remote exists."), storage.LeaseUnsettled},
		{"remote's storage failed the write", errors.New("Error 1105: unknown push error; open /r/.git permission denied"), storage.LeaseUnsettled},
		{"git remote declined the write", errors.New("Error 1105: unknown push error; git command failed (exit 1)\ncommand: git push --porcelain --force-with-lease=refs/dolt/data:abc origin refs/dolt/blobstore:refs/dolt/data\noutput:\nTo /r\n!\trefs/dolt/blobstore:refs/dolt/data\t[remote rejected] (pre-receive hook declined)\nDone\nerror: failed to push some refs to '/r'"), storage.LeaseUnsettled},
		{"context ended", context.Canceled, storage.LeaseUnsettled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, err := leaseOutcome(remoteName(t, "origin"), tc.pushErr)
			if outcome != tc.want {
				t.Fatalf("leaseOutcome(%v) = %q, want %q", tc.pushErr, outcome, tc.want)
			}
			if tc.want != storage.LeaseUnsettled {
				if err != nil {
					t.Fatalf("leaseOutcome(%v) = %q with error %v, want no error", tc.pushErr, outcome, err)
				}
				return
			}
			if !errors.Is(err, tc.pushErr) {
				t.Fatalf("leaseOutcome(%v) error = %v; the cause is not kept", tc.pushErr, err)
			}
			if err.Error() != `push remote "origin": `+tc.pushErr.Error() {
				t.Fatalf("leaseOutcome(%v) error = %q; want the push's own wording", tc.pushErr, err.Error())
			}
		})
	}
	lockTimeout := errors.New("acquire commit lock: timed out")
	for _, pushErr := range []error{
		nil,
		lockTimeout,
		fmt.Errorf("push remote %q: %w", "origin", RemoteUnreachableError{Attempts: 3, Symptom: "connection refused", Cause: noAncestor}),
		fmt.Errorf("push remote %q: %w", "origin", errors.New("Error 1105: failed to get remote db; the remote: gone 'file:///r' could not be accessed; operation not valid on a file")),
		fmt.Errorf("push remote %q: %w", "origin", errors.New("Error 1105: unknown push error; open /r/.git permission denied")),
		fmt.Errorf("leased push: %w", storage.ForcedPushLeaseError{}),
	} {
		pushed := storage.SyncPushResult{Head: "h"}
		result, gotErr, followErr := (&Store{}).retryPushAfterFollow(live, remoteName(t, "origin"), "master", false, pushed, pushErr)
		if !reflect.DeepEqual(result, pushed) || gotErr != pushErr || followErr != nil {
			t.Fatalf("retryPushAfterFollow(%v) = %+v, %v, %v; want the push's own outcome untouched", pushErr, result, gotErr, followErr)
		}
	}
}

// A caller's context that ends while Dolt is running the query reaches lit as
// context.Canceled through the driver's error, not as a bare Error 1105, so
// classifyPushOutcome and countsTowardUnsettled read a push or receive torn
// down mid-call as cancelled, the same as one cancelled before it started.
// SLEEP holds the engine inside the call when the cancel lands.
func TestACancelInsideDoltReachesLitAsContextCanceled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openSyncOrFatal(t, ctx, migratedDoltDir(t))
	defer func() { _ = st.Close() }()
	queryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)
	var slept any
	err := st.db.QueryRowContext(queryCtx, `SELECT SLEEP(30)`).Scan(&slept)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("query cancelled inside Dolt: error = %v (%T), want context.Canceled in the chain", err, err)
	}
}
