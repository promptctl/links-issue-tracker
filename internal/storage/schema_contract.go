package storage

// ContractOutcome is what a push did about the contract its lit carries
// pending for the remote it pushed to.
type ContractOutcome string

const (
	// ContractNone: no contract this lit carries is pending for the remote.
	ContractNone ContractOutcome = ""
	// ContractTaken: the contract was pending as of this store's last fetch,
	// and the fresh fetch found another push already raised the remote to it.
	ContractTaken ContractOutcome = "taken"
	// ContractHeld: a contract is pending and a hold kept the push from
	// applying it; the push sent as usual.
	ContractHeld ContractOutcome = "held"
	// ContractRaised: the push applied the contract and the remote took it.
	ContractRaised ContractOutcome = "raised"
	// ContractRaceLost: the gate passed, and another push moved the remote
	// before the contract's leased push landed; the next push gates it again.
	ContractRaceLost ContractOutcome = "race_lost"
	// ContractSkipped: a forced push, which replaces the remote's head and
	// runs no gate.
	ContractSkipped ContractOutcome = "skipped"
)

// ContractHoldKind names why a pending contract was held.
type ContractHoldKind string

const (
	// ContractReleasesShort: fewer than the required releases carry the
	// contract's expand.
	ContractReleasesShort ContractHoldKind = "releases_short"
	// ContractTooSoon: the first release carrying the expand is younger than
	// the minimum wait.
	ContractTooSoon ContractHoldKind = "too_soon"
	// ContractNotRelease: this lit is no release, and only a release raises
	// a remote.
	ContractNotRelease ContractHoldKind = "not_release"
	// ContractWriterBehind: a writer in the remote's writer record runs a lit
	// that does not carry the expand.
	ContractWriterBehind ContractHoldKind = "writer_behind"
	// ContractMalformed: a writer record row cannot be judged: it is no
	// entry, or its entry is dated ahead of this machine's day.
	ContractMalformed ContractHoldKind = "malformed"
	// ContractRemoteNotReady: the remote is not where the contract can land:
	// below the contract before it, or holding a head this store has not
	// taken.
	ContractRemoteNotReady ContractHoldKind = "remote_not_ready"
	// ContractUndone: the remote's owner stepped it back below the contract
	// (`lit downgrade --schema`), which holds it there until `lit upgrade
	// --remote` lifts the hold.
	ContractUndone ContractHoldKind = "undone"
	// ContractApplyFailed: applying the contract failed, on data its
	// constraints refuse or a column it changed, so this lit never sends it.
	ContractApplyFailed ContractHoldKind = "apply_failed"
)

// ContractHold is one reason a pending contract was held: its kind, the
// writer it names (the writer-record kinds only), and the reason as a
// sentence.
type ContractHold struct {
	Kind   ContractHoldKind `json:"kind"`
	Writer string           `json:"writer,omitempty"`
	Reason string           `json:"reason"`
}

// ContractStep is what a push did about a pending contract: the outcome, the
// contract's version (its "schema N"), every hold when held, and, raised, the
// newest release the contract's write floor locks out ("" when none is).
type ContractStep struct {
	Outcome          ContractOutcome `json:"outcome"`
	Schema           int64           `json:"schema,omitempty"`
	Holds            []ContractHold  `json:"holds,omitempty"`
	LockedOutThrough string          `json:"locked_out_through,omitempty"`
}
