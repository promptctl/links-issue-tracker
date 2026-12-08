// licenses generates the third-party-dependency compliance artifacts a
// distributed lit binary ships: THIRD_PARTY_LICENSES (the full license text of
// every module compiled into the binary), LICENSE-REPORT.md (a human-readable
// module-to-license table with a summary), and — when -sbom is given — a
// CycloneDX SBOM (a machine-readable bill of materials for vulnerability
// scanners). All three are different renderings of ONE inventory: the modules
// `go list -deps ./cmd/lit` resolves (classified once), plus the curated native
// C libraries cgo static-links but go.mod tooling can't see (see native.go).
// Deriving them from the same entries is the point — the SBOM provably describes
// the identical set the license report does, so the two release artifacts can
// never disagree about what is in the binary. [LAW:one-source-of-truth]
//
// It is invoked by .github/workflows/release-validate.yml BEFORE goreleaser
// runs, so the generated files exist at the repo root for .goreleaser.yml's
// archives.files to pick up (bundle + report) or for a later workflow step to
// stage as a standalone release asset (the SBOM) — the same pattern mkmanifest
// uses for the release manifest, generated outside goreleaser because
// goreleaser v2 has no hook point that fits.
//
// The set of modules covered is the union of `go list -deps ./cmd/lit`
// across the shipped targets in .goreleaser.yml — the modules linked into
// at least one release binary — not the full go.mod graph (which includes modules only reachable
// via other build tags, other packages in this repo, or test-only paths).
// That wider graph is not unexamined — it is what -graph below measures — but
// it is deliberately not what the bundle, report, and SBOM describe, because
// those three assert what is IN the binary and must not name a module that
// isn't.
//
// A second mode, -check, is the CI license-policy gate: it builds the same
// inventory and fails (non-zero exit) if any linked module's classified license
// is outside the committed policy (policy.json) — the allowlist of permissive
// licenses plus documented per-module exceptions. It writes no artifacts.
// Because it shares buildEntries with generation, it checks the exact licenses
// the report documents. [LAW:single-enforcer]
//
// A third mode, -graph, audits a deliberately different set: every module in
// the go.mod build list (`go list -m all`), linked or not. The two scopes
// answer two questions that have different right answers. What the binary
// links decides what lit must attribute and what legally binds it; what go.mod
// declares decides what an auditor — or a policy engine reading go.sum — will
// see, and that set is larger and carries coordinates the compiler never
// touches. Keeping -graph out of the shipped artifacts is the point: it must
// never add a module to the SBOM that is not in the binary. It shares the
// classifier and the policy with the other two modes so the word "permissive"
// cannot come to mean two things, and it reports rather than gates — see
// WriteGraphReport for why the measurement chose that. [LAW:single-enforcer]
//
// Artifact destinations must identify distinct files. Generation-only flags
// require generate mode, and -app-version requires an SBOM destination.
// Use -pkg to locate the lit release target: native attribution and the SBOM
// subject describe lit.
//
// Invocation:
//
//	go run ./tools/licenses \
//	  -pkg ./cmd/lit \
//	  -bundle THIRD_PARTY_LICENSES \
//	  -report LICENSE-REPORT.md \
//	  -sbom SBOM.cdx.json \
//	  -app-version 0.2.0
//
//	go run ./tools/licenses -check -pkg ./cmd/lit   # license-policy gate
//	go run ./tools/licenses -graph                  # module-graph audit
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	lc "github.com/google/licenseclassifier"
	"github.com/google/uuid"
)

// Entry is one third-party component compiled into the binary — a Go module or
// a statically-linked native C library — paired with its resolved license: the
// file it came from (Go modules only), the classifier's verdict, the raw text
// WriteBundle must ship verbatim, and the package URL the SBOM records.
// PackageURL is carried on the Entry (not recomputed in buildSBOM) so a Go
// module gets a pkg:golang purl and a native lib a pkg:generic one without the
// SBOM renderer branching on origin. [LAW:dataflow-not-control-flow]
type Entry struct {
	Module      Module
	LicenseFile string
	LicenseName string
	Confidence  float64
	Text        string
	PackageURL  string
	// Description is what the component IS, in one line — the sense CycloneDX
	// gives component.description. Curated per native lib (native.go) and empty
	// for Go modules, whose module path already names them and for which lit
	// holds no description it did not invent. Consumed by the SBOM only.
	Description string
	// Note is reader-facing context the license name alone doesn't carry — a
	// dual-license election, or the provenance behind a compound expression.
	// Curated per native lib (native.go); empty for classified Go modules. It
	// renders in LICENSE-REPORT.md's Notes section, in THIRD_PARTY_LICENSES,
	// and as a namespaced SBOM component property (licenseNoteProperty), so the
	// shipped artifacts explain themselves. It is NOT the component's
	// description: a licensing rationale is not what the component is.
	Note string
	// Acknowledgement records WHOSE license claim this row is: acknowledgementConcluded
	// for one lit arrived at — an election out of a dual grant, or an expression
	// composed from the ported sources' own headers — and empty for a row that
	// merely reports what a license file says. It is the machine-readable half
	// of Note: the note's prose explains an election to a person, while a
	// policy engine that independently resolves the coordinate needs a field to
	// tell a considered choice from a contradiction. Consumed by the SBOM only.
	Acknowledgement string
}

func main() {
	inv, err := parseCommandLine(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return // -h: the flag set has printed the usage, which is the whole answer
	}
	if err != nil {
		// FlagSet has already diagnosed syntax errors and printed usage.
		var syntax *syntaxError
		if !errors.As(err, &syntax) {
			fmt.Fprintf(os.Stderr, "licenses: %v\n", err)
		}
		os.Exit(2)
	}
	err = inv.run(os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "licenses: %v\n", err)
		os.Exit(1)
	}
}

type syntaxError struct{ error }

func (e *syntaxError) Unwrap() error { return e.error }

type invocation interface{ run(io.Writer) error }

type generate struct{ pkg, bundlePath, reportPath, sbomPath, appVersion string }
type checkPackage string
type graphAudit struct{}

func (g generate) run(w io.Writer) error {
	return run(g.pkg, g.bundlePath, g.reportPath, g.sbomPath, g.appVersion, w)
}
func (pkg checkPackage) run(w io.Writer) error { return runCheck(string(pkg), w) }
func (graphAudit) run(w io.Writer) error       { return runGraph(w) }

// parseCommandLine is the boundary that turns the command line into the one
// invocation to run. It fails loudly on every command line that asks for
// something the run would not do, rather than picking a winner or dropping a
// value: two modes at once, a flag the selected mode never reads, an operand,
// an -sbom with no path, or an -app-version with no SBOM to record it in.
// usage receives the flag set's own usage and parse errors.
// [LAW:parse-dont-validate] [LAW:no-silent-failure]
func parseCommandLine(args []string, usage io.Writer) (invocation, error) {
	fs := flag.NewFlagSet("licenses", flag.ContinueOnError)
	fs.SetOutput(usage)
	var inv generate
	fs.StringVar(&inv.pkg, "pkg", "./cmd/lit", "package whose linked dependency set to scan, as passed to `go list -deps`")
	fs.StringVar(&inv.bundlePath, "bundle", "THIRD_PARTY_LICENSES", "output path for the third-party attribution bundle")
	fs.StringVar(&inv.reportPath, "report", "LICENSE-REPORT.md", "output path for the human-readable license report")
	fs.StringVar(&inv.sbomPath, "sbom", "", "output path for the CycloneDX SBOM (omit to skip SBOM generation)")
	fs.StringVar(&inv.appVersion, "app-version", "", "lit version to record as the SBOM's subject component (empty: omit the version); requires -sbom")
	check := fs.Bool("check", false, "license-policy gate mode: verify every linked module's license against policy.json and exit non-zero on any violation; writes no artifacts")
	graph := fs.Bool("graph", false, "module-graph audit mode: classify every module `go list -m all` resolves — the set an auditor reading go.mod/go.sum sees, not just what the binary links — and report every license outside policy.json; writes no artifacts and does not gate")
	if err := fs.Parse(args); err != nil {
		return nil, &syntaxError{err}
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q: every input is a flag", fs.Arg(0))
	}
	// `-check -graph` almost certainly means the operator wanted both audits
	// and will otherwise believe they got them.
	if *check && *graph {
		return nil, errors.New("-check and -graph select different operations; run the tool once for each")
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *check || *graph {
		var ignored []string
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "check" && f.Name != "graph" && !(f.Name == "pkg" && *check) {
				ignored = append(ignored, "-"+f.Name)
			}
		})
		mode := "-graph"
		if *check {
			mode = "-check"
		}
		if len(ignored) > 0 {
			return nil, fmt.Errorf("%s would ignore %s", mode, strings.Join(ignored, ", "))
		}
		if *check {
			return checkPackage(inv.pkg), nil
		}
		return graphAudit{}, nil
	}
	if given["sbom"] && inv.sbomPath == "" {
		return nil, errors.New("-sbom needs a path; omit the flag to skip the SBOM")
	}
	if given["app-version"] && !given["sbom"] {
		return nil, errors.New("-app-version is recorded only in the SBOM, so it needs -sbom")
	}
	if inv.bundlePath == "" || inv.reportPath == "" {
		return nil, errors.New("-bundle and -report both need a path")
	}
	return inv, nil
}

// run performs the full generate-and-write pipeline: resolve linked modules,
// classify each one's license, and write the bundle, the report, and — when
// sbomPath is set — the SBOM. Factored out of main so the orchestration —
// including its error paths (no linked modules, classifier construction
// failing, an unwritable output path) — is directly testable without spawning
// a subprocess or parsing flags in the test.
// [LAW:effects-at-boundaries] it is the pipeline's effect shell: the one place
// the SBOM's serial and timestamp are minted, from the random source and the
// clock, for the pure renderers to record. main() is left holding only the
// command-line parse and the process-exit boundary.
func run(pkg, bundlePath, reportPath, sbomPath, appVersion string, stdout io.Writer) error {
	entries, err := buildEntries(pkg)
	if err != nil {
		return err
	}

	return publishInventory(entries, bundlePath, reportPath, sbomPath, appVersion, stdout)
}

// publishInventory writes the artifacts from one resolved inventory and mints
// the identity of each requested SBOM at publication.
func publishInventory(entries []Entry, bundlePath, reportPath, sbomPath, appVersion string, stdout io.Writer) error {
	outputs := []artifact{
		{bundlePath, func(f *os.File) error { return WriteBundle(f, entries) }},
		{reportPath, func(f *os.File) error { return WriteReport(f, entries) }},
	}
	if sbomPath != "" {
		outputs = append(outputs, artifact{sbomPath, func(f *os.File) error {
			return WriteSBOM(f, entries, appVersion, uuid.New(), time.Now())
		}})
	}
	if err := writeArtifacts(outputs); err != nil {
		return err
	}
	var paths []string
	for _, output := range outputs {
		paths = append(paths, output.path)
	}
	_, err := fmt.Fprintf(stdout, "licenses: wrote %s for %d components\n", strings.Join(paths, ", "), len(entries))
	return err
}

// buildEntries resolves the linked-module inventory for pkg and classifies each
// module's license — one Entry per module. This is the SINGLE enforcer of the
// classification pipeline: run() renders the bundle/report/SBOM from what this
// returns, and the end-to-end tests assert against the same function, so there
// is no second copy of "resolve modules, find the license file, classify it"
// that could pass in a test while run() emits different entries in production.
// [LAW:single-enforcer] [LAW:one-source-of-truth]
//
// It is the effectful boundary that gathers inputs (go list, license-file
// reads); the pure renderers (WriteBundle, WriteReport, buildSBOM) consume its
// output. [LAW:effects-at-boundaries]
func buildEntries(pkg string) ([]Entry, error) {
	mods, err := LinkedModules(pkg)
	if err != nil {
		return nil, fmt.Errorf("resolve linked modules: %w", err)
	}
	// An empty result almost certainly means the package argument or module
	// resolution is broken, not that the binary genuinely has zero
	// dependencies — lit links Dolt, cobra, viper, and dozens more.
	// [LAW:no-silent-failure] refuse to build an empty-but-successful-looking
	// inventory.
	if len(mods) == 0 {
		return nil, fmt.Errorf("no linked modules found for %s; refusing to write an empty bundle/report", pkg)
	}

	// Native attribution and the document subject both describe the release
	// command. Resolve aliases through Go so relative and import paths agree.
	targetCmd := exec.Command("go", "list", "-f", "{{.ImportPath}}", "--", pkg)
	targetCmd.Env = append(targetCmd.Environ(), "GOWORK=off")
	target, err := targetCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("resolve release target %q: %w", pkg, err)
	}
	if strings.TrimSpace(string(target)) != litModulePath+"/cmd/lit" {
		return nil, fmt.Errorf("package %q resolves to %q; release inventory requires %s/cmd/lit", pkg, strings.TrimSpace(string(target)), litModulePath)
	}

	classifier, err := lc.New(lc.DefaultConfidenceThreshold)
	if err != nil {
		return nil, fmt.Errorf("build license classifier: %w", err)
	}

	entries := make([]Entry, 0, len(mods))
	for _, m := range mods {
		licensePath, err := FindLicenseFile(m.Dir)
		if err != nil {
			// [LAW:no-silent-failure] a linked module with no discoverable or
			// unambiguous license file is an attribution gap, not a warning:
			// fail the build so a human resolves it (vendor an override,
			// replace the dependency) rather than shipping an incomplete or
			// silently-guessed bundle.
			return nil, fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
		}
		text, err := os.ReadFile(licensePath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", licensePath, err)
		}
		name, confidence := Classify(classifier, string(text))
		entries = append(entries, Entry{
			Module:      m,
			LicenseFile: licensePath,
			LicenseName: name,
			Confidence:  confidence,
			Text:        string(text),
			PackageURL:  goModulePURL(m.Path, m.Version),
		})
	}

	// Native C libraries (ICU, zstd, musl, compiler-rt) are cgo-static-linked
	// into release binaries but invisible to `go list -deps`. Append the curated
	// inventory here so every consumer — bundle, report, SBOM, AND the policy
	// gate — sees the complete set of what ships, from one function. Appending
	// (rather than a separate list threaded through each renderer) is the
	// single-enforcer choice: no consumer can forget them. [LAW:single-enforcer]
	//
	// The same classifier that read the Go modules' license files reads the
	// native libraries' embedded notices, and a curated license literal that
	// the notice bytes contradict fails here — before any artifact is written
	// and before the gate rules on anything. A false license claim in
	// THIRD_PARTY_LICENSES is the failure this tool exists to prevent, so it
	// stops the build for the same reason an unfindable module license does.
	// [LAW:no-silent-failure]
	native, err := nativeEntries(classifier)
	if err != nil {
		return nil, err
	}
	return append(entries, native...), nil
}

type artifact struct {
	path  string
	write func(*os.File) error
}

// Stage each directory's artifacts together on that filesystem. Exclusive
// creation in this private directory uses the destination's own name
// comparison rules, including case folding. No final path is opened to render.
const stagingName = ".licenses-staging"

func writeArtifacts(outputs []artifact) (result error) {
	type staged struct {
		path, temp, backup string
		original           os.FileInfo
	}
	var ready []staged
	type directory struct {
		info  os.FileInfo
		stage string
	}
	var dirs []directory
	keepStaging := false
	for _, output := range outputs {
		rawParent, name := filepath.Split(output.path)
		if rawParent == "" {
			rawParent = "."
		}
		parent, err := filepath.EvalSymlinks(rawParent)
		if err != nil {
			return fmt.Errorf("create %s: %w", output.path, err)
		}
		if name == "" || name == "." || name == ".." {
			return fmt.Errorf("output %q needs a file name", output.path)
		}
		parent, err = filepath.Abs(parent)
		if err != nil {
			return err
		}
		path := filepath.Join(parent, name)
		for _, part := range strings.Split(path, string(os.PathSeparator)) {
			if strings.EqualFold(part, stagingName) {
				return fmt.Errorf("output %q uses the reserved staging directory", output.path)
			}
		}
		info, err := os.Stat(parent)
		if err != nil {
			return fmt.Errorf("create %s: %w", output.path, err)
		}
		var dir string
		for _, d := range dirs {
			if os.SameFile(d.info, info) {
				dir = d.stage
				break
			}
		}
		if dir == "" {
			// Exclusive staging also serializes publication and rollback across
			// overlapping invocations. Fail fast when acquiring multiple parents.
			dir = filepath.Join(parent, stagingName)
			err = os.Mkdir(dir, 0700)
			if os.IsExist(err) {
				return fmt.Errorf("output directory %s is busy: %s exists; if generation was interrupted, restore previous/<filename> to its parent if needed, then remove the staging directory and regenerate the full set", parent, dir)
			}
			if err != nil {
				return fmt.Errorf("create staging directory: %w", err)
			}
			defer func(path string) {
				if !keepStaging {
					result = errors.Join(result, os.RemoveAll(path))
				}
			}(dir)
			for _, sub := range []string{"new", "previous"} {
				if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
					return err
				}
			}
			dirs = append(dirs, directory{info, dir})
		}
		item := staged{path: path, temp: filepath.Join(dir, "new", name)}
		item.original, err = os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if item.original != nil {
			if !item.original.Mode().IsRegular() {
				return fmt.Errorf("output %s must be a regular file", item.path)
			}
			for _, other := range ready {
				if other.original != nil && os.SameFile(item.original, other.original) {
					return fmt.Errorf("outputs %s and %s have the same destination", item.path, other.path)
				}
			}
		}
		f, err := os.OpenFile(item.temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
		if os.IsExist(err) {
			return fmt.Errorf("outputs have the same destination: %s", item.path)
		}
		if err != nil {
			return err
		}
		if item.original != nil {
			err = f.Chmod(item.original.Mode().Perm())
		}
		if err == nil {
			err = output.write(f)
		}
		if err == nil {
			err = f.Sync()
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return fmt.Errorf("stage %s: %w", item.path, err)
		}
		ready = append(ready, item)
	}

	// Keep the previous files available until every rename succeeds, so a
	// failed publication can restore the artifacts already installed.
	for i := range ready {
		item := &ready[i]
		if item.original == nil {
			continue
		}
		item.backup = filepath.Join(filepath.Dir(filepath.Dir(item.temp)), "previous", filepath.Base(item.path))
		if err := os.Link(item.path, item.backup); err != nil {
			return fmt.Errorf("back up %s: %w", item.path, err)
		}
	}
	for i, item := range ready {
		if err := os.Rename(item.temp, item.path); err != nil {
			for _, prev := range ready[:i] {
				if prev.backup == "" {
					err = errors.Join(err, os.Remove(prev.path))
				} else {
					if restoreErr := os.Rename(prev.backup, prev.path); restoreErr != nil {
						keepStaging = true
						err = errors.Join(err, fmt.Errorf("restore %s from %s: %w", prev.path, prev.backup, restoreErr))
					}
				}
			}
			return err
		}
	}
	// Persist the published names before discarding the rollback copies.
	// Windows does not support fsync on a directory handle.
	if runtime.GOOS != "windows" {
		for _, d := range dirs {
			parent := filepath.Dir(d.stage)
			f, err := os.Open(parent)
			if err == nil {
				err = errors.Join(f.Sync(), f.Close())
			}
			if err != nil {
				keepStaging = true
				return fmt.Errorf("persist publication in %s: %w", parent, err)
			}
		}
	}
	return nil
}
