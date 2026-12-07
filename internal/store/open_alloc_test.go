package store

import (
	"context"
	"runtime"
	"testing"
)

// storeOpenAllocBudget bounds what one read open of a small store allocates.
// The Dolt fork sizes its commit cache to a fixed ceiling on every database
// load (doltdb's commitCacheSize), and a cache library that allocates its map
// for that ceiling up front makes every open pay for entries it never holds.
// Measured on the migrated test store: 11 MB with a library that grows its
// maps with use, 104 MB with one that presizes them. The bound sits between.
const storeOpenAllocBudget = 40 << 20

// A store open pays for what it reads, not for an empty commit cache sized to
// its ceiling. TotalAlloc counts the whole process: without t.Parallel no
// other test body runs in the window, but goroutines an earlier test left
// running (a lock heartbeat, a Dolt background worker) can still allocate in
// it, which the bound's headroom over the measured 11 MB absorbs.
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
