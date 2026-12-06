// Package statusline keeps .lit/statusline.json, one file per checkout saying
// what that checkout is working on and what `lit next` would pick for it, so a
// terminal statusline can show both without running lit.
//
// The file costs lit nothing, and that is a property of this package's shape.
// A command records facts it already holds while doing its own work; this
// package folds them into the file after the command has closed its store.
// It takes plain paths and values and imports only the standard library and
// atomicfile, which imports only the standard library too — .golangci.yml
// holds both to that — so a write cannot reach the store, the workspace lock,
// or anything else that waits on another process.
// [LAW:effects-at-boundaries]
package statusline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/atomicfile"
)

// SchemaVersion is the version of the file's shape, and it stays 1: lit only
// ever adds fields, never renaming, removing, or changing the meaning of one,
// so every plugin reads every lit's file (docs/statusline.md, schema_version).
const SchemaVersion = 1

// relPath is where the file sits under a checkout's root.
const relPath = ".lit/statusline.json"

// excludeEntry keeps the file out of git status. .lit/ also holds committed
// project files, so the entry names the file and never the directory. Its
// trailing * covers the temporary sibling a write renames into place, which
// would otherwise show in a git status that runs mid-write.
const excludeEntry = "/" + relPath + "*"

// Ticket is a ticket as the statusline shows it. Description is the ticket's
// whole description, so a statusline can show what the work IS without
// running lit; empty when the ticket has none.
type Ticket struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// File is the statusline file's whole content. A nil slot is one this checkout
// holds no current record for: nothing has recorded it yet, or a later command
// invalidated the ticket it named.
type File struct {
	SchemaVersion int        `json:"schema_version"`
	WorkingOn     *WorkingOn `json:"working_on"`
	Next          *Next      `json:"next"`
}

// WorkingOn is the ticket this checkout last started, or that `lit next` last
// handed back to it as its own work in flight.
type WorkingOn struct {
	Ticket Ticket `json:"ticket"`
	// RollupProgress is the progress of the ticket's lane, counted by the
	// command that started the record.
	RollupProgress RollupProgress `json:"rollup_progress"`
	// Status is the ticket's status as the command that last read it saw it;
	// nil when that command read none.
	Status *string `json:"status"`
	// Phase is null in every file this lit writes: a ticket's status says
	// where its work stands, and no command reads a phase. The key stays
	// because the file's fields are only ever added (SchemaVersion), so a
	// reader written for an older lit finds it and shows nothing.
	Phase      *string   `json:"phase"`
	RecordedAt time.Time `json:"recorded_at"`
}

// RollupProgress is how far along a ticket's lane is: how many of the lane's
// tickets are closed, out of how many it holds — the "N/M done" of a lit
// backlog claim line. The two counts are separate fields so a reader renders
// them however it shows a fraction.
type RollupProgress struct {
	CompletedCount int `json:"rollup_completed_count"`
	TotalCount     int `json:"rollup_total_count"`
}

// Next is what the last plain `lit next` in this checkout picked. A nil Ticket
// is a recorded answer, not a missing one: that `lit next` found nothing to
// pick.
type Next struct {
	Ticket     *Ticket   `json:"ticket"`
	RecordedAt time.Time `json:"recorded_at"`
}

// Fact is one thing a command learned about this checkout's work in the course
// of its own job. The set is sealed, and each fact's whole effect on the file
// is its apply method, so what a command can say to the file is this list.
// [LAW:types-are-the-program]
type Fact interface {
	apply(f File, at time.Time) File
}

// Started says this checkout is working on a ticket, whose lane stands at a
// progress. A start carries its lane's count because the record it makes shows
// one, and its fields are set only by NewStarted, so outside this package no
// start can name its ticket without its count. [LAW:types-are-the-program]
type Started struct {
	ticket   Ticket
	progress RollupProgress
}

// NewStarted says this checkout is working on ticket, whose lane stands at
// progress.
func NewStarted(ticket Ticket, progress RollupProgress) Started {
	return Started{ticket: ticket, progress: progress}
}

// Picked says a plain `lit next` picked Ticket, or found nothing when Ticket is
// nil.
type Picked struct{ Ticket *Ticket }

// Retitled says Ticket's title and description are now Ticket's, so any
// record naming it shows them from here on; when the record was made does not
// change.
type Retitled struct{ Ticket Ticket }

// StatusRead says ticket ID is in Status, so the record of working on ID
// shows that status.
type StatusRead struct {
	ID     string
	Status string
}

// Invalidated says ticket ID has left the state the file's records describe —
// finished, closed, reopened, archived, deleted, or purged — so any record
// naming it no longer stands.
type Invalidated struct{ ID string }

// Replaced says the store the file's records describe was replaced wholesale,
// as a backup restore does, so none of them stands.
type Replaced struct{}

func (s Started) apply(f File, at time.Time) File {
	f.WorkingOn = &WorkingOn{Ticket: s.ticket, RollupProgress: s.progress, RecordedAt: at}
	return f
}

func (p Picked) apply(f File, at time.Time) File {
	f.Next = &Next{Ticket: p.Ticket, RecordedAt: at}
	return f
}

// Records are copied before they change, never edited in place: the file
// being folded may share them with the one it was folded from.
func (r Retitled) apply(f File, _ time.Time) File {
	if f.WorkingOn != nil && f.WorkingOn.Ticket.ID == r.Ticket.ID {
		working := *f.WorkingOn
		working.Ticket = r.Ticket
		f.WorkingOn = &working
	}
	if f.Next != nil && f.Next.Ticket != nil && f.Next.Ticket.ID == r.Ticket.ID {
		next, ticket := *f.Next, r.Ticket
		next.Ticket = &ticket
		f.Next = &next
	}
	return f
}

func (r StatusRead) apply(f File, _ time.Time) File {
	if f.WorkingOn != nil && f.WorkingOn.Ticket.ID == r.ID {
		working, status := *f.WorkingOn, r.Status
		working.Status = &status
		f.WorkingOn = &working
	}
	return f
}

func (i Invalidated) apply(f File, _ time.Time) File {
	if f.WorkingOn != nil && f.WorkingOn.Ticket.ID == i.ID {
		f.WorkingOn = nil
	}
	if f.Next != nil && f.Next.Ticket != nil && f.Next.Ticket.ID == i.ID {
		f.Next = nil
	}
	return f
}

func (Replaced) apply(f File, _ time.Time) File {
	f.WorkingOn, f.Next = nil, nil
	return f
}

// Facts is what one command recorded, in the order it learned it.
type Facts []Fact

// Record appends facts the command has just learned.
func (list *Facts) Record(facts ...Fact) { *list = append(*list, facts...) }

func (list Facts) applyTo(f File, at time.Time) File {
	for _, fact := range list {
		f = fact.apply(f, at)
	}
	return f
}

// Location is where one checkout's file lives, and the git exclude file that
// keeps it out of git status.
type Location struct {
	// File is under the checkout's own root, so every worktree has its own.
	File string
	// Exclude is info/exclude in the git common dir. Every worktree of the
	// repository reads it, so one entry covers them all.
	Exclude string
}

// LocationOf places the file for the checkout rooted at checkoutRoot, in the
// repository whose git common dir is gitCommonDir.
func LocationOf(checkoutRoot, gitCommonDir string) Location {
	return Location{
		File:    filepath.Join(checkoutRoot, filepath.FromSlash(relPath)),
		Exclude: filepath.Join(gitCommonDir, "info", "exclude"),
	}
}

// Outcome is what one Write did. A write that fails part way returns what it
// had done by then: an exclude entry added before the file could not be
// written stays added, and the Outcome says so.
type Outcome struct {
	// Changed names the file's slots, by their field names in the file, whose
	// records this write changed; empty, never nil, when nothing was written.
	Changed []string
	// Bytes is the size of the file written; zero when nothing was written.
	Bytes int
	// RollupProgress is the rollup progress the written file's working_on
	// shows; nil when nothing was written, or the file shows no working_on.
	RollupProgress *RollupProgress
	// Status is the status the written file's working_on shows; nil when
	// nothing was written, or the file shows no working_on or no status for it.
	Status *string
	// Created is true when the file did not exist before this write.
	Created bool
	// ExcludeAdded is true when this write added the exclude entry.
	ExcludeAdded bool
	// Replaced is why a record of the file already on disk could not be read
	// as this schema, so what it held is rewritten from these facts alone: the
	// whole file, or the one record parse dropped. Nil when it was read, when
	// there was none, or when the rewrite failed.
	Replaced error
}

// Write folds facts into the checkout's file. A command that recorded no facts
// writes nothing.
//
// It reads the file, applies the facts, and renames a complete new file into
// place, with no lock: a reader sees the old file or the new one, never a
// partial one. Two lit commands finishing in the same checkout at the same
// instant can each read the old file, and the later rename wins, dropping the
// other's facts until that slot is next recorded. Taking a lock to prevent that
// would let a statusline write wait on another process, which is the one cost
// this file must never have.
//
// The exclude entry is added only on the write that creates the file, and
// before the file exists, so the file never shows in git status and every later
// write pays nothing for it.
func Write(loc Location, facts Facts, now time.Time) (Outcome, error) {
	out := Outcome{Changed: []string{}}
	if len(facts) == 0 {
		return out, nil
	}
	prior := File{SchemaVersion: SchemaVersion}
	// unread names the slots whose record on disk this lit could not read, so
	// no record of them is known to compare against.
	var unread []string
	var replaced error
	raw, err := os.ReadFile(loc.File)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Created = true
	case err != nil:
		return out, fmt.Errorf("read statusline file: %w", err)
	default:
		parsed, dropped, parseErr := parse(raw)
		switch {
		case parseErr != nil:
			replaced, unread = fmt.Errorf("%s: %w", loc.File, parseErr), slots
		case dropped != nil:
			prior, replaced, unread = parsed, fmt.Errorf("%s: %w", loc.File, dropped), []string{"working_on"}
		default:
			prior = parsed
		}
	}
	if out.Created {
		out.ExcludeAdded, err = ensureExcluded(loc.Exclude)
		if err != nil {
			return out, err
		}
	}
	written := facts.applyTo(prior, now.UTC())
	payload, err := json.MarshalIndent(written, "", "  ")
	if err != nil {
		return out, fmt.Errorf("encode statusline file: %w", err)
	}
	payload = append(payload, '\n')
	if err := replaceFile(loc.File, payload); err != nil {
		return out, fmt.Errorf("write statusline file: %w", err)
	}
	out.Replaced = replaced
	out.Changed = changedSlots(prior, unread, written)
	out.Bytes = len(payload)
	if written.WorkingOn != nil {
		progress := written.WorkingOn.RollupProgress
		out.RollupProgress = &progress
		out.Status = written.WorkingOn.Status
	}
	return out, nil
}

// slots is every slot of the file.
var slots = []string{"working_on", "next"}

// changedSlots names the slots whose records differ between before and after,
// recorded_at included. A slot whose record could not be read (unread) has none
// to match, so it is changed: all it shows came from this write.
func changedSlots(before File, unread []string, after File) []string {
	changed := []string{}
	if slices.Contains(unread, "working_on") || !reflect.DeepEqual(before.WorkingOn, after.WorkingOn) {
		changed = append(changed, "working_on")
	}
	if slices.Contains(unread, "next") || !reflect.DeepEqual(before.Next, after.Next) {
		changed = append(changed, "next")
	}
	return changed
}

// parse reads a file this lit wrote. A file it cannot decode, or of another
// schema version, is not one it can merge into: err says why, and the file is
// replaced whole. A working_on with no rollup_progress — lit 0.19 to 0.21 wrote
// null when the command that made the record counted no lane, and an older lit
// no key at all — is a record this lit cannot carry, since a record of working
// on a ticket shows its lane's count: the file is read without it, and dropped
// says why. [LAW:types-are-the-program]
func parse(raw []byte) (f File, dropped error, err error) {
	// The outer working_on, and its rollup_progress, are shallower than the ones
	// File and WorkingOn declare, so they are the ones decoded: one decode reads
	// the file and whether its record was counted.
	var wire struct {
		File
		WorkingOn *struct {
			WorkingOn
			RollupProgress *RollupProgress `json:"rollup_progress"`
		} `json:"working_on"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return File{}, nil, err
	}
	f = wire.File
	if f.SchemaVersion != SchemaVersion {
		return File{}, nil, fmt.Errorf("schema_version %d, this lit writes %d", f.SchemaVersion, SchemaVersion)
	}
	switch on := wire.WorkingOn; {
	case on == nil:
	case on.RollupProgress == nil:
		dropped = errors.New("working_on has no rollup_progress, as an older lit wrote it; that record was dropped")
	default:
		working := on.WorkingOn
		working.RollupProgress = *on.RollupProgress
		// A phase an older lit recorded is not carried: this lit writes none.
		working.Phase = nil
		f.WorkingOn = &working
	}
	return f, dropped, nil
}

// ensureExcluded appends the exclude entry unless a line already holds it, and
// reports whether it appended.
func ensureExcluded(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read git exclude file: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	if slices.ContainsFunc(lines, func(line string) bool { return strings.TrimSpace(line) == excludeEntry }) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("create git info directory: %w", err)
	}
	separator := ""
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		separator = "\n"
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false, fmt.Errorf("open git exclude file: %w", err)
	}
	_, writeErr := file.WriteString(separator + excludeEntry + "\n")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return false, fmt.Errorf("write git exclude file: %w", err)
	}
	return true, nil
}

// replaceFile atomically replaces path with payload, creating path's
// directory if it is missing. Replaceable: each file it writes is rewritten by
// the next command that writes it. Its errors name the step that failed; the
// caller says which file it was writing.
func replaceFile(path string, payload []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}
	return atomicfile.WriteFile(path, payload, 0o644, atomicfile.Replaceable)
}
