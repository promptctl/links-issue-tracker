package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// startFacts is what the last invocation's event says about the claim its
// start took: whether the lane was held, whether Apply reported a handover,
// and whether the start announced it.
func startFacts(t *testing.T) map[string]any {
	t.Helper()
	facts := map[string]any{}
	for key, value := range writtenFacts(t, lastEvent(t)) {
		if strings.HasPrefix(key, "start.") {
			facts[key] = value
		}
	}
	return facts
}

// TestStartRefusesAndThenTakesOverAFreshForeignClaim is the ticket's own
// acceptance line, driven end-to-end: "an agent without a TTY can take over
// a fresh-claimed lane only by passing the explicit flag." Two checkouts
// over one store, exactly as claims_attribution_test.go and
// next_claims_e2e_test.go drive their scenarios — the claim being tested is
// about evidence that actually made the trip through sync, not an in-process
// stub.
func TestStartRefusesAndThenTakesOverAFreshForeignClaim(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	// resolveIdentity prefers CLAUDE_CODE_SESSION_ID over --by whenever
	// it is set, which would flatten alpha's and bravo's assignees to one value
	// if this process inherited it from an agent's own shell. Clearing it makes
	// --by the real identity source, as CLAUDE_CODE_SESSION_ID is for a
	// real agent session, so this test drives the two-distinct-identities case.
	// The shared-identity case is its own test below, and it transfers too.
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")

	alpha := filepath.Join(base, "alpha")
	runGit(t, base, "clone", remote, "alpha")
	runGit(t, alpha, "config", "user.email", "a@a.co")
	runGit(t, alpha, "config", "user.name", "alpha")
	if err := os.WriteFile(filepath.Join(alpha, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write readme error = %v", err)
	}
	runGit(t, alpha, "add", "-A")
	runGit(t, alpha, "commit", "-m", "seed")
	runGit(t, alpha, "push", "origin", "HEAD")
	runCLIInDir(t, alpha, "init", "--skip-hooks")

	epic := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "takeover epic", "--topic", "takeover-e2e", "--type", "epic"))
	ticket := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "the one ticket of its epic", "--topic", "takeover-e2e", "--type", "task", "--parent", epic))
	runCLIInDir(t, alpha, "start", ticket, "--by", "alpha-agent")
	runCLIInDir(t, alpha, "sync", "push", "--set-upstream")

	bravo := filepath.Join(base, "bravo")
	runGit(t, base, "clone", remote, "bravo")
	runGit(t, bravo, "config", "user.email", "b@b.co")
	runGit(t, bravo, "config", "user.name", "bravo")
	runCLIInDir(t, bravo, "init", "--skip-hooks")

	// A start that cannot land is refused before the takeover gate, so the
	// caller is never sent to --take for a start that would still fail.
	out, err := runCLIInDirAllowError(t, bravo, "start", ticket, "--by", "Doe, J")
	if err == nil || !strings.Contains(err.Error(), "cannot contain commas") || strings.Contains(out+err.Error(), "--take") {
		t.Fatalf("start %s --by %q = %q, %v; want the comma refusal ahead of the takeover gate", ticket, "Doe, J", out, err)
	}

	// Fresh foreign claim, no --take: refused, and the refusal names the
	// holder and instructs the flag rather than failing silently.
	// [LAW:no-silent-failure]
	out, err = runCLIInDirAllowError(t, bravo, "start", ticket, "--by", "bravo-agent")
	if err == nil {
		t.Fatalf("start %s without --take = %q, want a refusal (alpha's claim is fresh)", ticket, out)
	}
	if !strings.Contains(err.Error(), "--take") {
		t.Fatalf("refusal error = %v, want it to instruct --take", err)
	}
	if !strings.HasPrefix(err.Error(), ticket+" is held by stream ") || strings.Contains(err.Error(), "alpha-agent") {
		t.Fatalf("refusal error = %v, want provenance naming the holding checkout and nothing else", err)
	}
	// What the caller is told to do next is the rendered remediation. The gate
	// is a refusal, and the act that clears it is the flag.
	var stderr strings.Builder
	if code := WriteCommandError(&stderr, err); code != ExitValidation {
		t.Fatalf("refusal exit = %d, want %d (a refusal, not a fault):\n%s", code, ExitValidation, stderr.String())
	}
	_, remediation, found := strings.Cut(stderr.String(), "remediation: ")
	if !found {
		t.Fatalf("refusal rendered no remediation line:\n%s", stderr.String())
	}
	if !strings.Contains(remediation, "--take") {
		t.Fatalf("remediation = %q, want it to name --take", remediation)
	}
	for _, fault := range []string{"Retry the command", "lit doctor"} {
		if strings.Contains(remediation, fault) {
			t.Fatalf("remediation = %q, want no fault advice (%q)", remediation, fault)
		}
	}

	// Same command, --take: proceeds, and the takeover is visible in the
	// output rather than silent.
	out = runCLIInDir(t, bravo, "start", ticket, "--by", "bravo-agent", "--take")
	if !strings.Contains(out, "taking over") {
		t.Fatalf("start %s --take = %q, want it to announce the takeover", ticket, out)
	}
	// The transfer line itself, composed, not sampled: it names the checkout on
	// each side, and substring checks would pass on a dropped one.
	bothCheckouts := regexp.MustCompile(`claim transferred: (stream [a-z0-9]+) -> ([^\n]+)\n`)
	checkouts := bothCheckouts.FindStringSubmatch(out)
	if checkouts == nil || strings.Contains(checkouts[0], "agent") {
		t.Fatalf("start %s --take = %q, want the transfer line naming both checkouts and nothing else", ticket, out)
	}
	if checkouts[1] == checkouts[2] {
		t.Fatalf("transfer notice = %q, want two different checkouts: alpha and bravo are different clones", out)
	}
	if got, want := startFacts(t), map[string]any{"start.blocking": []any{}, "start.takes": true, "start.lane_family_issues": float64(1), "start.lane_held": true, "start.handover": true, "start.transfer_announced": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("takeover start event facts = %v, want %v", got, want)
	}

	// The lane is now bravo's: starting it again, still as bravo-agent, is
	// the happy path — no confirmation, no warning, no ceremony.
	out = runCLIInDir(t, bravo, "start", ticket, "--by", "bravo-agent")
	if strings.Contains(out, "claimed") || strings.Contains(out, "--take") {
		t.Fatalf("start %s on bravo's own lane = %q, want no takeover ceremony", ticket, out)
	}
	if got, want := startFacts(t), map[string]any{"start.blocking": []any{}, "start.takes": false, "start.lane_family_issues": float64(1), "start.lane_held": true, "start.handover": false, "start.transfer_announced": false}; !reflect.DeepEqual(got, want) {
		t.Fatalf("own-lane start event facts = %v, want %v", got, want)
	}
}

// TestStartOnAnExpiredForeignClaimIsSilent: alpha's claim has expired by the
// time bravo looks, and bravo's start reads exactly as a start on a ticket
// nobody ever touched — no refusal, no provenance line, no advisory to check
// for unmerged work, no transfer notice. An expired claim is not a claim, so
// there is nothing for the gate to inform anybody of.
//
// The freshness window is configured down to force alpha's claim to expire by
// the time bravo looks, rather than waiting out the real default — the same
// technique config_test.go uses to make claims.freshness_window a controllable
// test input.
func TestStartOnAnExpiredForeignClaimIsSilent(t *testing.T) {
	t.Parallel()
	isolateEvents(t)
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")

	alpha := filepath.Join(base, "alpha")
	runGit(t, base, "clone", remote, "alpha")
	runGit(t, alpha, "config", "user.email", "a@a.co")
	runGit(t, alpha, "config", "user.name", "alpha")
	if err := os.WriteFile(filepath.Join(alpha, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write readme error = %v", err)
	}
	runGit(t, alpha, "add", "-A")
	runGit(t, alpha, "commit", "-m", "seed")
	runGit(t, alpha, "push", "origin", "HEAD")
	runCLIInDir(t, alpha, "init", "--skip-hooks")

	epic := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "takeover epic", "--topic", "takeover-e2e", "--type", "epic"))
	ticket := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "the one ticket of its epic", "--topic", "takeover-e2e", "--type", "task", "--parent", epic))
	runCLIInDir(t, alpha, "start", ticket, "--by", "alpha-agent")
	runCLIInDir(t, alpha, "sync", "push", "--set-upstream")

	bravo := filepath.Join(base, "bravo")
	runGit(t, base, "clone", remote, "bravo")
	runGit(t, bravo, "config", "user.email", "b@b.co")
	runGit(t, bravo, "config", "user.name", "bravo")
	runCLIInDir(t, bravo, "init", "--skip-hooks")

	writeTinyFreshnessWindow(t, bravo)
	waitPastFreshnessWindow(t)

	out := runCLIInDir(t, bravo, "start", ticket, "--by", "bravo-agent")
	// The write still hands alpha's record over to bravo; it is the lane's
	// standing that keeps the handover unannounced, and the event says which.
	if got, want := startFacts(t), map[string]any{"start.blocking": []any{}, "start.takes": true, "start.lane_family_issues": float64(1), "start.lane_held": false, "start.handover": true, "start.transfer_announced": false}; !reflect.DeepEqual(got, want) {
		t.Fatalf("start over an expired claim event facts = %v, want %v", got, want)
	}
	// "--take", "take over" and "taking over" rather than a bare "take": the
	// fixture's topic is takeover-e2e, and the ticket id carries it.
	for _, residue := range []string{"claimed", "stale", "check for unmerged", "--take", "take over", "taking over", "claim transferred"} {
		if strings.Contains(out, residue) {
			t.Fatalf("start %s over an expired claim = %q, want no %q: an expired claim is not a claim, and the start reads as one on an untouched ticket", ticket, out, residue)
		}
	}
	if !strings.Contains(out, ticket) {
		t.Fatalf("start %s over an expired claim = %q, want the ordinary start summary naming the ticket", ticket, out)
	}
}

// waitPastFreshnessWindow sleeps long enough that any evidence timestamped
// before the call reads as older than a 1ms claims.freshness_window.
func waitPastFreshnessWindow(t *testing.T) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
}

// writeTinyFreshnessWindow puts in force in dir's checkout a
// claims.freshness_window short enough that any claim already on disk has
// expired the moment waitPastFreshnessWindow returns.
func writeTinyFreshnessWindow(t *testing.T, dir string) {
	t.Helper()
	writeCheckoutProject(t, dir, "[claims]\nfreshness_window = \"1ms\"\n")
}

// TestStartTakesOverALiveLaneUnderOneSharedIdentity is the takeover that
// carries no assignee change at all.
//
// Both checkouts name the SAME assignee, which is not a contrived case but the
// ordinary one — a checkout driving no agent session resolves no assignee
// whatsoever, so every checkout one person runs looks identical on that axis,
// and two worktrees of one agent session share a session id. Ownership is keyed
// on the checkout, not the assignee, so this IS a transfer; a write side
// comparing assignees would read it as a repeated self-start, exit 0, record
// nothing, and leave both checkouts believing they held the lane.
// [LAW:no-silent-failure]
func TestStartTakesOverALiveLaneUnderOneSharedIdentity(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")

	alpha := filepath.Join(base, "alpha")
	runGit(t, base, "clone", remote, "alpha")
	runGit(t, alpha, "config", "user.email", "a@a.co")
	runGit(t, alpha, "config", "user.name", "alpha")
	if err := os.WriteFile(filepath.Join(alpha, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write readme error = %v", err)
	}
	runGit(t, alpha, "add", "-A")
	runGit(t, alpha, "commit", "-m", "seed")
	runGit(t, alpha, "push", "origin", "HEAD")
	runCLIInDir(t, alpha, "init", "--skip-hooks")

	// One identity, both checkouts. Every start below names it.
	const shared = "one-identity"
	epic := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "takeover epic", "--topic", "takeover-e2e", "--type", "epic"))
	ticket := extractTicketID(t, runCLIInDir(t, alpha, "new", "--title", "the one ticket of its epic", "--topic", "takeover-e2e", "--type", "task", "--parent", epic))
	runCLIInDir(t, alpha, "start", ticket, "--by", shared)
	runCLIInDir(t, alpha, "sync", "push", "--set-upstream")

	bravo := filepath.Join(base, "bravo")
	runGit(t, base, "clone", remote, "bravo")
	runGit(t, bravo, "config", "user.email", "b@b.co")
	runGit(t, bravo, "config", "user.name", "bravo")
	runCLIInDir(t, bravo, "init", "--skip-hooks")

	// The holder is the checkout, so one identity in a second checkout is a
	// second holder: without --take its start is refused, naming the checkout
	// that holds the ticket.
	if _, err := runCLIInDirAllowError(t, bravo, "start", ticket, "--by", shared); err == nil || !strings.HasPrefix(err.Error(), ticket+" is held by stream ") {
		t.Fatalf("start %s in a second checkout of the same identity = %v, want the refusal naming alpha's checkout", ticket, err)
	}

	// Alpha's claim is live, so the takeover is the deliberate --take crossing;
	// the notice it prints is the subject here.
	out := runCLIInDir(t, bravo, "start", ticket, "--by", shared, "--take")
	if !strings.Contains(out, "claim transferred") {
		t.Fatalf("start %s --take over a live lane of the same identity = %q, want the transfer announced", ticket, out)
	}
	// The assignee is identical on both sides, so the stream labels are the only
	// thing in that line that can say anything moved.
	if !strings.Contains(out, "stream ") {
		t.Fatalf("transfer notice = %q, want the checkouts named: the assignee is the same on both sides and names nothing", out)
	}

	// The lane is now bravo's, and that is a fact about the RECORD rather than
	// about the line just printed: a second start by bravo is the happy path —
	// no gate, no notice — which is only true if the first start wrote the
	// establishing event that moved the lane here.
	out = runCLIInDir(t, bravo, "start", ticket, "--by", shared)
	if strings.Contains(out, "claim transferred") || strings.Contains(out, "--take") {
		t.Fatalf("start %s on bravo's own lane = %q, want no ceremony and no transfer notice: nothing moved", ticket, out)
	}
}

// TestStartOnAPresetAssigneeAnnouncesNoTransfer pins the distinction between an
// assignee and a holder. `lit new --assignee X` writes a row field and no
// establishing event, so nobody holds the ticket, and its first start must
// stay silent.
//
// A sibling is started and finished first so the lane is held when the preset
// ticket is, with nothing ahead of it in the lane to refuse its start:
// on an unclaimed lane the notice is never asked for, and the case would pass
// whatever the handover said. On a held lane it is the handover Apply reports
// that has to be absent, and reading "assignee set at creation" as "previously
// held" there prints `claim transferred: alice -> alice` for a ticket's
// first-ever start. Every other test here creates its ticket without
// --assignee, so the prior claimant is the exact zero value and the branch
// never fires.
func TestStartOnAPresetAssigneeAnnouncesNoTransfer(t *testing.T) {
	t.Parallel()
	setRunEnv(t, "CLAUDE_CODE_SESSION_ID", "")
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "remote.git")
	remote := filepath.Join(base, "remote.git")

	repo := filepath.Join(base, "solo")
	runGit(t, base, "clone", remote, "solo")
	runGit(t, repo, "config", "user.email", "a@a.co")
	runGit(t, repo, "config", "user.name", "solo")
	if err := os.WriteFile(filepath.Join(repo, "readme.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write readme error = %v", err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "seed")
	runGit(t, repo, "push", "origin", "HEAD")
	runCLIInDir(t, repo, "init", "--skip-hooks")

	epic := extractTicketID(t, runCLIInDir(t, repo, "new", "--title", "takeover epic", "--topic", "takeover-e2e", "--type", "epic"))
	sibling := extractTicketID(t, runCLIInDir(t, repo, "new", "--title", "sibling", "--topic", "takeover-e2e", "--type", "task", "--parent", epic))
	ticket := extractTicketID(t, runCLIInDir(t, repo, "new", "--title", "preset", "--topic", "takeover-e2e", "--type", "task", "--parent", epic, "--assignee", "alice"))
	runCLIInDir(t, repo, "start", sibling, "--by", "alice")
	runCLIInDir(t, repo, "done", sibling, "--by", "alice")

	out := runCLIInDir(t, repo, "start", ticket, "--by", "alice")
	if strings.Contains(out, "claim transferred") {
		t.Fatalf("first start of %s = %q, want no transfer notice: an assignee set at creation is a field, not a hold", ticket, out)
	}

	// The same command once the lane IS held, from a second checkout, announces
	// the change, so the silence above is the preset case specifically and not
	// a dead notice.
	runCLIInDir(t, repo, "sync", "push", "--set-upstream")
	other := filepath.Join(base, "other")
	runGit(t, base, "clone", remote, "other")
	runGit(t, other, "config", "user.email", "b@b.co")
	runGit(t, other, "config", "user.name", "other")
	runCLIInDir(t, other, "init", "--skip-hooks")
	out = runCLIInDir(t, other, "start", ticket, "--by", "bob", "--take")
	if !strings.Contains(out, "claim transferred") {
		t.Fatalf("start %s over a held lane from a second checkout = %q, want the transfer announced", ticket, out)
	}
}
