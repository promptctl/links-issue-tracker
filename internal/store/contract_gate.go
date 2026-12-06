package store

import (
	"fmt"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// contractReleases and contractWait are the owner's minimum wait: a contract
// cannot take effect until its expand has been released for at least 5
// releases and at least 1 week, so every lit still in use has had the expand
// long enough to be on it.
const (
	contractReleases = 5
	contractWait     = 7 * 24 * time.Hour
)

// judgeContract is the gate on contract c at a remote whose writer record is
// record, as of now, given the releases this lit knows: every reason it holds
// c, none when c may take effect. The expand's first release is the oldest
// release whose schema reaches c's expand; the wait runs from its day. A
// writer supports c when its lit carries everything below c, since that lit
// syncs onto the contracted remote (contractOnlyGap). A row the gate cannot
// judge holds c too. [LAW:effects-at-boundaries] a pure verdict on values.
func judgeContract(c migrations.Contract, releases []version.Release, record writerRecord, now time.Time) []storage.ContractHold {
	var holds []storage.ContractHold
	first := -1
	for i, r := range releases {
		if r.Schema >= c.Expand {
			first = i
			break
		}
	}
	carrying := 0
	if first >= 0 {
		carrying = len(releases) - first
	}
	if carrying < contractReleases {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractReleasesShort,
			Reason: fmt.Sprintf("%d release(s) carry expand v%d, and contract v%d waits for %d", carrying, c.Expand, c.Version, contractReleases)})
	}
	if first >= 0 {
		eligible := releases[first].Date.Add(contractWait)
		if dayOf(now).Before(eligible) {
			holds = append(holds, storage.ContractHold{Kind: storage.ContractTooSoon,
				Reason: fmt.Sprintf("expand v%d first shipped in lit %s on %s, and contract v%d waits until %s", c.Expand, releases[first].Version, releases[first].Date.Format(time.DateOnly), c.Version, eligible.Format(time.DateOnly))})
		}
	}
	for _, entry := range record.entries {
		if entry.schemaMax < c.Version-1 {
			holds = append(holds, storage.ContractHold{Kind: storage.ContractWriterBehind, Writer: entry.writer,
				Reason: fmt.Sprintf("writer %s runs lit %s, which carries schema %d and could not sync onto schema %d", entry.writer, entry.litVersion, entry.schemaMax, c.Version)})
		}
	}
	for _, row := range record.malformed {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractMalformed, Writer: row.writer,
			Reason: fmt.Sprintf("writer %s cannot be judged: %v", row.writer, row.err)})
	}
	return holds
}

// lockedOutThrough is the newest release c's write floor refuses: the newest
// whose schema is below c's version - 1, "" when none is.
func lockedOutThrough(c migrations.Contract, releases []version.Release) string {
	var through string
	for _, r := range releases {
		if r.Schema < c.Version-1 {
			through = r.Version
		}
	}
	return through
}
