package version

import (
	"testing"
	"time"
)

// A stamp reads back as the releases it names, oldest first; an empty stamp
// is no release.
func TestAReleaseHistoryStampReadsBack(t *testing.T) {
	t.Parallel()
	history, err := ParseReleaseHistory("0.28.0:2026-11-23:11,0.29.0:2026-12-06:11")
	if err != nil {
		t.Fatal(err)
	}
	want := []Release{
		{Version: "0.28.0", Date: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), Schema: 11},
		{Version: "0.29.0", Date: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Schema: 11},
	}
	got := history.Releases()
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ParseReleaseHistory = %+v, want %+v", got, want)
	}
	if history.String() != "0.28.0:2026-11-23:11,0.29.0:2026-12-06:11" {
		t.Fatalf("the history writes back as %q", history.String())
	}
	if none, err := ParseReleaseHistory(""); err != nil || len(none.Releases()) != 0 {
		t.Fatalf("ParseReleaseHistory(\"\") = %+v, %v; want no release", none, err)
	}
}

// A stamp that is not the grammar, names a version that is no release, or
// does not list its releases once each, oldest first, is refused.
func TestAMalformedReleaseHistoryStampIsRefused(t *testing.T) {
	t.Parallel()
	for _, stamp := range []string{
		"0.28.0",
		"0.28.0:2026-11-23",
		":2026-11-23:11",
		"0.28.0:23 Nov:11",
		"0.28.0:2026-11-23:x",
		"0.28.0:2026-11-23:0",
		"0.28.0:2026-11-23:11:extra",
		"x.y:2026-11-23:11",
		"1.0.0-rc1:2026-11-23:11",
		"01.2.3:2026-11-23:11",
		"0.29.0:2026-12-06:11,0.28.0:2026-11-23:11",
		"0.28.0:2026-11-23:11,0.28.0:2026-11-23:11",
	} {
		if _, err := ParseReleaseHistory(stamp); err == nil {
			t.Errorf("ParseReleaseHistory(%q) succeeded, want refused", stamp)
		}
	}
}
