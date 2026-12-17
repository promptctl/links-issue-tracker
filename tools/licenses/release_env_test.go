package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseEnvironmentSelectsActualDependencies(t *testing.T) {
	// This invokes go list on real, independently tagged modules. It exercises
	// Go's handling of GOFLAGS as well as GoReleaser's environment precedence.
	dir := t.TempDir()
	write := func(path, contents string) {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"inherited", "global", "build", "explicit"}
	mod := "module example.test/app\n\ngo 1.23\n\nrequire (\n"
	for _, name := range names {
		mod += " example.test/" + name + " v0.0.0\n"
		write(name+"/go.mod", "module example.test/"+name+"\n\ngo 1.23\n")
		write(name+"/dep.go", "package dep\n")
		write(name+".go", "//go:build "+name+"\n\npackage app\nimport _ \"example.test/"+name+"\"\n")
	}
	mod += ")\n"
	for _, name := range names {
		mod += "replace example.test/" + name + " => ./" + name + "\n"
	}
	write("go.mod", mod)
	write("app.go", "package app\n")
	t.Setenv("GOFLAGS", "-tags=inherited")
	t.Setenv("CGO_ENABLED", "0")
	for _, tc := range []struct {
		name   string
		build  releaseBuild
		global []string
		want   string
	}{
		{"inherited", releaseBuild{}, nil, "inherited"},
		{"global", releaseBuild{}, []string{"GOFLAGS=-tags=global"}, "global"},
		{"build overrides global", releaseBuild{Env: []string{"GOFLAGS=-tags=build"}}, []string{"GOFLAGS=-tags=global"}, "build"},
		{"flags override environment", releaseBuild{Env: []string{"GOFLAGS=-tags=build"}, Flags: []string{"-tags=explicit"}}, []string{"GOFLAGS=-tags=global"}, "explicit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := tc.build.listCommand(".", releaseTarget{"linux", "amd64"}, tc.global)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Dir = dir
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			mods, err := parseModuleList(string(out))
			if err != nil {
				t.Fatal(err)
			}
			if len(mods) != 1 || mods[0].Path != "example.test/"+tc.want {
				t.Fatalf("selected modules = %v, want only %s (output %q)", mods, tc.want, strings.TrimSpace(string(out)))
			}
		})
	}
}
