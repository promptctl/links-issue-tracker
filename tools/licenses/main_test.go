package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// litPkg is the actual package the release binary builds, referenced by its
// full import path (not "./cmd/lit") so `go list -deps` resolves it
// regardless of the test binary's working directory.
const litPkg = "github.com/promptctl/links-issue-tracker/cmd/lit"

// realInventory memoizes the one buildEntries(litPkg) run the whole test
// binary shares — a `go list -deps` plus ~150 license classifications, ~2s of
// deterministic work that each test needing it would otherwise redo on
// identical input.
// [LAW:one-source-of-truth] every consumer reads the same single-enforcer
// pipeline's output.
var realInventory struct {
	once    sync.Once
	entries []Entry
	err     error
}

// realEntries hands a test the real release package's inventory, built once
// per test binary. Each caller gets its own clone (Entry holds only value
// fields), so a test that splices synthetic entries in — the policy gate's
// rejection table does — cannot leak them into a sibling's copy. A failed
// build still fails every consumer loudly. [LAW:no-silent-failure]
//
// Tests whose subject is the building itself — run()'s orchestration, the
// lying-native-record refusal — keep their own direct calls: memoizing those
// would test the cache, not the pipeline.
func realEntries(t *testing.T) []Entry {
	t.Helper()
	realInventory.once.Do(func() {
		realInventory.entries, realInventory.err = buildEntries(litPkg)
	})
	if realInventory.err != nil {
		t.Fatalf("buildEntries(%s): %v", litPkg, realInventory.err)
	}
	return slices.Clone(realInventory.entries)
}

// TestEndToEndAgainstLitCoversDolt: build the real inventory for the real
// release package, and confirm the bundle carries the full license text of a
// known linked dependency (github.com/dolthub/dolt) and the report classifies
// it correctly. It goes through buildEntries — the same pipeline run() uses —
// so it asserts against production's inventory, not a copy.
// [LAW:single-enforcer]
func TestEndToEndAgainstLitCoversDolt(t *testing.T) {
	t.Parallel()
	entries := realEntries(t)

	var doltEntry *Entry
	for i := range entries {
		if entries[i].Module.Path == "github.com/dolthub/dolt/go" {
			doltEntry = &entries[i]
		}
	}

	if doltEntry == nil {
		t.Fatalf("github.com/dolthub/dolt/go not found among %d linked modules", len(entries))
	}
	if doltEntry.LicenseName != "Apache-2.0" {
		t.Errorf("dolt classified as %q, want Apache-2.0", doltEntry.LicenseName)
	}
	if !strings.Contains(doltEntry.Text, "Apache License") {
		t.Errorf("dolt's bundled text doesn't contain the Apache License header:\n%s", doltEntry.Text)
	}

	var bundle, report strings.Builder
	if err := WriteBundle(&bundle, entries); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	if err := WriteReport(&report, entries); err != nil {
		t.Fatalf("WriteReport: %v", err)
	}
	if !strings.Contains(bundle.String(), "github.com/dolthub/dolt/go") {
		t.Error("bundle doesn't mention github.com/dolthub/dolt/go")
	}
	if !strings.Contains(report.String(), "| github.com/dolthub/dolt/go | ") {
		t.Error("report doesn't list github.com/dolthub/dolt/go")
	}
}

// TestRunHappyPath exercises main()'s orchestration directly (not just the
// helpers it calls) against the real release package, writing all three
// output files and checking the stdout summary line.
//
// It is also the one test of the SBOM identity production mints: run() hands
// WriteSBOM a serial from the random source and a timestamp from the clock, so
// the shipped document must carry a random (version 4) UUID URN, never the
// nil UUID, and a UTC timestamp inside the run, never the zero time.
// [LAW:verifiable-goals]
func TestRunHappyPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "THIRD_PARTY_LICENSES")
	reportPath := filepath.Join(dir, "LICENSE-REPORT.md")
	sbomPath := filepath.Join(dir, "SBOM.cdx.json")

	var stdout strings.Builder
	// RFC 3339 in the SBOM keeps whole seconds, so the window opens on one.
	start := time.Now().Truncate(time.Second)
	if err := run(litPkg, bundlePath, reportPath, sbomPath, "9.9.9", &stdout); err != nil {
		t.Fatalf("run: %v", err)
	}
	end := time.Now()

	for _, path := range []string{bundlePath, reportPath, sbomPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if info.Size() == 0 {
			t.Errorf("%s is empty", path)
		}
	}
	if want := "wrote " + bundlePath + ", " + reportPath + ", " + sbomPath + " for "; !strings.Contains(stdout.String(), want) {
		t.Errorf("want three-artifact summary %q, got: %q", want, stdout.String())
	}

	data, err := os.ReadFile(sbomPath)
	if err != nil {
		t.Fatalf("read SBOM: %v", err)
	}
	var bom wireBOM
	if err := json.Unmarshal(data, &bom); err != nil {
		t.Fatalf("decode SBOM: %v", err)
	}
	serial, err := uuid.Parse(bom.SerialNumber)
	if err != nil || !strings.HasPrefix(bom.SerialNumber, "urn:uuid:") || serial.Version() != 4 || serial.Variant() != uuid.RFC4122 {
		t.Errorf("serialNumber = %q, want a urn:uuid: URN of a random (version 4) UUID (parse error: %v)", bom.SerialNumber, err)
	}
	stamped, err := time.Parse(time.RFC3339, bom.Metadata.Timestamp)
	if err != nil || !strings.HasSuffix(bom.Metadata.Timestamp, "Z") || stamped.Before(start) || stamped.After(end) {
		t.Errorf("metadata.timestamp = %q, want a UTC RFC 3339 time within the run [%s, %s] (parse error: %v)",
			bom.Metadata.Timestamp, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), err)
	}
	// Compare like inventories so an identity derived from the content fails.
	var previous string
	for range 2 {
		if err := publishInventory(synthEntries, bundlePath, reportPath, sbomPath, "9.9.9", io.Discard); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(sbomPath)
		if err != nil {
			t.Fatal(err)
		}
		var next wireBOM
		if err := json.Unmarshal(data, &next); err != nil {
			t.Fatal(err)
		}
		if next.SerialNumber == previous {
			t.Fatalf("repeated publication reused serial %q", previous)
		}
		previous = next.SerialNumber
	}

}

// TestRunWithoutSBOM covers the no-`-sbom` mode (main.go's SBOM-less branch):
// an empty sbomPath writes only the bundle + report, produces no SBOM file, and
// emits the two-artifact summary line. TestRunHappyPath exercises the
// three-artifact path, so without this the return-and-log branch for this still
// -supported CLI invocation would be uncovered. [LAW:verifiable-goals]
func TestRunWithoutSBOM(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "THIRD_PARTY_LICENSES")
	reportPath := filepath.Join(dir, "LICENSE-REPORT.md")
	sbomPath := filepath.Join(dir, "SBOM.cdx.json")

	var stdout strings.Builder
	if err := publishInventory(synthEntries, bundlePath, reportPath, "", "", &stdout); err != nil {
		t.Fatalf("run: %v", err)
	}

	for _, path := range []string{bundlePath, reportPath} {
		if info, err := os.Stat(path); err != nil || info.Size() == 0 {
			t.Errorf("%s missing or empty: %v", path, err)
		}
	}
	if _, err := os.Stat(sbomPath); !os.IsNotExist(err) {
		t.Errorf("no SBOM should be written for an empty sbomPath, but %s exists", sbomPath)
	}
	if want := "wrote " + bundlePath + ", " + reportPath + " for "; !strings.Contains(stdout.String(), want) {
		t.Errorf("want two-artifact summary %q, got: %q", want, stdout.String())
	}
}

// TestRunEmptyModulesGuard pins the "no linked modules found" error path.
// "fmt" is a real, valid `go list -deps` target that pulls in zero external
// modules (stdlib only) — a deterministic way to hit the guard without a
// fake LinkedModules implementation.
func TestRunEmptyModulesGuard(t *testing.T) {
	dir := t.TempDir()
	err := run("fmt", filepath.Join(dir, "bundle"), filepath.Join(dir, "report"), "", "", &strings.Builder{})
	if err == nil {
		t.Fatal("want error for a package with zero linked modules")
	}
	if !strings.Contains(err.Error(), "no linked modules found") {
		t.Errorf("error = %v, want it to name the empty-modules guard", err)
	}
}

// TestRunUnwritableBundlePath pins writeFile's create-error path as surfaced
// through publication: a bundle path inside a directory that doesn't exist.
func TestRunUnwritableBundlePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "no-such-subdir", "THIRD_PARTY_LICENSES")
	reportPath := filepath.Join(dir, "LICENSE-REPORT.md")

	err := publishInventory(synthEntries, bundlePath, reportPath, "", "", &strings.Builder{})
	if err == nil {
		t.Fatal("want error: bundle path's parent directory doesn't exist")
	}
	if !strings.Contains(err.Error(), "create") {
		t.Errorf("error = %v, want it to name the failing create", err)
	}
	if _, statErr := os.Stat(reportPath); statErr == nil {
		t.Error("report should not have been written when the bundle write failed first")
	}
}

func TestOutputCollisionPreservesBundle(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle")
	writeFixture(t, dir, "bundle", "original")
	alias := filepath.Join(dir, "alias")
	if err := os.Link(bundle, alias); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{bundle, alias} {
		err := publishInventory(synthEntries, bundle, filepath.Join(dir, "report"), other, "", io.Discard)
		if err == nil || !strings.Contains(err.Error(), "same destination") {
			t.Fatalf("collision with %s: %v", other, err)
		}
		data, err := os.ReadFile(bundle)
		if err != nil || string(data) != "original" {
			t.Fatalf("bundle after collision = %q, %v", data, err)
		}
	}
}

func TestRejectedGenerationLeavesDirectoryEmpty(t *testing.T) {
	for _, tc := range []struct{ sbom, want string }{
		{"bundle", "same destination"},
		{filepath.Join(stagingName, "report"), "reserved staging directory"},
	} {
		dir := t.TempDir()
		err := publishInventory(synthEntries, filepath.Join(dir, "bundle"), filepath.Join(dir, "report"), filepath.Join(dir, tc.sbom), "", io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("generation: %v, want %s", err, tc.want)
		}
		items, err := os.ReadDir(dir)
		if err != nil || len(items) != 0 {
			t.Fatalf("rejected generation left %v, %v", items, err)
		}
	}
}

func TestWrongReleaseTargetLeavesDirectoryEmpty(t *testing.T) {
	dir := t.TempDir()
	err := run(litModulePath+"/tools/licenses", filepath.Join(dir, "bundle"), filepath.Join(dir, "report"), filepath.Join(dir, "sbom"), "", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "release inventory requires") {
		t.Fatalf("wrong release target: %v", err)
	}
	items, err := os.ReadDir(dir)
	if err != nil || len(items) != 0 {
		t.Fatalf("rejected generation left %v, %v", items, err)
	}
}

func TestPublicationUsesPhysicalParent(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "real", "child")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// Preserve link/.. for the filesystem to resolve.
	alias := link + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "inventory"
	target := filepath.Join(dir, "real", "inventory")
	write := func(f *os.File) error { _, err := f.WriteString("inventory"); return err }
	err := writeArtifacts([]artifact{{alias, write}, {target, write}})
	if err == nil || !strings.Contains(err.Error(), "same destination") {
		t.Fatalf("aliased outputs: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target after refusal: %v", err)
	}
}

func TestOverlappingPublicationRefusesSecondWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory")
	err := writeArtifacts([]artifact{{path, func(f *os.File) error {
		err := writeArtifacts([]artifact{{path, func(*os.File) error { t.Fatal("second writer acquired destination"); return nil }}})
		if err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("overlap: %v", err)
		}
		_, err = f.WriteString("first")
		return err
	}}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "first" {
		t.Fatalf("published %q, %v", data, err)
	}
}

// TestParseCommandLineAcceptReject is the accept/reject table for the command
// line. The modes are independent booleans and every flag is defined for every
// mode, so a user can type a command line that asks for something no run will
// do: two audits at once, an SBOM from the policy gate, an SBOM with no path.
// The boundary's job is to make sure none of those becomes a run that quietly
// does less than it was asked — an operator who asked for an SBOM and got exit
// 0 with no file would have no way to notice. [LAW:parse-dont-validate]
func TestParseCommandLineAcceptReject(t *testing.T) {
	defaults := generate{pkg: "./cmd/lit", bundlePath: "THIRD_PARTY_LICENSES", reportPath: "LICENSE-REPORT.md"}
	with := func(edit func(*generate)) generate {
		inv := defaults
		edit(&inv)
		return inv
	}
	for _, tc := range []struct {
		name string
		args []string
		want invocation
		// wantErr lists what a refusal must name; empty means the line is accepted.
		wantErr []string
	}{
		{name: "no flags generates the artifacts", want: defaults},
		{name: "the release invocation generates all three artifacts",
			args: []string{"-pkg", "./cmd/lit", "-bundle", "B", "-report", "R", "-sbom", "S", "-app-version", "1.2.3"},
			want: generate{pkg: "./cmd/lit", bundlePath: "B", reportPath: "R", sbomPath: "S", appVersion: "1.2.3"}},
		{name: "the snapshot gate's empty -app-version is a versionless SBOM",
			args: []string{"-sbom", "S", "-app-version", ""},
			want: with(func(inv *generate) { inv.sbomPath = "S" })},
		{name: "-check runs the policy gate", args: []string{"-check"}, want: checkPackage("./cmd/lit")},
		{name: "-check reads -pkg", args: []string{"-check", "-pkg", "./x"},
			want: checkPackage("./x")},
		{name: "-graph runs the module-graph audit", args: []string{"-graph"}, want: graphAudit{}},
		{name: "-check=false is the default operation", args: []string{"-check=false"}, want: defaults},
		{name: "-check -graph is refused, not silently resolved", args: []string{"-check", "-graph"}, wantErr: []string{"-check", "-graph"}},
		{name: "-check refuses the generate-only flags it would ignore",
			args: []string{"-check", "-sbom", "S", "-app-version", "1.2.3"}, wantErr: []string{"-check would ignore -app-version, -sbom"}},
		{name: "-graph refuses -pkg, which it would ignore", args: []string{"-graph", "-pkg", "./x"}, wantErr: []string{"-graph would ignore -pkg"}},
		{name: "-sbom with an empty path is refused", args: []string{"-sbom", ""}, wantErr: []string{"-sbom needs a path"}},
		{name: "-app-version without -sbom is refused", args: []string{"-app-version", "1.2.3"}, wantErr: []string{"-app-version", "needs -sbom"}},
		{name: "the report needs a path", args: []string{"-report", ""}, wantErr: []string{"-report", "path"}},
		{name: "an operand is refused", args: []string{"./cmd/lit"}, wantErr: []string{`unexpected argument "./cmd/lit"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommandLine(tc.args, io.Discard)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("parseCommandLine(%q) = %+v, want an error", tc.args, got)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error must name %q, got: %v", want, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("parseCommandLine(%q): %v", tc.args, err)
			}
			if got != tc.want {
				t.Errorf("parseCommandLine(%q) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

// TestGraphModeDispatchesToTheAuditAndWritesNothing is the cheap half of the
// no-artifacts guarantee, and it runs on every PR.
//
// It buys its speed by running from outside any Go module, where the graph
// resolution fails at once instead of fetching the build list. That the error
// comes from the module-graph path is what proves the dispatch went to
// runGraph rather than run(); that no file appears proves the mode wrote
// nothing on the way out. [LAW:behavior-not-structure]
func TestGraphModeDispatchesToTheAuditAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "THIRD_PARTY_LICENSES")
	reportPath := filepath.Join(dir, "LICENSE-REPORT.md")
	sbomPath := filepath.Join(dir, "SBOM.cdx.json")

	t.Chdir(dir)

	var stdout strings.Builder
	op, err := parseCommandLine([]string{"-graph"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	err = op.run(&stdout)
	if err == nil {
		t.Fatal("want an error: the graph audit cannot resolve a build list from outside a module")
	}
	if !strings.Contains(err.Error(), "not inside a Go module") {
		t.Errorf("error came from somewhere other than the graph resolver — dispatch may not reach runGraph: %v", err)
	}

	for _, path := range []string{bundlePath, reportPath, sbomPath} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("graph mode wrote %s; it must write no artifacts", path)
		}
	}
}

// TestGraphModeWritesNoArtifacts exercises the successful command in its own module.
func TestGraphModeWritesNoArtifacts(t *testing.T) {
	requireWholeGraph(t)

	dir := t.TempDir()
	t.Chdir(dir)
	writeFixture(t, dir, "go.mod", "module example.com/graph\n\ngo 1.27\n\nrequire github.com/google/uuid v1.6.0\n")
	bundlePath := filepath.Join(dir, "THIRD_PARTY_LICENSES")
	reportPath := filepath.Join(dir, "LICENSE-REPORT.md")
	sbomPath := filepath.Join(dir, "SBOM.cdx.json")

	var stdout strings.Builder
	op, err := parseCommandLine([]string{"-graph"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := op.run(&stdout); err != nil {
		t.Fatalf("graph mode: %v", err)
	}

	for _, path := range []string{bundlePath, reportPath, sbomPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("graph mode wrote %s; it must write no artifacts", path)
		}
	}
	if !strings.Contains(stdout.String(), "license graph audit:") {
		t.Errorf("graph mode did not emit its report to stdout: %q", stdout.String())
	}
}

func TestReleaseBuildFlagsSelectDependencies(t *testing.T) {
	build := releaseBuild{Env: []string{"CGO_ENABLED=1", "GOFLAGS=-tags=icu_static"}, Flags: []string{"-tags=icu_static,vtprotobuf"}}
	cmd, err := build.listCommand(litPkg, releaseTarget{"linux", "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	mods, err := parseModuleList(string(out))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(mods, func(m Module) bool { return m.Path == "github.com/planetscale/vtprotobuf" }) {
		t.Fatal("release build tag failed to select vtprotobuf")
	}
}

// TestLinkedModulesDeterministic pins the "deterministic output for a fixed
// dependency set" acceptance criterion: two independent runs against the same
// package must resolve to byte-identical module lists.
func TestLinkedModulesDeterministic(t *testing.T) {
	t.Parallel()
	first, err := LinkedModules(litPkg)
	if err != nil {
		t.Fatalf("LinkedModules: %v", err)
	}
	if !slices.ContainsFunc(first, func(m Module) bool { return m.Path == "github.com/inconshreveable/mousetrap" }) {
		t.Error("release inventory omits Cobra's Windows-only mousetrap dependency")
	}
	second, err := LinkedModules(litPkg)
	if err != nil {
		t.Fatalf("LinkedModules: %v", err)
	}
	if len(first) != len(second) {
		t.Fatalf("module count differs across runs: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("module %d differs across runs: %+v vs %+v", i, first[i], second[i])
		}
	}
}
