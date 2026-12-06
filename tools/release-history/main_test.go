package main

import (
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/version"
)

// The history is every tag on stdin, in order, read into the stamp's grammar.
func TestTheHistoryListsEveryTagInTheStampsGrammar(t *testing.T) {
	t.Parallel()
	read := func(tag string) (version.Release, error) {
		day := map[string]string{"v0.1.0": "2026-05-24", "v0.2.0": "2026-06-01"}[tag]
		date, err := time.Parse(time.DateOnly, day)
		return version.Release{Version: strings.TrimPrefix(tag, "v"), Date: date, Schema: map[string]int64{"v0.1.0": 1, "v0.2.0": 2}[tag]}, err
	}
	got, err := releaseHistory(strings.NewReader("v0.1.0\nv0.2.0\n"), read)
	if err != nil || got != "0.1.0:2026-05-24:1,0.2.0:2026-06-01:2" {
		t.Fatalf("releaseHistory = %q, %v", got, err)
	}
	if none, err := releaseHistory(strings.NewReader(""), read); err != nil || none != "" {
		t.Fatalf("releaseHistory(no tags) = %q, %v; want empty", none, err)
	}
}
