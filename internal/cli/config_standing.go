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

// configFile is the project config file of one checkout as git answers for
// it: no file at all (fileAbsent), a working file HEAD does not hold
// (fileUncommitted), or the content HEAD holds (fileCommitted).
// [LAW:types-are-the-program] each arm holds only what it has, so content and
// a diff exist only where HEAD holds the file.
type configFile interface {
	// standing is how the file stands against the config in force held.
	standing(held model.ConfigInForce) standing
	// againstHead says how the working file stands against HEAD.
	againstHead() string
	// refusal is the fault of the file's state that keeps it out of force,
	// "" for none.
	refusal() string
}

// fileAbsent is a checkout with no working file and none at HEAD.
type fileAbsent struct{}

// fileUncommitted is a working file HEAD does not hold.
type fileUncommitted struct{}

// fileCommitted is the content HEAD holds, and whether the working file
// differs from it by git's own diff, a deleted working file included.
type fileCommitted struct {
	content []byte
	differs bool
}

// readConfigFile asks git how the checkout's project config file stands.
func readConfigFile(ctx context.Context, env environ.Env, ws workspace.Info) (configFile, error) {
	path := config.ProjectFile(pathspec.New(ws.RootDir)).String()
	_, statErr := os.Stat(path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, statErr)
	}
	tree, err := ws.WorkTree()
	if err != nil {
		return nil, err
	}
	content, committed, err := tree.Committed(ctx, env, config.ProjectPath)
	switch {
	case err != nil:
		return nil, err
	case committed:
		differs, err := tree.DiffersFromHead(ctx, env, config.ProjectPath)
		if err != nil {
			return nil, err
		}
		return fileCommitted{content: content, differs: differs}, nil
	case statErr == nil:
		return fileUncommitted{}, nil
	}
	return fileAbsent{}, nil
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

// standingOf is how file stands against held.
func standingOf(file configFile, held model.ConfigInForce) standing { return file.standing(held) }

func (fileAbsent) standing(held model.ConfigInForce) standing {
	if _, applied := held.(model.ConfigApplied); applied {
		return standingNoFile
	}
	return standingAgrees
}

func (fileUncommitted) standing(model.ConfigInForce) standing { return standingUncommitted }

// standing compares the committed content with the apply's byte for byte: an
// apply records the committed content, git's clean form, so both sides are
// that form.
func (f fileCommitted) standing(held model.ConfigInForce) standing {
	applied, isApplied := held.(model.ConfigApplied)
	switch {
	case f.differs:
		return standingUncommitted
	case isApplied && bytes.Equal(f.content, []byte(applied.Apply.Content)):
		return standingAgrees
	}
	return standingNotApplied
}

func (fileAbsent) againstHead() string      { return "does not exist" }
func (fileUncommitted) againstHead() string { return "is not committed" }
func (f fileCommitted) againstHead() string {
	if f.differs {
		return "differs from HEAD"
	}
	return "matches HEAD"
}

func (fileAbsent) refusal() string { return config.ProjectPath + " does not exist" }
func (fileUncommitted) refusal() string {
	return config.ProjectPath + " is not committed; commit it, then apply it"
}
func (f fileCommitted) refusal() string {
	if f.differs {
		return config.ProjectPath + " has changes since HEAD; commit them, then apply it"
	}
	return ""
}

// describe is the standing's name on a command's event and the sentence that
// says how the file stands, naming what to run: "" when it agrees, so `lit
// backlog` owes its line exactly when there is one. [LAW:one-source-of-truth]
// one row per standing holds both.
func (s standing) describe() (name, sentence string) {
	switch s {
	case standingAgrees:
		return "agrees", ""
	case standingNotApplied:
		return "not_applied", config.ProjectPath + " as committed is not the config in force; `lit config apply` puts it in force"
	case standingUncommitted:
		return "uncommitted", config.ProjectPath + " has changes that are not committed, and is not in force until it is committed and applied with `lit config apply`"
	case standingNoFile:
		return "no_file", "a project config is in force and this checkout has no " + config.ProjectPath + "; `lit config status` shows the one in force"
	}
	// [LAW:types-are-the-program] exception: Go has no closed enum; a standing
	// without its row stops here at its first use.
	panic(fmt.Sprintf("standing %d has no row", int(s)))
}

func (s standing) name() string {
	name, _ := s.describe()
	return name
}

func (s standing) sentence() string {
	_, sentence := s.describe()
	return sentence
}

// checkFile is the committed content of file that this lit can run on, or
// every fault that keeps the file out of force: the file missing, not
// committed or changed since HEAD, and every fault Check finds in the
// committed content, a key this lit does not read included, since in the
// applier's own lit that is a typo. Apply and init both judge a file here.
// [LAW:single-enforcer]
func checkFile(file configFile) (config.Checked, []string) {
	var faults []string
	if refusal := file.refusal(); refusal != "" {
		faults = append(faults, refusal)
	}
	committed, ok := file.(fileCommitted)
	if !ok {
		return config.Checked{}, faults
	}
	checked, err := config.Check(committed.content)
	unknown := checked.UnknownKeys()
	var refused config.Faults
	if errors.As(err, &refused) {
		for _, fault := range refused.Faults {
			faults = append(faults, fault.Error())
		}
		unknown = refused.Unknown
	}
	for _, key := range unknown {
		faults = append(faults, fmt.Sprintf("%s sets %q, which this version of lit does not read", config.ProjectPath, key))
	}
	return checked, faults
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

func (applyRefused) applyDecision()        {}
func (applyAlreadyInForce) applyDecision() {}
func (applyContent) applyDecision()        {}

// decideApply decides an apply of file against the config in force held.
// [LAW:effects-at-boundaries] pure; the command reads and writes around it.
func decideApply(file configFile, held model.ConfigInForce) applyDecision {
	checked, faults := checkFile(file)
	switch {
	case len(faults) > 0:
		return applyRefused{faults: faults}
	case standingOf(file, held) == standingAgrees:
		return applyAlreadyInForce{}
	}
	return applyContent{content: checked}
}

// initDecision is what `lit init` decides about the checkout's file: put
// nothing in force, refuse it, apply this content, or keep the apply the
// store already holds.
type initDecision interface{ initDecision() }

// initNoFile is a checkout with no file at all: init puts nothing in force.
type initNoFile struct{}

// initRefused names every fault that keeps the file out of force.
type initRefused struct{ faults []string }

// initContent is checked content to put in force over the defaults.
type initContent struct{ content config.Checked }

// initKept is checked content left out of force because the store already
// holds an apply, which init keeps whatever the file says.
type initKept struct{ held model.ConfigApplied }

func (initNoFile) initDecision()  {}
func (initRefused) initDecision() {}
func (initContent) initDecision() {}
func (initKept) initDecision()    {}

// decideInit is what `lit init` would put in force on a store with nothing
// applied, decided before it creates or adopts the store: nothing when the
// checkout has no file at all, else the file's content, or every fault that
// keeps it out.
func decideInit(file configFile) initDecision {
	if _, absent := file.(fileAbsent); absent {
		return initNoFile{}
	}
	checked, faults := checkFile(file)
	if len(faults) > 0 {
		return initRefused{faults: faults}
	}
	return initContent{content: checked}
}

// decideInitOver is init's decision on the store it made or adopted, holding
// held: content to apply is kept out of force when the store already holds
// an apply, so init opens the store to write only when it will write. The
// write's own transaction still refuses an apply some other init made since.
// [LAW:effects-at-boundaries] pure; applyOnInit reads and writes around it.
func decideInitOver(decision initDecision, held model.ConfigInForce) initDecision {
	applied, holds := held.(model.ConfigApplied)
	if _, content := decision.(initContent); content && holds {
		return initKept{held: applied}
	}
	return decision
}
