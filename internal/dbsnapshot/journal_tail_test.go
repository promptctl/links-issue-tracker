package dbsnapshot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/store/chunks"
	"github.com/dolthub/dolt/go/store/constants"
	"github.com/dolthub/dolt/go/store/hash"
	"github.com/dolthub/dolt/go/store/nbs"
)

// doltJournalName is the chunk journal's file name inside a noms directory,
// Dolt's own constant (nbs's chunkJournalName), which Dolt does not export.
// The fixtures name it to put bytes where Dolt's writer puts them; if Dolt
// renames the file, the append below fails instead of writing nothing.
const doltJournalName = "vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv"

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
	closed, err = os.ReadFile(filepath.Join(noms, doltJournalName))
	if err != nil {
		t.Fatal(err)
	}
	return db, noms, closed
}

// appendToJournal appends tail to the journal in noms.
func appendToJournal(t *testing.T, noms string, tail []byte) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(noms, doltJournalName), os.O_WRONLY|os.O_APPEND, 0)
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
	copied, err := os.ReadFile(filepath.Join(taken.Path, dbfactory.DoltDataDir, doltJournalName))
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

	taken, err := Take(context.Background(), os.Stderr, db, "")
	if err != nil {
		t.Fatalf("Take(): %v", err)
	}
	if copied := snapshotJournal(t, taken); !bytes.Equal(copied, closed) {
		t.Fatalf("the snapshot's journal holds %d bytes; want the %d its writer left at close", len(copied), len(closed))
	}
}

// A store whose journal holds records past a gap is one Dolt refuses to open
// for writing, and the one a snapshot taken before repair exists for: the
// snapshot is taken, its journal is the live journal byte for byte, and the
// refusal reaches the journal-warning observer naming the live store.
func TestTake_KeepsAJournalWithRecordsPastAGapAsCopied(t *testing.T) {
	t.Parallel()
	db, noms, closed := journaledStore(t)
	appendToJournal(t, noms, slices.Concat(make([]byte, 512), closed, closed))
	live, err := os.ReadFile(filepath.Join(noms, doltJournalName))
	if err != nil {
		t.Fatal(err)
	}
	var warnings []nbs.JournalWarning
	ctx := nbs.WithJournalWarningObserver(context.Background(), func(w nbs.JournalWarning) {
		warnings = append(warnings, w)
	})

	taken, err := Take(ctx, os.Stderr, db, "")
	if err != nil {
		t.Fatalf("Take() = %v; want the snapshot taken with the journal as copied", err)
	}
	if copied := snapshotJournal(t, taken); !bytes.Equal(copied, live) {
		t.Fatalf("the snapshot's journal holds %d bytes; want the live journal's %d", len(copied), len(live))
	}
	if len(warnings) != 1 || warnings[0].Store != noms || !errors.Is(warnings[0].Err, nbs.ErrJournalDataLoss) {
		t.Fatalf("journal warnings = %+v; want one naming %s with nbs.ErrJournalDataLoss", warnings, noms)
	}
}
