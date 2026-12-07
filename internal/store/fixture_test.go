package store

import (
	"context"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/deadline"
	"github.com/promptctl/links-issue-tracker/internal/dirtemplate"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// The package's migrated-store templates: each built once per test binary by
// the real Open (so a template cannot drift from what Open produces — it IS
// an Open artifact [LAW:one-source-of-truth]), then handed to tests as
// per-test directory copies. Copying ~0.1MB costs ~6ms where replaying the
// bootstrap+migration chain costs ~390ms, and every creation skipped is also
// one fewer pass through the driver's process-wide open semaphore, which
// opens one engine at a time, so the savings compound under t.Parallel.
//
// There are two templates, not one, because copies of a single template share
// its Dolt root commit: two stores seeded from the same template have RELATED
// history, while production workspaces are created independently and have
// unrelated history. Single-store tests draw from storeTemplate; a
// two-workspace sync test takes its second side from unrelatedStoreTemplate
// (unrelatedDoltDir) so the pair stays production-shaped;
// TestTheStoreTemplatesShareNoCommit proves the histories unrelated.
//
// [LAW:one-type-per-behavior] Both are the same build run twice: independence
// comes from two creations, not from anything either build does differently.
var (
	storeTemplate          = dirtemplate.New("dolt", buildStoreTemplate)
	unrelatedStoreTemplate = dirtemplate.New("dolt", buildStoreTemplate)
)

// migratedDoltDir returns a fresh, private path holding a database
// indistinguishable from one Open just created: a copy of the package
// template, inside t.TempDir() so each test keeps its own engine path
// (one engine per path) and the copy vanishes with the test.
//
// Adoptable piecemeal: any call site of the form
// Open(ctx, filepath.Join(t.TempDir(), "dolt"), id) becomes
// Open(ctx, migratedDoltDir(t), id). Tests whose subject is Open's own
// creation or migration of a store keep building from nothing — that cost is
// their premise. A test that drives migrations itself, down and back up from
// a migrated store (newContainmentFixture), starts from a copy like any other.
// The SECOND store of a two-workspace test comes from unrelatedDoltDir,
// never from a second migratedDoltDir call.
func migratedDoltDir(t testing.TB) string {
	t.Helper()
	return storeTemplate.Copy(t)
}

// unrelatedDoltDir is migratedDoltDir's counterpart for the other side of a
// two-workspace test: its copy comes from an independently built template, so
// its Dolt history shares no commit with migratedDoltDir copies — the shape
// two production workspaces actually have. Seeding both sides of a sync test
// from ONE template would silently move it onto the related-history path.
func unrelatedDoltDir(t *testing.T) string {
	t.Helper()
	return unrelatedStoreTemplate.Copy(t)
}

// templateWorkspace is the checkout that built the store templates, so every
// copy's history already carries its writer record entry: a write open under
// it on the suite's lit lands only its own commits.
const templateWorkspace = "test-workspace-id"

// buildStoreTemplate opens a new store at dir and closes it, so the template
// holds no engine.
func buildStoreTemplate(dir string) error {
	st, err := Open(context.Background(), testEnv(), testStderr(), dir, templateWorkspace)
	if err != nil {
		return fmt.Errorf("template Open: %w", err)
	}
	return st.Close()
}

func TestMain(m *testing.M) {
	os.Exit(withTestMirrorRoot(func() int { return dirtemplate.Run(m, storeTemplate, unrelatedStoreTemplate) }))
}

// testMirrorRoot is the git mirror root of every store this package's tests
// open (testEnv), made by TestMain and removed after the run, so no test
// writes a mirror into the user's cache directory.
var testMirrorRoot string

// withTestMirrorRoot runs run with testMirrorRoot made, and removes it after.
func withTestMirrorRoot(run func() int) int {
	dir, err := os.MkdirTemp("", "lit-mirrors-")
	if err != nil {
		panic("make the test mirror root: " + err.Error())
	}
	defer os.RemoveAll(dir)
	testMirrorRoot = dir
	return run()
}

// testEnv is the test process's environment, read when it is called, so a
// test's t.Setenv reaches the git the store it opens runs.
// The rest of the Env is suiteenv.Of's.
func testEnv() environ.Env {
	return suiteenv.Of(append(os.Environ(), MirrorRootEnvVar+"="+testMirrorRoot))
}

// envWith is testEnv with its run facts built from the suite's parts as change
// leaves them, for a test whose subject is one fact.
func envWith(change func(*suiteenv.FactParts)) environ.Env {
	parts := suiteenv.Parts()
	change(&parts)
	return testEnv().WithFacts(parts.Facts())
}

// envWithCeiling is testEnv with its run's released-schema ceiling at ceiling.
func envWithCeiling(ceiling version.SchemaCeiling) environ.Env {
	return envWith(func(p *suiteenv.FactParts) { p.ReleasedSchema = ceiling })
}

// envWithPolicy is testEnv with its run's raise policy at policy.
func envWithPolicy(policy version.RaisePolicy) environ.Env {
	return envWith(func(p *suiteenv.FactParts) { p.RaisePolicy = policy })
}

// envWithDeadlines is testEnv with its run's deadlines at d.
func envWithDeadlines(d deadline.Deadlines) environ.Env {
	return envWith(func(p *suiteenv.FactParts) { p.Deadlines = d })
}

// testStderr is where a store a test opens prints its notices: the test
// binary's own stderr, which go test shows beside a failure.
func testStderr() io.Writer { return os.Stderr }
