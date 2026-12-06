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

// judgeReleases is the first stage of the gate on contract c, as of now: the
// holds the releases this lit knows put on it, which cost no read of any
// remote. The expand's first release is the oldest release whose schema
// reaches c's expand, and the wait runs from its day; the releases carrying
// the expand are counted by that predicate, not by position. A History is in
// version order by construction (version.ParseReleaseHistory).
// [LAW:effects-at-boundaries] a pure verdict on values.
func judgeReleases(c migrations.Contract, history version.History, now time.Time) []storage.ContractHold {
	releases := history.Releases()
	var holds []storage.ContractHold
	carrying := 0
	var first *version.Release
	for i := range releases {
		if releases[i].Schema >= c.Expand {
			carrying++
			if first == nil {
				first = &releases[i]
			}
		}
	}
	if carrying < contractReleases {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractReleasesShort,
			Reason: fmt.Sprintf("%d release(s) carry expand v%d, and contract v%d waits for %d", carrying, c.Expand, c.Version, contractReleases)})
	}
	if first != nil {
		eligible := first.Date.Add(contractWait)
		if dayOf(now).Before(eligible) {
			holds = append(holds, storage.ContractHold{Kind: storage.ContractTooSoon,
				Reason: fmt.Sprintf("expand v%d first shipped in lit %s on %s, and contract v%d waits until %s", c.Expand, first.Version, first.Date.Format(time.DateOnly), c.Version, eligible.Format(time.DateOnly))})
		}
	}
	return holds
}

// judgeWriters is the second stage of the gate on contract c: the holds the
// writer record puts on it, read at the head this push sends, which
// fast-forwards the remote's head, so it is the remote's record and this
// checkout's own commits on it. A writer supports c when its row says its lit
// follows contracts (contractOnlyGap, which a lit has only from the release
// that writes the field) and its lit carries everything below c: only then
// does it sync onto the contracted remote. A row the gate cannot judge holds c,
// and so does an entry dated ahead of the reader, until its day comes.
// [LAW:effects-at-boundaries] a pure verdict on values.
func judgeWriters(c migrations.Contract, record writerRecord) []storage.ContractHold {
	var holds []storage.ContractHold
	for _, entry := range record.entries {
		switch {
		case !entry.followsContracts:
			holds = append(holds, storage.ContractHold{Kind: storage.ContractWriterBehind, Writer: entry.writer,
				Reason: fmt.Sprintf("writer %s runs lit %s, which predates contracts and could not sync onto schema %d", entry.writer, entry.litVersion, c.Version)})
		case entry.schemaMax < c.Version-1:
			holds = append(holds, storage.ContractHold{Kind: storage.ContractWriterBehind, Writer: entry.writer,
				Reason: fmt.Sprintf("writer %s runs lit %s, which carries schema %d and could not sync onto schema %d", entry.writer, entry.litVersion, entry.schemaMax, c.Version)})
		}
	}
	for _, entry := range record.ahead {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractWriterAhead, Writer: entry.writer,
			Reason: fmt.Sprintf("writer %s is dated %s, ahead of this machine's clock; it is judged once that day comes", entry.writer, entry.seen.Format(time.DateOnly))})
	}
	for _, row := range record.malformed {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractMalformed, Writer: row.writer,
			Reason: fmt.Sprintf("writer %s cannot be judged: %v", row.writer, row.err)})
	}
	return holds
}

// lockedOutThrough is the newest release c's write floor refuses: the newest
// whose schema is below c's version - 1, "" when none is.
func lockedOutThrough(c migrations.Contract, history version.History) string {
	var through string
	for _, r := range history.Releases() {
		if r.Schema < c.Version-1 {
			through = r.Version
		}
	}
	return through
}
