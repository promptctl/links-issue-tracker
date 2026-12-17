package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// seedEpicRaw creates a top-level epic through the store and returns its id:
// the container a test's tasks live inside, since a task is never outside one.
func seedEpicRaw(t *testing.T, ctx context.Context, ap *app.App, title, topic string) model.ID {
	t.Helper()
	prefix, err := ap.Workspace.IssuePrefix.Mintable()
	if err != nil {
		t.Fatalf("Mintable() error = %v", err)
	}
	epic, err := ap.Store.CreateIssue(ctx, storage.CreateIssueInput{Prefix: prefix.Value(), Title: storage.MustParseTitle(title), Lane: storage.DefaultLane, Topic: topic, IssueType: model.TypeEpic})
	if err != nil {
		t.Fatalf("CreateIssue(epic %q) error = %v", title, err)
	}
	return epic.ID
}

// seedTaskIn creates a task through the CLI inside the epic epicID and returns
// its id.
func seedTaskIn(t *testing.T, ctx context.Context, ap *app.App, title string, epicID model.ID) model.ID {
	t.Helper()
	var out bytes.Buffer
	if err := runNew(t, ctx, &out, ap, []string{"--title", title, "--topic", "redirect", "--type", "task", "--parent", epicID.Raw()}); err != nil {
		t.Fatalf("runNew(%q) error = %v", title, err)
	}
	return model.ID(strings.Fields(out.String())[0])
}

// seedOpenIssueRaw creates a task through the CLI, inside an epic of its own,
// and returns the task's id. Each task in its own epic keeps the tasks a test
// seeds independent of one another: none is held back by a sibling ranked
// ahead of it in a shared lane.
func seedOpenIssueRaw(t *testing.T, ctx context.Context, ap *app.App, title string) model.ID {
	t.Helper()
	return seedTaskIn(t, ctx, ap, title, seedEpicRaw(t, ctx, ap, title+" (epic)", "redirect"))
}

// TestCloseAsDuplicateRequiresTarget pins the parse-boundary requirement: a
// redirect resolution without --of is rejected before any write.
func TestCloseAsDuplicateRequiresTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	id := seedOpenIssueRaw(t, ctx, ap, "Duplicate without target")

	var out bytes.Buffer
	err := runTransition(t, ctx, &out, ap, []string{id.Raw(), "--resolution", "duplicate"}, closeSpec)
	if err == nil {
		t.Fatal("close --resolution duplicate without --of = nil error, want rejection")
	}
	if !strings.Contains(err.Error(), "--of") {
		t.Fatalf("error = %v, want guidance naming --of", err)
	}
}

// TestCloseAsObsoleteRejectsTarget pins the converse: a terminal resolution must
// not carry --of.
func TestCloseAsObsoleteRejectsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	id := seedOpenIssueRaw(t, ctx, ap, "Obsolete with target")
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")

	var out bytes.Buffer
	err := runTransition(t, ctx, &out, ap, []string{id.Raw(), "--resolution", "obsolete", "--of", canonical.Raw()}, closeSpec)
	if err == nil {
		t.Fatal("close --resolution obsolete --of X = nil error, want rejection")
	}
	if !strings.Contains(err.Error(), "--of") {
		t.Fatalf("error = %v, want message about --of", err)
	}
}

// TestRedirectTargetRejectedOnNonClose pins that --of exists only on close:
// no other transition registers the flag, so misuse is the parser's
// unknown-flag error rather than a runtime carve-out. [LAW:types-are-the-program]
func TestRedirectTargetRejectedOnNonClose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	id := seedOpenIssueRaw(t, ctx, ap, "Reopen with stray target")

	var out bytes.Buffer
	err := runTransition(t, ctx, &out, ap, []string{id.Raw(), "--of", "test-x"}, openSpec)
	if err == nil {
		t.Fatal("reopen --of X = nil error, want rejection")
	}
	if !strings.Contains(err.Error(), "unknown flag: --of") {
		t.Fatalf("error = %v, want unknown-flag parse rejection", err)
	}
}

// TestCloseAsDuplicateRecordsRedirectEdge is the CLI happy path: a duplicate
// close with --of records the canonical ticket as the redirect target, lifted
// out of the generic related group.
func TestCloseAsDuplicateRecordsRedirectEdge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var out bytes.Buffer
	if err := runTransition(t, ctx, &out, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("runTransition(close duplicate) error = %v", err)
	}
	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical {
		t.Fatalf("RedirectTarget = %#v, want the canonical ticket %s", detail.RedirectTarget, canonical)
	}
	if len(detail.Related) != 0 {
		t.Fatalf("Related = %#v, want empty (redirect lifted out)", detail.Related)
	}
}

// TestShowRendersRedirectDistinctFromRelated pins the rendering acceptance: a
// ticket closed as duplicate presents its canonical target under a `redirect:`
// group, not flattened into `related:`.
func TestShowRendersRedirectDistinctFromRelated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("runTransition(close duplicate) error = %v", err)
	}

	var out bytes.Buffer
	if err := runShow(t, ctx, &out, ap, []string{dup.Raw()}); err != nil {
		t.Fatalf("runShow(%s) error = %v", dup, err)
	}
	text := out.String()
	if !strings.Contains(text, "redirect:\n- "+canonical.Raw()) {
		t.Fatalf("show output missing redirect group for %s; got:\n%s", canonical, text)
	}
	if strings.Contains(text, "related:") {
		t.Fatalf("redirect must not render under related:; got:\n%s", text)
	}
}

// TestShowManualRelatedRendersUnchanged pins the no-regression half of the
// acceptance: a ticket with a manual related edge and no redirect renders the
// related group, with no redirect group.
func TestShowManualRelatedRendersUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	focal := seedOpenIssueRaw(t, ctx, ap, "Focal")
	peer := seedOpenIssueRaw(t, ctx, ap, "Peer")
	if _, err := ap.Store.AddRelation(ctx, storage.AddRelationInput{SrcID: focal, DstID: peer, Type: "related-to", CreatedBy: "test"}); err != nil {
		t.Fatalf("AddRelation(related) error = %v", err)
	}

	var out bytes.Buffer
	if err := runShow(t, ctx, &out, ap, []string{focal.Raw()}); err != nil {
		t.Fatalf("runShow(%s) error = %v", focal, err)
	}
	text := out.String()
	if !strings.Contains(text, "related:\n- "+peer.Raw()) {
		t.Fatalf("show output missing related group for %s; got:\n%s", peer, text)
	}
	if strings.Contains(text, "redirect:") {
		t.Fatalf("a manual related edge must not render as a redirect; got:\n%s", text)
	}
}

// TestShowRedirectAlongsideManualPeers pins that the redirect is a stored fact
// on the issue row, so it renders correctly even when manual related edges
// exist.
func TestShowRedirectAlongsideManualPeers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	peer := seedOpenIssueRaw(t, ctx, ap, "Peer")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")
	if _, err := ap.Store.AddRelation(ctx, storage.AddRelationInput{SrcID: dup, DstID: peer, Type: "related-to", CreatedBy: "test"}); err != nil {
		t.Fatalf("AddRelation(related) error = %v", err)
	}

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("runTransition(close duplicate) error = %v", err)
	}

	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical {
		t.Fatalf("RedirectTarget = %#v, want the canonical ticket %s even with a manual peer present", detail.RedirectTarget, canonical)
	}
	if len(detail.Related) != 1 || detail.Related[0].ID != peer {
		t.Fatalf("Related = %#v, want exactly the manual peer %s", detail.Related, peer)
	}

	var out bytes.Buffer
	if err := runShow(t, ctx, &out, ap, []string{dup.Raw()}); err != nil {
		t.Fatalf("runShow(%s) error = %v", dup, err)
	}
	text := out.String()
	if !strings.Contains(text, "redirect:\n- "+canonical.Raw()) {
		t.Fatalf("show output missing redirect group for %s; got:\n%s", canonical, text)
	}
	if !strings.Contains(text, "related:\n- "+peer.Raw()) {
		t.Fatalf("show output missing related group for manual peer %s; got:\n%s", peer, text)
	}
}

// TestCloseDuplicateOfAlreadyRelatedTicketRoundTrip pins the acceptance round
// trip: a manual related edge to the canonical does not collide with the close,
// a reopen clears the redirect atomically with the resolution, and the
// re-close succeeds.
func TestCloseDuplicateOfAlreadyRelatedTicketRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")
	if _, err := ap.Store.AddRelation(ctx, storage.AddRelationInput{SrcID: dup, DstID: canonical, Type: "related-to", CreatedBy: "test"}); err != nil {
		t.Fatalf("AddRelation(related) error = %v", err)
	}

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("close duplicate-of an already-related ticket must succeed, got: %v", err)
	}
	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical {
		t.Fatalf("RedirectTarget = %#v, want %s", detail.RedirectTarget, canonical)
	}
	// The manual edge and the redirect are two facts about the same pair; both
	// render.
	if len(detail.Related) != 1 || detail.Related[0].ID != canonical {
		t.Fatalf("Related = %#v, want the manual edge to %s preserved", detail.Related, canonical)
	}

	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw()}, openSpec); err != nil {
		t.Fatalf("reopen error = %v", err)
	}
	detail, err = ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() after reopen error = %v", err)
	}
	if detail.RedirectTarget != nil {
		t.Fatalf("RedirectTarget after reopen = %#v, want nil (cleared with the resolution)", detail.RedirectTarget)
	}
	if len(detail.Related) != 1 || detail.Related[0].ID != canonical {
		t.Fatalf("Related after reopen = %#v, want only the manual edge (no leaked machine edge)", detail.Related)
	}

	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("re-close duplicate-of the same canonical must succeed, got: %v", err)
	}
	detail, err = ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() after re-close error = %v", err)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical {
		t.Fatalf("RedirectTarget after re-close = %#v, want %s", detail.RedirectTarget, canonical)
	}
}

// TestReopenAfterPlainDuplicateCloseLeavesNoResidue pins the reopen half
// without any manual edge: close-dup then reopen leaves neither a redirect
// nor a related entry — the machine bookkeeping cannot outlive the close it
// belonged to.
func TestReopenAfterPlainDuplicateCloseLeavesNoResidue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("close duplicate error = %v", err)
	}
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw()}, openSpec); err != nil {
		t.Fatalf("reopen error = %v", err)
	}
	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.RedirectTarget != nil {
		t.Fatalf("RedirectTarget after reopen = %#v, want nil", detail.RedirectTarget)
	}
	if len(detail.Related) != 0 {
		t.Fatalf("Related after reopen = %#v, want empty (no leaked machine edge)", detail.Related)
	}
}

// TestCloseAsSupersededRoundTrip covers the second redirecting resolution end
// to end: --resolution superseded --of travels its own case arms (the
// Superseded{By} outcome, distinct from Duplicate{Of}) through the CLI, the
// store, and both renderers, so the redirect contract is pinned for the whole
// redirecting subset, not just duplicate.
func TestCloseAsSupersededRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	replacement := seedOpenIssueRaw(t, ctx, ap, "Replacement")
	old := seedOpenIssueRaw(t, ctx, ap, "Superseded")

	var out bytes.Buffer
	if err := runTransition(t, ctx, &out, ap, []string{old.Raw(), "--resolution", "superseded", "--of", replacement.Raw()}, closeSpec); err != nil {
		t.Fatalf("runTransition(close superseded) error = %v", err)
	}
	// The close adjacency output surfaces the redirect at the close moment.
	if !strings.Contains(out.String(), "redirect:\n- "+replacement.Raw()) {
		t.Fatalf("close adjacency missing redirect group for %s; got:\n%s", replacement, out.String())
	}

	detail, err := ap.Store.GetIssueDetail(ctx, old)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if got := detail.Issue.ResolutionValue(); got == nil || *got != "superseded" {
		t.Fatalf("ResolutionValue() = %v, want superseded", got)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != replacement {
		t.Fatalf("RedirectTarget = %#v, want the replacement ticket %s", detail.RedirectTarget, replacement)
	}
	if len(detail.Related) != 0 {
		t.Fatalf("Related = %#v, want empty (the redirect is not a peer link)", detail.Related)
	}

	var show bytes.Buffer
	if err := runShow(t, ctx, &show, ap, []string{old.Raw()}); err != nil {
		t.Fatalf("runShow(%s) error = %v", old, err)
	}
	if !strings.Contains(show.String(), "redirect:\n- "+replacement.Raw()) {
		t.Fatalf("show output missing redirect group for %s; got:\n%s", replacement, show.String())
	}
}

// TestCloseAsDuplicateOfDeletedCanonicalRejected pins the retention rule at
// the CLI surface: closing duplicate-of a deleted canonical is rejected with
// a message naming the target and its retention state — no storage internals
// leak — and the duplicate stays open. The archived converse succeeds, since
// "duplicate of something already done" is the most common real redirect.
func TestCloseAsDuplicateOfDeletedCanonicalRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{canonical.Raw()}, deleteSpec); err != nil {
		t.Fatalf("runTransition(delete canonical) error = %v", err)
	}
	err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec)
	if err == nil {
		t.Fatal("close duplicate-of a deleted canonical = nil error, want rejection")
	}
	if !strings.Contains(err.Error(), canonical.Raw()) || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("error = %v, want the canonical target and its retention state named", err)
	}
	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.Issue.StatusValue() != "open" || detail.RedirectTarget != nil {
		t.Fatalf("status/redirect = %q/%#v, want open with no redirect — the rejected close must not persist",
			detail.Issue.StatusValue(), detail.RedirectTarget)
	}
}

// TestCloseAsDuplicateOfArchivedCanonicalAllowed pins the accept half at the
// CLI surface: an archived canonical is a legal redirect target.
func TestCloseAsDuplicateOfArchivedCanonicalAllowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var sink bytes.Buffer
	if err := runTransition(t, ctx, &sink, ap, []string{canonical.Raw()}, archiveSpec); err != nil {
		t.Fatalf("runTransition(archive canonical) error = %v", err)
	}
	if err := runTransition(t, ctx, &sink, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("close duplicate-of an archived canonical must succeed, got: %v", err)
	}
	detail, err := ap.Store.GetIssueDetail(ctx, dup)
	if err != nil {
		t.Fatalf("GetIssueDetail() error = %v", err)
	}
	if detail.RedirectTarget == nil || detail.RedirectTarget.ID != canonical {
		t.Fatalf("RedirectTarget = %#v, want the archived canonical %s", detail.RedirectTarget, canonical)
	}
}

// TestCloseAsDuplicateRendersRedirectAdjacency pins the epic's done/close arm:
// closing as duplicate surfaces the redirect target in the capture-at-close
// adjacency output, the moment the closing agent most needs "where it went".
func TestCloseAsDuplicateRendersRedirectAdjacency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ap := newTestCLIApp(t)
	canonical := seedOpenIssueRaw(t, ctx, ap, "Canonical")
	dup := seedOpenIssueRaw(t, ctx, ap, "Duplicate")

	var out bytes.Buffer
	if err := runTransition(t, ctx, &out, ap, []string{dup.Raw(), "--resolution", "duplicate", "--of", canonical.Raw()}, closeSpec); err != nil {
		t.Fatalf("runTransition(close duplicate) error = %v", err)
	}
	if !strings.Contains(out.String(), "redirect:\n- "+canonical.Raw()) {
		t.Fatalf("close adjacency missing redirect group for %s; got:\n%s", canonical, out.String())
	}
}
