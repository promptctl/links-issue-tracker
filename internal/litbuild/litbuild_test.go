package litbuild

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The module root is where ./cmd/lit lives, found from this package's source
// whatever the working directory — this test's own cwd is internal/litbuild.
func TestModuleRootHoldsTheLitModule(t *testing.T) {
	t.Parallel()
	root, err := ModuleRoot()
	if err != nil {
		t.Fatalf("ModuleRoot() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "lit", "main.go")); err != nil {
		t.Errorf("ModuleRoot() = %q, which holds no cmd/lit/main.go: %v", root, err)
	}
}

// A lit this host runs must be built for this host, so a GOOS or GOARCH the
// caller's environment carries for another platform does not reach the build:
// the environment the build runs under names the host's.
func TestTheBuildTargetsTheHostWhateverTheEnvironmentNames(t *testing.T) {
	t.Parallel()
	environ := []string{"GOOS=plan9", "GOARCH=mips", "HOME=/h"}
	build := buildCommand(context.Background(), "/root", "/out/lit", false, environ)
	got := map[string]string{}
	for _, kv := range build.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			got[k] = v
		}
	}
	for key, want := range map[string]string{"GOOS": runtime.GOOS, "GOARCH": runtime.GOARCH, "HOME": "/h"} {
		if got[key] != want {
			t.Errorf("the build runs with %s=%q, want %q (environment handed in: %q)", key, got[key], want, environ)
		}
	}
}
