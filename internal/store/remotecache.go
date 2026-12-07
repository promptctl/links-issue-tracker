package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	doltenv "github.com/dolthub/dolt/go/libraries/doltcore/env"
	"github.com/dolthub/dolt/go/libraries/doltcore/grpcendpoint"
	"github.com/dolthub/dolt/go/libraries/utils/earl"
	"github.com/dolthub/dolt/go/libraries/utils/gitcmd"
	embedded "github.com/dolthub/driver/v2"

	"github.com/promptctl/links-issue-tracker/internal/dbsnapshot"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// Dolt gives every git-backed remote its own bare-repo mirror under
// `<db>/.dolt/git-remote-cache/<sha256(url|ref)>/repo.git`, and it deletes one
// never. The key hashes the URL with `git+` stripped from its scheme and any
// query and fragment cleared — normalized, but nowhere near canonicalized, so
// any re-spelling that survives that stripping — a GitHub org rename, an
// scp-vs-ssh rewrite — sends the next open to a fresh key, which clones a whole
// new mirror and abandons the previous one forever.
// Nothing upstream collects them; Dolt ships no prune, evict, or cleanup for
// this directory.
//
// [LAW:effects-at-boundaries] Which directories are abandoned is a pure function
// of two key sets (splitMirrors); only pruneRemoteCache touches disk.

// mirrorGit builds "git <args...>" against the mirror at gitDir, run as spec
// says. It is the one way lit runs git on a mirror.
// [LAW:single-enforcer] gitcmd starts it, so it runs with core.longpaths (a
// mirror ref sits about 175 characters below the database directory, past
// Windows' MAX_PATH from a database a few directories deep), and a cancelled
// ctx ends it and everything it started. git hands -c settings on to the
// processes it spawns on this side, but not to the upload-pack it starts in a
// local repository, so a fetch from another mirror goes through mirrorFetch.
func mirrorGit(ctx context.Context, env environ.Env, gitDir string, stdin io.Reader, args ...string) *gitcmd.Cmd {
	return env.Git(ctx, "", stdin, append([]string{"--git-dir", gitDir}, args...)...)
}

// mirrorFetch builds a fetch of refspecs into the mirror at gitDir from the
// mirror at source. It names an upload-pack that sets core.longpaths itself,
// because git starts a local source's upload-pack without the -c gitcmd gives
// git.
func mirrorFetch(ctx context.Context, env environ.Env, gitDir, source string, refspecs ...string) *gitcmd.Cmd {
	return mirrorGit(ctx, env, gitDir, nil, append([]string{"fetch", "--no-tags", "--quiet", "--upload-pack", "git -c " + gitcmd.LongPaths + " upload-pack", source}, refspecs...)...)
}

// isRemoteCacheKey reports whether a directory name is one of dbfactory's cache
// keys — a lowercase hex sha256 and nothing else. Anything else under the cache
// base was not put there by dbfactory, so this prune does not own it and must
// never delete it. [LAW:parse-dont-validate] the name's shape is the only
// evidence that a directory belongs to the cache; a name failing this is not a
// cache entry at all, rather than a cache entry we are unsure about.
func isRemoteCacheKey(name string) bool {
	if len(name) != sha256.Size*2 {
		return false
	}
	if name != strings.ToLower(name) {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

// splitMirrors divides the cache directories on disk into the live ones, which
// a configured remote's key names, and the abandoned rest, each sorted. Every
// open reaches a mirror through a configured remote's key, so an abandoned
// directory is one no open can reach, and deleting it costs nothing a later
// open would use. A configured remote with no directory has not been opened
// here yet; its key is simply absent from onDisk and changes nothing.
func splitMirrors(keys map[string]string, onDisk []string) (live, abandoned []string) {
	configured := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		configured[key] = struct{}{}
	}
	for _, key := range onDisk {
		if _, ok := configured[key]; ok {
			live = append(live, key)
		} else {
			abandoned = append(abandoned, key)
		}
	}
	sort.Strings(live)
	sort.Strings(abandoned)
	return live, abandoned
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// remoteCacheCollection is what one collection job over the remote cache has to
// say for itself: how much it removed, the bytes that freed, and why it stopped
// short, if it did. It is produced on every path — success and failure alike —
// because a collection rides on a push that already succeeded or is about to,
// must never retract it, and must never go quiet either.
// [LAW:dataflow-not-control-flow] the caller runs the same steps every time and
// renders this value; it does not branch on whether a collection ran.
//
// Each job is its own named type over this shape (remoteCachePruneOutcome,
// refSweepOutcome), so the type a caller holds says which job it is reporting
// on and the rendering below is written once. [LAW:one-type-per-behavior]
type remoteCacheCollection struct {
	Removed   int
	Reclaimed int64
	// Problem is why the job did not run to completion, empty when it did:
	// "the cache was not collected this run, and here is why".
	Problem string
}

// report renders the line a caller surfaces, naming the job and what it
// removes, and is empty exactly when the job looked and found nothing to do.
//
// Empty is not a swallowed failure here: every state that matters — work
// performed, I/O failure — renders non-empty, so nothing a reader
// would act on can reach the empty value. The routine case earns silence because
// this line rides on every push, and "nothing abandoned" repeated forever is how
// a channel stops being read before the one message that mattered arrives.
//
// A problem does not erase confirmed work. A removal is not undone by a later
// error, so a run that collected two things and then failed on the third
// reports both facts in that order. [LAW:no-silent-failure] the earlier arm must
// not swallow what the loop already proved.
func (o remoteCacheCollection) report(job, one, many string) string {
	// Bytes freed with nothing removed is a sibling prune that finished a
	// directory this one was part-way through: confirmed work all the same.
	didWork := o.Removed > 0 || o.Reclaimed > 0
	switch {
	case o.Problem != "" && didWork:
		return fmt.Sprintf("%s: removed %d %s (%s), then failed: %s",
			job, o.Removed, plural(o.Removed, one, many), storage.FormatBytes(o.Reclaimed), o.Problem)
	case o.Problem != "":
		return job + ": " + o.Problem
	case didWork:
		return fmt.Sprintf("%s: removed %d %s, reclaimed %s",
			job, o.Removed, plural(o.Removed, one, many), storage.FormatBytes(o.Reclaimed))
	default:
		return ""
	}
}

// remoteCachePruneOutcome is what one prune of abandoned mirrors has to say for
// itself.
type remoteCachePruneOutcome remoteCacheCollection

// Report renders the prune's line; see remoteCacheCollection.report.
func (o remoteCachePruneOutcome) Report() string {
	return remoteCacheCollection(o).report("remote-cache prune", "abandoned mirror", "abandoned mirrors")
}

// gitCacheRootFor is the root Dolt's sqle provider hands the engine's
// GitCacheBaseFor for the store rooted at doltRootDir: the *database's* own
// directory (`dbLocations[db].Abs(".")`), which the embedded connector lays
// down as `<doltRootDir>/<database>`. So the last segment is
// doltDatabaseName, never the workspace id, which names a different thing and
// only coincides with the database name in a repository called "links". A
// mirror base's identity is this directory (mirrorBaseIdentity).
// [LAW:one-source-of-truth] every segment comes from the constant that defines
// it: the root from the Store and the database name from doltDatabaseName.
func gitCacheRootFor(doltRootDir string) string {
	return filepath.Join(doltRootDir, doltDatabaseName)
}

// remoteCacheBase is where dbfactory keeps this store's mirrors (MirrorBase).
func (s *Store) remoteCacheBase() string {
	return s.mirrorBase
}

// legacyRemoteCacheBase is where dbfactory kept the mirrors of the store
// rooted at doltRootDir before they moved to its MirrorBase. Nothing writes
// there now; the prune removes what an older lit left.
func legacyRemoteCacheBase(doltRootDir string) string {
	return filepath.Join(gitCacheRootFor(doltRootDir), dbfactory.DoltDir, dbsnapshot.RemoteCacheDirName)
}

// listRemoteCacheKeys returns the cache keys present under base: the
// directories dbfactory names with a cache key. Everything else in a base —
// its root file, Dolt's spools of table files — is not a mirror. A base that
// does not exist is a store that has never opened a git remote — zero keys is
// the true answer to "which mirrors are on disk", not a failure swallowed.
func listRemoteCacheKeys(base string) ([]string, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read git remote cache %s: %w", base, err)
	}
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && isRemoteCacheKey(entry.Name()) {
			keys = append(keys, entry.Name())
		}
	}
	return keys, nil
}

// bytesUnder totals the apparent bytes of the files under root, so an
// outcome reports what collecting actually reclaimed rather than how many
// things it touched. A root that does not exist holds nothing, and a file
// that vanishes mid-walk — a concurrent prune, a collection finishing — holds
// nothing now either: both read zero, the size they truly have. Any other
// failure is returned, never a partial sum. [LAW:no-silent-failure]
func bytesUnder(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// remoteDialer is how a store opens every remote, as the dialer Dolt's one
// params builder reads (env.Remote.DBFactoryParams, which the engine's
// provider calls with a dialer of its own). The engine takes these settings as
// config (configure), and every open this package makes builds its params
// through that builder with this dialer (openParams). Dolt keeps one store
// per git mirror in a process, which either route may open first, so both
// carry one set of options: the mirror base, no info branch, and the history
// settings Dolt reads from its own config. [LAW:one-source-of-truth]
type remoteDialer struct {
	mirrorRoot, doltRootDir string
}

// Dolt's builder finds each setting by a type assertion on the dialer, so a
// method it renames would drop the setting without a word.
// [LAW:types-are-the-program] the compiler holds the dialer to every interface
// the builder reads.
var (
	_ dbfactory.GRPCDialProvider            = remoteDialer{}
	_ dbfactory.GitCacheRootProvider        = remoteDialer{}
	_ dbfactory.GitCacheBaseProvider        = remoteDialer{}
	_ dbfactory.GitRemoteInfoBranchDisabler = remoteDialer{}
)

// GitCacheRoot is the database's own directory, the root the engine's
// provider hands Dolt (gitCacheRootFor), whose config Dolt reads a git
// remote's history settings from.
func (d remoteDialer) GitCacheRoot() (string, bool) {
	return gitCacheRootFor(d.doltRootDir), true
}

// GitCacheBase is the store's mirror base, so an open here and the engine's
// reach the one store the process keeps for a mirror (Dolt keys it by the
// cache repository's path).
func (d remoteDialer) GitCacheBase() (string, bool) {
	return MirrorBase(d.mirrorRoot, d.doltRootDir), true
}

// GitRemoteInfoBranchDisabled is true: every git remote is the user's own
// repository, so no store lit opens pushes an info branch there.
func (remoteDialer) GitRemoteInfoBranchDisabled() bool { return true }

// GetGRPCDialParams refuses: lit dials a gRPC remote only through its engine.
func (remoteDialer) GetGRPCDialParams(grpcendpoint.Config) (dbfactory.GRPCRemoteConfig, error) {
	return dbfactory.GRPCRemoteConfig{}, errors.New("lit opens a gRPC remote only through its engine")
}

// configure gives the engine these settings in its own form. The engine
// serves the one database at doltRootDir, so every git remote it opens keeps
// its mirror in that database's base, whatever spelling of the root Dolt hands
// the callback. Dolt calls it when it opens a remote of any kind, so a store
// with any remote has a base, empty when no remote is git; an engine that
// opens none (a bootstrap, a snapshot) lays down no base.
func (d remoteDialer) configure(cfg *embedded.Config) {
	cfg.GitCacheBaseFor = func(string) string { return mirrorBaseOpenedBy(d.mirrorRoot, d.doltRootDir) }
	cfg.DisableGitRemoteInfoBranch = d.GitRemoteInfoBranchDisabled()
}

// openParams are the params an open of the remote named name carries, given
// the url and params dolt_remotes holds for it: the ones the engine's own open
// of that remote carries.
func (d remoteDialer) openParams(name, url string, raw sql.NullString) (map[string]any, error) {
	params, err := decodeRemoteParams(name, raw)
	if err != nil {
		return nil, err
	}
	remote := doltenv.Remote{Name: name, Url: url, Params: params}
	opened, err := remote.DBFactoryParams(d)
	if err != nil {
		return nil, fmt.Errorf("params of remote %q (%s): %w", name, url, err)
	}
	return opened, nil
}

// remoteDialer is this store's (remoteDialer).
func (s *Store) remoteDialer() remoteDialer {
	return remoteDialer{mirrorRoot: s.mirrorRoot, doltRootDir: s.doltRootDir}
}

// mirrorRepo is the cache repository Dolt opens for the mirror named key in
// base: `<base>/<key>/repo.git`. [LAW:one-source-of-truth] every path to a
// mirror's repository is this one, and mirrorKeyOf holds it to the path Dolt
// returns for each configured remote.
func mirrorRepo(base, key string) string {
	return filepath.Join(base, key, "repo.git")
}

// mirrorKeyOf is the mirror key naming repo, the cache repository Dolt opens
// for a remote under base. A repository anywhere but mirrorRepo of its key is
// not a mirror of this base.
func mirrorKeyOf(base, repo string) (string, error) {
	key := filepath.Base(filepath.Dir(repo))
	if mirrorRepo(base, key) != filepath.Clean(repo) {
		return "", fmt.Errorf("dolt keeps a remote's cache repository at %s, which is not a mirror under %s", repo, base)
	}
	return key, nil
}

// remoteMirrorKeys names, by remote, the cache directory of every git-backed
// remote configured on this store. A remote that is not git-backed has no
// mirror and no entry.
//
// [LAW:one-source-of-truth] each name is read off dbfactory.GitRemoteCacheKey,
// fed the url and the params an open of the remote carries (openParams): the
// parse and the hash CreateDB opens the cache repository with. So the key is the directory Dolt writes for every URL
// shape, not a copy of its derivation that a shape it never met could make
// drift.
func (s *Store) remoteMirrorKeys(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, url, params FROM dolt_remotes`)
	if err != nil {
		return nil, fmt.Errorf("list dolt remotes: %w", err)
	}
	defer rows.Close()
	keys := map[string]string{}
	for rows.Next() {
		var name, remoteURL string
		var rawParams sql.NullString
		if err := rows.Scan(&name, &remoteURL, &rawParams); err != nil {
			return nil, fmt.Errorf("scan dolt remote: %w", err)
		}
		params, err := s.remoteDialer().openParams(name, remoteURL, rawParams)
		if err != nil {
			return nil, err
		}
		u, err := earl.Parse(remoteURL)
		if err != nil {
			return nil, fmt.Errorf("parse the url of remote %q (%s): %w", name, remoteURL, err)
		}
		repo, err := dbfactory.GitRemoteCacheKey(u, params)
		if errors.Is(err, dbfactory.ErrNotGitRemote) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("derive cache key of remote %q (%s): %w", name, remoteURL, err)
		}
		if keys[name], err = mirrorKeyOf(s.mirrorBase, repo); err != nil {
			return nil, fmt.Errorf("remote %q: %w", name, err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dolt remotes: %w", err)
	}
	return keys, nil
}

// decodeRemoteParams is the params column dolt_remotes holds for the remote
// name, as the env.Remote params Dolt renders it from (dtables
// remotes_table.go). A remote with none has none: the column is SQL NULL, or
// JSON null where Dolt rendered a nil map.
func decodeRemoteParams(name string, raw sql.NullString) (map[string]string, error) {
	var params map[string]string
	if raw.Valid {
		if err := json.Unmarshal([]byte(raw.String), &params); err != nil {
			return nil, fmt.Errorf("decode params of remote %q: %w", name, err)
		}
	}
	return params, nil
}

// readAbandonedMirrors reads the configured remotes' keys and the directories
// under base as they stand now, and names the abandoned ones.
func (s *Store) readAbandonedMirrors(ctx context.Context, base string) ([]string, error) {
	keys, err := s.remoteMirrorKeys(ctx)
	if err != nil {
		return nil, err
	}
	onDisk, err := listRemoteCacheKeys(base)
	if err != nil {
		return nil, err
	}
	_, abandoned := splitMirrors(keys, onDisk)
	return abandoned, nil
}

// pruneRemoteCache collects the mirrors no configured remote maps to.
//
// It runs without the commit lock, and what makes a removal safe is the
// eligibility rule rather than exclusion: a directory is eligible only when NO
// configured remote derives its key, and every open reaches a cache through a
// configured remote's key, so a mirror stays unreachable for exactly as long as
// it stays abandoned. [LAW:no-ambient-temporal-coupling] the rule owns this
// safety, not a lock some caller has to remember to still be holding.
//
// "For as long as it stays abandoned" is the entire caveat, and it is why the
// abandoned set is read again before each directory instead of trusted from the
// start. The first read is a snapshot and this loop has no bound on how long it
// runs. A sibling process that re-spells a remote back to a spelling this cache
// still holds and pushes through it makes Dolt write a LIVE mirror at a key this
// loop is already carrying. Deleting on the snapshot would be the live-mirror
// deletion this whole feature exists to prevent. [LAW:one-source-of-truth] the
// decision that deletes reads the inputs, not a copy of them.
//
// A directory removed in error costs a re-clone on the
// next open — dbfactory.ensureBareRepo re-creates a missing cache — and never a
// lost commit: the store's own data lives in `.dolt/noms`, which this never
// touches. That is why the prune reports rather than fails; it cannot damage
// anything a push has not already made durable on the remote.
//
// The same pass removes what no open reaches by construction: the
// in-repository cache an older lit kept (legacyRemoteCacheBase), and the bases
// of repositories that were deleted (sweepOrphanedMirrorBases).
func (s *Store) pruneRemoteCache(ctx context.Context) remoteCachePruneOutcome {
	base := s.remoteCacheBase()
	read := func() ([]string, error) { return s.readAbandonedMirrors(ctx, base) }
	var outcome remoteCachePruneOutcome
	if abandoned, err := read(); err != nil {
		outcome.Problem = err.Error()
	} else {
		outcome = collectAbandonedMirrors(base, abandoned, read)
	}
	return joinPruneOutcomes(outcome, collectLegacyRemoteCache(s.doltRootDir), sweepOrphanedMirrorBases(s.mirrorRoot))
}

// collectLegacyRemoteCache removes the in-repository cache an older lit kept
// for the store rooted at doltRootDir, counted as one mirror set removed.
func collectLegacyRemoteCache(doltRootDir string) remoteCachePruneOutcome {
	freed, removed, err := removeTreeCounting(legacyRemoteCacheBase(doltRootDir))
	outcome := remoteCachePruneOutcome{Reclaimed: freed}
	if err != nil {
		outcome.Problem = fmt.Sprintf("remove the in-repository git remote cache: %v", err)
	} else if removed {
		outcome.Removed = 1
	}
	return outcome
}

// joinPruneOutcomes is the one outcome of several collections run in one
// prune: their counts summed and their problems joined in order.
func joinPruneOutcomes(outcomes ...remoteCachePruneOutcome) remoteCachePruneOutcome {
	var joined remoteCachePruneOutcome
	var problems []string
	for _, o := range outcomes {
		joined.Removed += o.Removed
		joined.Reclaimed += o.Reclaimed
		if o.Problem != "" {
			problems = append(problems, o.Problem)
		}
	}
	joined.Problem = strings.Join(problems, "; ")
	return joined
}

// collectAbandonedMirrors removes the abandoned mirrors under base, reading the
// abandoned set again through reread before each one and removing a key only
// if the fresh read still names it.
func collectAbandonedMirrors(base string, abandoned []string, reread func() ([]string, error)) remoteCachePruneOutcome {
	var outcome remoteCachePruneOutcome
	var problems []string
	for _, key := range abandoned {
		now, err := reread()
		if err != nil {
			// A read that fails closes the gate for every key still to come,
			// not only this one.
			problems = append(problems, fmt.Errorf("re-check abandoned mirror %s: %w", key, err).Error())
			break
		}
		if !slices.Contains(now, key) {
			continue
		}
		reclaimed, collected, err := collectAbandonedMirror(base, key)
		outcome.Reclaimed += reclaimed
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if collected {
			outcome.Removed++
		}
	}
	// Every entry is attempted and a failure to remove one records itself
	// rather than ending the walk. Returning on the first error would make one
	// permanently unremovable directory a head-of-line blocker: abandoned is
	// sorted, so that same entry is reached first on every push forever and
	// nothing sorting after it is ever attempted again, however removable it
	// is. [LAW:dataflow-not-control-flow] which entries get visited does not
	// depend on what the earlier ones did.
	outcome.Problem = strings.Join(problems, "; ")
	return outcome
}

// collectAbandonedMirror removes one abandoned mirror and reports what this
// call itself did: the bytes of every file it unlinked, and whether it
// unlinked the mirror's directory. Its bytes stand even when it fails part-way,
// because a later failure does not restore them.
//
// Ownership is per unlink. Two explicit pushes are not serialized against each
// other — the single-flight lock belongs to the background mirror and is a
// non-blocking probe, not mutual exclusion — so a sibling prune can be
// collecting the same directory at the same moment. A file is unlinked once,
// by one of them, so each byte is counted by exactly one prune and the figures
// of two overlapping prunes add up to what they removed between them. A path
// already gone is a sibling's work: neither an error nor a reclaim of this
// call's, since reporting it as either would invent a failure or a figure out
// of someone else's success. [LAW:no-silent-failure]
//
// A crash part-way leaves the directory still named by its key, so the next
// prune classifies it and finishes the job. Nothing is ever staged under a name
// isRemoteCacheKey refuses, which is what would strand it.
func collectAbandonedMirror(base, key string) (reclaimed int64, collected bool, err error) {
	reclaimed, collected, err = removeTreeCounting(filepath.Join(base, key))
	if err != nil {
		return reclaimed, false, fmt.Errorf("remove abandoned mirror %s: %w", key, err)
	}
	return reclaimed, collected, nil
}

// removeTreeCounting removes path and everything under it, depth first,
// returning the bytes of the files this call unlinked and whether it unlinked
// path itself. A path already gone was removed by someone else and counts for
// nothing here.
func removeTreeCounting(path string) (freed int64, removed bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if errors.Is(err, fs.ErrNotExist) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		// A child that will not go does not stop its siblings, as with
		// os.RemoveAll: one stuck file must not pin the rest of a mirror's
		// bytes on disk on every prune that reaches it.
		var failed []error
		for _, entry := range entries {
			n, _, err := removeTreeCounting(filepath.Join(path, entry.Name()))
			freed += n
			if err != nil {
				failed = append(failed, err)
			}
		}
		if len(failed) > 0 {
			return freed, false, errors.Join(failed...)
		}
	}
	if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		return freed, false, nil
	} else if err != nil {
		return freed, false, err
	}
	if !info.IsDir() {
		freed += info.Size()
	}
	return freed, true, nil
}

// SyncRemoteMirrorHolds reports whether this store's git mirror of remote —
// the bare repo dbfactory keeps at mirrorRepo of its key — holds
// every one of commits as a git commit object. See the storage.Syncer
// contract for what the answer proves. It contacts no network: the mirror is
// a local directory, asked with one `git cat-file --batch-check`.
//
// "Cannot prove it" and "could not ask" are kept apart. A remote whose URL has
// no mirror (not git-backed), a mirror not yet on disk, an empty commit list,
// or a commit the mirror lacks are all false with no error — each is a true
// "this mirror does not hold them". A remote this store does not know, a URL
// that will not parse, or a git that fails to answer is the error.
// [LAW:no-silent-failure] [LAW:one-source-of-truth] the path comes from
// remoteMirrorKeys, the key Dolt itself writes the mirror at.
func (s *Store) SyncRemoteMirrorHolds(ctx context.Context, remote storage.RemoteName, commits []string) (bool, error) {
	if len(commits) == 0 {
		return false, nil
	}
	remotes, err := s.SyncListRemotes(ctx)
	if err != nil {
		return false, err
	}
	index := slices.IndexFunc(remotes, func(r storage.SyncRemote) bool { return r.Name == remote.String() })
	if index < 0 {
		return false, fmt.Errorf("remote %q is not configured on this store", remote)
	}
	keys, err := s.remoteMirrorKeys(ctx)
	if err != nil {
		return false, err
	}
	key, gitBacked := keys[remote.String()]
	if !gitBacked {
		return false, nil
	}
	gitDir := mirrorRepo(s.remoteCacheBase(), key)
	if _, err := os.Stat(gitDir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("stat git mirror of remote %q: %w", remote, err)
	}
	return gitDirHoldsCommits(ctx, s.env, gitDir, commits)
}

// gitDirHoldsCommits asks one git repository whether every one of commits is
// a commit object in it. `cat-file --batch-check` answers each input line with
// "<oid> <type> <size>" or "<input> missing", so absence is an answer and only
// git failing to run is an error.
func gitDirHoldsCommits(ctx context.Context, env environ.Env, gitDir string, commits []string) (bool, error) {
	out, err := mirrorGit(ctx, env, gitDir, strings.NewReader(strings.Join(commits, "\n")+"\n"), "cat-file", "--batch-check").Output()
	if err != nil {
		return false, fmt.Errorf("ask git mirror %s for %d commit(s): %w", gitDir, len(commits), err)
	}
	answers := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(answers) != len(commits) {
		return false, fmt.Errorf("ask git mirror %s: %d answer(s) for %d commit(s): %q", gitDir, len(answers), len(commits), out)
	}
	for i, answer := range answers {
		if !strings.HasPrefix(answer, commits[i]+" commit ") {
			return false, nil
		}
	}
	return true, nil
}
