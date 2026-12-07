package storage

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/model"
)

// ConfigStore holds the project config applies: the config a store's
// decisions run on is state of the store, and this is its one owner.
type ConfigStore interface {
	// ApplyConfig records content as an apply decided over the store's heads,
	// by ConfigApplyOf against the config in force the store holds inside the
	// write, and returns it in force with every ticket the same write carried
	// onto the statuses it puts in force (SettleOnto), in id order.
	ApplyConfig(ctx context.Context, in ApplyConfigInput) (model.ConfigApplied, []model.StatusSettle, error)
	// ConfigInForce is the config the store's decisions run on now.
	ConfigInForce(ctx context.Context) (model.ConfigInForce, error)
}

// StatusesInForce is the status set st's config in force puts in force, the
// set every read hydrates under and every write plans against.
// [LAW:one-source-of-truth] ConfigInForce.Statuses is the one derivation of
// the statuses in force: a reader holding no config reads them here, and an
// apply derives them from the config it holds (PlanApply).
func StatusesInForce(ctx context.Context, st ConfigStore) (model.StatusSet, error) {
	held, err := st.ConfigInForce(ctx)
	if err != nil {
		return model.StatusSet{}, err
	}
	return held.Statuses()
}

// ApplyConfigInput is an apply as its command decided it: content only
// config.Check makes, who applies it, and the config in force the command
// decided against.
type ApplyConfigInput struct {
	Content config.Checked
	By      string
	// Against is the config in force the command read and decided against.
	// The write refuses when the store holds another by then, so an apply
	// never replaces a config in force its command did not read, and
	// `lit init` applies only into a store with nothing applied by passing
	// the defaults. The other heads are applies the store does not run on,
	// and the apply replaces them whether or not its command read them.
	Against model.ConfigInForce
}

// ApplyPlan is what an apply writes: the apply ConfigApplyOf decides, and
// every ticket it carries onto the statuses it puts in force, in id order.
type ApplyPlan struct {
	Apply   model.ConfigApply
	Settles []model.Settle
}

// PlanApply plans in against held, the config in force, whose heads are
// heads, over every issue leavesUnder reads under held's statuses.
// [LAW:single-enforcer] both engines plan an apply here, under the one
// derivation of held's statuses, so two engines given one store write one
// history.
func PlanApply(held model.ConfigInForce, heads []model.ConfigApply, in ApplyConfigInput, leavesUnder func(prior model.StatusSet) ([]model.Issue, error)) (ApplyPlan, error) {
	apply, err := ConfigApplyOf(held, heads, in)
	if err != nil {
		return ApplyPlan{}, err
	}
	prior, err := held.Statuses()
	if err != nil {
		return ApplyPlan{}, err
	}
	leaves, err := leavesUnder(prior)
	if err != nil {
		return ApplyPlan{}, err
	}
	next, err := model.StatusesOf(in.Content.Content())
	if err != nil {
		return ApplyPlan{}, err
	}
	ordered := slices.SortedFunc(slices.Values(leaves), func(a, b model.Issue) int { return cmp.Compare(a.ID, b.ID) })
	settles, err := SettleOnto(ordered, prior, next)
	if err != nil {
		return ApplyPlan{}, err
	}
	return ApplyPlan{Apply: apply, Settles: settles}, nil
}

// ConfigApplyOf decides the apply a request records into a store whose config
// in force is held and whose heads (model.ConfigHeads) are heads: decided
// over every head, so it is in force once written; refused with
// ConfigChangedError when held is not the config the request was decided
// against, and with ConfigNotHeldError when the store's schema predates
// applies. Pure, so every engine records the same apply for the same request
// and stamps it with its own id and time. [LAW:single-enforcer]
// [LAW:effects-at-boundaries]
func ConfigApplyOf(held model.ConfigInForce, heads []model.ConfigApply, in ApplyConfigInput) (model.ConfigApply, error) {
	if !model.SameInForce(held, in.Against) {
		return model.ConfigApply{}, ConfigChangedError{Decided: in.Against, Held: held}
	}
	if _, predates := held.(model.ConfigPredatesApplies); predates {
		return model.ConfigApply{}, ConfigNotHeldError{}
	}
	var over []model.ID
	for _, head := range heads {
		over = append(over, head.ID)
	}
	return model.ConfigApply{
		Content:   string(in.Content.Content()),
		Over:      over,
		CreatedBy: model.Text(Actor(in.By)),
	}, nil
}

// ConfigChangedError is an apply refused because the config in force changed
// between the command's decision and its write: another apply, or a sync that
// landed one. Nothing is written; run the command again to decide against
// the config in force now.
type ConfigChangedError struct {
	Decided model.ConfigInForce
	Held    model.ConfigInForce
}

func (e ConfigChangedError) Error() string {
	return fmt.Sprintf("the config in force changed while this command ran: it decided against %s, and the store now holds %s; nothing was applied", namedApply(e.Decided), namedApply(e.Held))
}

// namedApply names a config in force down to its apply: two applies of one
// content share a fact, and a write tells them apart.
func namedApply(c model.ConfigInForce) string {
	if applied, ok := c.(model.ConfigApplied); ok {
		return fmt.Sprintf("%s (apply %s)", c.Fact(), applied.Apply.ID.Raw())
	}
	return c.Fact()
}

// ConfigNotHeldError is an apply into a store whose schema predates applies,
// read through an open that does not migrate it.
type ConfigNotHeldError struct{}

func (ConfigNotHeldError) Error() string {
	return "this store's schema predates applied config, so it cannot hold an apply; run a lit command that opens it for writing to migrate it first"
}
