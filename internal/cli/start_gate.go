package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// refuseBlockedStart is the readiness gate on a start, the admitFunc startSpec
// hands the hold gate: it refuses a start that takes an issue lit holds
// blocked — into in_progress, over from another holder, or back — naming every
// reason and what clears each one. A blocked issue is not pullable work, by
// whatever route an agent names it: `lit next` declines to serve it, and this
// is what makes declining binding. A start that takes nothing — another session
// of the holding checkout re-running it — lands, blocked or not.
//
// [LAW:single-enforcer] The verdict is the one `lit next`, `lit backlog`, `lit
// ls --columns blocked` and the epic plan reach: annotateIssues run over this
// one issue under the same required-fields policy, read by ClassifyReadiness.
// No rule of its own decides what blocks.
//
// Every start records what it takes and every reason that blocks the issue,
// before the verdict, so a refused start's event and a landed one carry the
// same facts, and an empty list says the gate found nothing. [LAW:nothing-unseen]
func refuseBlockedStart(ctx context.Context, inv Invocation, ap *app.App, plan claims.StatusPlan) error {
	requiredFields, err := readyRequiredFields(ctx, inv.Env, ap)
	if err != nil {
		return err
	}
	annotated, err := annotateIssues(ctx, ap.Store, requiredFields, []model.Issue{plan.Current})
	if err != nil {
		return err
	}
	readiness := ClassifyReadiness(annotated.rows[0].Annotations)
	telemetry.Set(ctx, "start.takes", plan.Takes())
	telemetry.Set(ctx, "start.blocking", blockingFacts(readiness.BlockingReasons()))
	reasons, blocked := readiness.Blocked()
	if !blocked || !plan.Takes() {
		return nil
	}
	return blockedStartError{blocked: blockedIssue{relations: annotated.details[plan.Current.ID], ancestry: annotated.ancestry}, reasons: reasons}
}

// blockingFact is one reason a start's issue is blocked, as the event records
// it: the annotation kind, and its detail — the blocker or sibling id, the
// label, or the field.
type blockingFact struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func blockingFacts(reasons []BlockingReason) []blockingFact {
	facts := make([]blockingFact, len(reasons))
	for i, reason := range reasons {
		facts[i] = blockingFact{Kind: reason.Kind.String(), Detail: reason.Detail}
	}
	return facts
}

// blockedStartError is the readiness gate's refusal of a start: the issue as
// readiness read it, and every reason it is blocked for.
type blockedStartError struct {
	blocked blockedIssue
	reasons blockedBy
}

func (e blockedStartError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s is blocked and cannot be started until every reason below clears:", e.blocked.relations.Issue.ID)
	for _, reason := range e.reasons.all() {
		fmt.Fprintf(&b, "\n  %s: %s", reason.Phrase(), reason.clears(e.blocked))
	}
	return b.String()
}
