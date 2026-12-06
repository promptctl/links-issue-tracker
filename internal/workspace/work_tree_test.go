package workspace

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Each answer `git cat-file --batch` can write is read by its own arm: a found
// object to exactly the size its header names, newlines and every byte in its
// content included, and a missing one as missing. Output that is not n
// answers is refused, never read short.
func TestParseCatFileBatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		want []catFileObject
	}{
		{"found and missing", "abc commit 3\nxyz\nHEAD:.lit/config.toml missing\n",
			[]catFileObject{{found: true, kind: "commit", content: []byte("xyz")}, {}}},
		{"content holding newlines and a header's shape", "abc blob 21\na\n\nb missing\nc blob 1\nabc blob 0\n\n",
			[]catFileObject{{found: true, kind: "blob", content: []byte("a\n\nb missing\nc blob 1")}, {found: true, kind: "blob", content: []byte{}}}},
		{"both missing", "HEAD^{commit} missing\nHEAD:x missing\n", []catFileObject{{}, {}}},
	} {
		got, err := parseCatFileBatch([]byte(tc.out), 2)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: parseCatFileBatch = %#v, %v; want %#v", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ name, out string }{
		{"one answer of two", "HEAD^{commit} missing\n"},
		{"content shorter than its size", "abc commit 9\nxyz\nHEAD:x missing\n"},
		{"content not ended by a newline", "abc commit 3\nxyzHEAD:x missing\n"},
		{"a header with no size", "abc commit\nxyz\nHEAD:x missing\n"},
	} {
		if got, err := parseCatFileBatch([]byte(tc.out), 2); err == nil {
			t.Errorf("%s: parseCatFileBatch = %#v, want it refused", tc.name, got)
		}
	}
}

// What HEAD holds at a path, asked of a real checkout: nothing before the
// first commit, nothing when HEAD does not hold the path, the stored bytes
// when it does, and a refusal when the path is a directory.
func TestCommittedReadsWhatHeadHolds(t *testing.T) {
	ctx := context.Background()
	root := canonicalTempDir(t)
	run(t, root, "git", "init")
	tree, err := Info{RootDir: root, PrivateGitDir: filepath.Join(root, ".git")}.WorkTree()
	if err != nil {
		t.Fatal(err)
	}
	commit := func(msg string) {
		run(t, root, "git", "add", "-A")
		run(t, root, "git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", msg)
	}
	committed := func(rel string) ([]byte, bool, error) { return tree.Committed(ctx, testEnv(), rel) }

	if content, ok, err := committed(".lit/config.toml"); err != nil || ok || content != nil {
		t.Fatalf("before the first commit: Committed = %q, %t, %v; want nothing held", content, ok, err)
	}
	commit("seed")
	if content, ok, err := committed(".lit/config.toml"); err != nil || ok || content != nil {
		t.Fatalf("a commit without the file: Committed = %q, %t, %v; want nothing held", content, ok, err)
	}
	const content = "[sync]\nreceive = false\n\n"
	if err := os.MkdirAll(filepath.Join(root, ".lit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".lit", "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	commit("config")
	if got, ok, err := committed(".lit/config.toml"); err != nil || !ok || string(got) != content {
		t.Fatalf("a committed file: Committed = %q, %t, %v; want %q", got, ok, err, content)
	}
	if got, ok, err := committed(".lit"); err == nil {
		t.Fatalf("a directory: Committed = %q, %t, nil; want it refused", got, ok)
	}
}

// A workspace with no checkout git directory refuses to make a WorkTree.
func TestAWorkspaceWithNoCheckoutHasNoWorkTree(t *testing.T) {
	if _, err := (Info{RootDir: canonicalTempDir(t)}).WorkTree(); err == nil {
		t.Fatal("WorkTree() of a workspace with no checkout git directory = nil error, want it refused")
	}
}
