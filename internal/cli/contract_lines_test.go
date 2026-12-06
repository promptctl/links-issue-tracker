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
	}}
	raced := storage.ContractStep{Outcome: storage.ContractRaceLost, Schema: 13, Expand: 12}
	for _, tc := range []struct {
		name    string
		step    storage.ContractStep
		verbose bool
		want    []string
	}{
		{"raised", raised, false, []string{"raised origin/master to schema 13", "lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12"}},
		{"raised, locking out no release", storage.ContractStep{Outcome: storage.ContractRaised, Schema: 13, Expand: 12}, false, []string{"raised origin/master to schema 13", "undo: lit downgrade --schema 12"}},
		{"held", held, false, []string{"contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` clears a row whose checkout is gone"}},
		{"held, verbose", held, true, []string{"contract v13 is held: writer ws-b runs lit 0.29.0", "contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` clears a row whose checkout is gone"}},
		{"race lost", raced, false, nil},
		{"race lost, verbose", raced, true, []string{"contract v13: another push moved origin/master first; the next push gates it again"}},
		{"no contract", storage.ContractStep{}, true, nil},
	} {
		if got := contractLines(tc.step, origin, "master", tc.verbose); !slices.Equal(got, tc.want) {
			t.Errorf("%s: contractLines = %q, want %q", tc.name, got, tc.want)
		}
	}
}
