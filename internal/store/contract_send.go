package store

import (
	"fmt"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A remote's contract level moves only two ways: up, by the gated push that
// judged the minimum wait and the writer record (contractWithinLock), and
// down, by the remote downgrade, whose head carries the contract hold it
// stepped back to. Every other push sends a head at the remote's own level.
// The level is data inside whatever head lands, so the verdict sits in
// refuseSchemaSend, which every push runs: the plain push, the forced push,
// the mirror's, and the leased edits. [LAW:single-enforcer]

// contractRaise is the contract level a push is admitted to raise its remote
// to: the gate's contract, once it judged it, and zero for every other push.
// [LAW:dataflow-not-control-flow] every push runs the one verdict; this value
// is what differs.
type contractRaise struct{ to int64 }

// noContractRaise admits no contract: the push sends the remote's own level,
// or a held lowering.
var noContractRaise = contractRaise{}

// ContractSendRefusedError refuses a push whose head holds a contract level
// other than the remote head's, outside the gate's raise and a held step-back.
type ContractSendRefusedError struct {
	Remote string
	Branch string
	// RemoteLevel is the remote head's contract level as of the last fetch,
	// meaningful only when RemoteKnown is true.
	RemoteLevel int64
	// RemoteKnown is false when this store holds no head of the remote's
	// branch, so the push creates it and every contract it holds is a raise.
	RemoteKnown bool
	// CommitLevel is the contract level of the head the push would send.
	CommitLevel int64
}

func (e *ContractSendRefusedError) Error() string {
	if e.CommitLevel > e.RemoteLevel {
		remoteHolds := fmt.Sprintf("%s/%s has no head here, so the push creates it", e.Remote, e.Branch)
		if e.RemoteKnown {
			remoteHolds = fmt.Sprintf("%s/%s holds contract level %d", e.Remote, e.Branch, e.RemoteLevel)
		}
		return fmt.Sprintf("refusing to push to %s/%s: this backlog holds contract v%d and %s, and a remote is raised to a contract only by the gated `lit sync push` from a release carrying it, once the minimum wait has passed and every writer in the remote's record supports it",
			e.Remote, e.Branch, e.CommitLevel, remoteHolds)
	}
	return fmt.Sprintf("refusing to push to %s/%s: it would step %s/%s back from contract level %d to %d with a head that holds no contract hold there, and a remote's contracts are stepped back only by `lit downgrade --schema %d --remote %s`, whose head holds them off",
		e.Remote, e.Branch, e.Remote, e.Branch, e.RemoteLevel, e.CommitLevel, e.CommitLevel, e.Remote)
}

// EventRecord is the remote refused, both contract levels, and whether the
// remote's was known: an unknown remote has no level, and a 0 would read as
// one holding no contract.
func (e *ContractSendRefusedError) EventRecord() (map[string]any, map[string]int) {
	fields := map[string]any{
		"contract_send.remote":       e.Remote,
		"contract_send.branch":       e.Branch,
		"contract_send.remote_known": e.RemoteKnown,
		"contract_send.commit_level": e.CommitLevel,
	}
	if e.RemoteKnown {
		fields["contract_send.remote_level"] = e.RemoteLevel
	}
	return fields, nil
}

var _ model.RecordedError = (*ContractSendRefusedError)(nil)

// refuseContractSend refuses a push of a head at contract level commitLevel,
// carrying the contract hold commitHold, to remote/branch whose head is
// remoteHead. A head above the remote's level lands only up to raise, the
// gate's contract. A head below it lands only when it carries a contract hold
// at or above its own level and below the remote's: the step-back the remote
// downgrade wrote, never a hold an earlier undo left on a remote since
// raised, and only by a push that replaces the remote head (replaces). A
// remote this store holds no head of holds no contract, so a push that
// creates it carries none but the gate's.
// [LAW:effects-at-boundaries] a pure verdict on the values the caller read.
func refuseContractSend(remote storage.RemoteName, branch string, remoteHead remoteSchema, commitLevel int64, commitHold metaSchemaVersion, replaces bool, raise contractRaise) error {
	if commitHold.malformed != nil {
		return commitHold.malformed
	}
	raised := commitLevel > remoteHead.contract && commitLevel > raise.to
	held := commitHold.present && commitLevel <= commitHold.version && commitHold.version < remoteHead.contract
	lowered := replaces && commitLevel < remoteHead.contract && !held
	if !raised && !lowered {
		return nil
	}
	return &ContractSendRefusedError{
		Remote:      remote.String(),
		Branch:      branch,
		RemoteLevel: remoteHead.contract,
		RemoteKnown: remoteHead.known,
		CommitLevel: commitLevel,
	}
}
