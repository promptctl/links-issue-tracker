package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// refuseBlockedStart is the readiness gate on a start, the admitFunc startSpec
// hands the hold gate: it refuses a start that takes an issue lit holds
// blocked — into in_progress, over from another checkout, or back — naming
// every reason and what clears each one. A blocked issue is not pullable work,
// by whatever route an agent names it: `lit next` declines to serve it, and
// this is what makes declining binding.
//
// [LAW:single-enforcer] The verdict is the one `lit next`, `lit backlog`, `lit
// ls --columns blocked` and the epic plan reach: annotateIssues run over this
// one issue under the same required-fields policy, read by ClassifyReadiness.
// No rule of its own decides what blocks.
//
// The kinds that block are recorded on the command's event before the verdict,
// an empty list for a start the gate let through, so a refused start's event
// and a landed one carry the same fact. [LAW:nothing-unseen]
func refuseBlockedStart(ctx context.Context, inv Invocation, ap *app.App, issue model.Issue) error {
	requiredFields, err := readyRequiredFields(ctx, inv.Env, ap)
	if err != nil {
		return err
	}
	annotated, err := annotateIssues(ctx, ap.Store, requiredFields, []model.Issue{issue})
	if err != nil {
		return err
	}
	reasons := ClassifyReadiness(annotated.rows[0].Annotations).BlockingReasons()
	kinds := make([]string, len(reasons))
	for i, reason := range reasons {
		kinds[i] = reason.Kind.String()
	}
	telemetry.Set(ctx, "start.blocking_kinds", kinds)
	if len(reasons) == 0 {
		return nil
	}
	site := reasonSite{subject: annotated.details[issue.ID], epics: annotated.epics}
	lines := make([]blockedLine, len(reasons))
	for i, reason := range reasons {
		lines[i] = blockedLine{reason: reason, clears: reason.clears(site)}
	}
	return blockedStartError{issueID: issue.ID, first: lines[0], more: lines[1:]}
}

// blockedStartError is the readiness gate's refusal of a start. The reasons are
// head-plus-tail so a refusal naming no reason cannot be built: its claim is
// "not startable, and here is why", as statusBlocked's is on the epic plan.
// [LAW:types-are-the-program]
type blockedStartError struct {
	issueID model.ID
	first   blockedLine
	more    []blockedLine
}

// blockedLine is one reason a start was refused for, in the words every surface
// that names a blocker uses (BlockingReason.Phrase), and what clears it.
type blockedLine struct {
	reason BlockingReason
	clears string
}

func (e blockedStartError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s is blocked and cannot be started until every reason below clears:", e.issueID)
	for _, line := range e.lines() {
		fmt.Fprintf(&b, "\n  %s: %s", line.reason.Phrase(), line.clears)
	}
	return b.String()
}

func (e blockedStartError) lines() []blockedLine {
	return append([]blockedLine{e.first}, e.more...)
}
