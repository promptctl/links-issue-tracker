package storage

// ContractOutcome is what a push did about the contract its lit carries
// pending: none pending, held below it, raised the remote to it, or lost the
// race to another push after its gate passed.
type ContractOutcome string

const (
	// ContractNone: the store has no contract pending, so the push ran no gate.
	ContractNone ContractOutcome = ""
	// ContractHeld: the gate held the contract; the push went on below it.
	ContractHeld ContractOutcome = "held"
	// ContractRaised: the push applied the contract and raised the remote.
	ContractRaised ContractOutcome = "raised"
	// ContractRaceLost: the gate passed, another push moved the remote first,
	// and the contract was discarded; the push went on below it.
	ContractRaceLost ContractOutcome = "race_lost"
)

// ContractHoldKind is why a contract's gate held it.
type ContractHoldKind string

const (
	// ContractReleasesShort: fewer than 5 releases carry the expand.
	ContractReleasesShort ContractHoldKind = "releases_short"
	// ContractTooSoon: the expand's first release is less than a week old.
	ContractTooSoon ContractHoldKind = "too_soon"
	// ContractWriterBehind: a writer in the record runs a lit that could not
	// sync onto the contracted remote.
	ContractWriterBehind ContractHoldKind = "writer_behind"
	// ContractMalformed: a writer record row the gate cannot judge.
	ContractMalformed ContractHoldKind = "malformed"
	// ContractRemoteNotReady: the remote is not where the contract can land:
	// not at the schema below it, held lower, or ahead of this store.
	ContractRemoteNotReady ContractHoldKind = "remote_not_ready"
)

// ContractHold is one reason a contract's gate held it: its kind, the writer
// record row it names (its workspace id, for writer_behind and malformed,
// which `lit sync forget-writer` takes), and the reason as a sentence.
type ContractHold struct {
	Kind   ContractHoldKind `json:"kind"`
	Writer string           `json:"writer,omitempty"`
	Reason string           `json:"reason"`
}

// ContractStep is what a push did about the contract its lit carries
// pending: the outcome, the contract and its expand, every reason the gate
// held it, and, once raised, the newest release that can no longer write.
type ContractStep struct {
	Outcome ContractOutcome `json:"outcome"`
	Schema  int64           `json:"schema,omitempty"`
	Expand  int64           `json:"expand,omitempty"`
	Holds   []ContractHold  `json:"holds,omitempty"`
	// LockedOutThrough is the newest release whose schema is below the
	// contract's write floor, "" when no release is.
	LockedOutThrough string `json:"locked_out_through,omitempty"`
}
