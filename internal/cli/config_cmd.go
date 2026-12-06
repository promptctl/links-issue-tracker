package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/app"
	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/telemetry"
)

// configFamily is `lit config`: put the committed project config in force,
// and say how the checkout's file stands against the config in force.
var configFamily = commandFamily[appSubcommand]{
	usage: "usage: lit config <apply|status> ...",
	subcommands: []subcommandRow[appSubcommand]{
		{name: "apply", payload: appSubcommand{access: app.AccessWriteRoutine, declare: configApplyLeaf}},
		{name: "status", payload: appSubcommand{access: app.AccessRead, declare: configStatusLeaf}},
	},
}

// configApplyLeaf is `lit config apply`: it decides on values — how the
// file stands in git, what Check finds in the committed content, the config
// in force — and only then writes, over the config in force it decided
// against, so an apply that landed in between refuses it.
// [LAW:effects-at-boundaries]
func configApplyLeaf() appLeaf {
	fs := newCobraFlagSet("config apply")
	resolveActor := registerActor(fs)
	const usage = "usage: lit config apply [--by <name>]"
	return appLeaf{fs: fs, positionals: 0, usage: usage, work: func(ctx context.Context, inv Invocation, ap *app.App, _ []string) error {
		file, err := readConfigFile(ctx, inv.Env, ap.Workspace)
		if err != nil {
			return err
		}
		held, err := ap.Store.ConfigInForce(ctx)
		if err != nil {
			return fmt.Errorf("read the config in force: %w", err)
		}
		decision := decideApply(file, held)
		telemetry.Set(ctx, "config.applied", false)
		switch d := decision.(type) {
		case applyRefused:
			return model.ValidationError{Message: "lit config apply put nothing in force:\n  - " + strings.Join(d.faults, "\n  - ")}
		case applyAlreadyInForce:
			_, err := fmt.Fprintf(inv.Stdout, "%s is already in force (%s); nothing changed\n", config.ProjectPath, held.Fact())
			return err
		case applyContent:
			applied, settled, err := ap.Store.ApplyConfig(ctx, storage.ApplyConfigInput{Content: d.content, By: resolveActor(inv.Env), Against: held})
			if err != nil {
				return err
			}
			telemetry.Set(ctx, "config.applied", true)
			telemetry.Set(ctx, "config.digest", string(applied.Apply.Digest()))
			recordSettled(ctx, settled)
			lines := append([]string{fmt.Sprintf("%s is in force (%s), over %s", config.ProjectPath, applied.Fact(), held.Fact())}, settledLines(settled)...)
			_, err = fmt.Fprintln(inv.Stdout, strings.Join(lines, "\n"))
			return err
		}
		// [LAW:types-are-the-program] exception: Go has no closed sum;
		// decideApply returns only the arms above, and another stops here.
		panic(fmt.Sprintf("lit config apply: no arm for %T", decision))
	}}
}

// recordSettled records on the command's event the tickets an apply carried
// onto the statuses it puts in force: how many, zero included, and which, as
// a landing records its settles (landingMetadata). [LAW:nothing-unseen]
func recordSettled(ctx context.Context, settled []model.StatusSettle) {
	telemetry.Set(ctx, "config.settled", len(settled))
	telemetry.Set(ctx, "config.settled_moves", strings.Join(describeSettles(settled, model.ID.Raw), ", "))
}

// settledLines reports the tickets an apply carried onto the statuses it puts
// in force, one line each (describeSettles).
func settledLines(settled []model.StatusSettle) []string {
	lines := describeSettles(settled, model.ID.Raw)
	for i, line := range lines {
		lines[i] = "  " + line
	}
	return lines
}

// configStatusLeaf is `lit config status`: the config in force, whether the
// working file matches HEAD, and how the committed file stands against the
// config in force.
func configStatusLeaf() appLeaf {
	fs := newCobraFlagSet("config status")
	const usage = "usage: lit config status"
	return appLeaf{fs: fs, positionals: 0, usage: usage, work: func(ctx context.Context, inv Invocation, ap *app.App, _ []string) error {
		file, err := readConfigFile(ctx, inv.Env, ap.Workspace)
		if err != nil {
			return err
		}
		held, err := ap.Store.ConfigInForce(ctx)
		if err != nil {
			return fmt.Errorf("read the config in force: %w", err)
		}
		standing := file.standing(held)
		telemetry.Set(ctx, "config.standing", standing.name())
		return writeConfigStatus(inv.Stdout, file, held, configOf(inv.Env, held), standing)
	}}
}

// writeConfigStatus renders the status: one line for the config in force,
// one for the file against HEAD, one for the file against the config in
// force.
func writeConfigStatus(w io.Writer, file configFile, held model.ConfigInForce, read configRead, standing standing) error {
	inForce := "the built-in defaults, under your global config"
	if applied, ok := held.(model.ConfigApplied); ok {
		inForce = fmt.Sprintf("%s, applied by %s at %s", held.Fact(), applied.Apply.CreatedBy.Raw(), applied.Apply.CreatedAt.Format(time.RFC3339))
	}
	if _, err := read.run(); err != nil {
		inForce += "; " + err.Error()
	}
	againstForce := standing.sentence()
	if againstForce == "" {
		againstForce = config.ProjectPath + " and the config in force agree"
	}
	_, err := fmt.Fprintf(w, "in force: %s\n%s %s\n%s\n", inForce, config.ProjectPath, file.againstHead(), againstForce)
	return err
}

// configStandingLines is `lit backlog`'s one line when the working file, the
// committed file and the config in force are not all the same, and none when
// they agree. A standing lit cannot tell, because git cannot answer for the
// file or the store cannot read the config in force, is that line too, naming
// why, and config.standing_error on the event: the line is beside the
// backlog, which still prints. [LAW:no-silent-failure]
// [LAW:dataflow-not-control-flow] the standing decides the lines; the caller
// prints them whatever they are.
func configStandingLines(ctx context.Context, inv Invocation, ap *app.App) []string {
	standing, err := configStandingOf(ctx, inv, ap)
	telemetry.Set(ctx, "config.standing_error", telemetry.ErrorText(err))
	if err != nil {
		return []string{"config: could not tell how " + config.ProjectPath + " stands against the config in force: " + err.Error()}
	}
	telemetry.Set(ctx, "config.standing", standing.name())
	if sentence := standing.sentence(); sentence != "" {
		return []string{"config: " + sentence}
	}
	return nil
}

// configStandingOf is how the project config file stands against the config
// in force of ap's store.
func configStandingOf(ctx context.Context, inv Invocation, ap *app.App) (standing, error) {
	held, err := ap.Store.ConfigInForce(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the config in force: %w", err)
	}
	file, err := readConfigFile(ctx, inv.Env, ap.Workspace)
	if err != nil {
		return 0, err
	}
	return file.standing(held), nil
}
