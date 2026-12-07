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
// the build's own value of each, the last one, as os/exec passes a repeated
// key, is the host's.
func TestTheBuildTargetsTheHostWhateverTheEnvironmentNames(t *testing.T) {
	t.Parallel()
	otherOS, otherArch := "plan9", "mips"
	environ := []string{"GOOS=" + otherOS, "GOARCH=" + otherArch, "HOME=/h"}
	build := buildCommand(context.Background(), "/root", "/out/lit", false, environ)
	for key, want := range map[string]string{"GOOS": runtime.GOOS, "GOARCH": runtime.GOARCH} {
		if got := lastValue(build.Env, key); got != want {
			t.Errorf("the build's %s = %q, want the host's %q (environment handed in: %q)", key, got, want, environ)
		}
	}
	if got := lastValue(build.Env, "HOME"); got != "/h" {
		t.Errorf("the build's HOME = %q, want the inherited %q: the rest of the environment carries through", got, "/h")
	}
}

// lastValue is key's value in env as os/exec passes it: a repeated key's last.
func lastValue(env []string, key string) string {
	value := ""
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			value = v
		}
	}
	return value
}
