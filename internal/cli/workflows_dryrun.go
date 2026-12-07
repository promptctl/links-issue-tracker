package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/workflows"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// workflowsDryRunLeaf answers "what would inject on <event> for a ticket
// labeled <label>?" without a real occasion ever happening: it builds an
// Occasion from flags alone, matches it against the loaded Set, and prints
// every match with why it matched (Definition.MatchReasons) and the body
// that would be injected. This is the same "why" computation Dispatch's real
// firing trace uses (internal/workflows/trace.go), so a hypothetical here
// and a real firing explain themselves identically. [LAW:single-enforcer]
//
// Never writes a firing trace itself — nothing actually fired, there is
// nothing to record — and reads the store only to peek at the status set in
// force, as the overview does, so it stays a wsCmd like the rest of
// `lit workflows`. A state the set does not define is refused: no ticket here
// can enter or exit it.
func workflowsDryRunLeaf() wsLeaf {
	fs := newCobraFlagSet("workflows dry-run")
	event := fs.String("event", "", "Semantic event the hypothetical occasion fires (see the event catalog in 'lit workflows')")
	labels := fs.StringArray("label", "Label the hypothetical ticket carries (repeatable)")
	enter := fs.StringArray("enter", "State the hypothetical ticket enters (repeatable: a start from open exits open and enters plan)")
	exit := fs.StringArray("exit", "State the hypothetical ticket exits (repeatable)")
	issue := fs.String("issue", "", "Issue id to interpolate into <id> in previewed bodies")
	return wsLeaf{fs: fs, positionals: 0, usage: workflowsUsage, work: func(ctx context.Context, inv Invocation, ws workspace.Info, _ []string) error {
		statuses, err := workspaceStatuses(ctx, inv, ws)
		if err != nil {
			return err
		}
		// A ticket only ever enters or exits a status of the workspace's set,
		// so an occasion naming another state is one that cannot happen here.
		// [LAW:no-silent-failure] refused, never answered with "nothing fires".
		for _, state := range append(slices.Clone(*enter), *exit...) {
			if name := model.StatusName(state); !statuses.Defines(name) {
				return model.ValidationError{Message: "dry-run: " + model.UnknownStatusError{Name: name, Set: statuses}.Error()}
			}
		}

		occasion := workflows.Occasion{
			Event:   workflows.Event(*event),
			IssueID: model.ID(*issue),
			Labels:  *labels,
			Entered: *enter,
			Exited:  *exit,
		}
		set := workflows.Load(inv.Env, ws.RootDir)
		matched := set.Matching(occasion)

		if err := printDryRunOccasion(inv.Stdout, occasion); err != nil {
			return err
		}
		return printDryRunMatches(inv.Stdout, matched, occasion)
	}}
}

func printDryRunOccasion(w io.Writer, o workflows.Occasion) error {
	_, err := fmt.Fprintf(w, "occasion: event=%s labels=%s entered=%s exited=%s issue=%s\n\n",
		orDash(string(o.Event)), orDash(strings.Join(o.Labels, ",")), stateList(o.Entered), stateList(o.Exited), orDash(fmt.Sprint(o.IssueID)))
	return err
}

// stateList renders states as a list of quoted names, [] when there are none.
func stateList(states []string) string {
	quoted := make([]string, len(states))
	for i, state := range states {
		quoted[i] = strconv.Quote(state)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

func printDryRunMatches(w io.Writer, matched []workflows.Definition, o workflows.Occasion) error {
	if _, err := fmt.Fprintf(w, "Fired (%d)\n", len(matched)); err != nil {
		return err
	}
	if len(matched) == 0 {
		_, err := fmt.Fprintln(w, "  (none)")
		return err
	}
	for _, def := range matched {
		reasons := def.MatchReasons(o)
		if _, err := fmt.Fprintf(w, "  %s  [%s]\n", formatDefinitionRef(def), strings.Join(reasons, ", ")); err != nil {
			return err
		}
		body := workflows.Interpolate(def.Body, o.IssueID)
		for _, line := range strings.Split(body, "\n") {
			if _, err := fmt.Fprintf(w, "    %s\n", line); err != nil {
				return err
			}
		}
	}
	return nil
}
