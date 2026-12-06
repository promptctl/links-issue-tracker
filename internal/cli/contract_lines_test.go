package cli

import (
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A push that raised the remote to a contract says so in every mode, with the
// lit versions it locked out and the command that undoes it. A row the gate
// cannot judge prints on every push with the command that clears it; every
// other hold, and a lost race, prints only under --verbose.
func TestAPushSaysWhatItDidAboutItsContract(t *testing.T) {
	t.Parallel()
	origin := remoteName(t, "origin")
	raised := storage.ContractStep{Outcome: storage.ContractRaised, Schema: 13, Expand: 12, LockedOutThrough: "0.29.0"}
	held := storage.ContractStep{Outcome: storage.ContractHeld, Schema: 13, Expand: 12, Holds: []storage.ContractHold{
		{Kind: storage.ContractWriterBehind, Writer: "ws-b", Reason: "writer ws-b runs lit 0.29.0"},
		{Kind: storage.ContractMalformed, Writer: "ws-c", Reason: "writer ws-c cannot be judged"},
		{Kind: storage.ContractWriterAhead, Writer: "ws-d", Reason: "writer ws-d is dated 2099-01-01"},
	}}
	raced := storage.ContractStep{Outcome: storage.ContractRaceLost, Schema: 13, Expand: 12}
	skipped := storage.ContractStep{Outcome: storage.ContractSkipped, Schema: 13, Expand: 12}
	broken := storage.ContractStep{Outcome: storage.ContractHeld, Schema: 13, Expand: 12, Holds: []storage.ContractHold{
		{Kind: storage.ContractChangesColumns, Reason: "contract v13 changes columns (adds t.c int)"},
	}}
	for _, tc := range []struct {
		name    string
		step    storage.ContractStep
		named   bool
		verbose bool
		want    []string
	}{
		{"raised", raised, false, false, []string{"raised origin/master to schema 13", "lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12"}},
		{"raised, locking out no release", storage.ContractStep{Outcome: storage.ContractRaised, Schema: 13, Expand: 12}, false, false, []string{"raised origin/master to schema 13", "undo: lit downgrade --schema 12"}},
		{"held", held, false, false, []string{"contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` clears a row whose checkout is gone", "contract v13 is held: writer ws-d is dated 2099-01-01; `lit sync forget-writer ws-d` clears a row whose checkout is gone"}},
		{"held, verbose", held, false, true, []string{"contract v13 is held: writer ws-b runs lit 0.29.0", "contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` clears a row whose checkout is gone", "contract v13 is held: writer ws-d is dated 2099-01-01; `lit sync forget-writer ws-d` clears a row whose checkout is gone"}},
		{"race lost", raced, false, false, nil},
		{"race lost, verbose", raced, false, true, []string{"contract v13: another push moved origin/master first; the next push gates it again"}},
		{"no contract", storage.ContractStep{}, false, true, nil},
		{"raised on a named remote", raised, true, false, []string{"raised origin/master to schema 13", "lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12 --remote origin"}},
		{"skipped", skipped, false, false, nil},
		{"changes columns", broken, false, false, []string{"contract v13 is held: contract v13 changes columns (adds t.c int)"}},
		{"skipped, verbose", skipped, false, true, []string{"contract v13: a forced push runs no gate; the next push gates it"}},
	} {
		if got := contractLines(tc.step, origin, "master", tc.named, tc.verbose); !slices.Equal(got, tc.want) {
			t.Errorf("%s: contractLines = %q, want %q", tc.name, got, tc.want)
		}
	}
}
