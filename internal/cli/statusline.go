package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/claims"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/statusline"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// recordStatusline writes the facts a command recorded to its checkout's
// statusline file and puts what the write did on the command's event. A
// failure is a warning and never the command's failure: the command's own work
// is already done, and the file is a record of it, not part of it.
func recordStatusline(ctx context.Context, stderr io.Writer, ws workspace.Info, facts statusline.Facts) {
	out, err := statusline.Write(statusline.LocationOf(ws.RootDir, ws.GitCommonDir), facts, time.Now())
	recordStatuslineEvent(ctx, out, err)
	if err != nil {
		fmt.Fprintf(stderr, "warning: statusline file not written: %v\n", err)
		return
	}
	if out.Replaced != nil {
		fmt.Fprintf(stderr, "warning: statusline file held what this lit cannot read, rewritten: %v\n", out.Replaced)
	}
}

// recordStatuslineEvent puts one statusline write on the command's event.
// Every key is set on every command that passes through the write, so a
// command that wrote nothing reads as zero bytes and no slots changed, not as
// a command the file never heard from. The record is in memory: it adds no
// store access and no lock to the write. [LAW:nothing-unseen]
func recordStatuslineEvent(ctx context.Context, out statusline.Outcome, err error) {
	telemetry.Count(ctx, "statusline.bytes", out.Bytes)
	telemetry.Set(ctx, "statusline.changed", out.Changed)
	telemetry.Set(ctx, "statusline.created", out.Created)
	telemetry.Set(ctx, "statusline.exclude_added", out.ExcludeAdded)
	telemetry.Set(ctx, "statusline.rollup_progress", out.RollupProgress)
	telemetry.Set(ctx, "statusline.status", out.Status)
	telemetry.Set(ctx, "statusline.replaced", telemetry.ErrorText(out.Replaced))
	telemetry.Set(ctx, "statusline.error", telemetry.ErrorText(err))
}

// nextStatuslineFacts is what a `lit next` outcome tells the statusline file.
// Work handed back to this checkout is what it is working on, whatever narrowed
// the question, and its rollup progress and phase are read from the evidence
// routing read. The pick is "what's next" only when the question was the plain
// one: a filtered or --all `lit next` answers a different question.
func nextStatuslineFacts(outcome NextOutcome, plain bool, evidence claims.Evidence) statusline.Facts {
	var facts statusline.Facts
	var picked *statusline.Ticket
	switch o := outcome.(type) {
	case ResumedOwnWork:
		picked = statuslineTicketRef(o.Row.Issue)
		facts.Record(started(evidence.LaneProgressWith(o.Row.Issue), o.Row.Issue), statusRead(ticketStateOf(o.Row.Issue, evidence.IssueEvents(o.Row.Issue.ID))))
	case ServedFromClaim:
		picked = statuslineTicketRef(o.Row.Issue)
	case ServedFromEpicLane:
		picked = statuslineTicketRef(o.Row.Issue)
	case ServedFromNewLane:
		picked = statuslineTicketRef(o.Row.Issue)
	case ServedFromDependency:
		picked = statuslineTicketRef(o.Row.Issue)
	case ServedPastExhaustion:
		picked = statuslineTicketRef(o.Row.Issue)
	case ServedPastNarrowing:
		picked = statuslineTicketRef(o.Row.Issue)
	case Exhausted, Narrowed, NoWork:
	default:
		panic(fmt.Sprintf("nextStatuslineFacts: unhandled NextOutcome %T", outcome))
	}
	if plain {
		facts.Record(statusline.Picked{Ticket: picked})
	}
	return facts
}

func statuslineTicketRef(issue model.Issue) *statusline.Ticket {
	ticket := app.StatuslineTicket(issue)
	return &ticket
}

// started is this checkout working on worked, with progress, the lane's with
// worked counted, as the statusline file records it. The progress is the count
// the claim line renders, read from the same reading, so the file and lit
// backlog agree when the file is written; docs/statusline.md says when it goes
// stale. [LAW:one-source-of-truth]
func started(progress claims.LaneProgress, worked model.Issue) statusline.Started {
	return statusline.NewStarted(app.StatuslineTicket(worked), statusline.RollupProgress{CompletedCount: progress.Done, TotalCount: progress.Total})
}

// statusRead is the worked-on ticket's status, as the statusline file records
// it: the one lit show prints, so the file and lit agree when the file is
// written; docs/statusline.md says when it goes stale. [LAW:one-source-of-truth]
func statusRead(worked ticketState) statusline.StatusRead {
	return statusline.StatusRead{ID: worked.issue.ID.Raw(), Status: string(worked.issue.StatusName())}
}

// statusesInForce is the status set the store's config in force puts in force.
func statusesInForce(ctx context.Context, st storage.ConfigStore) (model.StatusSet, error) {
	held, err := st.ConfigInForce(ctx)
	if err != nil {
		return model.StatusSet{}, err
	}
	return held.Statuses()
}
