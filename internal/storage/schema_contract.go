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
	// ContractRaiseUnsettled: the push carrying the contract reached the
	// remote and its answer was lost, so the remote may hold the contract.
	ContractRaiseUnsettled ContractOutcome = "raise_unsettled"
	// ContractRaceLost: the gate passed, and another push moved the remote
	// before the contract's leased push landed; the next push gates it again.
	ContractRaceLost ContractOutcome = "race_lost"
	// ContractSkipped: a forced push, which replaces the remote's head and
	// runs no gate.
	ContractSkipped ContractOutcome = "skipped"
)

// Announced reports whether a push announces the outcome whatever failed
// after it: a raise the remote took, and one it may have taken.
func (o ContractOutcome) Announced() bool {
	return o == ContractRaised || o == ContractRaiseUnsettled
}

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
	// below the contract before it, never fetched, holding a head this store
	// has not taken, or at a schema below the contract's expand.
	ContractRemoteNotReady ContractHoldKind = "remote_not_ready"
	// ContractSchemaHeld: the remote's owner holds its schema back (`lit
	// downgrade --schema`, meta.schema_hold), which holds every contract until
	// `lit upgrade --remote` lifts it.
	ContractSchemaHeld ContractHoldKind = "schema_held"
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
// version of the contract its raise reaches (its "schema N"), every hold when
// held, and, raised, the lowest contract the raise carried the remote to and
// the newest release the reached contract's minimum writer schema locks out ("" when
// none is). A raise carries a remote through several contracts when the
// backlog already holds them, so the undo steps back from the lowest.
type ContractStep struct {
	Outcome          ContractOutcome `json:"outcome"`
	Schema           int64           `json:"schema,omitempty"`
	Lowest           int64           `json:"lowest,omitempty"`
	Holds            []ContractHold  `json:"holds,omitempty"`
	LockedOutThrough string          `json:"locked_out_through,omitempty"`
}
