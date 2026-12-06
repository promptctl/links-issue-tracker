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
	got, err := parseReleaseHistory("0.28.0:2026-11-23:11,0.29.0:2026-12-06:11")
	if err != nil {
		t.Fatal(err)
	}
	want := []Release{
		{Version: "0.28.0", Date: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), Schema: 11},
		{Version: "0.29.0", Date: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), Schema: 11},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("parseReleaseHistory = %+v, want %+v", got, want)
	}
	if none, err := parseReleaseHistory(""); err != nil || len(none) != 0 {
		t.Fatalf("parseReleaseHistory(\"\") = %v, %v; want no releases", none, err)
	}
}

// A stamp that is not <version>:<YYYY-MM-DD>:<schema> entries is a broken
// producer, refused rather than read as some history.
func TestAMalformedReleaseHistoryStampIsRefused(t *testing.T) {
	t.Parallel()
	for _, stamp := range []string{"0.28.0", "0.28.0:2026-11-23", ":2026-11-23:11", "0.28.0:23 Nov:11", "0.28.0:2026-11-23:x", "0.28.0:2026-11-23:0", "0.28.0:2026-11-23:11:extra"} {
		if _, err := parseReleaseHistory(stamp); err == nil || !strings.Contains(err.Error(), "<version>:<YYYY-MM-DD>:<schema>") {
			t.Errorf("parseReleaseHistory(%q) = %v, want refused", stamp, err)
		}
	}
}
