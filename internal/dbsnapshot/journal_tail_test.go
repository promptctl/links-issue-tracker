package dbsnapshot

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dolthub/dolt/go/store/chunks"
	"github.com/dolthub/dolt/go/store/constants"
	"github.com/dolthub/dolt/go/store/hash"
	"github.com/dolthub/dolt/go/store/nbs"
)

// doltJournalName is the chunk journal's file name inside a noms directory,
// Dolt's own constant (nbs's chunkJournalName). Only this fixture names it,
// to put a writer's padding where Dolt's writer puts it; if Dolt renames the
// file, the append below fails instead of padding nothing.
const doltJournalName = "vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv"

// A snapshot copied while the journal's writer still holds it carries the
// zeros the writer pads past its last record (4 MiB on Linux); the snapshot
// holds the journal as the writer leaves it at close, every record and none
// of the padding.
func TestTake_CutsTheJournalPaddingAWriterHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "db")
	noms := filepath.Join(db, ".dolt", "noms")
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
	journal := filepath.Join(noms, doltJournalName)
	closed, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(journal, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	taken, err := Take(ctx, os.Stderr, db, "")
	if err != nil {
		t.Fatalf("Take(): %v", err)
	}
	copied, err := os.ReadFile(filepath.Join(taken.Path, ".dolt", "noms", doltJournalName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, closed) {
		t.Fatalf("the snapshot's journal holds %d bytes; want the %d its writer left at close", len(copied), len(closed))
	}
}
