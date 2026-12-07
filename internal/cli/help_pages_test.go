package cli

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// helpPageOf renders `lit <args> --help`, and the page with its whitespace
// flowed to single spaces, so a sentence the help text wraps reads as the one
// line it is.
func helpPageOf(t *testing.T, args ...string) (page, flowed string) {
	t.Helper()
	page, err := runLit(t, t.TempDir(), append(args, "--help")...)
	if err != nil {
		t.Fatalf("Run(%v --help) error = %v", args, err)
	}
	return page, normalizeWhitespace(page)
}

// wholeHours is d as the help writes a duration, failing the test when d is
// not a whole number of hours the help could have written.
func wholeHours(t *testing.T, d time.Duration) int {
	t.Helper()
	if d <= 0 || d%time.Hour != 0 {
		t.Fatalf("%s is not a whole number of hours; the help states it in hours", d)
	}
	return int(d / time.Hour)
}

// Every embedded help file is the description its command's page opens with:
// a file is wired to the command it names, and to no other.
func TestEveryHelpFileOpensItsCommandsPage(t *testing.T) {
	t.Parallel()
	pages := renderedHelpPages(t)
	files, err := fs.Glob(helpTextFS, "helptext/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("fs.Glob(helptext/*.txt) = %v, %v; want the embedded help files", files, err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(path.Base(file), ".txt")
		page, ok := pages[name]
		if !ok {
			t.Errorf("helptext/%s.txt names no advertised command", name)
			continue
		}
		if !strings.HasPrefix(page, helpText(name)+"\n\n") {
			t.Errorf("lit %s --help does not open with helptext/%s.txt:\n%s", name, name, page)
		}
	}
}

// `lit start --help` is the one list of what blocks a ticket, read by an agent
// to predict a refusal before it tries. Each blocking kind's entry opens with
// the line a refused start prints for that kind, rendered here by the refusal's
// own code with placeholders, so the help is held to the refusal rather than
// to a copy of it: a kind added to the registry, or a reason that reads or
// clears differently, fails here until the help says so. The help states the
// passed-down form once, as a rule over every kind, so every kind's passed-down
// line is held to that rule.
func TestStartHelpNamesEveryReasonAsARefusedStartPrintsIt(t *testing.T) {
	t.Parallel()
	page, flowed := helpPageOf(t, "start")
	// placeholder is what the help writes for the message each kind's refusal
	// names: the blocker's id, the sibling's, the field's name. A label kind
	// names its label from the kind itself.
	placeholder := map[annotation.Kind]string{
		annotation.MissingField:          "<field>",
		annotation.OpenDependency:        "<blocker>",
		annotation.EarlierSiblingPending: "<sibling>",
		annotation.NeedsDesign:           "",
		annotation.External:              "",
	}
	reasonOf := func(kind annotation.Kind, via model.ID) BlockingReason {
		t.Helper()
		reasons := ClassifyReadiness([]annotation.Annotation{{Kind: kind, Message: placeholder[kind], Via: via}}).BlockingReasons()
		if len(reasons) != 1 {
			t.Fatalf("a %s annotation classified as %d reasons, want 1", kind, len(reasons))
		}
		return reasons[0]
	}

	// The passed-down form as the help states it: the reason names the epic
	// holding it, and clears as it clears on that epic or when the ticket moves
	// out from under it.
	const named = " (via epic <E>)"
	const movesOut = "; or when <id> moves out from under <E> (`lit parent set --child <id> --parent <epic>`)"
	for _, form := range []string{"<reason>" + named, "<how it clears on <E>>" + movesOut} {
		if !strings.Contains(flowed, form) {
			t.Errorf("lit start --help does not state the passed-down form\n  %s\n%s", form, page)
		}
	}

	for _, kind := range blockingKinds() {
		if _, ok := placeholder[kind]; !ok {
			t.Errorf("blocking kind %s has no entry: write it in helptext/start.txt and name its placeholder here", kind)
			continue
		}
		own := reasonOf(kind, "")
		if line := own.clearing("<id>"); !strings.Contains(flowed, line) {
			t.Errorf("lit start --help does not print the %s refusal line\n  %s\n%s", kind, line, page)
		}

		onEpic := own.clearing("<E>")
		if !strings.HasPrefix(onEpic, own.Phrase()) {
			t.Fatalf("the %s refusal line %q does not open with its reason %q", kind, onEpic, own.Phrase())
		}
		passed := reasonOf(kind, "<E>")
		if want := own.Phrase() + named; passed.Phrase() != want {
			t.Errorf("a %s reason passed down from <E> reads %q; lit start --help says %q", kind, passed.Phrase(), want)
		}
		if want := passed.Phrase() + strings.TrimPrefix(onEpic, own.Phrase()) + movesOut; passed.clearing("<id>") != want {
			t.Errorf("a %s reason passed down from <E> clears as\n  %s\nlit start --help says\n  %s", kind, passed.clearing("<id>"), want)
		}
	}

	window := config.Defaults().Claims.FreshnessWindow
	if want := fmt.Sprintf("claims.freshness_window (%dh by default)", wholeHours(t, window)); !strings.Contains(flowed, want) {
		t.Errorf("lit start --help does not state the freshness window's default as %q:\n%s", want, page)
	}
}

// `lit backlog --help` defines every verdict a row can carry, in the legend's
// words, and every way the claim line names a holder. Both are read from the
// tables the view renders from, so a verdict or holder added or reworded fails
// here until the help explains it.
func TestBacklogHelpDefinesEveryVerdictAndClaimHolder(t *testing.T) {
	t.Parallel()
	page, flowed := helpPageOf(t, "backlog")
	for _, v := range verdicts {
		if want := "- " + v.name + ": " + v.means; !strings.Contains(flowed, want) {
			t.Errorf("lit backlog --help does not define the verdict %q as the legend does (%q):\n%s", v.name, want, page)
		}
	}

	holders := []string{claimStatement("", "a claim standing above")}
	for holder := range claimHolderCount {
		holders = append(holders, holderBadges[holder]("<name>", "<path> (<branch>)"))
	}
	for _, holder := range holders {
		if !strings.Contains(flowed, "- "+holder+":") {
			t.Errorf("lit backlog --help does not explain the claim holder %q:\n%s", holder, page)
		}
	}

	if want := fmt.Sprintf("(ORPHANED) past %d hours", wholeHours(t, orphanedThreshold)); !strings.Contains(flowed, want) {
		t.Errorf("lit backlog --help does not state the orphaned threshold as %q:\n%s", want, page)
	}
}

// A bulk transition runs its single verb's checks, so its help names that verb
// as the one that decides what is refused.
func TestBulkTransitionHelpNamesItsVerb(t *testing.T) {
	t.Parallel()
	page, flowed := helpPageOf(t, "bulk", "start")
	if want := "A ticket `lit start` would refuse is refused here in the same words"; !strings.Contains(flowed, want) {
		t.Errorf("lit bulk start --help does not name lit start as what decides a refusal (%q):\n%s", want, page)
	}
}

// A subcommand that is itself a command group answers `--help` with the
// group's own help, never with its default action's flags or a page reached
// only after the store opens.
func TestANestedGroupAnswersHelpWithItsOwnHelp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path []string
		help *HelpRequestedError
	}{
		{[]string{"sync", "remote"}, syncRemoteFamily.help()},
		{[]string{"sync", "reconcile"}, reconcileFamily.help()},
		{[]string{"bulk", "label"}, bulkLabelFamily.help()},
	} {
		t.Run(strings.Join(row.path, " "), func(t *testing.T) {
			t.Parallel()
			if page, _ := helpPageOf(t, row.path...); page != helpPage(row.help.Detail, row.help.Usage) {
				t.Errorf("lit %s --help = %q, want the group's help %q", strings.Join(row.path, " "), page, row.help.Usage)
			}
		})
	}
}
