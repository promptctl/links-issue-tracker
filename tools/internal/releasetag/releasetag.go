// Package releasetag reads a release tag's migration registry out of git:
// the one reader tools/schema-release-check (the install guard and the
// released-schema ceiling) and tools/release-history (the release history a
// build stamps) ask a tag's schema of. [LAW:one-source-of-truth]
package releasetag

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
)

// RegistryInTree is the migration registry's directory in the repository.
const RegistryInTree = "internal/store/migrations/"

// SchemaMax is the highest forward migration tag's registry holds, read
// through migrations.ParseRegistry, so a registry the runner would refuse is
// refused here too.
func SchemaMax(tag string, stderr io.Writer) (int64, error) {
	ups, err := Ups(tag, stderr)
	if err != nil {
		return 0, err
	}
	registry, err := Registry(tag, ups)
	if err != nil {
		return 0, err
	}
	return registry.MaxVersion(), nil
}

// Ups is the UpIdentity of every migration file in tag's registry.
func Ups(tag string, stderr io.Writer) (UpIDs, error) {
	var out bytes.Buffer
	cmd := exec.Command("git", "ls-tree", "-z", "refs/tags/"+tag, "--", RegistryInTree)
	cmd.Stdout, cmd.Stderr = &out, stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", RegistryInTree, tag, err)
	}
	blobs, err := parseLsTree(out.String())
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", RegistryInTree, tag, err)
	}
	ups := UpIDs{}
	for name, blob := range blobs {
		var content bytes.Buffer
		cmd := exec.Command("git", "cat-file", "blob", blob)
		cmd.Stdout, cmd.Stderr = &content, stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("read %s at %s: %w", name, tag, err)
		}
		ups[name] = migrations.UpIdentity(content.Bytes())
	}
	return ups, nil
}

// Registry reads release's file names by the rule the runner reads
// its own: migrations.ParseRegistry. [LAW:one-source-of-truth]
func Registry(tag string, release UpIDs) (migrations.Registry, error) {
	registry, err := migrations.ParseRegistry(slices.Collect(maps.Keys(release)))
	if err != nil {
		return migrations.Registry{}, fmt.Errorf("%s at %s: %w", RegistryInTree, tag, err)
	}
	return registry, nil
}

// UpIDs maps a migration file's name to its migrations.UpIdentity.
type UpIDs map[string]string

// parseLsTree reads `git ls-tree -z` output, NUL-terminated
// "<mode> <type> <id>\t<path>" entries, into each file's blob id.
func parseLsTree(out string) (map[string]string, error) {
	ids := map[string]string{}
	for _, entry := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, file, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("unreadable git ls-tree entry %q", entry)
		}
		ids[path.Base(file)] = fields[2]
	}
	return ids, nil
}
