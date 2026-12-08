package dbsnapshot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/store/chunks"
	"github.com/dolthub/dolt/go/store/constants"
	"github.com/dolthub/dolt/go/store/hash"
	"github.com/dolthub/dolt/go/store/nbs"
)

// journaledStore makes a database directory whose chunk store has committed
// one chunk and closed, and returns the directory, its noms directory, and
// the journal as its writer left it at close.
func journaledStore(t *testing.T) (db, noms string, closed []byte) {
	t.Helper()
	ctx := context.Background()
	db = filepath.Join(t.TempDir(), "db")
	noms = filepath.Join(db, dbfactory.DoltDataDir)
	if err := os.MkdirAll(noms, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := nbs.NewLocalJournalingStore(ctx, constants.FormatDefaultString, noms, nbs.NewUnlimitedMemQuotaProvider(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	chunk := chunks.NewChunk([]byte("a chunk the journal records"))
	if err := st.Put(ctx, chunk, func(chunks.Chunk) chunks.InsertAddrsCb {
		return func(context.Context, hash.HashSet, chunks.PendingRefExists) error { return nil }
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.Commit(ctx, chunk.Hash(), hash.Hash{}); err != nil || !ok {
		t.Fatalf("Commit() = %v, %v; want a committed root", ok, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	closed, err = os.ReadFile(filepath.Join(noms, chunks.JournalFileID))
	if err != nil {
		t.Fatal(err)
	}
	return db, noms, closed
}

// appendToJournal appends tail to the journal in noms.
func appendToJournal(t *testing.T, noms string, tail []byte) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(noms, chunks.JournalFileID), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(tail); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// snapshotJournal reads the journal a snapshot holds.
func snapshotJournal(t *testing.T, taken Taken) []byte {
	t.Helper()
	copied, err := os.ReadFile(filepath.Join(taken.Path, dbfactory.DoltDataDir, chunks.JournalFileID))
	if err != nil {
		t.Fatal(err)
	}
	return copied
}

// A snapshot copied while the journal's writer still holds it carries the
// zeros the writer pads past its last record (4 MiB on Linux); the snapshot
// holds the journal as the writer leaves it at close, every record and none
// of the padding.
func TestTake_CutsTheJournalPaddingAWriterHolds(t *testing.T) {
	t.Parallel()
	db, noms, closed := journaledStore(t)
	appendToJournal(t, noms, make([]byte, 1<<20))

	taken, err := Take(context.Background(), os.Stderr, db, "", listEveryCopy)
	if err != nil {
		t.Fatalf("Take(, listEveryCopy): %v", err)
	}
	if copied := snapshotJournal(t, taken); !bytes.Equal(copied, closed) {
		t.Fatalf("the snapshot's journal holds %d bytes; want the %d its writer left at close", len(copied), len(closed))
	}
}

// A store whose journal holds records past a gap is one Dolt refuses to open
// for writing, and the one a snapshot taken before repair exists for: the
// snapshot is taken, its journal is the live journal byte for byte, and the
// refusal reaches the journal-warning observer naming the live store and the
// live journal, never the snapshot's copy.
func TestTake_KeepsAJournalWithRecordsPastAGapAsCopied(t *testing.T) {
	t.Parallel()
	db, noms, closed := journaledStore(t)
	appendToJournal(t, noms, slices.Concat(make([]byte, 512), closed, closed))
	live, err := os.ReadFile(filepath.Join(noms, chunks.JournalFileID))
	if err != nil {
		t.Fatal(err)
	}
	var warnings []nbs.JournalWarning
	ctx := nbs.WithJournalWarningObserver(context.Background(), func(w nbs.JournalWarning) {
		warnings = append(warnings, w)
	})

	taken, err := Take(ctx, os.Stderr, db, "", listEveryCopy)
	if err != nil {
		t.Fatalf("Take(, listEveryCopy) = %v; want the snapshot taken with the journal as copied", err)
	}
	if copied := snapshotJournal(t, taken); !bytes.Equal(copied, live) {
		t.Fatalf("the snapshot's journal holds %d bytes; want the live journal's %d", len(copied), len(live))
	}
	if len(warnings) != 1 || warnings[0].Store != noms || !errors.Is(warnings[0].Err, nbs.ErrJournalDataLoss) {
		t.Fatalf("journal warnings = %+v; want one naming %s with nbs.ErrJournalDataLoss", warnings, noms)
	}
	if text := warnings[0].Err.Error(); !strings.Contains(text, filepath.Join(noms, chunks.JournalFileID)) || strings.Contains(text, DirFor(db)) {
		t.Fatalf("journal warning %q; want it to name the live journal and nothing under %s", text, DirFor(db))
	}
}

// Every journal problem a snapshot's cut meets is reported under the live
// store's chunk store, the one whose next writable open meets the same
// journal, and never under the copy's path, which the snapshot's rename
// retires: here Dolt's own warning for a record whose checksum fails.
func TestTake_NamesTheLiveStoreInEveryJournalWarning(t *testing.T) {
	t.Parallel()
	db, noms, closed := journaledStore(t)
	torn := slices.Clone(closed)
	torn[len(torn)-3] ^= 0xff
	appendToJournal(t, noms, torn)
	var warnings []nbs.JournalWarning
	ctx := nbs.WithJournalWarningObserver(context.Background(), func(w nbs.JournalWarning) {
		warnings = append(warnings, w)
	})

	if _, err := Take(ctx, os.Stderr, db, "", listEveryCopy); err != nil {
		t.Fatalf("Take(, listEveryCopy): %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("no journal warning; want Dolt's warning for the torn record")
	}
	for _, w := range warnings {
		if w.Store != noms {
			t.Errorf("journal warning %q names %s; want the live store %s", w.Err, w.Store, noms)
		}
	}
}
