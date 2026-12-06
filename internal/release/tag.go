package release

import (
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/version"
)

// Tag is a release tag that has been parsed: holding a non-zero one is the
// proof that it names a release, so a manifest URL built from it is a single,
// safe path segment. The zero Tag names no release.
//
// [LAW:parse-dont-validate] ParseTag is the only way to make a non-zero Tag,
// whichever door the string arrives through — a user's --to or the release feed.
type Tag struct{ s string }

// ParseTag accepts s exactly when release-tags.sh calls it a release tag.
func ParseTag(s string) (Tag, error) {
	// The shape is version.IsReleaseTag's, the one Go copy of
	// scripts/release-tags.sh's RELEASE_TAG_ERE. origin also carries
	// v0.2.0.1-shaped tags, GitHub releases with no assets, and matching the
	// shape exactly keeps them from reaching a manifest download.
	if !version.IsReleaseTag(s) {
		return Tag{}, fmt.Errorf("%q is not a release tag (a release tag is vX.Y.Z with no leading zeros, e.g. v0.4.1)", s)
	}
	return Tag{s: s}, nil
}

// String returns the tag as published, v-prefixed: the URL path segment the
// release's assets live under.
func (t Tag) String() string { return t.s }
