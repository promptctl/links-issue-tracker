package cli

import (
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Zero is the uncapped default; a negative limit is a typo refused rather than
// read as uncapped.
func TestParseLimitRefusesANegativeLimit(t *testing.T) {
	for _, limit := range []int{0, 1, 50} {
		if got, err := parseLimit(limit); err != nil || got != storage.Limit(limit) {
			t.Errorf("parseLimit(%d) = %d, %v; want %d", limit, got, err, limit)
		}
	}
	if _, err := parseLimit(-5); err == nil {
		t.Fatal("parseLimit(-5) accepted a negative limit")
	}
}
