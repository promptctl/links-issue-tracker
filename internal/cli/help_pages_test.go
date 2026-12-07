package cli

import (
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/annotation"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// helpPageOf renders `lit <args> --help` with its whitespace flowed to single
// spaces, so a sentence the help text wraps reads as the one line it is.
func helpPageOf(t *testing.T, args ...string) (page, flowed string) {
	t.Helper()
	page, err := runLit(t, t.TempDir(), append(args, "--help")...)
	if err != nil {
		t.Fatalf("Run(%v --help) error = %v", args, err)
	}
	return page, strings.Join(strings.Fields(page), " ")
}

// `lit start --help` is the one list of what blocks a ticket, read by an agent
// to predict a refusal before it tries. Each blocking kind's entry opens with
// the line a refused start prints for that kind, rendered here by the refusal's
// own code with placeholders, so the help is held to the refusal rather than
// to a copy of it: a kind added to the registry, or a reason that reads or
// clears differently, fails here until the help says so. The passed-down form
// is one rule for every kind, so the help states it once and is checked once.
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
	for _, kind := range blockingKinds() {
		if _, ok := placeholder[kind]; !ok {
			t.Errorf("blocking kind %s has no entry: write it in helptext/start.txt and name its placeholder here", kind)
			continue
		}
		if line := reasonOf(kind, "").clearing("<id>"); !strings.Contains(flowed, line) {
			t.Errorf("lit start --help does not print the %s refusal line\n  %s\n%s", kind, line, page)
		}
	}

	own, passed := reasonOf(annotation.OpenDependency, ""), reasonOf(annotation.OpenDependency, "<E>")
	phrased := "<reason>" + strings.TrimPrefix(passed.Phrase(), own.Phrase())
	cleared := "<how it clears on <E>>" + strings.TrimPrefix(passed.clearing("<id>"), passed.Phrase()+": "+passed.by.Clears(passed.Detail, "<E>"))
	for _, line := range []string{phrased, cleared} {
		if !strings.Contains(flowed, line) {
			t.Errorf("lit start --help does not state the passed-down form\n  %s\n%s", line, page)
		}
	}
}

// A command family's help describes the family before its usage line, so
// `lit dep --help` and `lit label --help` say what an edge and a label do
// rather than only how to type the command.
func TestFamilyHelpDescribesTheFamilyAboveItsUsage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		family  string
		opening string
		usage   string
	}{
		{"dep", "Add, remove and list the relationships between tickets.", depFamily.usage},
		{"label", "Add and remove a ticket's labels:", labelFamily.usage},
	} {
		t.Run(row.family, func(t *testing.T) {
			t.Parallel()
			page, _ := helpPageOf(t, row.family)
			if !strings.HasPrefix(page, row.opening) || !strings.HasSuffix(page, "\n\n"+row.usage+"\n") {
				t.Errorf("lit %s --help = %q, want its description opening %q and its usage line last", row.family, page, row.opening)
			}
		})
	}
}

// `lit backlog --help` defines every verdict a row can carry and every way the
// claim line names a holder, in the words the view prints. Both are rendered
// here by the view's own code, so a verdict or holder added or reworded fails
// here until the help explains it.
func TestBacklogHelpDefinesEveryVerdictAndClaimHolder(t *testing.T) {
	t.Parallel()
	page, flowed := helpPageOf(t, "backlog")
	for _, name := range verdictNames {
		if !strings.Contains(flowed, "- "+name+":") {
			t.Errorf("lit backlog --help does not define the verdict %q:\n%s", name, page)
		}
	}

	self := model.NewAttribution("aaaaaaaaaaaa", "ws")
	foreign := model.NewAttribution("bbbbbbbbbbbb", "ws")
	addresses := map[model.Attribution]workspace.Checkout{elsewhereHolder: {Path: "<path>", Branch: "<branch>"}}
	heldBy := func(by model.Attribution) claims.Held { return claims.Held{Tenure: claims.Tenure{By: by}} }
	holders := []string{
		claimPrefix(heldBy(self), self, addresses),
		claimPrefix(heldBy(elsewhereHolder), self, addresses),
		strings.TrimSuffix(claimPrefix(heldBy(foreign), self, addresses), nameCheckout(foreign)) + "<name>",
		claimPrefix(heldBy(model.Attribution{}), self, addresses),
		claimStatement("", "a claim standing above"),
	}
	for _, holder := range holders {
		if !strings.Contains(flowed, "- "+holder+":") {
			t.Errorf("lit backlog --help does not explain the claim holder %q:\n%s", holder, page)
		}
	}
}
