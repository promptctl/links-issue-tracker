package main

import (
	"strings"
	"testing"
)

// The history is every tag on stdin, in order, with the day and the highest
// migration git reports for it.
func TestTheHistoryListsEveryTagWithItsDayAndSchema(t *testing.T) {
	t.Parallel()
	answers := map[string]string{
		"log -1 --format=%cd --date=format-local:%Y-%m-%d v0.1.0": "2026-05-24",
		"ls-tree --name-only v0.1.0:internal/store/migrations":    "00001_baseline.sql\nREADME.md\nembed.go",
		"log -1 --format=%cd --date=format-local:%Y-%m-%d v0.2.0": "2026-06-01",
		"ls-tree --name-only v0.2.0:internal/store/migrations":    "00001_baseline.sql\n00002_add_lane.sql",
	}
	git := func(args ...string) (string, error) { return answers[strings.Join(args, " ")], nil }
	got, err := releaseHistory(strings.NewReader("v0.1.0\nv0.2.0\n"), git)
	if err != nil || got != "0.1.0:2026-05-24:1,0.2.0:2026-06-01:2" {
		t.Fatalf("releaseHistory = %q, %v", got, err)
	}
	if none, err := releaseHistory(strings.NewReader(""), git); err != nil || none != "" {
		t.Fatalf("releaseHistory(no tags) = %q, %v; want empty", none, err)
	}
}
