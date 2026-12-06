// schema-release-check refuses a source install of lit whose schema no
// published release supports. scripts/install.sh's source mode builds and runs
// it before building lit, passing the newest release tag in this checkout as
// its one argument: the empty string when the checkout has none.
//
// A tree is released when every migration it embeds is in the tag's
// internal/store/migrations under the same migrations.UpIdentity: the Ups that
// release's binary ran. This binary is built from the same tree as the lit
// about to be installed, so it embeds the same registry. Comparing Ups, not
// only the highest version, refuses a tree whose migration shares a version
// with the release's but not its Up SQL: a lit built from it would record that
// version for SQL no release ran. A Down fixed in place changes no Up, so it
// leaves its migration released.
//
// Every run prints one comparison line on stdout, whatever the verdict:
//
//	schema-release-check: tree=10 release_tag=v0.18.0 release_schema=9 verdict=refuse
//
// Exit codes: 0, install; 3, the tree carries a migration the newest release
// does not; 1, the tree cannot be shown released (no release tag, or the
// comparison could not be made). CI's install step accepts 3 and nothing else,
// because a merged migration leaves master ahead until its release is cut.
//
// With -released-schema, it instead prints the released-schema ceiling of this
// tree against the tag and nothing else (printReleasedSchema): the number every
// from-source build stamps into internal/version.ReleasedSchema
// (scripts/version-ldflags.sh). An empty tag prints 0: with no release known,
// no schema is released. It exits 1 when the comparison cannot be made.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/tools/internal/releasetag"
)

const (
	exitInstall   = 0
	exitUnknown   = 1
	exitTreeAhead = 3
	latestRelease = "scripts/install.sh --latest-release"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-released-schema" {
		os.Exit(printReleasedSchema(os.Args[2], os.Stdout, os.Stderr))
	}
	if len(os.Args) == 3 && os.Args[1] == "-schema-max" {
		os.Exit(printSchemaMax(os.Args[2], os.Stdout, os.Stderr))
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: schema-release-check <newest release tag, or \"\" when there is none>")
		os.Exit(exitUnknown)
	}
	os.Exit(run(os.Args[1], os.Stdout, os.Stderr))
}

// outcome is one run's comparison and verdict. A value the run could not
// establish reads "none" (there is no release tag) or "unknown" (reading it
// failed), so the comparison line always carries all three.
type outcome struct {
	tree, tag, schema string
	exit              int
	refusal           string // stderr text; empty exactly when exit is exitInstall
}

// run prints the comparison on stdout every time, then any refusal on stderr.
// [LAW:nothing-unseen] a passing install shows the comparison it passed.
func run(tag string, stdout, stderr io.Writer) int {
	o := compare(tag, stderr)
	verdict := "install"
	if o.exit != exitInstall {
		verdict = "refuse"
	}
	fmt.Fprintf(stdout, "schema-release-check: tree=%s release_tag=%s release_schema=%s verdict=%s\n", o.tree, o.tag, o.schema, verdict)
	fmt.Fprint(stderr, o.refusal)
	return o.exit
}

func compare(tag string, stderr io.Writer) outcome {
	embedded, err := migrations.Embedded()
	if err != nil {
		return outcome{tree: "unknown", tag: or(tag, "none"), schema: "unknown", exit: exitUnknown,
			refusal: fmt.Sprintf("error: schema-release-check: %v\n", err)}
	}
	tree := embedded.MaxVersion()
	if tag == "" {
		return outcome{tree: fmt.Sprint(tree), tag: "none", schema: "none", exit: exitUnknown,
			refusal: fmt.Sprintf("error: this checkout has no release tag (vX.Y.Z), so nothing shows its schema (%d) is released; lit was not installed.\n"+
				"       In a git clone, fetch the release tags (git fetch origin --tags); or install a release: %s\n", tree, latestRelease)}
	}
	released, unreleased, err := releaseSchema(tag, embedded, stderr)
	if err != nil {
		return outcome{tree: fmt.Sprint(tree), tag: tag, schema: "unknown", exit: exitUnknown,
			refusal: fmt.Sprintf("error: schema-release-check: %v\n", err)}
	}
	o := outcome{tree: fmt.Sprint(tree), tag: tag, schema: fmt.Sprint(released), exit: exitInstall}
	if len(unreleased) > 0 {
		o.exit = exitTreeAhead
		o.refusal = fmt.Sprintf("error: this tree's migrations reach schema %d, and the newest release, %s, supports schema %d at most.\n"+
			"       %s does not carry these migrations as this tree has them: %s.\n"+
			"       A lit built from this tree would migrate a workspace to a schema no release supports, so it was not installed.\n"+
			"       Install a release: %s\n", tree, tag, released, tag, strings.Join(unreleased, ", "), latestRelease)
	}
	return o
}

// printReleasedSchema prints the released-schema ceiling of this tree against
// tag: the highest version N such that every migration this tree carries at or
// below N is in tag's registry with the same Up, and N is no higher than tag's own
// highest. A migration edited, or re-added, under a released number lowers the
// ceiling below that number. No tag is ceiling 0.
// [LAW:one-source-of-truth] it reads the install guard's own comparison
// (releaseSchema), so the guard and the ceiling cannot disagree about what is
// released.
func printReleasedSchema(tag string, stdout, stderr io.Writer) int {
	if tag == "" {
		fmt.Fprintln(stdout, 0)
		return exitInstall
	}
	ceiling, err := releasedCeiling(tag, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: schema-release-check: %v\n", err)
		return exitUnknown
	}
	fmt.Fprintln(stdout, ceiling)
	return exitInstall
}

// printSchemaMax prints the highest migration version in a registry: this
// tree's embedded one for an empty tag, else tag's, each read through
// migrations.ParseRegistry, so a registry the runner would refuse is refused
// here too (scripts/cross-version-check.sh). It exits 1 when it cannot read one.
func printSchemaMax(tag string, stdout, stderr io.Writer) int {
	max, err := schemaMax(tag, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: schema-release-check: %v\n", err)
		return exitUnknown
	}
	fmt.Fprintln(stdout, max)
	return exitInstall
}

func schemaMax(tag string, stderr io.Writer) (int64, error) {
	if tag == "" {
		embedded, err := migrations.Embedded()
		if err != nil {
			return 0, err
		}
		return embedded.MaxVersion(), nil
	}
	release, err := releasetag.Ups(tag, stderr)
	if err != nil {
		return 0, err
	}
	registry, err := releasetag.Registry(tag, release)
	if err != nil {
		return 0, err
	}
	return registry.MaxVersion(), nil
}

// releasedCeiling is printReleasedSchema's number.
func releasedCeiling(tag string, stderr io.Writer) (int64, error) {
	embedded, err := migrations.Embedded()
	if err != nil {
		return 0, err
	}
	ceiling, unreleased, err := releaseSchema(tag, embedded, stderr)
	if err != nil {
		return 0, err
	}
	for _, name := range unreleased {
		version, ok := migrations.ParseVersion(name)
		if !ok {
			return 0, fmt.Errorf("embedded migration %s has no version", name)
		}
		ceiling = min(ceiling, version-1)
	}
	return ceiling, nil
}

func or(s, empty string) string {
	if s == "" {
		return empty
	}
	return s
}

// releaseSchema is the highest migration version in tag's registry, and the
// migrations this tree embeds that tag's registry does not hold with the same Up.
func releaseSchema(tag string, embedded migrations.Registry, stderr io.Writer) (int64, []string, error) {
	release, err := releasetag.Ups(tag, stderr)
	if err != nil {
		return 0, nil, err
	}
	registry, err := releasetag.Registry(tag, release)
	if err != nil {
		return 0, nil, err
	}
	tree, err := treeUps(embedded)
	if err != nil {
		return 0, nil, err
	}
	return registry.MaxVersion(), unreleasedMigrations(tree, release), nil
}

// treeUps is the UpIdentity of every migration this binary embeds.
func treeUps(embedded migrations.Registry) (releasetag.UpIDs, error) {
	ups := releasetag.UpIDs{}
	for _, m := range embedded.Migrations() {
		content, err := migrations.FS.ReadFile(m.Name)
		if err != nil {
			return nil, fmt.Errorf("read embedded migration %s: %w", m.Name, err)
		}
		ups[m.Name] = migrations.UpIdentity(content)
	}
	return ups, nil
}

// unreleasedMigrations is every tree migration the release lacks or holds a
// different Up for, in name order. Empty exactly when the release carries
// the whole tree's registry, which bounds the tree's schema by the release's.
func unreleasedMigrations(tree, release releasetag.UpIDs) []string {
	var unreleased []string
	for name, id := range tree {
		if release[name] != id {
			unreleased = append(unreleased, name)
		}
	}
	slices.Sort(unreleased)
	return unreleased
}
