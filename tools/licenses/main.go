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
// The set of modules covered is exactly what `go list -deps ./cmd/lit`
// resolves to — the modules the compiler actually links into the shipped
// binary — not the full go.mod graph (which includes modules only reachable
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
	"slices"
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
	if err == nil {
		err = inv.run(os.Stdout)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "licenses: %v\n", err)
		os.Exit(1)
	}
}

// mode is the single operation this invocation performs. The command line
// offers the modes as independent booleans for backward compatibility — CI and
// release-validate.yml pass `-check` — but two booleans can both be set, and a
// program that silently honoured one and ignored the other would do something
// the operator did not ask for. Collapsing them into one value at the boundary
// makes that state unrepresentable everywhere downstream.
// [LAW:types-are-the-program]
type mode int

const (
	modeGenerate mode = iota // default: write bundle, report, and optionally SBOM
	modeCheck                // -check: the CI license-policy gate over the link closure
	modeGraph                // -graph: the module-graph audit over the whole build list
)

func (m mode) String() string {
	return [...]string{"generation", "-check", "-graph"}[m]
}

// reads names the flags mode m acts on. Every mode reads -check and -graph,
// which select it; the rest are the operation's inputs.
func (m mode) reads() []string {
	switch m {
	case modeCheck:
		return []string{"check", "graph", "pkg"}
	case modeGraph:
		return []string{"check", "graph"}
	default:
		return []string{"check", "graph", "pkg", "bundle", "report", "sbom", "app-version"}
	}
}

// invocation is one run of the tool: the operation and the flag values it
// reads. A field the selected mode does not read holds its flag default,
// because parseCommandLine refuses a command line that sets it.
type invocation struct {
	mode                                              mode
	pkg, bundlePath, reportPath, sbomPath, appVersion string
}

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
	var inv invocation
	fs.StringVar(&inv.pkg, "pkg", "./cmd/lit", "package whose linked dependency set to scan, as passed to `go list -deps`")
	fs.StringVar(&inv.bundlePath, "bundle", "THIRD_PARTY_LICENSES", "output path for the third-party attribution bundle")
	fs.StringVar(&inv.reportPath, "report", "LICENSE-REPORT.md", "output path for the human-readable license report")
	fs.StringVar(&inv.sbomPath, "sbom", "", "output path for the CycloneDX SBOM (omit to skip SBOM generation)")
	fs.StringVar(&inv.appVersion, "app-version", "", "lit version to record as the SBOM's subject component (empty: omit the version); requires -sbom")
	check := fs.Bool("check", false, "license-policy gate mode: verify every linked module's license against policy.json and exit non-zero on any violation; writes no artifacts")
	graph := fs.Bool("graph", false, "module-graph audit mode: classify every module `go list -m all` resolves — the set an auditor reading go.mod/go.sum sees, not just what the binary links — and report every license outside policy.json; writes no artifacts and does not gate")
	if err := fs.Parse(args); err != nil {
		return invocation{}, err
	}
	if fs.NArg() > 0 {
		return invocation{}, fmt.Errorf("unexpected argument %q: every input is a flag", fs.Arg(0))
	}
	// `-check -graph` almost certainly means the operator wanted both audits
	// and will otherwise believe they got them.
	if *check && *graph {
		return invocation{}, errors.New("-check and -graph select different operations; run the tool once for each")
	}
	if *check {
		inv.mode = modeCheck
	}
	if *graph {
		inv.mode = modeGraph
	}

	given := map[string]bool{}
	var ignored []string
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if !slices.Contains(inv.mode.reads(), f.Name) {
			ignored = append(ignored, "-"+f.Name)
		}
	})
	if len(ignored) > 0 {
		return invocation{}, fmt.Errorf("%s would ignore %s; run the tool once for each operation", inv.mode, strings.Join(ignored, ", "))
	}
	if given["sbom"] && inv.sbomPath == "" {
		return invocation{}, errors.New("-sbom needs a path; omit the flag to skip the SBOM")
	}
	if given["app-version"] && !given["sbom"] {
		return invocation{}, errors.New("-app-version is recorded only in the SBOM, so it needs -sbom")
	}
	return inv, nil
}

// run performs the invocation's operation. Each mode takes what it reads from
// the one invocation value, so main() holds one call rather than a branch whose
// arms drift apart. [LAW:dataflow-not-control-flow]
func (inv invocation) run(stdout io.Writer) error {
	switch inv.mode {
	case modeCheck:
		return runCheck(inv.pkg, stdout)
	case modeGraph:
		return runGraph(stdout)
	default:
		return run(inv.pkg, inv.bundlePath, inv.reportPath, inv.sbomPath, inv.appVersion, stdout)
	}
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

	if err := writeFile(bundlePath, func(f *os.File) error { return WriteBundle(f, entries) }); err != nil {
		return err
	}
	if err := writeFile(reportPath, func(f *os.File) error { return WriteReport(f, entries) }); err != nil {
		return err
	}

	written := []string{bundlePath, reportPath}
	// The SBOM is opt-in (no -sbom = skip) because it ships as a standalone
	// release asset rather than inside every archive: only the release
	// pipeline needs it, whereas the bundle + report always generate. When
	// requested it renders from the very same entries — no second module
	// resolution. [LAW:one-source-of-truth]
	if sbomPath != "" {
		if err := writeFile(sbomPath, func(f *os.File) error { return WriteSBOM(f, entries, appVersion, uuid.New(), time.Now()) }); err != nil {
			return err
		}
		written = append(written, sbomPath)
	}

	fmt.Fprintf(stdout, "licenses: wrote %s for %d components\n", strings.Join(written, ", "), len(entries))
	return nil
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

// writeFile creates path, runs write against it, syncs it to durable storage,
// and closes it — checking every step's error on the success path. A
// deferred Close alone would swallow a failing Close; and Close (close(2))
// does not by itself guarantee previously buffered writes reached disk — only
// fsync(2) does, which is why Sync runs explicitly before Close rather than
// being folded into a "Close catches it" claim. This file IS the compliance
// artifact the tool exists to produce correctly, so a truncated or corrupted
// write must be a loud error, not a silently short-written attribution
// bundle. [LAW:no-silent-failure]
func writeFile(path string, write func(*os.File) error) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}
