package version

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// ReleaseHistory is every published release of lit the producer of this
// binary knew, as FormatReleaseHistory writes it: each release tag's version,
// the UTC day it was released (its tag's creation day), and the highest
// forward schema its
// registry carries, oldest first. A contract's minimum wait is counted on it.
// Empty when the producer read no release tag. See ReadReleaseHistory.
var ReleaseHistory string

// releaseTagPattern is scripts/release-tags.sh's RELEASE_TAG_ERE: a release
// tag is exactly vMAJOR.MINOR.PATCH with no leading zero in any part, the
// shape release-validate.yml cuts, so every release tag is valid semver.
// origin also carries v0.2.0.1-shaped tags, GitHub releases with no assets,
// and matching the shape exactly keeps them out.
//
// [LAW:one-source-of-truth] exception: release-tags.sh is the definition; Go
// cannot source it, so this is its one Go copy, read by internal/release's
// ParseTag and by the release history, and
// TestReleaseTagParsesExactlyTheReleaseTags (scripts/install_test.go) holds
// it to the same accept-set.
var releaseTagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// IsReleaseTag reports whether s is a release tag: vX.Y.Z exactly.
func IsReleaseTag(s string) bool { return releaseTagPattern.MatchString(s) }

// Release is one published release of lit: its version (the release tag
// without its v), the UTC day it was released, and the highest
// forward schema its registry carries.
type Release struct {
	Version string
	Date    time.Time
	Schema  int64
}

// History is a release history: release versions, each once, oldest first.
// [LAW:parse-dont-validate] ParseReleaseHistory is the only way to make a
// non-empty one, so holding a History is the proof of its order. The zero
// History is no release at all.
type History struct {
	releases []Release
}

// Releases is the history's releases, oldest first.
func (h History) Releases() []Release { return slices.Clone(h.releases) }

// String is the history as its stamp, FormatReleaseHistory's grammar.
func (h History) String() string { return FormatReleaseHistory(h.releases) }

// ReadReleaseHistory reads the ReleaseHistory stamp through
// ParseReleaseHistory. cmd/lit reads it once and hands it down on the run's
// facts.
func ReadReleaseHistory() (History, error) {
	return ParseReleaseHistory(ReleaseHistory)
}

// ParseReleaseHistory reads a release history stamp. An empty stamp (a bare
// `go build`, or a checkout with no release tag) is no release, so nothing
// decided on release history passes. Any other stamp that is not
// `<version>:<YYYY-MM-DD>:<schema>` entries joined by commas, each a release
// version listed once, oldest first, is a broken producer, reported rather
// than read as some history. [LAW:parse-dont-validate] [LAW:no-silent-failure]
func ParseReleaseHistory(stamp string) (History, error) {
	if stamp == "" {
		return History{}, nil
	}
	var releases []Release
	for _, entry := range strings.Split(stamp, ",") {
		release, err := parseRelease(entry)
		if err != nil {
			return History{}, err
		}
		if n := len(releases); n > 0 && semver.Compare("v"+releases[n-1].Version, "v"+release.Version) >= 0 {
			return History{}, fmt.Errorf("this lit was built with release history %q, which does not list its releases once each, oldest first", stamp)
		}
		releases = append(releases, release)
	}
	return History{releases: releases}, nil
}

// parseRelease reads one release history entry.
func parseRelease(entry string) (Release, error) {
	malformed := fmt.Errorf("this lit was built with release history entry %q, which is not <version>:<YYYY-MM-DD>:<schema> with a release version (X.Y.Z)", entry)
	parts := strings.Split(entry, ":")
	if len(parts) != 3 || !IsReleaseTag("v"+parts[0]) {
		return Release{}, malformed
	}
	date, err := time.Parse(time.DateOnly, parts[1])
	if err != nil {
		return Release{}, malformed
	}
	schema, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || schema < 1 {
		return Release{}, malformed
	}
	return Release{Version: parts[0], Date: date, Schema: schema}, nil
}

// FormatReleaseHistory is releases as the ReleaseHistory stamp, the grammar
// ParseReleaseHistory reads. [LAW:one-source-of-truth] the stamp's one
// writer, beside its one reader.
func FormatReleaseHistory(releases []Release) string {
	entries := make([]string, len(releases))
	for i, r := range releases {
		entries[i] = fmt.Sprintf("%s:%s:%d", r.Version, r.Date.Format(time.DateOnly), r.Schema)
	}
	return strings.Join(entries, ",")
}
