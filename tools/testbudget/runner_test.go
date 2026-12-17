package main

import (
	"compress/gzip"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/tools/internal/gotestjson"
)

// ciRun reads the timing and verdict events from the named CI artifact.
func ciRun(t *testing.T, name string) gotestjson.Run {
	t.Helper()
	f := recorded(t, filepath.Join("ci-9bcd6e48", name+".json.gz"))
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	run, err := gotestjson.Read(z, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Cut) != 0 {
		t.Fatalf("cut packages = %+v", run.Cut)
	}
	for _, pkg := range run.Packages {
		if pkg.Verdict == gotestjson.Fail {
			t.Fatalf("recorded package failed: %s", pkg.ImportPath)
		}
		if (pkg.ImportPath == cliPackage || pkg.ImportPath == storePackage) && pkg.Verdict != gotestjson.Pass {
			t.Fatalf("calibration package did not pass: %s", pkg.ImportPath)
		}
	}
	return run
}

func TestBudgetSecondsPreservesFractionalLimits(t *testing.T) {
	if got := budgetSeconds(362500 * time.Millisecond); got != "362.5s" {
		t.Errorf("budget = %s, want 362.5s", got)
	}
}

func TestViolationReportsObservedAndReferenceTime(t *testing.T) {
	var out strings.Builder
	writeRunnerViolation(&out, "", violation{
		ImportPath: cliPackage,
		Elapsed:    435 * time.Second,
		Budget:     362500 * time.Millisecond,
	}, runnerFor("AMD EPYC 7763"))
	if !strings.Contains(out.String(), "435.0s observed = 300.0s in 9V45 reference seconds (limit 250.0s)") {
		t.Errorf("missing reference comparison: %s", out.String())
	}
}

func TestRecordedRunnerClassesPassAndDetectPackageSlowdowns(t *testing.T) {
	for _, tc := range []struct {
		file, model string
	}{
		{"epyc-7763", "AMD EPYC 7763 64-Core Processor"},
		{"epyc-9v45", "AMD EPYC 9V45 96-Core Processor"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			run := ciRun(t, tc.file)
			limits := runnerFor(tc.model).limits(budgets)
			// The archived runs calibrate CLI and store. Other packages can
			// improve and receive tighter budgets independently of this data.
			packages := slices.DeleteFunc(slices.Clone(run.Packages), func(p gotestjson.Package) bool {
				_, calibrated := calibrations[p.ImportPath]
				return !calibrated
			})
			if got := enforce(packages, limits, defaultBudget); len(got) != 0 {
				t.Fatalf("recorded run exceeded limits: %+v", got)
			}
			for _, path := range []string{cliPackage, storePackage} {
				scaled := slices.Clone(packages)
				found := false
				for i := range scaled {
					if scaled[i].ImportPath != path {
						continue
					}
					found = true
					// The gate uses the package's terminal elapsed time. Scale
					// the test durations too, as a uniformly slower package
					// would report them in the stream.
					scaled[i].Elapsed = scaled[i].Elapsed * 3 / 2
					scaled[i].Tests = slices.Clone(scaled[i].Tests)
					for j := range scaled[i].Tests {
						scaled[i].Tests[j].Elapsed = scaled[i].Tests[j].Elapsed * 3 / 2
					}
				}
				if !found {
					t.Fatalf("missing package %s", path)
				}
				got := enforce(scaled, limits, defaultBudget)
				if len(got) != 1 || got[0].ImportPath != path {
					t.Errorf("1.5x %s violations = %+v", path, got)
				}
			}
		})
	}
}

func TestRunnerLimitsOnlyChangeCalibratedPackages(t *testing.T) {
	for _, tc := range []struct {
		model      string
		cli, store time.Duration
	}{
		{"AMD EPYC 9V45", 250 * time.Second, 280 * time.Second},
		{"AMD EPYC 7763", 362500 * time.Millisecond, 406 * time.Second},
		{"AMD EPYC 9V74", 300 * time.Second, 440 * time.Second},
		{"Intel(R) Xeon(R) Platinum 8573C", 300 * time.Second, 336 * time.Second},
		{"unknown", 300 * time.Second, 440 * time.Second},
	} {
		t.Run(tc.model, func(t *testing.T) {
			limits := runnerFor(tc.model).limits(budgets)
			if limits[cliPackage] != tc.cli || limits[storePackage] != tc.store {
				t.Errorf("limits = %s/%s, want %s/%s", limits[cliPackage], limits[storePackage], tc.cli, tc.store)
			}
			if limits["github.com/promptctl/links-issue-tracker/cmd/lit"] != budgets["github.com/promptctl/links-issue-tracker/cmd/lit"] {
				t.Error("changed an uncalibrated package's limit")
			}
		})
	}
}
