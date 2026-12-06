//go:build !windows

package shellquote

import (
	"os/exec"
	"testing"
)

// A quoted word reads back as itself through /bin/sh, whatever characters the
// shell would otherwise expand, split or end a quote on.
func TestAQuotedWordReadsBackAsItselfInSh(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "plain", "two words", "it's", "''", `$HOME`, "`id`", `back\slash`, "line\nbreak", "*?[a]", `"double"`} {
		out, err := exec.Command("/bin/sh", "-c", "printf %s "+Quote(s)).Output()
		if err != nil {
			t.Fatalf("sh -c printf %%s %s: %v", Quote(s), err)
		}
		if string(out) != s {
			t.Errorf("sh read %s back as %q, want %q", Quote(s), out, s)
		}
	}
}
