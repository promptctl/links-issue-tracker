package store

import (
	"context"
	"errors"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// loseTheNextPushAnswer makes the next leased push from st that the remote
// takes answer as online-GC contention does when it hits the write of the
// tracking ref: the remote holds the push, and origin's tracking ref is put
// back at stale's head, where that failed write left it. It reports whether
// the loss fired.
func loseTheNextPushAnswer(t *testing.T, ctx context.Context, st *Store, stale storage.RemoteName) *bool {
	t.Helper()
	fired := new(bool)
	st.pushAnswerHookForTest = func(err error) error {
		if *fired || err != nil {
			return err
		}
		*fired = true
		if err := st.ExecRawForTest(ctx, `CALL DOLT_FETCH(?, 'refs/heads/master:refs/remotes/origin/master')`, stale.String()); err != nil {
			t.Errorf("put origin's tracking ref back at %s's head: %v", stale, err)
		}
		return errors.New("cannot update manifest: database is read only")
	}
	t.Cleanup(func() { st.pushAnswerHookForTest = nil })
	return fired
}
