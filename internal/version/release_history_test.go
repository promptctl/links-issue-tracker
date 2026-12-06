package version

import (
	"strings"
	"testing"
	"time"
)

// A release history stamp reads as its releases, oldest first; no stamp is no
// release.
func TestAReleaseHistoryStampReadsAsItsReleases(t *testing.T) {
	t.Parallel()
	history, err := ParseReleaseHistory("0.28.0:2026-11-23:11,0.29.0:2026-12-06:11")
	if err != nil {
		t.Fatal(err)
	}
	got := history.Releases()
	want := []Release{
		{Version: "0.28.0", Date: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), Schema: 11},
		{Version: "0.29.0", Date: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Schema: 11},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("parseReleaseHistory = %+v, want %+v", got, want)
	}
	if none, err := ParseReleaseHistory(""); err != nil || len(none.Releases()) != 0 {
		t.Fatalf("ParseReleaseHistory(\"\") = %v, %v; want no releases", none, err)
	}
}

// A stamp that is not <version>:<YYYY-MM-DD>:<schema> entries is a broken
// producer, refused rather than read as some history.
func TestAMalformedReleaseHistoryStampIsRefused(t *testing.T) {
	t.Parallel()
	for _, stamp := range []string{"0.28.0", "0.28.0:2026-11-23", ":2026-11-23:11", "0.28.0:23 Nov:11", "0.28.0:2026-11-23:x", "0.28.0:2026-11-23:0", "0.28.0:2026-11-23:11:extra"} {
		if _, err := ParseReleaseHistory(stamp); err == nil || !strings.Contains(err.Error(), "<version>:<YYYY-MM-DD>:<schema>") {
			t.Errorf("ParseReleaseHistory(%q) = %v, want refused", stamp, err)
		}
	}
	for _, stamp := range []string{"x.y:2026-11-23:11", "1.0.0-rc1:2026-11-23:11", "0.29.0:2026-12-06:11,0.28.0:2026-11-23:11", "0.28.0:2026-11-23:11,0.28.0:2026-11-23:11"} {
		if _, err := ParseReleaseHistory(stamp); err == nil {
			t.Errorf("ParseReleaseHistory(%q) succeeded, want refused: a release version listed once each, oldest first", stamp)
		}
	}
}

// What FormatReleaseHistory writes ReadReleaseHistory reads back.
func TestAFormattedHistoryReadsBack(t *testing.T) {
	t.Parallel()
	releases := []Release{
		{Version: "0.28.0", Date: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), Schema: 11},
		{Version: "0.29.0", Date: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Schema: 12},
	}
	history, err := ParseReleaseHistory(FormatReleaseHistory(releases))
	got := history.Releases()
	if err != nil || len(got) != 2 || got[0] != releases[0] || got[1] != releases[1] {
		t.Fatalf("ParseReleaseHistory(FormatReleaseHistory) = %+v, %v; want %+v", got, err, releases)
	}
}
