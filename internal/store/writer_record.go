package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/version"
)

// The writer record is who writes a shared history and which lit each one
// runs: one meta row per checkout, keyed by the checkout's workspace id (the
// store, and so the pusher, is per clone and shared by its worktrees), holding
// the version of lit it last wrote with, the highest schema that lit carries,
// and the day the entry was written (refreshed at most weekly). It is what a
// schema change reads to know whether every writer still in use can follow a
// contract. It lives in meta, a baseline table, so it raises no schema and
// every released lit ignores the keys it does not read; only a row's own
// checkout writes it, so two checkouts never write one row, and no row is ever
// deleted.
//
// Every head a checkout pushes is made by its write opens or by a reconcile,
// so both record: the write open as a commit of its own (recordWriter), a
// reconcile in the marker commit it settles on (spineWriter.settle), since
// its replay projects only backlog content and would carry no meta change. The
// push itself records nothing: the mirror pushes a file-copied clone with no
// engine on it, where a commit would diverge the live store.

// writerKeyPrefix begins every writer record row's meta key; the rest is the
// writer's workspace id.
const writerKeyPrefix = "writer:"

// writerAbsence is how long a writer must go without writing before it drops
// out of the record: 4 weeks. A writer away longer than a month (a clone on a
// laptop left behind, a CI runner deleted) is no longer in use, and one that
// returns after a contract is told to run `lit upgrade` and loses nothing. A
// shorter window drops people on an ordinary holiday; a longer one lets one
// abandoned clone hold every contract for months.
const writerAbsence = 4 * 7 * 24 * time.Hour

// writerRefresh is how old a writer's entry may grow before its next write
// writes it again: a week, so the record costs at most one commit per writer
// per week. The writer last wrote at most a week after its entry's day, so the
// record keeps an entry until writerAbsence+writerRefresh after that day, and
// no writer drops out before it has gone writerAbsence without writing.
const writerRefresh = 7 * 24 * time.Hour

// seenLayout is the day of a writer's entry, as its row holds it: a UTC date.
const seenLayout = time.DateOnly

// writerRow is a writer record row's value as JSON. Fields a later lit adds
// are ignored on read, so a newer writer's row stays readable here.
type writerRow struct {
	LitVersion string `json:"lit_version"`
	SchemaMax  int64  `json:"schema_max"`
	Seen       string `json:"seen"`
}

// writerEntry is one writer's entry in the record: its workspace id, the lit
// it last wrote with, the highest schema that lit carries, and the day of the
// entry. Only parseWriterEntry builds one, from a row that is an entry.
// [LAW:parse-dont-validate]
type writerEntry struct {
	writer     string
	litVersion string
	schemaMax  int64
	seen       time.Time
}

// malformedWriterRow is a writer record row that is not an entry, and why.
// Nothing says when its writer last wrote or which lit it runs, so it is a
// writer the record cannot judge, never one it can count as following.
type malformedWriterRow struct {
	writer string
	err    error
}

// writerRecord is the writer record at a commit, as of a day: every entry
// still in use, and every row that is not an entry.
type writerRecord struct {
	entries   []writerEntry
	malformed []malformedWriterRow
}

// parseWriterEntry reads the row keyed key with value raw as an entry, or
// says why it is not one.
func parseWriterEntry(key, raw string) (writerEntry, error) {
	var row writerRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		return writerEntry{}, fmt.Errorf("meta %s = %q is not a writer record entry: %w", key, raw, err)
	}
	seen, seenErr := time.Parse(seenLayout, row.Seen)
	var problems []error
	if strings.TrimSpace(row.LitVersion) == "" {
		problems = append(problems, errors.New("it names no lit_version"))
	}
	if row.SchemaMax < 1 {
		problems = append(problems, fmt.Errorf("its schema_max %d is not a schema version", row.SchemaMax))
	}
	if seenErr != nil {
		problems = append(problems, fmt.Errorf("its seen %q is not a %s date", row.Seen, seenLayout))
	}
	if len(problems) > 0 {
		return writerEntry{}, fmt.Errorf("meta %s = %q is not a writer record entry: %w", key, raw, errors.Join(problems...))
	}
	return writerEntry{writer: strings.TrimPrefix(key, writerKeyPrefix), litVersion: row.LitVersion, schemaMax: row.SchemaMax, seen: seen}, nil
}

// dayOf is now's UTC date, the day an entry written now holds.
func dayOf(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// inUse reports whether the entry is still part of the record on the day of
// now: its day is within writerAbsence+writerRefresh of it. An entry dated
// after now (its writer's clock ran ahead) is recent, so in use.
func (e writerEntry) inUse(now time.Time) bool {
	return dayOf(now).Sub(e.seen) <= writerAbsence+writerRefresh
}

// current reports whether the entry already says what stamp records: the same
// lit and schema, on a day at most writerRefresh-1 days before stamp's. An
// entry dated after stamp's day is not current, so a checkout whose clock ran
// ahead dates its entry again once its clock is right.
func (e writerEntry) current(stamp writerStamp) bool {
	age := dayOf(stamp.now).Sub(e.seen)
	return e.litVersion == stamp.lit && e.schemaMax == stamp.schemaMax && age >= 0 && age < writerRefresh
}

// writerRecordAt is the writer record at commit, as of now, in workspace id
// order. A remote's record is read at its fetched head.
func (s *Store) writerRecordAt(ctx context.Context, commit string, now time.Time) (writerRecord, error) {
	at, err := atCommit(commit)
	if err != nil {
		return writerRecord{}, err
	}
	var record writerRecord
	err = s.queryRows(ctx, `SELECT meta_key, meta_value FROM `+at.table("meta")+` WHERE meta_key LIKE ? ORDER BY meta_key`, []any{writerKeyPrefix + "%"}, func(rows *sql.Rows) error {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		entry, err := parseWriterEntry(key, raw)
		switch {
		case err != nil:
			record.malformed = append(record.malformed, malformedWriterRow{writer: strings.TrimPrefix(key, writerKeyPrefix), err: err})
		case entry.inUse(now):
			record.entries = append(record.entries, entry)
		}
		return nil
	})
	if err != nil {
		return writerRecord{}, fmt.Errorf("read the writer record at %s: %w", commit, err)
	}
	return record, nil
}

// writerStamp is what a write by this run records as this checkout's entry:
// the checkout's workspace id, the run's lit, the highest schema that lit
// carries, and the time of the write.
type writerStamp struct {
	writer    string
	lit       string
	schemaMax int64
	now       time.Time
}

// writerStamp is what a write by this run, now, records.
func (s *Store) writerStamp() (writerStamp, error) {
	support, err := version.CarriedSchemaSupport()
	if err != nil {
		return writerStamp{}, err
	}
	return writerStamp{writer: s.workspaceID, lit: s.env.Facts().Lit(), schemaMax: support.Max, now: s.clock.Now()}, nil
}

// key is the meta key of the checkout's entry.
func (w writerStamp) key() string { return writerKeyPrefix + w.writer }

// rows is the meta rows a write sets to record w over held, the checkout's
// row as a read found it: none when held is an entry that is already current,
// else the one row that says w. A held row that is not an entry is replaced.
// [LAW:single-enforcer] the one decision of what a writer record row holds.
func (w writerStamp) rows(held heldMeta) ([]metaRow, error) {
	if held.found {
		if entry, err := parseWriterEntry(w.key(), held.value); err == nil && entry.current(w) {
			return nil, nil
		}
	}
	value, err := json.Marshal(writerRow{LitVersion: w.lit, SchemaMax: w.schemaMax, Seen: w.now.UTC().Format(seenLayout)})
	if err != nil {
		return nil, fmt.Errorf("encode this checkout's writer record entry: %w", err)
	}
	return []metaRow{{key: w.key(), value: string(value)}}, nil
}

// recordWriter commits this checkout's entry as a commit of its own when it
// is not current, and reports whether it did; a current entry leaves nothing
// to commit. Its caller has committed the working set before it, so the
// commit holds the entry alone.
func (s *Store) recordWriter(ctx context.Context) (bool, error) {
	stamp, err := s.writerStamp()
	if err != nil {
		return false, err
	}
	var recorded bool
	err = s.withStampedMutation(ctx, commitStamp{Message: fmt.Sprintf("writer record: %s writes with lit %s", stamp.writer, stamp.lit)}, func(ctx context.Context, tx *sql.Tx) error {
		held, err := s.getMeta(ctx, tx, stamp.key())
		if err != nil {
			return err
		}
		rows, err := stamp.rows(held)
		if err != nil {
			return err
		}
		recorded = len(rows) > 0
		return s.setMetaRows(ctx, tx, rows)
	})
	if err != nil {
		return false, fmt.Errorf("commit this checkout's writer record entry: %w", err)
	}
	return recorded, nil
}
