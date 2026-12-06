package version

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// repoFile reads a path relative to the repository root. Tests run with cwd set
// to the package directory, so the root is two levels up.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(repoPath(rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// repoPath joins elems onto the repository root.
func repoPath(elems ...string) string {
	return filepath.Join(append([]string{"..", ".."}, elems...)...)
}

// exportedNames returns the variable names carried on a shell script's `export`
// statements.
//
// The membership question has to be asked of the statement, never of the file.
// scripts/version-ldflags.sh contains the word "export" and the word
// "LIT_BUILD_ORIGIN" whichever way it is written — the first on the line
// exporting Commit and Date, the second on its own assignment — so a pair of
// substring tests over the file body is true even when the export line has
// dropped the variable entirely, which is precisely the regression worth
// catching. Parsing returns the set the caller actually needs, leaving no way
// to satisfy the check except by exporting. [LAW:parse-dont-validate]
//
// Membership rather than a match on the literal `export A B C` line, because
// the contract is that the variable leaves the script, not the order the three
// names are written in. [LAW:behavior-not-structure]
func exportedNames(script string) map[string]bool {
	names := map[string]bool{}
	for _, line := range strings.Split(script, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "export" {
			continue
		}
		// `export FOO=bar` names FOO just as `export FOO` does.
		for _, field := range fields[1:] {
			names[strings.SplitN(field, "=", 2)[0]] = true
		}
	}
	return names
}

// TestEveryProducerStampsOrigin is the machine-checked half of the contract the
// var block above declines to recite: the link-time variables have exactly
// three writers, and every one of them stamps Origin. Version is the single
// field a writer may withhold, and the asymmetry is
// TestOnlyTheJustfileOmitsVersion's to own.
//
// A producer that forgets Origin makes a binary that presents itself as a
// release because nothing said otherwise: the surfaces that key on provenance go
// quiet on the only binary anyone runs, and every test still passes. That
// failure is invisible from inside Go, so it is checked here, against the
// producers themselves.
func TestEveryProducerStampsOrigin(t *testing.T) {
	t.Parallel()

	// The two from-source entrypoints do not spell the value themselves; they
	// carry it from the one shared script, which is what keeps them from
	// drifting apart the way an inline copy in each could.
	ldflags := repoFile(t, "scripts/version-ldflags.sh")
	if !strings.Contains(ldflags, `LIT_BUILD_ORIGIN="`+OriginSource+`"`) {
		t.Errorf("scripts/version-ldflags.sh does not set LIT_BUILD_ORIGIN to %q", OriginSource)
	}
	exported := exportedNames(ldflags)
	for _, name := range []string{"LIT_BUILD_COMMIT", "LIT_BUILD_DATE", "LIT_BUILD_ORIGIN"} {
		if !exported[name] {
			t.Errorf("scripts/version-ldflags.sh assigns but never exports %s, so neither caller would receive it", name)
		}
	}

	for _, site := range []struct{ file, want string }{
		{"Justfile", "${pkg}.Origin=${LIT_BUILD_ORIGIN}"},
		{"scripts/install.sh", "${pkg}.Origin=${LIT_BUILD_ORIGIN}"},
	} {
		if got := repoFile(t, site.file); !strings.Contains(got, site.want) {
			t.Errorf("%s does not pass %s to the linker — a binary it builds would carry no provenance and read as a release", site.file, site.want)
		}
	}

	// goreleaser is the only producer allowed to stamp "release", and it states
	// the value literally rather than from a template: the fact recorded is
	// about the producer, not about any particular build of it.
	const releaseStamp = "internal/version.Origin=" + OriginRelease
	if got := repoFile(t, ".goreleaser.yml"); !strings.Contains(got, releaseStamp) {
		t.Errorf(".goreleaser.yml does not stamp %s — released binaries would read as source builds and warn about their own age", releaseStamp)
	}
}

// TestOnlyTheJustfileOmitsVersion pins the omission the IsDev discriminator is
// built on. `just build` deliberately does not stamp Version; that is what
// leaves internal/version.Version empty, and so IsDev true: `lit version`
// reports the binary as a dev build, and `lit upgrade` never calls it already
// current. The other two producers must stamp it — scripts/install.sh from
// `git describe`, goreleaser from the tag — so their binaries carry a version
// `lit upgrade` can compare against the latest release.
//
// Both halves are asserted because only one of them is the interesting failure
// today and either is fatal. An edit adding -X .../version.Version=… to the
// build recipe would flip every `just build` binary out of dev mode; an edit
// dropping it from install.sh would put every installed binary INTO dev mode,
// where `lit upgrade` reinstalls over it on every run. A test that checked
// only the omission would pass through the second one unchanged.
func TestOnlyTheJustfileOmitsVersion(t *testing.T) {
	t.Parallel()

	// Matched in both spellings a producer could use: the recipes build the
	// flag from a ${pkg} variable, goreleaser writes the import path out.
	justfile := repoFile(t, "Justfile")
	for _, form := range []string{"${pkg}.Version=", "internal/version.Version="} {
		if strings.Contains(justfile, form) {
			t.Errorf("the Justfile stamps %s — `just build` would stop being IsDev, and `lit version` would stop reporting a local build as one", form)
		}
	}

	for _, site := range []struct{ file, want string }{
		{"scripts/install.sh", "${pkg}.Version="},
		{".goreleaser.yml", "internal/version.Version="},
	} {
		if !strings.Contains(repoFile(t, site.file), site.want) {
			t.Errorf("%s no longer stamps %s — the binaries it produces would read as dev builds, and `lit upgrade` would reinstall over them on every run", site.file, site.want)
		}
	}
}

// TestOnlyGoreleaserClaimsReleaseProvenance pins the asymmetry that makes the
// default safe. Exactly one producer may say "release"; everything else — the
// from-source entrypoints, and any build that stamps nothing at all — must land
// on the side that reports its age, because an unknown producer is a binary
// nobody can vouch for and silence is the wrong answer for it.
//
// The one exception is scripts/cross-version-check.sh: it builds a release
// stand-in into a temporary directory it removes on exit, to step a store down
// and raise it back as a release would. The non-Go build sites (the Justfile,
// scripts/, .github/, tools/ and build/) are scanned, so a further claimant
// there fails here.
func TestOnlyGoreleaserClaimsReleaseProvenance(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"scripts/cross-version-check.sh": true}
	sites := []string{"Justfile"}
	for _, dir := range []string{"scripts", ".github", "tools", "build"} {
		err := filepath.WalkDir(repoPath(dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(repoPath(), path)
			sites = append(sites, filepath.ToSlash(rel))
			return err
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	for _, rel := range sites {
		if !allowed[rel] && strings.Contains(repoFile(t, rel), ".Origin="+OriginRelease) {
			t.Errorf("%s stamps Origin=%s — only goreleaser, and the cross-version check's throwaway build, may claim release provenance", rel, OriginRelease)
		}
	}
	if !strings.Contains(repoFile(t, "scripts/cross-version-check.sh"), ".Origin="+OriginRelease) {
		t.Error("scripts/cross-version-check.sh no longer stamps release provenance; drop its exception here")
	}
}

// TestEveryProducerStampsTheReleasedSchema pins the released-schema ceiling at
// every producer. A producer that forgets it builds a lit with ceiling 0, which
// migrates no existing workspace and pushes nothing; one that stamped the
// tree's own schema would let an unreleased migration reach a real workspace.
// The from-source producers carry the number the one shared script reads from
// the newest release tag; goreleaser states that a release's schema is its own.
func TestEveryProducerStampsTheReleasedSchema(t *testing.T) {
	t.Parallel()

	ldflags := repoFile(t, "scripts/version-ldflags.sh")
	if !strings.Contains(ldflags, "tools/schema-release-check -released-schema") {
		t.Error("scripts/version-ldflags.sh does not read LIT_BUILD_RELEASED_SCHEMA from tools/schema-release-check -released-schema")
	}
	if !strings.Contains(ldflags, `LIT_BUILD_RELEASED_SCHEMA="${_lit_released}@${_lit_newest_tag:-`+releasedLabelNoTag+`}"`) {
		t.Errorf("scripts/version-ldflags.sh does not stamp <version>@<tag>, or @%s with no tag — the ceiling's source would be lost", releasedLabelNoTag)
	}
	// A tree with no .git of its own reads no tags, as install.sh's guard
	// reads none, so a tarball inside another repo cannot borrow its tags.
	if !strings.Contains(ldflags, `if [ -e "$_lit_root/.git" ]; then`) {
		t.Error("scripts/version-ldflags.sh reads release tags without checking the checkout has its own .git")
	}
	if !exportedNames(ldflags)["LIT_BUILD_RELEASED_SCHEMA"] {
		t.Error("scripts/version-ldflags.sh never exports LIT_BUILD_RELEASED_SCHEMA, so neither caller would receive it")
	}
	for _, file := range []string{"Justfile", "scripts/install.sh"} {
		if !strings.Contains(repoFile(t, file), "${pkg}.ReleasedSchema=${LIT_BUILD_RELEASED_SCHEMA}") {
			t.Errorf("%s does not pass ${pkg}.ReleasedSchema=${LIT_BUILD_RELEASED_SCHEMA} to the linker — a lit it builds would have released-schema ceiling 0", file)
		}
	}
	// Only a real release claims its own schema; a snapshot is stamped 0.
	const releaseStamp = "internal/version.ReleasedSchema={{ if .IsSnapshot }}0@" + releasedLabelSnapshot + "{{ else }}" + ReleasedSchemaCarried + "{{ end }}"
	if !strings.Contains(repoFile(t, ".goreleaser.yml"), releaseStamp) {
		t.Errorf(".goreleaser.yml does not stamp %s — released binaries would refuse every migration and push, or snapshots would claim to be releases", releaseStamp)
	}
}

// TestNoCIJobWritesToTheTracker pins the owner's ruling that CI holds no
// write access to the lit backlog. The backlog is the refs/dolt/data ref of
// this repository, so any job holding a contents write grant can push it,
// whatever it runs: every workflow declares its top-level permissions, none of
// them writes contents, and the one job that may is release-validate.yml's
// publish job, which creates the release tag. A token from any other secret
// would need no grant, so no file under .github reads a secret but the
// workflow's own GITHUB_TOKEN, and none names the ways lit writes a remote
// store. A scheduled job that held the grant once migrated the shared store to
// a schema no release carries.
func TestNoCIJobWritesToTheTracker(t *testing.T) {
	t.Parallel()
	const publisherFile, publisherJob = "release-validate.yml", "publish"
	dir := repoPath(".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	type permissioned struct {
		Permissions any `yaml:"permissions"`
	}
	var workflow struct {
		Permissions any                     `yaml:"permissions"`
		Jobs        map[string]permissioned `yaml:"jobs"`
	}
	writesContents := func(p any) bool {
		switch v := p.(type) {
		case string:
			return v == "write-all"
		case map[string]any:
			return v["contents"] == "write"
		}
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		workflow.Permissions, workflow.Jobs = nil, nil
		if err := yaml.Unmarshal(b, &workflow); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if workflow.Permissions == nil {
			t.Errorf("%s declares no top-level permissions, so its jobs get the repository's default token", name)
		} else if writesContents(workflow.Permissions) {
			t.Errorf("%s grants contents write to every job", name)
		}
		for job, j := range workflow.Jobs {
			if writesContents(j.Permissions) && (name != publisherFile || job != publisherJob) {
				t.Errorf("%s job %s grants contents write — CI never writes to the lit tracker", name, job)
			}
		}
	}
	pushes := regexp.MustCompile(`sync\s+push|refs/dolt|report-to-lit`)
	secret := regexp.MustCompile(`secrets\.([A-Za-z0-9_]+)`)
	called := regexp.MustCompile(`scripts/[A-Za-z0-9_.-]+\.sh`)
	scripts := map[string]bool{}
	err = filepath.WalkDir(repoPath(".github"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range called.FindAll(b, -1) {
			scripts[string(m)] = true
		}
		if m := pushes.Find(b); m != nil {
			t.Errorf("%s contains %q — CI never writes to the lit tracker", path, m)
		}
		for _, m := range secret.FindAllSubmatch(b, -1) {
			if string(m[1]) != "GITHUB_TOKEN" {
				t.Errorf("%s reads secret %s — CI's only credential is its GITHUB_TOKEN, whose grant this test bounds", path, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A script a workflow runs is CI too. The cross-version check is the one
	// that writes a remote, and every line of it that does runs through
	// fenced, which refuses any origin but the script's throwaway remote. A
	// write is a command, so a line is judged by what the shell runs of it:
	// not its comment, and not a single-quoted string it hands printf or jq
	// as data (dataPrograms), which names refs and events it reads.
	const crossVersion = "scripts/cross-version-check.sh"
	writesRemote := regexp.MustCompile(`sync\s+push|refs/dolt|report-to-lit|git\s+push|--remote`)
	for rel := range scripts {
		body := repoFile(t, rel)
		if rel != crossVersion {
			if m := pushes.FindString(body); m != "" {
				t.Errorf("%s, which CI runs, contains %q — CI never writes to the lit tracker", rel, m)
			}
			continue
		}
		if !strings.Contains(body, `[ "$(git remote get-url origin)" = "$work/remote.git" ] ||`) {
			t.Errorf("%s no longer defines fenced over its throwaway remote", rel)
		}
		lines := strings.Split(body, "\n")
		runs, err := shellRuns(body)
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		for i, run := range runs {
			code := strings.TrimSpace(run)
			if !writesRemote.MatchString(code) {
				continue
			}
			if !strings.HasPrefix(code, "fenced ") {
				t.Errorf("%s:%d writes a remote outside fenced: %s", rel, i+1, strings.TrimSpace(lines[i]))
			}
		}
	}
}

// dataPrograms are the commands whose single-quoted arguments are data to
// them, a format or a program in their own language, never shell: the refs
// and events those name are read, not written. A single-quoted argument of
// any other command is kept, since bash -c, eval or ssh runs it as shell.
var dataPrograms = map[string]bool{"printf": true, "jq": true}

// shellRuns is a shell script's text line by line with what the shell itself
// does not run taken out: each comment, and the contents of each
// single-quoted argument of a dataPrograms command. Quoting carries across
// lines, as a single-quoted program can span several, and a command
// substitution quotes afresh inside double quotes. A backslash-newline joins
// its line to the next, whose run holds the whole command; any other
// backslash outside single quotes escapes the character after it. A "#"
// starts a comment only where a word starts: after a blank or an operator
// character. A command starts at a line, after ; & | or (, and inside $( ).
// A here-document's body or a backtick substitution is text this reader
// cannot tell apart from code, and a script that ends inside a quote or a
// substitution was not followed; each is an error rather than lines read
// wrong.
func shellRuns(body string) ([]string, error) {
	// A frame is one quoting context: the script's own, a double-quoted
	// string, or a command substitution, with the parentheses opened in it
	// and where in the run its current command starts.
	type frame struct {
		double   bool
		parens   int
		cmdStart int
	}
	stack := []frame{{}}
	var runs []string
	var run strings.Builder
	single, data, comment, wordStart := false, false, false, true
	for i := 0; i < len(body); i++ {
		c := body[i]
		top := &stack[len(stack)-1]
		switch {
		case c == '\n':
			runs = append(runs, run.String())
			run.Reset()
			comment = false
			for f := range stack {
				stack[f].cmdStart = 0
			}
		case comment:
		case single:
			if c == '\'' {
				single = false
			}
			if c == '\'' || !data {
				run.WriteByte(c)
			}
		case c == '\\' && i+1 < len(body) && body[i+1] == '\n':
			runs = append(runs, "")
			run.WriteByte(' ')
			i++
		case c == '\\' && i+1 < len(body):
			run.WriteString(body[i : i+2])
			i++
		case c == '`':
			return nil, fmt.Errorf("line %d holds a backtick substitution, which this reader does not follow", len(runs)+1)
		case c == '$' && i+1 < len(body) && body[i+1] == '(':
			run.WriteString("$(")
			stack = append(stack, frame{cmdStart: run.Len()})
			i++
		case top.double:
			if c == '"' {
				stack = stack[:len(stack)-1]
			}
			run.WriteByte(c)
		case strings.HasPrefix(body[i:], "<<<"):
			run.WriteString("<<<")
			i += 2
		case strings.HasPrefix(body[i:], "<<"):
			return nil, fmt.Errorf("line %d opens a here-document, whose body this reader does not follow", len(runs)+1)
		case c == '#' && wordStart:
			comment = true
		case c == '\'':
			command := strings.Fields(run.String()[top.cmdStart:])
			single, data = true, len(command) > 0 && dataPrograms[command[0]]
			run.WriteByte(c)
		case c == '"':
			stack = append(stack, frame{double: true})
			run.WriteByte(c)
		case c == ';' || c == '&' || c == '|' || c == '(':
			if c == '(' {
				top.parens++
			}
			run.WriteByte(c)
			top.cmdStart = run.Len()
		case c == ')' && top.parens > 0:
			top.parens--
			run.WriteByte(c)
		case c == ')' && len(stack) > 1:
			stack = stack[:len(stack)-1]
			run.WriteByte(c)
		default:
			run.WriteByte(c)
		}
		wordStart = strings.IndexByte(" \t\n;&|()<>", c) >= 0
	}
	if single || len(stack) != 1 {
		return nil, fmt.Errorf("the script ends inside a quote or a command substitution (single quote open: %v, contexts open: %d)", single, len(stack)-1)
	}
	return append(runs, run.String()), nil
}

// shellRuns keeps what the shell runs of each line and drops what it does not:
// comments, and the contents of a single-quoted argument printf or jq reads as
// data, across lines and inside a command substitution within double quotes.
// A single-quoted argument any other command takes is kept, since it may run
// as shell. What it cannot follow is an error.
func TestShellRunsKeepsWhatTheShellRuns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, script string
		want         []string
	}{
		{"a comment", "a # sync push\nb", []string{"a ", "b"}},
		{"a comment after an operator", "a;# sync push", []string{"a;"}},
		{"a hash inside a word", "a#b", []string{"a#b"}},
		{"a jq program across lines", "jq 'x\nsync push' f", []string{"jq '", "' f"}},
		{"a jq program after a pipe", "x | jq '.sync push'", []string{"x | jq ''"}},
		{"a printf format in a substitution in double quotes", `v="$(printf '%s' sync push)" # c`, []string{`v="$(printf '' sync push)" `}},
		{"a command a shell runs", "bash -c 'git push origin HEAD'", []string{"bash -c 'git push origin HEAD'"}},
		{"a here-string", "cat <<< 'sync push'", []string{"cat <<< 'sync push'"}},
		{"a heredoc marker in double quotes", `echo "a<<b"`, []string{`echo "a<<b"`}},
		{"a continued command", "lit sync \\\n  push", []string{"", "lit sync    push"}},
	} {
		got, err := shellRuns(c.script)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: shellRuns(%q) = (%q, %v), want %q", c.name, c.script, got, err, c.want)
		}
	}
	for _, script := range []string{"cat <<EOF\nit's\nEOF\nsync push\n: isn't", "echo `git push`", "echo 'open", `echo "$(cat`} {
		if got, err := shellRuns(script); err == nil {
			t.Errorf("shellRuns(%q) = %q, want an error", script, got)
		}
	}
}

// TestSchemaCeilingReadsTheStamp pins the stamp's grammar and the
// source each form names: unstamped fails closed at 0, the release stamp is
// the carried schema, "<version>@<label>" is that version from the tag (or the
// snapshot, or no tag) the label names, and anything else is a broken
// producer.
func TestSchemaCeilingReadsTheStamp(t *testing.T) {
	saved := ReleasedSchema
	t.Cleanup(func() { ReleasedSchema = saved })
	carried, err := CarriedSchemaSupport()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		stamp  string
		want   int64
		source string
		ok     bool
	}{
		{"", 0, "without a released-schema stamp", true},
		{ReleasedSchemaCarried, carried.Max, "is a release", true},
		{"11@v0.24.0", 11, "release tag v0.24.0", true},
		{"0@none", 0, "had no release tag", true},
		{"0@snapshot", 0, "snapshot build", true},
		{"11", 0, "", false},
		{"11@", 0, "", false},
		{"-1@v0.1.0", 0, "", false},
		{"v11@v0.1.0", 0, "", false},
	} {
		ReleasedSchema = tc.stamp
		got, err := ReadReleasedSchemaCeiling()
		if (err == nil) != tc.ok || got.Max != tc.want || !strings.Contains(got.Source, tc.source) {
			t.Errorf("ReadReleasedSchemaCeiling() with stamp %q = %+v, %v; want max %d naming %q, ok=%v", tc.stamp, got, err, tc.want, tc.source, tc.ok)
		}
	}
}

// TestEveryProducerStampsReleaseHistory holds every producer to stamping
// ReleaseHistory. A binary built without it reads no release, so every
// contract it carries waits on "0 releases" forever with nothing saying a
// stamp was missing: the failure is invisible from inside Go, so it is
// checked here, against the producers. A release must refuse to build
// without the history its workflow hands it, so goreleaser reads the
// variable through `.Env`, which fails on an unset key.
func TestEveryProducerStampsReleaseHistory(t *testing.T) {
	t.Parallel()
	if !exportedNames(repoFile(t, "scripts/version-ldflags.sh"))["LIT_BUILD_RELEASE_HISTORY"] {
		t.Error("scripts/version-ldflags.sh never exports LIT_BUILD_RELEASE_HISTORY, so neither from-source caller would receive it")
	}
	for _, site := range []struct{ file, want string }{
		{"Justfile", "${pkg}.ReleaseHistory=${LIT_BUILD_RELEASE_HISTORY}"},
		{"scripts/install.sh", "${pkg}.ReleaseHistory=${LIT_BUILD_RELEASE_HISTORY}"},
		{".goreleaser.yml", "{{ else }}{{ .Env.LIT_RELEASE_HISTORY }}{{ end }}"},
		{".github/workflows/release-validate.yml", `-e LIT_RELEASE_HISTORY="$LIT_RELEASE_HISTORY"`},
	} {
		if !strings.Contains(repoFile(t, site.file), site.want) {
			t.Errorf("%s does not carry %s; a binary it builds would hold every contract on a release history it was never given", site.file, site.want)
		}
	}
}
