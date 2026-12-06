package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// The writer record is who writes a shared history and which lit each one
// runs: one meta row per checkout, keyed by the checkout's workspace id (the
// store, and so the pusher, is per clone and shared by its worktrees), holding
// the version of lit it last wrote with, the highest schema that lit carries,
// and the day the entry was written (refreshed at most weekly). It is what a
// schema change reads to know whether every writer still in use can follow a
// contract. It lives in meta, a baseline table, so it raises no schema and
// every released lit ignores the keys it does not read. Only a row's own
// checkout writes it, so two checkouts never write one row. The one delete is
// `lit sync forget-writer` (SyncForgetWriter), for a checkout that is gone,
// landed on the remote's head by a leased push; a forgotten checkout that
// writes again records itself afresh at its next write.
//
// Every commit that carries this lit's own change records it: a write open, as
// a commit of its own before any write (recordWriter); a reconcile, in the
// marker commit it settles on (spineWriter.settle), since its replay projects
// only backlog content and carries no meta change; and the hold lift of `lit
// upgrade --remote`, in the lift's commit (LiftSchemaHold). A commit of
// stranded writes versions writes another process made, so it records
// nothing. The push itself records nothing: the mirror pushes a file-copied
// clone with no engine on it, where a commit would diverge the live store.

// writerKeyPrefix begins every writer record row's meta key; the rest is the
// writer's workspace id.
const writerKeyPrefix = "writer:"

// isWriterRecordKey reports whether a meta key is a writer record row's. Such
// a row says who writes the history, not what a write did to the backlog, so
// `lit undo` reads its change as no write and a revert leaves it as it is.
func isWriterRecordKey(key string) bool { return strings.HasPrefix(key, writerKeyPrefix) }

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
// still in use, and every row that is not an entry the day can judge.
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

// writerClockSkew is how far after a reader's day an entry's day may be and
// still be judged: a writer's clock a little ahead, across UTC midnight. An
// entry dated further ahead says nothing true about when its writer wrote.
const writerClockSkew = 24 * time.Hour

// dayOf is now's UTC date, the day an entry written now holds.
func dayOf(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// judgedAt is the entry as a reader on the day of now can judge it, or why it
// cannot: an entry dated more than writerClockSkew after that day.
func (e writerEntry) judgedAt(key string, now time.Time) (writerEntry, error) {
	if ahead := e.seen.Sub(dayOf(now)); ahead > writerClockSkew {
		return writerEntry{}, fmt.Errorf("meta %s is dated %s, %s after %s", key, e.seen.Format(seenLayout), ahead, dayOf(now).Format(seenLayout))
	}
	return e, nil
}

// inUse reports whether the entry is still part of the record on the day of
// now: its day is within writerAbsence+writerRefresh of it.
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
		if err == nil {
			entry, err = entry.judgedAt(key, now)
		}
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
	support := s.schemaSupport()
	return writerStamp{writer: s.workspaceID, lit: s.env.Facts().Lit(), schemaMax: support.Max, now: s.clock.Now()}, nil
}

// key is the meta key of the checkout's entry.
func (w writerStamp) key() string { return writerKeyPrefix + w.writer }

// writerWrite is what a commit sets to record a writer stamp, and what that
// does with the entry.
type writerWrite struct {
	rows    []metaRow
	outcome storage.WriterRecordOutcome
}

// over is what a commit sets to record w over held, the checkout's row as a
// read found it: nothing when held is an entry that is already current, else
// the one row that says w, set over no row, an entry that is not current, or
// a row that is not an entry. [LAW:single-enforcer] the one decision of what
// a writer record row holds.
func (w writerStamp) over(held heldMeta) (writerWrite, error) {
	outcome := storage.WriterRecordWritten
	if held.found {
		entry, err := parseWriterEntry(w.key(), held.value)
		switch {
		case err != nil:
			outcome = storage.WriterRecordReplaced
		case entry.current(w):
			return writerWrite{outcome: storage.WriterRecordCurrent}, nil
		}
	}
	value, err := json.Marshal(writerRow{LitVersion: w.lit, SchemaMax: w.schemaMax, Seen: w.now.UTC().Format(seenLayout)})
	if err != nil {
		return writerWrite{}, fmt.Errorf("encode this checkout's writer record entry: %w", err)
	}
	return writerWrite{rows: []metaRow{{key: w.key(), value: string(value)}}, outcome: outcome}, nil
}

// recordOver sets, in the session's working set, what recording w over the
// checkout's row there takes, for the caller to commit, and says what that
// did with the entry.
func (s *Store) recordOver(ctx context.Context, tx *sql.Tx, w writerStamp) (storage.WriterRecordOutcome, error) {
	held, err := s.getMeta(ctx, tx, w.key())
	if err != nil {
		return storage.WriterRecordNotReached, err
	}
	write, err := w.over(held)
	if err != nil {
		return storage.WriterRecordNotReached, err
	}
	return write.outcome, s.setMetaRows(ctx, tx, write.rows)
}

// recordWriter commits this checkout's entry as a commit of its own when it
// is not current, and says what it did with it; a current entry leaves
// nothing to commit. Writes standing in the working set are versioned first,
// by the one place that commits them (commitStandingWrites), so the record's
// commit holds the entry alone. [LAW:single-enforcer]
func (s *Store) recordWriter(ctx context.Context) (storage.WriterRecordOutcome, error) {
	if err := s.commitStandingWrites(ctx); err != nil {
		return storage.WriterRecordNotReached, err
	}
	stamp, err := s.writerStamp()
	if err != nil {
		return storage.WriterRecordNotReached, err
	}
	var outcome storage.WriterRecordOutcome
	err = s.withStampedMutation(ctx, commitStamp{Message: fmt.Sprintf("writer record: %s writes with lit %s", stamp.writer, stamp.lit)}, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		outcome, err = s.recordOver(ctx, tx, stamp)
		return err
	})
	if err != nil {
		return storage.WriterRecordNotReached, fmt.Errorf("commit this checkout's writer record entry: %w", err)
	}
	return outcome, nil
}

// SyncForgetWriter drops writer's row from the writer record of
// remote/branch, for a checkout that is gone and so never rewrites its own
// row: a row the gate cannot judge, or one naming a lit behind a contract,
// holds that contract until it ages out. The delete lands on the remote's
// head itself: a scratch branch off this store's head, which must hold the
// fetched head, then a commit, a leased push on that head, and the landing.
// A reconcile replays backlog content only, so a delete made locally would be
// dropped the first time this checkout's push reconciled. A lost lease is an
// error naming the race. This checkout's own row is refused (its next write
// writes it again), and so is a row the head does not hold.
// [LAW:no-silent-failure]
func (s *Store) SyncForgetWriter(ctx context.Context, remote storage.RemoteName, branch string, writer string) (storage.SyncPushResult, error) {
	branch, err := requireSyncArg("branch", branch)
	if err != nil {
		return storage.SyncPushResult{}, err
	}
	writer = strings.TrimSpace(writer)
	if writer == "" || writer == s.workspaceID {
		return storage.SyncPushResult{}, fmt.Errorf("forget writer %q: a checkout forgets only another, gone checkout; this checkout's own row is rewritten by its next write", writer)
	}
	key := writerKeyPrefix + writer
	var pushed storage.SyncPushResult
	err = s.runSyncMutation(ctx, func(ctx context.Context) error {
		if err := s.commitStrandedWrites(ctx, strandedWritesCommitMessage); err != nil {
			return err
		}
		hash, synced, err := s.trackingHeadHash(ctx, remote, branch)
		if err != nil {
			return err
		}
		if !synced {
			return fmt.Errorf("forget writer %s: %s has no %s branch here; fetch it first", writer, remote, branch)
		}
		localHead, err := s.headCommitWithinLock(ctx)
		if err != nil {
			return err
		}
		base, err := mergeBase(ctx, s.db, localHead, hash)
		if err != nil {
			return err
		}
		if shared, ok := base.shared(); !ok || shared != hash {
			return fmt.Errorf("forget writer %s: this backlog has not taken %s/%s's head; `lit sync pull --remote %s` takes it", writer, remote, branch, remote)
		}
		at, err := atCommit(localHead)
		if err != nil {
			return err
		}
		var held int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+at.table("meta")+` WHERE meta_key = ?`, key).Scan(&held); err != nil {
			return fmt.Errorf("read meta %s: %w", key, err)
		}
		if held == 0 {
			return fmt.Errorf("forget writer %s: %s/%s's writer record holds no row for it", writer, remote, branch)
		}
		home, err := activeBranch(ctx, s.db)
		if err != nil {
			return err
		}
		scratch := contractScratchPrefix + "forget/" + branch
		return s.runOnScratch(ctx, home, []string{scratch}, localHead, attemptOnce, func() error {
			if err := s.clearMetaRows(ctx, nil, key); err != nil {
				return err
			}
			if err := s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: "writer record: forget " + writer}); err != nil {
				return err
			}
			lease, result, err := s.pushLeasedWithinLock(ctx, remote, scratch, branch, hash, false, noContractRaise)
			if err != nil {
				return err
			}
			if lease != storage.LeaseHeld {
				return fmt.Errorf("forget writer %s: another push moved %s/%s first (%s); run it again", writer, remote, branch, lease)
			}
			pushed = result
			return s.landScratch(ctx, home, result.Head, attemptOnce)
		})
	})
	return pushed, err
}
