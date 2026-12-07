package store

import (
	"context"
	"runtime"
	"testing"
)

// storeOpenAllocBudget bounds what one read open of a small store allocates.
// The Dolt fork builds its commit cache at 1<<20 entries on every database
// load, and a cache library that sizes its map to capacity up front makes each
// open allocate about 82 MB it never uses; an open that grows its maps with
// use allocates a small fraction of that. The bound sits between the two.
const storeOpenAllocBudget = 40 << 20

// A store open pays for what it reads, not for an empty cache sized for a
// million commits. Not parallel: TotalAlloc counts every goroutine in the
// process, and a top-level test without t.Parallel runs alone.
func TestAStoreOpenDoesNotAllocateAnEmptyCommitCache(t *testing.T) {
	ctx := context.Background()
	dir := migratedDoltDir(t)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	st, err := OpenForRead(ctx, testEnv(), testStderr(), dir, "test-workspace-id")
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("OpenForRead() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > storeOpenAllocBudget {
		t.Errorf("a read open allocated %d MB, over its %d MB budget", allocated>>20, storeOpenAllocBudget>>20)
	} else {
		t.Logf("a read open allocated %d MB", allocated>>20)
	}
}
