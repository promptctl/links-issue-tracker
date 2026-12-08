package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/store/chunks"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
)

// A snapshot, taken with the refusal every caller passes, keeps a store a
// repair would cut, and refuses only a store whose journal lost its manifest's
// root, listing nothing for it.
func TestASnapshotRefusesOnlyAStoreWhoseJournalLostItsRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		damage  func(t *testing.T, journal string)
		refused bool
	}{
		{"a sound store", func(*testing.T, string) {}, false},
		{"a journal with records past a gap", func(t *testing.T, journal string) {
			records, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(journal, slices.Concat(records, make([]byte, 512), records), 0o644); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a journal that lost every record", func(t *testing.T, journal string) {
			if err := os.Truncate(journal, 0); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"a journal file that is gone", func(t *testing.T, journal string) {
			if err := os.Remove(journal); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := migratedDoltDir(t)
			tc.damage(t, filepath.Join(root, doltDatabaseName, dbfactory.DoltDataDir, chunks.JournalFileID))

			_, err := dbsnapshot.Take(context.Background(), testStderr(), root, "", RefuseCopyWithoutRoot)

			var rootMissing StoreRootMissingError
			if refused := errors.As(err, &rootMissing); refused != tc.refused || (!refused && err != nil) {
				t.Fatalf("Take = %v; want refused as StoreRootMissingError: %t", err, tc.refused)
			}
			listed, err := dbsnapshot.List(root)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 0, false: 1}[tc.refused]; len(listed) != want {
				t.Errorf("snapshots listed = %d, want %d", len(listed), want)
			}
		})
	}
}
