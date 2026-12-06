// Command release-history prints the release history a lit build stamps into
// internal/version.ReleaseHistory (version.FormatReleaseHistory): for each
// release tag, oldest first, the tag's version, the UTC day the tag was
// made, and the highest forward migration its registry holds, read by
// tools/internal/releasetag, the reader the install guard uses. It reads the
// release tags on stdin, as scripts/release-tags.sh's release_tags selects
// and orders them, so the shape of a release tag has one definition.
// [LAW:one-source-of-truth]
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/version"
	"github.com/promptctl/links-issue-tracker/tools/internal/releasetag"
)

func main() {
	history, err := releaseHistory(os.Stdin, readRelease)
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-history: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(history)
}

// readRelease is the release tag names, read through git. A release's day is
// its tag's creation day: release-validate.yml publishes an annotated tag
// dated when it publishes, so a run re-triggered on an older commit is dated
// the day it released, not the day of the commit; a lightweight tag, as every
// release before annotated tags was cut, is dated by its commit.
func readRelease(tag string) (version.Release, error) {
	cmd := exec.Command("git", "for-each-ref", "--format=%(creatordate:format-local:%Y-%m-%d)", "refs/tags/"+tag)
	// The day is a UTC day, whatever zone this machine is in.
	cmd.Env = append(os.Environ(), "TZ=UTC")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return version.Release{}, fmt.Errorf("read the day of %s: %w", tag, err)
	}
	day, err := time.Parse(time.DateOnly, strings.TrimSpace(string(out)))
	if err != nil {
		return version.Release{}, fmt.Errorf("the day of %s: %w", tag, err)
	}
	schema, err := releasetag.SchemaMax(tag, os.Stderr)
	if err != nil {
		return version.Release{}, err
	}
	return version.Release{Version: strings.TrimPrefix(tag, "v"), Date: day, Schema: schema}, nil
}

// releaseHistory is the history of the release tags tags names, one per line,
// each read by read, in the stamp's grammar. It is read back through
// version.ParseReleaseHistory before it is printed, so a history the binary
// would refuse never reaches a build. [LAW:no-silent-failure]
func releaseHistory(tags io.Reader, read func(tag string) (version.Release, error)) (string, error) {
	var releases []version.Release
	scanner := bufio.NewScanner(tags)
	for scanner.Scan() {
		tag := strings.TrimSpace(scanner.Text())
		if tag == "" {
			continue
		}
		release, err := read(tag)
		if err != nil {
			return "", err
		}
		releases = append(releases, release)
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read the release tags: %w", err)
	}
	history, err := version.ParseReleaseHistory(version.FormatReleaseHistory(releases))
	if err != nil {
		return "", err
	}
	return history.String(), nil
}
