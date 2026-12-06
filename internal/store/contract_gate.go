package store

import (
	"fmt"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/store/migrations"
	"github.com/promptctl/links-issue-tracker/internal/version"
)

// The minimum wait: a contract takes effect only once its expand has been
// released for at least contractReleases releases and at least contractWait.
const (
	contractReleases = 5
	contractWait     = 7 * 24 * time.Hour
)

// judgeReleases is the minimum wait's verdict on contract c, on day now: the
// releases carrying c's expand are those whose forward schema is at or above
// it, counted by that predicate; the first of them, in version order, starts
// the wait. [LAW:effects-at-boundaries] a pure verdict on values.
func judgeReleases(c migrations.Contract, history version.History, now time.Time) []storage.ContractHold {
	var carrying []version.Release
	for _, r := range history.Releases() {
		if r.Schema >= c.Expand {
			carrying = append(carrying, r)
		}
	}
	var holds []storage.ContractHold
	if len(carrying) < contractReleases {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractReleasesShort,
			Reason: fmt.Sprintf("%d release(s) carry expand v%d, and contract v%d waits for %d", len(carrying), c.Expand, c.Version, contractReleases)})
	}
	if len(carrying) > 0 {
		first := carrying[0]
		if due := first.Date.Add(contractWait); now.Before(due) {
			holds = append(holds, storage.ContractHold{Kind: storage.ContractTooSoon,
				Reason: fmt.Sprintf("expand v%d first shipped in lit %s on %s, and contract v%d waits until %s", c.Expand, first.Version, first.Date.Format(time.DateOnly), c.Version, due.Format(time.DateOnly))})
		}
	}
	return holds
}

// judgeWriters is the writer record's verdict on contract c: every entry in
// use must run a lit that carries c's expand, since that lit writes the shape
// c enforces; a row the record cannot judge (no entry, or one dated ahead of
// this machine's day) holds c, named. The record is read at the head this push
// sends, which fast-forwards the remote's, so it is the remote's record with
// this checkout's own commits on it. [LAW:effects-at-boundaries]
func judgeWriters(c migrations.Contract, record writerRecord) []storage.ContractHold {
	var holds []storage.ContractHold
	for _, entry := range record.entries {
		if entry.schemaMax < c.Expand {
			holds = append(holds, storage.ContractHold{Kind: storage.ContractWriterBehind, Writer: entry.writer,
				Reason: fmt.Sprintf("writer %s runs lit %s, which carries schema %d, below contract v%d's expand v%d", entry.writer, entry.litVersion, entry.schemaMax, c.Version, c.Expand)})
		}
	}
	for _, row := range record.malformed {
		holds = append(holds, storage.ContractHold{Kind: storage.ContractMalformed, Writer: row.writer,
			Reason: fmt.Sprintf("writer %s cannot be judged: %v", row.writer, row.err)})
	}
	return holds
}

// lockedOutThrough is the newest release a minimum writer schema of minWriter refuses: the
// newest whose forward schema is below it, "" when none is.
func lockedOutThrough(minWriter int64, history version.History) string {
	var through string
	for _, r := range history.Releases() {
		if r.Schema < minWriter {
			through = r.Version
		}
	}
	return through
}
