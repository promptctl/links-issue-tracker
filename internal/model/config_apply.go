package model

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// ConfigApply is one apply of a project config into a store: the content of
// the committed .lit/config.toml that `lit config apply` (or `lit init`) put in
// force, who put it there, and when. Applies are append-only: an apply
// replaces the applies it was decided over and leaves them in the store, so
// the history of every config the store ran on can be read back. The id is minted
// per apply, never derived from the content, so applying content an older
// apply carried is a new apply, and the one in force.
type ConfigApply struct {
	ID      ID     `json:"id"`
	Content string `json:"content"`
	// Over is the applies this one was decided over: the store's heads when
	// it was written (ConfigHeads), the config in force and every apply made
	// concurrently with it. None, the defaults were in force. Like a merge
	// commit's parents, it records which applies each apply replaced, which
	// no clock can reorder (InForce).
	Over      []ID      `json:"over,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy Text      `json:"created_by"`
}

// Clone is the apply; it shares no slice.
func (a ConfigApply) Clone() ConfigApply {
	a.Over = slices.Clone(a.Over)
	return a
}

// Digest names the apply's content: the hex SHA-256 of it.
func (a ConfigApply) Digest() ConfigDigest { return ConfigDigest(sha256Hex([]byte(a.Content))) }

// ConfigDigest names one config content.
type ConfigDigest string

// ConfigInForce is the project config a store's decisions run on: the
// built-in defaults, an apply, or none because the store's schema predates
// applies. Nothing applied is the Defaults arm and nothing else; a store whose
// schema predates applies holds none at that schema, which is a different fact
// and its own arm. [LAW:types-are-the-program]
type ConfigInForce interface {
	// Fact names the config in force for a command's event:
	// applied:<digest>, defaults, or predates-applies. [LAW:nothing-unseen]
	Fact() string
	// Statuses is the status set this config puts in force: the default set
	// for the defaults and for a store that predates applies, and an apply's
	// [statuses] (StatusesOf) otherwise.
	Statuses() (StatusSet, error)
	// identity is the arm, and for an apply which apply: two applies of one
	// content are two configs in force.
	identity() string
}

// ConfigDefaults is a store with nothing applied: the built-in defaults are
// in force.
type ConfigDefaults struct{}

// ConfigApplied is a store with an apply in force (InForce).
type ConfigApplied struct{ Apply ConfigApply }

// ConfigPredatesApplies is a store whose schema is below the migration that
// holds applies, read by an open that does not migrate.
type ConfigPredatesApplies struct{}

func (ConfigDefaults) Fact() string        { return "defaults" }
func (c ConfigApplied) Fact() string       { return "applied:" + string(c.Apply.Digest()) }
func (ConfigPredatesApplies) Fact() string { return "predates-applies" }

func (ConfigDefaults) Statuses() (StatusSet, error)        { return DefaultStatuses(), nil }
func (c ConfigApplied) Statuses() (StatusSet, error)       { return StatusesOf([]byte(c.Apply.Content)) }
func (ConfigPredatesApplies) Statuses() (StatusSet, error) { return DefaultStatuses(), nil }

func (c ConfigDefaults) identity() string        { return c.Fact() }
func (c ConfigApplied) identity() string         { return "applied:" + c.Apply.ID.Raw() }
func (c ConfigPredatesApplies) identity() string { return c.Fact() }

// ConfigHeads is the applies no apply among applies was decided over: the
// config in force, and every apply made concurrently with it, none decided
// over another. The next apply is decided over all of them.
func ConfigHeads(applies []ConfigApply) []ConfigApply {
	replaced := map[ID]bool{}
	for _, a := range applies {
		for _, id := range a.Over {
			replaced[id] = true
		}
	}
	heads := []ConfigApply{}
	for _, a := range applies {
		if !replaced[a.ID] {
			heads = append(heads, a)
		}
	}
	return heads
}

// InForce is the config in force in a store that holds applies: the defaults
// when it holds none, else the newest of its heads (ConfigHeads) by lit's
// recency order. An apply decided over another replaces it whatever either
// applier's clock said; the clock decides only between applies made
// concurrently, none decided over another. A store whose every apply was
// decided over by another holds a loop no apply can make, and has no config
// in force. [LAW:single-enforcer] the one place an apply list becomes the
// config in force. [LAW:no-ambient-temporal-coupling] a clock breaks ties
// and orders nothing an apply replaced.
func InForce(applies []ConfigApply) (ConfigInForce, error) {
	if len(applies) == 0 {
		return ConfigDefaults{}, nil
	}
	heads := ConfigHeads(applies)
	if len(heads) == 0 {
		return nil, ConfigApplyLoopError{Applies: applies}
	}
	return ConfigApplied{Apply: slices.MaxFunc(heads, ConfigApplyOrdering)}, nil
}

// ConfigApplyLoopError is a store whose every apply was decided over by
// another: a loop of Over that no apply can make, since an apply is decided
// over applies that exist before its id is minted. A store holding one was
// written by something other than lit.
type ConfigApplyLoopError struct{ Applies []ConfigApply }

func (e ConfigApplyLoopError) Error() string {
	ids := make([]string, len(e.Applies))
	for i, a := range e.Applies {
		ids[i] = a.ID.Raw()
	}
	return fmt.Sprintf("the store's config applies (%s) were each decided over another, a loop no apply makes, so no config is in force; restore the store from a backup", strings.Join(ids, ", "))
}

// SameInForce reports whether a and b are one config in force: the same arm,
// and for an apply the same apply, not merely the same content. A write that
// decided against a is refused when the store holds b instead.
func SameInForce(a, b ConfigInForce) bool { return a.identity() == b.identity() }
