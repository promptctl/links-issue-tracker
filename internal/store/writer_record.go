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
// and the day the entry was written (refreshed at most weekly). It lives in
// meta, a baseline table, so it raises no schema and every released lit
// ignores the keys it does not read; only a row's own checkout writes it, so
// two checkouts never write one row. A contract reads it at the remote's head
// to know whether every writer still in use can follow
// (design-docs/schema-reversibility.md).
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
// out of the record: 4 weeks. A contract already waits at least a week and 5
// releases, a writer away longer than a month (a clone on a laptop left
// behind, a CI runner deleted) is no longer in use, and one that returns after
// a contract is told to run `lit upgrade` and loses nothing. A shorter window
// drops people on an ordinary holiday; a longer one lets one abandoned clone
// hold every contract for months.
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

// writerEntry is one writer's entry in the record, as read: its workspace id,
// and either the lit it last wrote with and the day it did, or why its row is
// not an entry. A malformed row is kept as what it is, never read as no
// writer: a writer the record cannot judge is one a contract cannot count as
// following it. [LAW:parse-dont-validate]
type writerEntry struct {
	writer     string
	litVersion string
	schemaMax  int64
	seen       time.Time
	malformed  error
}

// parseWriterEntry reads the row keyed key with value raw as an entry.
func parseWriterEntry(key, raw string) writerEntry {
	entry := writerEntry{writer: strings.TrimPrefix(key, writerKeyPrefix)}
	var row writerRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		entry.malformed = fmt.Errorf("meta %s = %q is not a writer record entry: %w", key, raw, err)
		return entry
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
		entry.malformed = fmt.Errorf("meta %s = %q is not a writer record entry: %w", key, raw, errors.Join(problems...))
		return entry
	}
	entry.litVersion, entry.schemaMax, entry.seen = row.LitVersion, row.SchemaMax, seen
	return entry
}

// dayOf is now's UTC date, the day an entry written now holds.
func dayOf(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// inUse reports whether the entry is still part of the record on the day of
// now: its day is within writerAbsence+writerRefresh of it. A malformed entry
// is in use, since nothing says when its writer last wrote.
func (e writerEntry) inUse(now time.Time) bool {
	if e.malformed != nil {
		return true
	}
	return dayOf(now).Sub(e.seen) <= writerAbsence+writerRefresh
}

// current reports whether the entry already says what a write by a lit named
// lit carrying schemaMax would record on the day of now: the same lit and
// schema, written less than writerRefresh before. A malformed entry is not.
func (e writerEntry) current(lit string, schemaMax int64, now time.Time) bool {
	return e.malformed == nil && e.litVersion == lit && e.schemaMax == schemaMax && dayOf(now).Sub(e.seen) < writerRefresh
}

// writerRecordAt is the writer record at commit, as of now: every entry still
// in use, in workspace id order. A remote's record is read at its fetched
// head.
func (s *Store) writerRecordAt(ctx context.Context, commit string, now time.Time) ([]writerEntry, error) {
	at, err := atCommit(commit)
	if err != nil {
		return nil, err
	}
	var entries []writerEntry
	err = s.queryRows(ctx, `SELECT meta_key, meta_value FROM `+at.table("meta")+` WHERE meta_key LIKE ? ORDER BY meta_key`, []any{writerKeyPrefix + "%"}, func(rows *sql.Rows) error {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		if entry := parseWriterEntry(key, raw); entry.inUse(now) {
			entries = append(entries, entry)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the writer record at %s: %w", commit, err)
	}
	return entries, nil
}

// setWriterEntry sets this checkout's entry, in tx, to the run's lit, the
// highest schema that lit carries, and today, unless the entry tx holds is
// already current; a checkout with no entry holds "", which is not an entry.
// It reports whether it set it. The caller commits tx: a write open commits
// the entry alone (recordWriter), and a reconcile commits it with the marker
// that settles the head this checkout pushes (spineWriter.settle).
// [LAW:single-enforcer] the one writer of these rows.
func (s *Store) setWriterEntry(ctx context.Context, tx *sql.Tx) (bool, error) {
	support, err := version.CarriedSchemaSupport()
	if err != nil {
		return false, err
	}
	lit, now := s.env.Facts().Lit(), s.clock.Now()
	key := writerKeyPrefix + s.workspaceID
	held, err := s.getMeta(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if parseWriterEntry(key, held).current(lit, support.Max, now) {
		return false, nil
	}
	want, err := json.Marshal(writerRow{LitVersion: lit, SchemaMax: support.Max, Seen: now.UTC().Format(seenLayout)})
	if err != nil {
		return false, fmt.Errorf("encode this checkout's writer record entry: %w", err)
	}
	if err := s.setMeta(ctx, tx, key, string(want)); err != nil {
		return false, err
	}
	return true, nil
}

// recordWriter commits this checkout's entry as a commit of its own when it
// is not current, and reports whether it did; a current entry leaves nothing
// to commit. The caller's working set holds nothing else, so the commit holds
// the entry alone.
func (s *Store) recordWriter(ctx context.Context) (bool, error) {
	var recorded bool
	err := s.withStampedMutation(ctx, commitStamp{Message: fmt.Sprintf("writer record: %s writes with lit %s", s.workspaceID, s.env.Facts().Lit())}, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		recorded, err = s.setWriterEntry(ctx, tx)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("commit this checkout's writer record entry: %w", err)
	}
	return recorded, nil
}
