package main

import (
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/version"
)

// readFake reads a release from a table keyed by tag.
func readFake(days map[string]string, schemas map[string]int64) func(string) (version.Release, error) {
	return func(tag string) (version.Release, error) {
		date, err := time.Parse(time.DateOnly, days[tag])
		return version.Release{Version: strings.TrimPrefix(tag, "v"), Date: date, Schema: schemas[tag]}, err
	}
}

// The history is every tag on stdin, in order, in the stamp's grammar; no tag
// is no history.
func TestTheHistoryListsEveryTagInTheStampsGrammar(t *testing.T) {
	t.Parallel()
	read := readFake(map[string]string{"v0.1.0": "2026-05-24", "v0.2.0": "2026-06-01"}, map[string]int64{"v0.1.0": 1, "v0.2.0": 2})
	got, err := releaseHistory(strings.NewReader("v0.1.0\nv0.2.0\n"), read)
	if err != nil || got != "0.1.0:2026-05-24:1,0.2.0:2026-06-01:2" {
		t.Fatalf("releaseHistory = %q, %v", got, err)
	}
	if none, err := releaseHistory(strings.NewReader(""), read); err != nil || none != "" {
		t.Fatalf("releaseHistory(no tags) = %q, %v; want empty", none, err)
	}
}

// Tags out of version order make a history the binary would refuse, so the
// tool refuses it before a build stamps it.
func TestAHistoryTheBinaryWouldRefuseIsNeverPrinted(t *testing.T) {
	t.Parallel()
	read := readFake(map[string]string{"v0.1.0": "2026-05-24", "v0.2.0": "2026-06-01"}, map[string]int64{"v0.1.0": 1, "v0.2.0": 2})
	if got, err := releaseHistory(strings.NewReader("v0.2.0\nv0.1.0\n"), read); err == nil {
		t.Fatalf("releaseHistory(out of order) = %q, want refused", got)
	}
}
