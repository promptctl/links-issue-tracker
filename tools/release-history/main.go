// Command release-history prints the release history a lit build stamps into
// internal/version.ReleaseHistory: one `<version>:<date>:<schema>` entry per
// release tag, comma-separated, oldest first. The version is the tag without
// its `v`, the date is the tagged commit's (YYYY-MM-DD, UTC), and the schema
// is the highest migration the tag's registry holds. It reads the release tags
// on stdin, as scripts/release-tags.sh's release_tags selects them, so the
// shape of a release tag has one definition. [LAW:one-source-of-truth]
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

func main() {
	history, err := releaseHistory(os.Stdin, gitOutput)
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-history: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(history)
}

// gitOutput is git's stdout for args, or why git failed.
func gitOutput(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	// The dates are UTC days, whatever zone this machine is in.
	cmd.Env = append(os.Environ(), "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// releaseHistory is the history of the release tags tags names, one per line,
// read through git.
func releaseHistory(tags io.Reader, git func(args ...string) (string, error)) (string, error) {
	var entries []string
	scanner := bufio.NewScanner(tags)
	for scanner.Scan() {
		tag := strings.TrimSpace(scanner.Text())
		if tag == "" {
			continue
		}
		date, err := git("log", "-1", "--format=%cd", "--date=format-local:%Y-%m-%d", tag)
		if err != nil {
			return "", err
		}
		files, err := git("ls-tree", "--name-only", tag+":internal/store/migrations")
		if err != nil {
			return "", err
		}
		registry, err := migrations.ParseRegistry(strings.Split(files, "\n"))
		if err != nil {
			return "", fmt.Errorf("the registry of %s: %w", tag, err)
		}
		entries = append(entries, fmt.Sprintf("%s:%s:%d", strings.TrimPrefix(tag, "v"), date, registry.MaxVersion()))
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read the release tags: %w", err)
	}
	return strings.Join(entries, ","), nil
}
