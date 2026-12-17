package main

import (
	"maps"
	"strings"
	"time"
)

const (
	cliPackage   = "github.com/promptctl/links-issue-tracker/internal/cli"
	storePackage = "github.com/promptctl/links-issue-tracker/internal/store"
)

// calibration holds the reference and previous limits for a package.
type calibration struct {
	reference time.Duration
	previous  time.Duration
}

// [LAW:one-source-of-truth] Keep both limits together for each calibrated package.
var calibrations = map[string]calibration{
	cliPackage:   {reference: 250 * time.Second, previous: 300 * time.Second},
	storePackage: {reference: 280 * time.Second, previous: 440 * time.Second},
}

// runner describes a CPU class measured independently of the run being gated.
// A zero factor means the model has no calibration and uses the previous caps.
type runner struct {
	model  string
	factor float64
}

func runnerFor(model string) runner {
	r := runner{model: model}
	switch cpu := strings.ToUpper(model); {
	case strings.Contains(cpu, "AMD EPYC 9V45"):
		r.factor = 1
	case strings.Contains(cpu, "AMD EPYC 7763"):
		r.factor = 1.45
	case strings.Contains(cpu, "XEON(R) PLATINUM 8573C"):
		r.factor = 1.2
	}
	return r
}

// limits converts the two calibrated packages' reference budgets to wall
// seconds on this runner. Other packages retain their existing limits.
// [LAW:single-enforcer] Unknown CPUs retain the previous limits until measured.
func (r runner) limits(reference map[string]time.Duration) map[string]time.Duration {
	limits := maps.Clone(reference)
	for path, calibration := range calibrations {
		if budget, ok := reference[path]; ok {
			if r.factor == 0 {
				limits[path] = calibration.previous
			} else {
				limits[path] = time.Duration(float64(budget) * r.factor)
			}
		}
	}
	return limits
}

// The per-package budgets CI enforces on every PR live here.
// [LAW:one-source-of-truth]
//
// CLI and store use 9V45 reference seconds. Run 47738318604 at SHA
// 9bcd6e48a798d914b00dce87b16a9eb517815b37 measured CLI/store at
// 214.585/236.025s on 9V45 and 315.794/330.584s on 7763. The fixed
// 1.45 factor approximates the paired ratios of 1.47 and 1.40. The
// Xeon 8573C factor of 1.2 bridges the 7763 and 8573C observations in
// run 47866966320. Other models retain the previous caps until a
// comparable calibration is available.
//
// This is concurrent wall time. A busy neighboring package can still
// increase the measured time, even on the same CPU model. Class factors
// cannot separate that contention from the package's own work.
//
// Budgets must not rise to absorb code regressions. Improve fixtures,
// parallelism or the placement of scale tests when a package grows slow.
var budgets = packageBudgets()

func packageBudgets() map[string]time.Duration {
	budgets := map[string]time.Duration{
		// 31s (EPYC 7763 and 9V74) at calibration. The package's tests are
		// parallel, and the runner's 4 slots pick them up in no fixed order, so the
		// wall is roughly its longest test plus whatever ran before that test got
		// a slot. Keep every test short, not only the sum small.
		// TestBurstOfMutationsNeverHitsEngineReadOnlyCollision's ~16s is a floor:
		// its runtime is the production mirror-contention it exists to reproduce.
		"github.com/promptctl/links-issue-tracker/cmd/lit": 50 * time.Second,

		// 37s (EPYC 7763); cold corpus load makes it the suite's noisiest
		// package. Five genuine buildEntries runs (~2s each) plus sub-second
		// tests; the content tests share one memoized inventory. The graph audit
		// is env-gated and does not run here.
		"github.com/promptctl/links-issue-tracker/tools/licenses": 60 * time.Second,

		// 27s (EPYC 9V74), over what the default's headroom absorbs.
		"github.com/promptctl/links-issue-tracker/tools/perfbench": 45 * time.Second,
	}
	for path, calibration := range calibrations {
		budgets[path] = calibration.reference
	}
	return budgets
}

// Every package not listed above — today all at or under ~15s on the slowest
// runner — gets this budget, so a new or newly slow package is caught
// without anyone remembering to enroll it. A package that legitimately
// outgrows the default graduates to an explicit entry with its rationale, not
// a bigger default.
const defaultBudget = 30 * time.Second
