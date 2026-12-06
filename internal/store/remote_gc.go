package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/libraries/doltcore/doltdb"
	"github.com/dolthub/dolt/go/libraries/doltcore/ref"
	"github.com/dolthub/dolt/go/libraries/utils/filesys"
	"github.com/dolthub/dolt/go/store/chunks"
	"github.com/dolthub/dolt/go/store/datas"
	"github.com/dolthub/dolt/go/store/hash"
	"github.com/dolthub/dolt/go/store/nbs"
	"github.com/dolthub/dolt/go/store/types"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// collectRemote runs the remote's GC from this checkout once a bound's
// re-root at head has been pushed to remote's branch. A force push only adds
// table files, and the remote never runs a GC of its own, so without this the
// remote keeps every write it ever took however short its history is.
//
// It runs under the commit lock, as every fetch and push does: the remote is
// opened through the git mirror they all read and write. What keeps a peer's
// write to the remote safe is not the lock but the remote's own manifest,
// which takes each of the GC's writes only over the view it read
// (collectRemoteView). The scratch store goes however the GC ended. It is
// made beside the dolt root, as Recover makes its candidate, rather than in
// the system temp directory, which only the process's TMPDIR names. Nothing
// there is cleaned up for it, so it has one name, held under the commit lock
// by one GC at a time, and each GC starts by removing the one a killed GC
// left: an interrupted GC leaves at most one behind, until the next.
func (s *Store) collectRemote(ctx context.Context, remote storage.RemoteName, branch string, head string) (gc storage.RemoteGC, err error) {
	var leftover bool
	err = s.withCommitLock(ctx, func(ctx context.Context) (err error) {
		scratch := filepath.Join(workspaceStorageDir(s.doltRootDir), remoteGCScratchName)
		if leftover, err = emptyDir(scratch); err != nil {
			return fmt.Errorf("create the remote GC's scratch store: %w", err)
		}
		defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
		remoteDB, err := s.openRemoteDB(ctx, remote)
		if err != nil {
			return err
		}
		var gcErr error
		gc, gcErr = collectRemoteView(ctx, remoteDB, scratch, branch, head)
		return errors.Join(gcErr, remoteDB.Close())
	})
	gc.LeftoverScratch = leftover
	return gc, err
}

// remoteGCScratchName is the remote GC's scratch store, beside the dolt root.
const remoteGCScratchName = "lit-remote-gc"

// emptyDir makes dir an empty directory, reporting whether one was there
// already.
func emptyDir(dir string) (existed bool, err error) {
	_, statErr := os.Lstat(dir)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return false, statErr
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, err
	}
	return statErr == nil, os.Mkdir(dir, 0o700)
}

// remoteTableStore is what the remote's GC needs of the remote's store: its
// chunks and root, its table files, and a swap of the whole table set. A git
// remote's store is one per process, shared by every open of the remote; the
// GC reaches it through the hold its own open took, which its Close releases.
type remoteTableStore interface {
	chunks.ChunkStore
	chunks.TableFileStore
	ReplaceTableFiles(ctx context.Context, tableFiles map[hash.Hash]uint32) error
}

// collectRemoteView is the remote's GC over the view remoteDB read when it
// opened. Every check reads that view, and every write lands only while the
// remote still holds it, so a peer's write anywhere in between ends the GC
// with the remote whole:
//  1. unless the view's branch is at head the GC ends RemoteGCMoved having
//     written nothing, and a dataset other than a branch is an error before
//     any write (datasetsAt);
//  2. it builds, in scratch, the table files head reaches named as branch
//     alone (buildCollectedSet), from the remote itself, and uploads them;
//  3. it points the remote's root at the scratch store's, which names branch
//     and nothing else, while the remote's root is still the view's
//     (pointRootAt): one write drops every other branch, or the GC ends
//     RemoteGCMoved with every branch kept;
//  4. it points the remote's manifest at exactly the collected table files
//     (replaceTableFiles), while its lock is still step 3's.
func collectRemoteView(ctx context.Context, remoteDB *doltdb.DoltDB, scratch, branch, head string) (gc storage.RemoteGC, err error) {
	db := doltdb.ExposeDatabaseFromDoltDB(remoteDB)
	// [LAW:parse-dont-validate] the one shape the GC can replace: a git
	// remote's store, reached through the hold this open took on it.
	remote, ok := datas.ChunkStoreFromDatabase(db).(remoteTableStore)
	if !ok {
		return gc, fmt.Errorf("the remote's store is a %T; the remote's GC replaces the table files of a git remote's store", datas.ChunkStoreFromDatabase(db))
	}
	viewRoot, err := remote.Root(ctx)
	if err != nil {
		return gc, fmt.Errorf("read the remote's root: %w", err)
	}
	if gc.BytesBefore, err = storeBytesOf(ctx, remote); err != nil {
		return gc, err
	}
	keepAt, others, err := datasetsAt(ctx, db, viewRoot, ref.NewBranchRef(branch))
	if err != nil {
		return gc, err
	}
	// [LAW:no-ambient-temporal-coupling] the view owns "a peer wrote first":
	// every step below reads it or lands only over it.
	if keepAt.String() != head {
		gc.Outcome = storage.RemoteGCMoved
		return gc, nil
	}

	collected, err := buildCollectedSet(ctx, scratch, remoteDB, branch, head)
	if err != nil {
		return gc, err
	}
	defer func() { err = errors.Join(err, collected.Close()) }()
	collectedCS := datas.ChunkStoreFromDatabase(doltdb.ExposeDatabaseFromDoltDB(collected))
	collectedFiles, ok := collectedCS.(chunks.TableFileStore)
	if !ok {
		return gc, fmt.Errorf("the remote GC's scratch store is a %T, which lists no table files", collectedCS)
	}
	if gc.CollectedBytes, err = storeBytesOf(ctx, collectedFiles); err != nil {
		return gc, err
	}
	sources, err := collectedFiles.Sources(ctx)
	if err != nil {
		return gc, fmt.Errorf("list the collected table files: %w", err)
	}
	files, pending, err := uploadTableFiles(ctx, sources, remote)
	if err != nil {
		return gc, err
	}
	// Each uploaded file stays protected from collection until the manifest
	// names it, so its handle closes only once the GC has ended.
	defer func() { err = errors.Join(err, closeAll(pending)) }()

	pointed, err := pointRootAt(ctx, collectedCS, sources.Root, remote, viewRoot)
	if err != nil {
		return gc, err
	}
	if !pointed {
		gc.Outcome = storage.RemoteGCMoved
		return gc, nil
	}
	gc.DroppedBranches = others
	gc.Outcome, err = replaceTableFiles(ctx, remote, files)
	return gc, err
}

// datasetsAt reads every dataset root names: the commit keep names, and the
// other branches, none of which the collected files hold.
// Anything else is an error, because the root the GC writes names keep
// alone: the GC drops nothing until it can name everything it drops.
func datasetsAt(ctx context.Context, db datas.Database, root hash.Hash, keep ref.DoltRef) (keepAt hash.Hash, others []string, err error) {
	datasets, err := db.DatasetsByRootHash(ctx, root)
	if err != nil {
		return keepAt, nil, fmt.Errorf("read the remote's datasets: %w", err)
	}
	err = datasets.IterAll(ctx, func(id string, addr hash.Hash) error {
		switch {
		case id == keep.String():
			keepAt = addr
		case isBranch(id):
			others = append(others, id)
		default:
			return fmt.Errorf("the remote holds %s, which is not a branch the remote's GC can drop", id)
		}
		return nil
	})
	return keepAt, others, err
}

// isBranch reports whether a dataset id names a branch. ref.Parse reads an
// id that is not a ref as a branch, so a working set or any other dataset
// outside refs/ has to be told apart first.
func isBranch(id string) bool {
	if !ref.IsRef(id) {
		return false
	}
	r, err := ref.Parse(id)
	return err == nil && r.GetType() == ref.BranchRefType
}

// buildCollectedSet opens a fresh store in dir holding the chunks reachable
// from head in source and a root that names head as branch and nothing else:
// the root the remote holds once its other branches are gone, and table files
// holding everything that root reaches. The store has no chunk journal, so
// every chunk it holds is in a table file the remote can take.
func buildCollectedSet(ctx context.Context, dir string, source *doltdb.DoltDB, branch, head string) (*doltdb.DoltDB, error) {
	nomsDir := filepath.Join(dir, "noms")
	tempDir := filepath.Join(dir, "tmp")
	for _, d := range []string{nomsDir, tempDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("create the remote GC's scratch store: %w", err)
		}
	}
	collected, err := doltdb.LoadDoltDBWithParams(ctx, types.Format_DOLT, "file://"+filepath.ToSlash(nomsDir), filesys.LocalFS, map[string]any{dbfactory.DisableSingletonCacheParam: struct{}{}})
	if err != nil {
		return nil, fmt.Errorf("open the remote GC's scratch store: %w", err)
	}
	addr := hash.Parse(head)
	err = collected.PullChunks(ctx, tempDir, source, []hash.Hash{addr}, nil, nil)
	if err == nil {
		err = collected.SetHead(ctx, ref.NewBranchRef(branch), addr)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("copy what %s reaches into the remote GC's scratch store: %w", head, err), collected.Close())
	}
	return collected, nil
}

// uploadTableFiles writes every table file of sources to the remote, as
// Dolt's clone writes a table file to its sink, and returns them as the
// table set the remote's manifest takes, with the handle of each write: a
// written file is protected from collection until its handle closes, which
// the caller does once the manifest names it or the GC has ended. Writing a
// table file does not touch the remote's manifest. A chunk journal or an
// appendix is not a shape the collected store writes, so either one is an
// error rather than a file left behind. On an error, the handles of the
// files already written are closed.
func uploadTableFiles(ctx context.Context, sources chunks.TableFileSources, remote chunks.TableFileStore) (files map[hash.Hash]uint32, pending []io.Closer, err error) {
	if len(sources.AppendixTableFiles) > 0 {
		return nil, nil, fmt.Errorf("the collected store lists %d appendix table files, which the remote's GC does not write", len(sources.AppendixTableFiles))
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, closeAll(pending))
			pending = nil
		}
	}()
	files = make(map[hash.Hash]uint32, len(sources.TableFiles))
	for _, file := range sources.TableFiles {
		name, ok := hash.MaybeParse(file.FileID())
		if !ok || file.FileID() == chunks.JournalFileID {
			return nil, pending, fmt.Errorf("the collected store lists %q, which is not a table file the remote can take", file.FileID())
		}
		open := func() (io.ReadCloser, uint64, error) { return file.Open(ctx) }
		handle, err := remote.WriteTableFile(ctx, file.FileID()+file.LocationSuffix(), file.SplitOffset(), file.NumChunks(), nil, open)
		if err != nil {
			return nil, pending, fmt.Errorf("write table file %s to the remote: %w", file.FileID(), err)
		}
		pending = append(pending, handle)
		files[name] = uint32(file.NumChunks())
	}
	return files, pending, nil
}

// closeAll closes every handle, joining what each close returns.
func closeAll(handles []io.Closer) error {
	var err error
	for _, h := range handles {
		err = errors.Join(err, h.Close())
	}
	return err
}

// pointRootAt makes root, read from collected, the remote's root while the
// remote's root is still last, and reports whether it did. It is one
// compare-and-swap (nbs Commit, which never retries over another root), and
// the remote checks root's references are chunks it holds before it lands.
func pointRootAt(ctx context.Context, collected chunks.ChunkStore, root hash.Hash, remote chunks.ChunkStore, last hash.Hash) (bool, error) {
	chunk, err := collected.Get(ctx, root)
	if err != nil {
		return false, fmt.Errorf("read the collected root %s: %w", root, err)
	}
	getAddrs := func(c chunks.Chunk) chunks.InsertAddrsCb {
		return func(_ context.Context, addrs hash.HashSet, _ chunks.PendingRefExists) error {
			return types.InsertAddrsFromNomsValue(c, types.Format_DOLT, addrs)
		}
	}
	if err := remote.Put(ctx, chunk, getAddrs); err != nil {
		return false, fmt.Errorf("write the collected root %s to the remote: %w", root, err)
	}
	pointed, err := remote.Commit(ctx, root, last)
	if err != nil {
		return false, fmt.Errorf("point the remote's root at %s: %w", root, err)
	}
	return pointed, nil
}

// replaceTableFiles points the remote's manifest at exactly files, under a
// new GC generation (NomsBlockStore.ReplaceTableFiles, dolt patch 10), while the
// manifest's lock is the one the remote last wrote. A write that landed in
// between leaves the table set whole, with the other branches already
// dropped. The new generation is what keeps a writer whose view predates the
// GC from landing table files that reference a chunk it dropped: that writer
// re-checks them against the new files first.
func replaceTableFiles(ctx context.Context, remote remoteTableStore, files map[hash.Hash]uint32) (storage.RemoteGCOutcome, error) {
	err := remote.ReplaceTableFiles(ctx, files)
	switch {
	case errors.Is(err, nbs.ErrConcurrentManifestWriteDuringOverwrite):
		return storage.RemoteGCDropped, nil
	case err != nil:
		return storage.RemoteGCDropped, fmt.Errorf("point the remote's manifest at the collected table files: %w", err)
	}
	return storage.RemoteGCReplaced, nil
}

// storeBytesOf is the bytes of the table files the store's view holds.
func storeBytesOf(ctx context.Context, cs chunks.TableFileStore) (int64, error) {
	size, err := cs.Size(ctx)
	if err != nil {
		return 0, fmt.Errorf("measure the table files: %w", err)
	}
	return int64(size), nil
}

// openRemoteDB opens remote's database the way Dolt's SQL provider opens it
// for a push (env.Remote.GetRemoteDB, dolt libraries/doltcore/env/remotes.go):
// the URL and params dolt_remotes holds, the remote's name as the git
// remote's, and gitRemoteParams, so the open reads through the mirror every
// push and fetch keeps. A git remote's store is one per process: the open is
// a hold on it, shared with the engine's own opens of the remote, and the
// caller's Close releases that hold, never the store under another holder.
func (s *Store) openRemoteDB(ctx context.Context, remote storage.RemoteName) (*doltdb.DoltDB, error) {
	var remoteURL string
	var rawParams sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT url, params FROM dolt_remotes WHERE name = ?`, remote.String()).Scan(&remoteURL, &rawParams); err != nil {
		return nil, fmt.Errorf("read remote %q: %w", remote, err)
	}
	params, err := decodeRemoteParams(remote.String(), rawParams)
	if err != nil {
		return nil, err
	}
	params[dbfactory.GitRemoteNameParam] = remote.String()
	base, err := ensureMirrorBase(s.mirrorRoot, s.doltRootDir)
	if err != nil {
		return nil, err
	}
	params = gitRemoteParams(params, base)
	params[dbfactory.DisableSingletonCacheParam] = struct{}{}
	remoteDB, err := doltdb.LoadDoltDBWithParams(ctx, types.Format_DOLT, remoteURL, filesys.LocalFS, params)
	if err != nil {
		return nil, fmt.Errorf("open remote %q (%s): %w", remote, remoteURL, err)
	}
	return remoteDB, nil
}
