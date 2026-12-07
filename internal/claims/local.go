package claims

import "github.com/promptctl/links-issue-tracker/internal/model"

// LocalCheckouts is what this machine can prove about its own checkouts: the
// workspace it belongs to, and the stream token of each checkout of that
// workspace that still exists on disk. It is the fourth leg of the claim
// predicate — "the holder is live, as far as this machine can tell" — reduced to
// the only form that leg can honestly take: a holder this machine can prove is
// gone.
//
// The asymmetry is deliberate. Deleting a worktree is a local fact, observable
// instantly by the machine that owns it and by nobody else, so a claim from a
// deleted checkout dies here at once and everywhere else waits out the freshness
// window. A different clone on the same machine carries a different workspace id
// and is never pruned by this one.
//
// Presence proves nothing in the other direction. A worktree on disk outlives
// the session that made it as a matter of course, and a `git worktree lock` is
// a holder's declaration, not work: a session that dies leaves both behind, and
// either one read as liveness would hold the lane for as long as the tree sits
// there. So nothing here can carry a claim; only the holder's own recent
// activity does (leg 3).
//
// The zero value is a machine that has enumerated nothing and therefore proves
// nothing: no holder is void, which is precisely the "where uncheckable, let
// freshness govern" default. That the degenerate case is the zero value —
// rather than a nil callback each caller must remember to fill in, or a flag
// saying whether the callback is meaningful — is why no caller of Derive has an
// unsafe way to spell "I cannot check." [LAW:types-are-the-program]
//
// Enumerating the live worktrees is not this package's job (it is the liveness
// ticket's); this type is the seam that work plugs into, as data.
type LocalCheckouts struct {
	workspace string
	live      map[string]struct{}
}

// NewLocalCheckouts records the live checkouts of one workspace by the stream
// token each holds. Callers that cannot enumerate pass the zero LocalCheckouts
// instead of calling this with a guess.
func NewLocalCheckouts(workspaceID string, liveStreams []string) LocalCheckouts {
	live := make(map[string]struct{}, len(liveStreams))
	for _, stream := range liveStreams {
		live[stream] = struct{}{}
	}
	return LocalCheckouts{workspace: workspaceID, live: live}
}

// Void reports that an event's producer is a checkout this machine has proven
// absent: an identified checkout of this workspace that the enumeration did not
// list. That makes the event evidence about a stream that no longer exists.
//
// Voiding is stronger than ignoring, and the difference is why derivation drops
// these events outright rather than merely refusing to let them hold a claim. An
// *unattributed* establishing event belongs to the public checkout, an
// unaddressable holder that still holds; reading past it to an older, attributed
// ancestor would invent a holder that the public one already superseded. A void
// event is *disproven*: we know exactly which checkout produced it and we know
// it is gone, so the lane genuinely reverts to whoever else has standing in it.
// Unaddressable stops the search; disproven falls through.
//
// The public checkout and every other clone are never void — precisely the
// holders no machine can prove absent, whose evidence outlives every
// enumeration and is retired by freshness alone. The identity test runs first
// for that reason: it is also what keeps the zero LocalCheckouts inert, since
// its empty workspace would otherwise match the public checkout's empty one and
// void every unattributed holder on the strength of having enumerated nothing.
// [LAW:single-enforcer] Every reader of "is this holder gone" asks here.
func (l LocalCheckouts) Void(at model.Attribution) bool {
	_, listed := l.live[at.Stream().Raw()]
	return at.Present() && at.Workspace() == l.workspace && !listed
}
