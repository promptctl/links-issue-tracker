package model

import (
	"slices"
	"time"
)

// ConfigApply is one apply of a project config into a store: the content of
// the committed .lit/config.toml that `lit config apply` (or `lit init`) put in
// force, who put it there, and when. Applies are append-only: a newer apply
// replaces an older one in force and leaves it in the store, so the history of
// every config the store ran on can be read back. The id is minted per apply,
// never derived from the content, so applying content an older apply carried
// is a new apply, and the newest.
type ConfigApply struct {
	ID      ID     `json:"id"`
	Content string `json:"content"`
	// Over is the apply this one was decided against, the config in force
	// when it was made; empty, the defaults. Two applies made concurrently
	// over one predecessor name the same one, which recency alone cannot
	// tell from a sequence.
	Over      ID        `json:"over,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy Text      `json:"created_by"`
}

// Clone is the apply; it shares no slice.
func (a ConfigApply) Clone() ConfigApply { return a }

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
	// identity is the arm, and for an apply which apply: two applies of one
	// content are two configs in force.
	identity() string
}

// ConfigDefaults is a store with nothing applied: the built-in defaults are
// in force.
type ConfigDefaults struct{}

// ConfigApplied is a store whose newest apply is in force.
type ConfigApplied struct{ Apply ConfigApply }

// ConfigPredatesApplies is a store whose schema is below the migration that
// holds applies, read by an open that does not migrate.
type ConfigPredatesApplies struct{}

func (ConfigDefaults) Fact() string        { return "defaults" }
func (c ConfigApplied) Fact() string       { return "applied:" + string(c.Apply.Digest()) }
func (ConfigPredatesApplies) Fact() string { return "predates-applies" }

func (c ConfigDefaults) identity() string        { return c.Fact() }
func (c ConfigApplied) identity() string         { return "applied:" + c.Apply.ID.Raw() }
func (c ConfigPredatesApplies) identity() string { return c.Fact() }

// InForce is the config in force in a store that holds applies: the newest
// apply by lit's one recency order, or the defaults when it holds none.
// [LAW:single-enforcer] the one place an apply list becomes the config in
// force.
func InForce(applies []ConfigApply) ConfigInForce {
	if len(applies) == 0 {
		return ConfigDefaults{}
	}
	return ConfigApplied{Apply: slices.MaxFunc(applies, ConfigApplyOrdering)}
}

// SameInForce reports whether a and b are one config in force: the same arm,
// and for an apply the same apply, not merely the same content. A write that
// decided against a is refused when the store holds b instead.
func SameInForce(a, b ConfigInForce) bool { return a.identity() == b.identity() }
