package storage

import (
	"testing"
	"time"
)

// A batch landing in one transaction reads in history in the order it was
// made: each write is stamped past the history it was planned against and
// past the write before it, though none of the batch is in that history.
func TestStampEachOrdersABatchPastItsHistoryAndItself(t *testing.T) {
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	later := now.Add(time.Second)
	var tally StampTally
	got := tally.StampEach(func() time.Time { return now }, []time.Time{{}, {}, later, {}})
	want := []time.Time{
		now,
		now.Add(time.Nanosecond),
		later.Add(time.Nanosecond),
		later.Add(2 * time.Nanosecond),
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("stamp %d = %s, want %s", i, got[i].Format(time.RFC3339Nano), want[i].Format(time.RFC3339Nano))
		}
	}
}
