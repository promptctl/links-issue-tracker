package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/pathspec"
	"github.com/promptctl/links-issue-tracker/internal/workspace"
)

// projectFileRel is the project config file's path from a checkout's root.
const projectFileRel = ".lit/config.toml"

// configFile is the project config file of one checkout as git answers for
// it: whether a working file exists, the content HEAD holds (committed false
// when HEAD holds none), and whether the working file differs from HEAD's —
// a deleted working file included — by git's own diff.
type configFile struct {
	working   bool
	committed bool
	content   []byte
	differs   bool
}

// readConfigFile asks git how the checkout's project config file stands.
func readConfigFile(ctx context.Context, env environ.Env, ws workspace.Info) (configFile, error) {
	path := config.ProjectFile(pathspec.New(ws.RootDir)).String()
	_, statErr := os.Stat(path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return configFile{}, fmt.Errorf("read %s: %w", path, statErr)
	}
	tree, err := ws.WorkTree()
	if err != nil {
		return configFile{}, err
	}
	content, committed, err := tree.Committed(ctx, env, projectFileRel)
	if err != nil {
		return configFile{}, err
	}
	file := configFile{working: statErr == nil, committed: committed, content: content}
	if committed {
		if file.differs, err = tree.DiffersFromHead(ctx, env, projectFileRel); err != nil {
			return configFile{}, err
		}
	}
	return file, nil
}

// standing is how the project config file stands against the config in
// force: one closed set of answers, each computed from the file and the
// config in force alone. [LAW:types-are-the-program]
type standing int

const (
	// standingAgrees: the working file, the committed file and the config in
	// force are one config, or there is no file and the defaults are in force.
	standingAgrees standing = iota + 1
	// standingNotApplied: the committed file is not the config in force.
	standingNotApplied
	// standingUncommitted: the working file differs from HEAD's, a new file
	// HEAD does not hold and a deleted one included.
	standingUncommitted
	// standingNoFile: an apply is in force and no checkout file exists.
	standingNoFile
)

// standingOf is how file stands against held. Comparing the committed
// content with the apply's is a byte compare: an apply records the committed
// content, git's clean form, so both sides are that form.
func standingOf(file configFile, held model.ConfigInForce) standing {
	applied, isApplied := held.(model.ConfigApplied)
	switch {
	case file.differs || (file.working && !file.committed):
		return standingUncommitted
	case !file.committed && isApplied:
		return standingNoFile
	case !file.committed:
		return standingAgrees
	case isApplied && bytes.Equal(file.content, []byte(applied.Apply.Content)):
		return standingAgrees
	}
	return standingNotApplied
}

// sentence says how the file stands, naming what to run; "" when it agrees,
// so `lit backlog` owes its line exactly when this has one.
func (s standing) sentence() string {
	switch s {
	case standingNotApplied:
		return projectFileRel + " as committed is not the config in force; `lit config apply` puts it in force"
	case standingUncommitted:
		return projectFileRel + " has changes that are not committed, and is not in force until it is committed and applied with `lit config apply`"
	case standingNoFile:
		return "a project config is in force and this checkout has no " + projectFileRel + "; `lit config status` shows the one in force"
	}
	return ""
}

// name is the standing on a command's event.
func (s standing) name() string {
	return map[standing]string{standingAgrees: "agrees", standingNotApplied: "not_applied", standingUncommitted: "uncommitted", standingNoFile: "no_file"}[s]
}

// applyDecision is what `lit config apply` decides on values before it
// writes: refuse, change nothing, or apply this content.
type applyDecision interface{ applyDecision() }

// applyRefused names every fault that keeps the file out of force.
type applyRefused struct{ faults []string }

// applyAlreadyInForce is the committed file already in force.
type applyAlreadyInForce struct{}

// applyContent is checked content to put in force.
type applyContent struct{ content config.Checked }

// applyKept is init's checked content left out of force because the store
// already holds an apply, which init keeps whatever the file says.
type applyKept struct{ held model.ConfigApplied }

func (applyRefused) applyDecision()        {}
func (applyAlreadyInForce) applyDecision() {}
func (applyContent) applyDecision()        {}
func (applyKept) applyDecision()           {}

// decideApply decides an apply of file against the config in force held. A
// refusal names every fault: the file missing, not committed or changed since
// HEAD, and every fault Check finds in the committed content, a key this lit
// does not read included, since in the applier's own lit that is a typo.
// [LAW:effects-at-boundaries] pure; the command reads and writes around it.
func decideApply(file configFile, held model.ConfigInForce) applyDecision {
	var faults []string
	switch {
	case !file.working && !file.committed:
		return applyRefused{faults: []string{projectFileRel + " does not exist"}}
	case !file.committed:
		return applyRefused{faults: []string{projectFileRel + " is not committed; commit it, then apply it"}}
	case file.differs:
		faults = append(faults, projectFileRel+" has changes since HEAD; commit them, then apply it")
	}
	checked, err := config.Check(file.content)
	unknown := checked.UnknownKeys()
	var refused config.Faults
	if errors.As(err, &refused) {
		for _, fault := range refused.Faults {
			faults = append(faults, fault.Error())
		}
		unknown = refused.Unknown
	}
	for _, key := range unknown {
		faults = append(faults, fmt.Sprintf("%s sets %q, which this version of lit does not read", projectFileRel, key))
	}
	if len(faults) > 0 {
		return applyRefused{faults: faults}
	}
	if standingOf(file, held) == standingAgrees {
		return applyAlreadyInForce{}
	}
	return applyContent{content: checked}
}

// decideInit is what `lit init` would put in force on a store with nothing
// applied: nothing when the checkout has no file at all, else what apply
// would decide over the defaults.
func decideInit(file configFile) applyDecision {
	if !file.working && !file.committed {
		return applyAlreadyInForce{}
	}
	return decideApply(file, model.ConfigDefaults{})
}

// decideInitOver is init's decision on the store it made or adopted, holding
// held: content to apply is kept out of force when the store already holds
// an apply, so init opens the store to write only when it will write. The
// write's own transaction still refuses an apply some other init made since.
// [LAW:effects-at-boundaries] pure; applyOnInit reads and writes around it.
func decideInitOver(decision applyDecision, held model.ConfigInForce) applyDecision {
	applied, holds := held.(model.ConfigApplied)
	if _, content := decision.(applyContent); content && holds {
		return applyKept{held: applied}
	}
	return decision
}
