package cli

import (
	"slices"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A push that raised the remote to a contract, or may have, says so in every
// mode: the schema, the lit versions it locked out, and the undo, which steps
// back every contract the raise carried and names the remote when the push
// named one. A hold a person must act on prints on every
// push; every other hold, a lost race and a skipped gate print only under
// --verbose.
func TestAPushSaysWhatItDidAboutItsContract(t *testing.T) {
	t.Parallel()
	origin := remoteName(t, "origin")
	raised := storage.ContractStep{Outcome: storage.ContractRaised, Schema: 13, Lowest: 13, LockedOutThrough: "0.29.0"}
	held := storage.ContractStep{Outcome: storage.ContractHeld, Schema: 13, Holds: []storage.ContractHold{
		{Kind: storage.ContractWriterBehind, Writer: "ws-b", Reason: "writer ws-b runs lit 0.29.0"},
		{Kind: storage.ContractMalformed, Writer: "ws-c", Reason: "writer ws-c cannot be judged"},
		{Kind: storage.ContractApplyFailed, Reason: "contract v13 does not apply: it changes columns (adds t.c int)"},
	}}
	raced := storage.ContractStep{Outcome: storage.ContractRaceLost, Schema: 13}
	skipped := storage.ContractStep{Outcome: storage.ContractSkipped, Schema: 13}
	for _, tc := range []struct {
		name    string
		step    storage.ContractStep
		named   bool
		verbose bool
		want    []string
	}{
		{"raised", raised, false, false, []string{"raised origin/master to schema 13", "lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12"}},
		{"raised on a named remote", raised, true, false, []string{"raised origin/master to schema 13", "lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12 --remote origin"}},
		{"raised, locking out no release", storage.ContractStep{Outcome: storage.ContractRaised, Schema: 13, Lowest: 13}, false, false, []string{"raised origin/master to schema 13", "undo: lit downgrade --schema 12"}},
		{"raised through two contracts", storage.ContractStep{Outcome: storage.ContractRaised, Schema: 15, Lowest: 13}, false, false, []string{"raised origin/master to schema 15", "undo: lit downgrade --schema 12"}},
		{"held", held, false, false, []string{
			"contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` drops a row whose checkout is gone",
			"contract v13 is held: contract v13 does not apply: it changes columns (adds t.c int)",
		}},
		{"held, verbose", held, false, true, []string{
			"contract v13 is held: writer ws-b runs lit 0.29.0",
			"contract v13 is held: writer ws-c cannot be judged; `lit sync forget-writer ws-c` drops a row whose checkout is gone",
			"contract v13 is held: contract v13 does not apply: it changes columns (adds t.c int)",
		}},
		{"a hold kind not named", storage.ContractStep{Outcome: storage.ContractHeld, Schema: 13, Holds: []storage.ContractHold{{Kind: "new_kind", Reason: "a reason"}}}, false, false, []string{"contract v13 is held: a reason"}},
		{"race lost", raced, false, false, nil},
		{"race lost, verbose", raced, false, true, []string{"contract v13: another push moved origin/master first; the next push gates it again"}},
		{"skipped", skipped, false, false, nil},
		{"skipped, verbose", skipped, false, true, []string{"contract v13: a forced push runs no gate; the next push gates it"}},
		{"possibly raised", storage.ContractStep{Outcome: storage.ContractRaiseUnsettled, Schema: 13, Lowest: 13, LockedOutThrough: "0.29.0"}, false, false, []string{
			"may have raised origin/master to schema 13: the push carrying it reached the remote and its answer was lost; `lit sync fetch --remote origin` shows whether it took it",
			"lit 0.29.0 and older can no longer write to it", "undo: lit downgrade --schema 12",
		}},
		{"taken", storage.ContractStep{Outcome: storage.ContractTaken, Schema: 13}, false, false, nil},
		{"taken, verbose", storage.ContractStep{Outcome: storage.ContractTaken, Schema: 13}, false, true, []string{"contract v13: another push already raised origin/master to it"}},
		{"schema held", storage.ContractStep{Outcome: storage.ContractHeld, Schema: 13, Holds: []storage.ContractHold{{Kind: storage.ContractSchemaHeld, Reason: "held"}}}, false, false, nil},
		{"no contract", storage.ContractStep{}, false, true, nil},
	} {
		if got := contractLines(tc.step, origin, "master", tc.named, tc.verbose); !slices.Equal(got, tc.want) {
			t.Errorf("%s: contractLines = %q, want %q", tc.name, got, tc.want)
		}
	}
}
