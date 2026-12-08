# Forks

`lit` builds Dolt and go-mysql-server from forks owned by the
[promptctl](https://github.com/promptctl) organization, not from upstream, wired
in by `replace` directives in [`go.mod`](go.mod). This file is the contract for
those forks: what is patched, why, what would retire each patch, how to move a
fork onto a newer upstream, and the check that proves a move did not quietly
drag a copyleft-licensed dependency back into the binary.

Forks exist because `lit` needs to change what Dolt *imports*, and you cannot do
that from outside Dolt. They are permanent. Individual patches are not — each
one below carries the condition that would let it be deleted.

## What `lit` forks

| Module in `go.mod` | Upstream | What `lit` builds | Branch | Current pin |
| --- | --- | --- | --- | --- |
| `github.com/dolthub/dolt/go` | [dolthub/dolt](https://github.com/dolthub/dolt) | [promptctl/dolt](https://github.com/promptctl/dolt) | `lit` | `v0.40.5-0.20261208041923-4c8dc0850901` |
| `github.com/dolthub/go-mysql-server` | [dolthub/go-mysql-server](https://github.com/dolthub/go-mysql-server) | [promptctl/go-mysql-server](https://github.com/promptctl/go-mysql-server) | `lit` | `v0.20.1-0.20261206064633-0be54331e430` |
| `github.com/dolthub/driver/v2` | [dolthub/driver](https://github.com/dolthub/driver) | [`./internal/vendor/dolthub-driver`](internal/vendor/dolthub-driver) | — | `v2.4.2-0.20261202085344-278c39ebc005` |

The driver is the odd one out: a patched copy that lives in this repository
rather than on GitHub, so that a patch travels in the same pull request as the
change that needed it. Its ledger is
[`internal/vendor/dolthub-driver/README.lit-patch.md`](internal/vendor/dolthub-driver/README.lit-patch.md)
and is not repeated here.

## The invariant that makes this file checkable

**Each fork branch holds exactly the upstream commit that `go.mod`'s `require`
line names for that module, plus the fork's patches.** A `replace` directive
substitutes the source without touching the `require` line, so `go.mod` keeps
stating the upstream coordinate `lit` diverged from:

| Module | `require` names | Fork branch is that commit, plus the patches below |
| --- | --- | --- |
| `github.com/dolthub/dolt/go` | `v0.40.5-0.20261206014549-92f19680c734` | `92f19680c734` |
| `github.com/dolthub/go-mysql-server` | `v0.20.1-0.20261204225830-7d4864597635` | `7d4864597635` |

So "what did `lit` change?" is not a claim this file makes — it is a command
anyone can run:

```sh
git clone https://github.com/promptctl/dolt.git && cd dolt
git diff 92f19680c734..lit
```

The fork's `lit` branch takes upstream by merging it, so that commit is the
upstream parent of the latest merge, and the diff from it to `lit` is the
fork's patches and nothing else. Keep the invariant when you move a fork, or
that command stops answering the question and this file becomes the only
record — which is the state it exists to prevent.

Every version and commit quoted in this file's tables and shell snippets is
checked against `go.mod` on each `go test ./...`, in both directions:
`tools/licenses/forks_test.go` fails if a pin moves without the prose following,
and fails if the prose names a pin the build no longer uses. Prose is exempt
deliberately, so read a version in a sentence as illustration and a version in a
table as fact.

## Why forks, and not a `replace` pointed at a rewrite

Because a `replace` directive cannot remove a dependency, and removing
dependencies is the point.

The Go tool reports a replaced module under its **original** path and version,
with only the replacement's *directory* changed. Point
`github.com/hashicorp/golang-lru` at permissively licensed code and the `require`
line still says `golang-lru`, the SBOM entry is still
`pkg:golang/github.com/hashicorp/golang-lru@v2.0.7`, and every scanner that
resolves that coordinate still returns MPL-2.0 — while our own SBOM now asserts a
license the ecosystem disagrees with. The coordinate is what an auditor sees, and
a coordinate leaves `go.mod` only when nothing imports it any more.

No `lit` source file ever imported `golang-lru`. Its importers were exactly the
two modules forked here, which is why both are forked and not just one — measured
with `go list -deps ./cmd/lit` before the removal: `github.com/dolthub/go-mysql-server/sql`
was the only importer of v1, from the single file `sql/cache.go`, and v2 came from
several Dolt packages (`store/nbs`, `libraries/doltcore/doltdb`,
`libraries/doltcore/remotestorage`). The only way to stop importing a module is
to change the files that import it, and the only way to change those files is to
own a fork of the module they live in. go-mysql-server's Patch 1 and Dolt's
Patch 2 below are those removals; the replacement they wire in is
`github.com/promptctl/primitives` (MIT, clean-room provenance recorded in that
module's `PROVENANCE.md`).

Dolt's other copyleft import, `github.com/dolthub/fslock` (LGPL-3.0 with a
static-linking exception), needs no patch: upstream itself replaced it with
`github.com/dolthub/file-locks` (Apache-2.0).

## Patch ledger

Patch numbers are stable. A patch upstream made unnecessary leaves its number
unused; no later patch takes it.

### promptctl/dolt

#### Patch 2 — replace `hashicorp/golang-lru/v2` with `promptctl/primitives/lru`

Seven files under `go/`: `libraries/doltcore/remotestorage/map_chunk_cache.go`,
`libraries/doltcore/doltdb/doltdb.go`, `store/nbs/store.go`,
`store/nbs/archive_reader.go`, `store/nbs/archive_build.go`,
`store/nbs/table_set.go`, `store/nbs/table_set_test.go`.

Those are this module's only importers of `github.com/hashicorp/golang-lru/v2`
(MPL-2.0) — six linked files and one test file. The replacement carries the same
generic API, so the patch is the import line plus each file's `NOTICE` comment —
no call-site edits.

The same patch adds a `replace` in the fork's own `go.mod` resolving
`github.com/dolthub/go-mysql-server` to the promptctl fork, at
`0be54331e430`. Inside `lit`'s build it is ignored (a non-main module's replaces
always are); it exists so the fork built standalone also links the fork, and so
the upstream go-mysql-server coordinate cannot re-record `golang-lru` as an
indirect require of this module. It must move whenever the go-mysql-server pin
above moves.

**Retire it never** — this patch is the fork's reason to exist. It ends only if
upstream itself drops the MPL-2.0 dependency, at which point the whole ledger
entry collapses into a merge.

#### Patch 3 — remove the dead rolling-hash splitter and the nbs benchmark harness

Deletes `go/store/prolly/tree/node_splitter.go`'s `rollingHashSplitter` (type,
constructor, constants, and pattern function), its benchmark in
`node_splitter_test.go`, the whole `go/store/nbs/benchmarks/` tree, and the
deleted files' rows in `go/utils/copyrightshdrs/main.go`'s expected-file table.
Nothing is added: this patch is a cut, not a substitution.

Both buzhash coordinates leave the module with it. `rollingHashSplitter` is
the sole importer of `github.com/kch42/buzhash` and is reachable only from
its own benchmark — `defaultSplitterFactory` has only ever been
`newKeySplitter`, which hashes keys against a Weibull-modelled threshold and
never touches buzhash. The benchmarks tree is a hand-run harness nothing in
the module imports, and its `gen` package is the sole importer of
`github.com/silvasur/buzhash` — the same 2016 code republished under the
author's renamed account, at the identical pseudo-version timestamp. Both
coordinates classify as Unknown (a hand-written, profane WTFPL variant no
classifier matches), the worst kind of row a license gate can hold. No chunk
boundary moves: nothing on the write path changed, verified twice against the
pins on both sides of this patch — a 200k-tuple prolly tree built under each
yields the identical root hash and identical 2,257 chunk addresses, and
enumerating every chunk of a real pre-existing lit workspace store (56,933
across newgen and oldgen) under each is byte-identical in address and size.

**Retire it when** upstream itself deletes the dead rolling-hash path or drops
buzhash, and the `require` line moves past that change. Until then, a merge
that revives `rollingHashSplitter` on a live path is a storage-format decision,
not a conflict to resolve mechanically: stop and escalate.

#### Patch 5 — cut the plot-rendering test code that put `gonum.org/v1/plot` in go.mod

`go/store/prolly/tree/samples_test.go` loses `plotIntHistogram` and
`plotNodeSizeDistribution` — this module's only importers of
`gonum.org/v1/plot`, whose requirement graph carries
`github.com/golang/freetype` (GPL-2.0 dual FTL), `github.com/ajstarks/svgo`
(CC-BY-4.0), and four go-fonts font modules (OFL-1.1 twice, one GUST
license, and DejaVu's unclassifiable Bitstream-derived terms). The `Samples`
statistics and the text summaries stay, and the permanently skipped
`TestKeySplitterDistribution` harness in `node_splitter_test.go` prints
summaries instead of rendering PNGs. `go mod tidy` drops the whole plot stack
from the fork's go.mod, and `lit`'s go.sum with it carries no source hash
(`h1:`) for those modules — two coordinates (`git.sr.ht/~sbinet/gg`,
`github.com/go-pdf/fpdf`) are in neither go.sum, and what remains of the rest
is go.mod-graph bookkeeping, explained in [LICENSE-NOTES.md](LICENSE-NOTES.md).

**Retire it when** upstream deletes its plot dependency (it serves one
hand-run benchmark plot) and the `require` line moves past that change. A
merge that revives the plot import restores GPL to the fork's manifest, so
treat a conflict here as a licensing decision, not a mechanical resolution.

#### Patch 6 — make `emitStats` shutdown tolerate an already-gone stats consumer

`go/store/datas/pull/puller.go`, plus
`go/store/datas/pull/puller_emit_stats_shutdown_test.go` (a new file, not
upstream's).

`Puller.Pull` starts `emitStats`, whose sender goroutine writes progress to an
unbuffered channel, and defers a cancel that `wg.Wait`s for it. The consumer
(`pullerProgFunc` in `dolt_pull.go`, shared by DOLT_PUSH) is torn down by its
own context, which nothing orders relative to emitStats's `done` signal. When
the caller's context is canceled mid-push, the consumer exits first and
upstream's plain sends block forever — the periodic ticker send pins the
goroutine before it can see `done`, and the final post-`done` flush pins it
during shutdown — so `Pull` never returns and the caller's database engine
stays held. `lit` bounds the background mirror's engine hold with a context
deadline: the deadline kills a hung push's git subprocess, and without the
patch the shutdown deadlock holds the engine anyway. The patch makes the ticker
send also select on `done` and the final flush best-effort
(`select`/`default`), and the new test pins that `cancel()` returns with no
consumer draining.

**Retire it when** upstream fixes the emitStats shutdown ordering (no upstream
PR exists yet) and the `require` line moves past it. Retiring the patch does
not retire the fork.

#### Patch 7 — a remote close that fails is logged, and a cache sheds the fork's old anchor

`go/libraries/doltcore/sqle/dprocedures/dolt_fetch.go`,
`go/libraries/doltcore/sqle/dprocedures/dolt_pull.go`,
`go/libraries/doltcore/sqle/database_provider.go`,
`go/store/blobstore/git_blobstore.go`, a comment in
`go/store/blobstore/git_refs.go`, plus
`go/store/blobstore/git_blobstore_last_known_ref_test.go` (a new file, not
upstream's).

Upstream closes the remote database `DOLT_FETCH`, `DOLT_PULL` and `DOLT_PUSH`
open, and keeps one fetch-negotiation anchor per remote,
`refs/dolt/remotes/<remote>/<ref>/last`, which `GitBlobstore.Teardown` writes
with a compare-and-swap against the value it read at open before deleting the
instance's UUID-owned refs. The fork carries two things beside that:

- `dprocedures.CloseRemoteDB` closes a remote database and logs a failed close
  instead of discarding it. Under Patch 24 closing a git remote can release the
  last hold on its store and tear the store down, so a close can fail with
  real work undone; by then the procedure's work has landed, so the failure is
  logged rather than returned. `DOLT_FETCH`, `DOLT_PULL` and the provider's
  clone of a remote close their remote through it.
- `Teardown` also deletes `refs/dolt/last-known/<remote>/<ref>`, the anchor
  this fork kept before upstream had one. A cache that ref sits in pins a
  superseded snapshot of the remote against `git gc` for as long as it stays.
  `TestGitBlobstore_Teardown_DeletesTheForksOldAnchor` pins the delete.

**Retire it when** upstream reports a failed close of the remote fetch, pull
and clone open, and the `require` line moves past that change. The
`refs/dolt/last-known` delete is lit's to make, and lit makes it: its ref
sweep carries that ref into the anchor and deletes it at every compaction
(`internal/store/remotecache_refs.go`), so the fork's delete can go. Retiring
the patch does not retire the fork.

#### Patch 8 — tell a git remote's URL from any other

`go/libraries/doltcore/dbfactory/git_remote.go`,
`go/libraries/doltcore/env/remotes.go`, and a test in
`go/libraries/doltcore/dbfactory/git_remote_test.go`.

Upstream exports `GitRemoteCacheKey(*url.URL, params) (string, error)`, the
path of a git remote's cache repository, and fails it for a URL that is not
git-backed with an error that says so only in text. `lit` prunes the mirrors no
configured remote maps to, so it computes the cache key of every configured
remote and has to skip the ones that are not git remotes without skipping a
malformed one. The fork adds `dbfactory.ErrNotGitRemote`, which
`GitRemoteCacheKey` and the git remote factory wrap for a URL whose scheme is
not git-backed, and `dbfactory.IsGitRemoteScheme`, the one predicate the
factory and `env.Remote` share for that question. `internal/store/remotecache.go`
skips a non-git remote by `errors.Is(err, dbfactory.ErrNotGitRemote)`.

**Retire it when** upstream distinguishes a non-git URL from a malformed one
with an error a caller can match, and the `require` line moves past that
change. Dropping it without that leaves `internal/store/remotecache.go` unable
to tell a remote it should skip from one it cannot read.

#### Patch 9 — `DOLT_PUSH --force-with-lease`, a compare-and-swap on the pushed branch

`go/store/datas/database_common.go`, `go/libraries/doltcore/doltdb/doltdb.go`,
`go/libraries/doltcore/ref/ref.go`, `go/libraries/doltcore/env/remotes.go`,
`go/libraries/doltcore/env/actions/remotes.go`,
`go/libraries/doltcore/sqle/dprocedures/dolt_push.go`,
`go/cmd/dolt/cli/flags.go`, `go/cmd/dolt/cli/arg_parser_helpers.go`, plus
`go/store/datas/database_lease_test.go`,
`go/libraries/doltcore/env/push_lease_test.go` and
`go/libraries/doltcore/env/actions/push_lease_test.go` (new files, not
upstream's). `go/store/datas/database.go` differs only by its `NOTICE` comment.

Upstream's forced push overwrites whatever the remote branch names: the root
update behind it retries an optimistic-lock failure against the fresh root, so
a peer's push that landed after the pusher last read the remote is lost.
Publishing a re-rooted history has to refuse instead.

- `--force-with-lease=<branch>:<commit>` sets the lease: `env.ApplyPushLease`
  finds the push target for `<branch>` and sets `ref.UpdateMode.Lease`
  (`*hash.Hash`) to `<commit>`, refusing a lease that names no branch the push
  updates.
- The lease is `datas.HeadIsAt(expected, newHead)`, a `Precondition` on
  upstream's `SetHead`. It is checked inside the root update, on every retry,
  and refuses with `datas.ErrStaleInfo` unless the branch's head is `<commit>`
  or already the pushed commit — the second so that a push retried after its
  first attempt landed does not report its own write as stale. A leased push
  goes through the same head move as a forced one, so the commit hooks a forced
  push runs run for it too.
- `actions.Push` reports a leased push as forced only when it is not a
  fast-forward, judged from what the pushing database holds, as git reports
  `(forced update)`.

Patch 14 carries `ErrStaleInfo` through `DOLT_PUSH` to the driver, so
`internal/store/push_lease.go` recognizes a stale lease by `errors.Is`.

**Retire it when** upstream ships a conditional push (git's
`--force-with-lease` or an equivalent compare-and-swap) and the `require`
line moves past that change. Dropping it without that turns every leased
push in `internal/store` into an error, and a bare `--force` in its place
would overwrite a peer's push.

#### Patch 10 — re-check against a new GC generation, and replace a store's table files under one

`go/store/nbs/store.go` and `go/store/nbs/generational_chunk_store.go`, plus
`go/store/nbs/gc_generation_test.go` (a new file, not upstream's) and
`TestAHoldReplacesItsRemotesTableFiles` in
`go/libraries/doltcore/dbfactory/git_remote_holds_test.go`.

A writer adding table files reads its view of the store's GC generation, and
upstream retries a manifest whose generation changed against that same view, so
it finds the same mismatch every time: a writer whose view predates another
process collecting the store spins until its context ends, and without a
deadline never returns. A writer (`AddTableFilesToManifest`, plain or
generational) rebases onto the manifest before the retry, whose ref check
then runs against the files the store holds, so a chunk referencing one the
new generation dropped fails with `ErrTableFileNotFound`.

- The manifest write checks the generation again against its own read. The
  two reads disagree when a new generation lands between them, and on a git
  remote also when `GitBlobstore`'s one-second read TTL lapses between them:
  the check is served the manifest it last synced, and the write's read
  fetches the new one. That `ErrGCGenerationExpired` gets the same rebase and
  retry.
- A rebase that leaves the view on the generation it just checked against
  would find the same mismatch on every pass, so the writer fails with
  `ErrGCGenerationExpired` instead. `rebase` adopts a manifest whose
  generation changed under an unchanged lock, as `swapTables` writes when the
  specs are unchanged, so that case moves the view.
- A collection (the GC finalizer's add) does not rebase. A new generation
  another process started under it invalidates its mark, and swapping its
  specs in over that generation would drop files the mark never saw, so it
  fails with `ErrGCGenerationExpired`.

`(*NomsBlockStore).ReplaceTableFiles` points a store's manifest at exactly the
given table files, keeping its root and starting a new GC generation, in one
manifest write; a refusal while the manifest has moved past the view is
`ErrConcurrentManifestWriteDuringOverwrite`. A git remote's store is reached
through the hold an open takes (Patch 24), and `dbfactory`'s hold embeds the
`*nbs.NomsBlockStore`, so the method is promoted through it.
`internal/store/remote_gc.go` calls it through its own `remoteTableStore` port
to run a git remote's GC after a re-root: the remote never collects itself,
and a force push only adds table files.

**Retire it when** upstream rebases a writer on a GC-generation mismatch,
whether the check before the write finds it or the manifest write does, fails
a writer whose rebase does not move it off the generation, fails a collection
that finds one, and offers a way to replace a remote's table set under a new
generation, and the `require` line moves past that change. Dropping it without
that leaves the shared remote holding every write ever pushed, and the bare
`OverwriteStoreManifest` in its place keeps the generation, so a writer
holding the old one could reference a chunk the replacement dropped.

#### Patch 12 — read a rooted path as local on Windows

`go/libraries/doltcore/env/git_remote_url.go` and its test.

Git for Windows refuses a path past MAX_PATH (260 characters) unless
`core.longpaths` is set, and it is off by default. A ref under a git remote
cache sits about 175 characters below the database directory, so pushing from
a database a few directories deep fails with `Filename too long` and git exit
128. Every git the fork starts runs with `core.longpaths` on through `gitcmd`
(Patch 13). Upstream's `NormalizeGitRemoteUrl` reads `/srv/git/repo.git` as a
schemeless host on Windows, where `filepath.IsAbs` is false for a path with no
volume, and returns `git+https:///srv/git/repo.git`; with the patch a path
that starts with a separator is local and gains the current drive.
`TestGitBackedRemoteURL` and the git-backed remote tests in `internal/store`
fail on the nightly `windows` lane without the patch.

**Retire it when** upstream reads a rooted path as local on Windows, and the
`require` line moves past that change. Dropping it without that brings back
every git-backed remote named by a rooted path failing on Windows.

#### Patch 13 — a cancelled git ends with everything it started

`go/libraries/utils/proctree/` and `go/libraries/utils/gitcmd/` (added),
`go/libraries/utils/gitauth/cmd.go` (deleted), the `killProcessGroup` bodies in
`go/libraries/utils/gitauth/cmd_unix.go` and `cmd_windows.go` (deleted),
`go/store/blobstore/internal/git/runner.go`,
`go/libraries/doltcore/dbfactory/git_remote.go`,
`go/store/blobstore/git_blobstore.go`, `go/store/nbs/store.go`, and the
blobstore and nbs tests that construct a `GitBlobstore`.

os/exec's cancel kills the one process it started. git runs its transport in
a child (ssh, `git-remote-http`, and on Windows the real `git.exe` behind Git
for Windows' launcher), which keeps running and keeps git's output pipes open.
Upstream kills git's process group on cancel (`gitauth.CmdKillGroupOnCancel`),
which reaches only the members still in that group, has no counterpart on
Windows, and reports a cancel to no one: the caller gets an exit status it
cannot tell from a failed git.

- `gitcmd` is the one way the fork and `lit` start git. `gitcmd.Command`
  starts git with `gitauth.CmdSetsid`, in a session of its own with no
  controlling terminal, so neither git nor ssh can stop to prompt: a missing
  credential fails as an auth error.
- It runs each git as a `proctree`: on POSIX a cancel stops the tree from the
  root down and kills every member; on Windows git starts suspended in a Job
  Object, which a cancel terminates.
- `gitcmd` owns git's output pipes. While the context lives, a read of output
  left open after git exits waits at most 10s for more (`waitDelay`, reported
  as `exec.ErrWaitDelay`), since what holds it is a process git left behind;
  once the context is done, at most 1s.
- A run the context ended (killed, cut, or a git that exited non-zero once the
  context was done, as one Ctrl-C reached before the kill does) returns a
  `*gitcmd.Cancelled` and hands it to the observer on its context, which is
  how `lit`'s event records a cancel inside `CALL DOLT_FETCH` or `DOLT_PUSH`,
  whose errors reach `lit` only as text. The observer has it within
  `gitcmd.CancelBound` of git's exit, and `lit`'s interrupt grace is derived
  from that bound.
- The `GitBlobstore` constructors take the opener's context, and the git the
  store runs on no caller's context of its own (`Teardown`'s, and the read-path
  fetches readers share) runs with the opener's values and without its
  cancellation, so a gc its deadline kills reaches that observer.
- `gitcmd` passes `core.longpaths=true` to every git.

`internal/store/git_cancel_test.go` and `internal/workspace`'s
`TestGitOutputCancellationKillsSubprocess` fail without the patch; the second
fails on the nightly `windows` lane.

**Retire it when** upstream ends a cancelled git's whole process tree on every
platform, starts git where it cannot prompt, and reports the cancel to its
caller, and the `require` line moves past that change. Dropping it without that
brings back a cancelled push or fetch whose transport outlives `lit`, and a
cancel `lit` cannot tell from a failure.

#### Patch 14 — a push rejection keeps its cause through `DOLT_PUSH`

`go/libraries/doltcore/env/actions/remotes.go`,
`go/libraries/doltcore/sqle/dprocedures/dolt_push.go`.

`lit` decides three push verdicts off Dolt's own errors: a stale lease
(`datas.ErrStaleInfo`), a non-fast-forward rejection (`doltdb.ErrIsAhead`,
`actions.ErrCantFF`, `datas.ErrMergeNeeded`) and a remote with no common
ancestor (`doltdb.ErrNoCommonAncestor`). Upstream's `PushToRemoteBranch` wraps
its error's cause with `%w`, but `DoPush` reports a rejected target only as a
line of text, and `DOLT_PUSH` rebuilds the error it prefixes with the push's
report as text.

- `DoPush` collects every rejected target's error, a stale lease's and a
  non-fast-forward's alike, and wraps them onto the `ErrFailedToPush` it
  returns.
- `datas.ErrStaleInfo` joins the errors `PushToRemoteBranch` passes through
  unchanged.
- `DOLT_PUSH` prefixes the report with `"%s\n%w"`, keeping the error's chain.

Every message reads as upstream's, except a non-fast-forward rejection, which
appends its cause as a stale one does. `TestAStaleLeaseLeavesTheBranchOnItsHistory`,
`TestSyncPushFollowsAReRootedRemote` and
`TestAQuietForksRefusedPushIsNotSuperseded` in `internal/store` fail without
the patch.

**Retire it when** upstream's `DOLT_PUSH` returns its rejections with their
causes wrapped, and the `require` line moves past that change. Dropping it
without that turns every refused push into a plain failure that is never
followed, and every stale lease into an unsettled one.

#### Patch 15 — a read-only journaling store takes no lock and writes nothing

`go/store/nbs/journal.go`, `go/store/nbs/journal_writer.go`,
`go/store/nbs/store.go`, `go/libraries/doltcore/dbfactory/file.go`, plus
`go/store/nbs/journal_read_only_test.go` and
`go/libraries/doltcore/dbfactory/journal_lock_test.go` (new files, not
upstream's).

Upstream's journaling store takes its directory's LOCK whenever it is free, so
a read open keeps every writer out for its lifetime. A store that falls back
to read-only because another holds LOCK opens the journal file read-write and
finishes it at close, truncating its padding and syncing it: a store without
the lock writing a file the lock holder appends to.

- `nbs.JournalLock` is how a store treats LOCK: `JournalLockOrReadOnly` (the
  zero value, upstream's behavior), `JournalLockOrFail`, or `JournalReadOnly`,
  which never tries it. `JournalingStoreOptions.Lock` carries it, in place of
  upstream's `FailOnLockTimeout`. dbfactory reads it from the params map once:
  upstream's `FailOnJournalLockTimeoutParam`, or the fork's
  `JournalReadOnlyParam`. Both in one map is refused.
- `bootstrapJournal` branches on `canWrite`: only a store holding LOCK cuts the
  journal's tail (`cutTail`) or writes index records. A store without it opens
  the journal `O_RDONLY` (`openReadOnlyJournal`). If it cannot read the index,
  it reports that through its warnings callback (Patch 16) and reads the whole
  journal.
- On a corrupt index a writable open rebuilds it with a warning, as upstream
  does. An index read that its context cancelled returns the cancel's cause
  instead: a cancelled read says nothing about the index, and rebuilding would
  discard a good one.
- A journal syncs at close only when it has padding to cut or unsynced chunk
  records (`unsyncd > 0`), so a store that wrote nothing, a read-only one
  always among them, closes without an fsync.

lit opens every read engine `JournalReadOnly` (driver `Config.JournalReadOnly`,
`internal/vendor/dolthub-driver`). `TestAReadOpenWritesNothing` and
`TestAWriteOpensBesideAnOpenReader` in `internal/store` fail without the patch.

**Retire it when** upstream offers a journaling store that opens read-only
without trying the lock and writes no file while read-only, and the `require`
line moves past that change. Dropping it without that puts the writes back on
every read command and lets a read command keep writers out.

#### Patch 16 — a journal warning goes to the observer its store was opened under

`go/store/nbs/journal.go`, `go/libraries/doltcore/dbfactory/file.go`, plus
`go/store/nbs/journal_warnings_test.go` (a new file, not upstream's) and a test
in `go/libraries/doltcore/dbfactory/file_cache_test.go`.

Dolt reports a recoverable journal problem, such as a garbage journal tail or
an index a read-only open passed over (Patch 15), through a journaling store's
`warningsCb`. Upstream's dbfactory hard-wires that callback to
`nbs.JournalParserLoggingWarningsCb`, which calls `logrus.Error`, and
`ChunkJournal`'s lazy bootstrap from `Persist` and `Open` hard-wires it again,
so lit could see the warning only as a line on stderr, never on the command's
event.

- `nbs.WithJournalWarningObserver(ctx, observe)` puts an observer on a context,
  the way `gitcmd.WithObserver` (Patch 13) does for git. The observer receives
  an `nbs.JournalWarning`: the warning and the store it came from, its
  directory on this filesystem (dbfactory's `storeDir`, the URL's path
  unescaped and in the OS's separators), since one process opens several
  stores. `nbs.JournalWarningsCb(ctx, store)` is the
  callback that hands warnings to it, or the logging callback when the context
  carries none.
- dbfactory's `CreateDB` resolves the callback from the open's context, and a
  `ChunkJournal` keeps the callback it was constructed with for every
  bootstrap, eager or lazy.

lit installs the observer in `invocationContext` (`internal/cli/invocation_event.go`),
which records each warning as a `dolt.journal_warnings` occurrence
(`docs/events.md`). `TestAReadThatPassedOverTheJournalIndexSaysSoOnItsEvent` and
`TestAWriteThatRecoveredAJournalTailSaysSoOnItsEvent` in `internal/cli` fail
without the patch.

**Retire it when** upstream's dbfactory takes a journaling store's warnings
callback from its caller instead of hard-wiring the logging one, and the
`require` line moves past that change. Dropping it without that sends every
journal warning back to stderr and leaves the command's event without it.

#### Patch 17 — a journaling store tells an observer when it takes its lock and lets it go

`go/store/nbs/journal.go`, `go/store/nbs/store.go`, plus
`go/store/nbs/journal_lock_observer_test.go` (a new file, not upstream's).

A journaling store takes its directory's LOCK inside the open and releases it
inside the close, and upstream tells nothing outside the store either instant.
lit could then announce a write engine's hold only after the open returned, and
retire it only before the close began, so under load a writer would see a held
LOCK with no holder announced for seconds and fail `workspace_busy` behind a
healthy holder.

- `nbs.WithJournalLockObserver(ctx, nbs.JournalLockObserver{Taken, Released})`
  puts an observer on a context, the way `nbs.WithJournalWarningObserver`
  (Patch 16) does. The open calls `Taken` once the lock is held, and the store
  calls `Released` once it has let the lock go, on close or on an open that
  failed after taking it. A context without an observer gets a no-op.
- `journalFileLock.release` is the one release path; `Close` and every failed
  open go through it, and it reports `Released` at most once.

lit installs the observer for each write engine's open (`lockHold.under`,
`internal/store/lock_hold.go`), which records the hold as a `lock.holds`
occurrence (`docs/events.md`) and heartbeats a routine hold to the writers
waiting behind it. `TestAWriterWaitsOutARoutineHolderWhoseEngineIsWorking` in
`internal/store` fails without the patch.

**Retire it when** upstream lets a journaling store's caller learn when it
takes and releases LOCK, and the `require` line moves past that change.
Dropping it without that leaves lit announcing a hold only after the open
returns, so writers behind a slow open fail on contention again.

#### Patch 18 — a root commit reaches the journal alone, and a clean open writes nothing

`go/store/nbs/journal.go`, `go/store/nbs/journal_writer.go`,
`go/store/nbs/journal_read_only_test.go`, plus
`go/store/nbs/journal_root_test.go` (a new file, not upstream's).

The journal is the source of truth for the root, and every open reads it from
there, so a manifest write that carries only a root is a checkpoint nothing
reads. Upstream writes one at every open and every close: four of the seven
full flushes one `lit new` issues, and on macOS, where a drive's cache flush
falls to 230-310ms for seconds at a time, those flushes put a single write past
a second.

- `trueUpBackingManifest` never writes: when the journal holds a root, the
  in-memory contents take it and the manifest file is left as it is. It runs
  only for a journal holding a root record; Patch 27 opens one holding none.
- `ChunkJournal.Close` goes through `closeBackingManifest`, which writes the
  manifest only when it is missing or names other table files. `Update`'s and
  `UpdateGCGen`'s manifest writes stay, so conjoin and GC record the root and
  sync before anything they delete; Patch 27 syncs the journal before each.
- `cutTail` truncates and syncs only when there is a tail to cut, and a
  writable open syncs the journal before it saves an index record, so the
  journal stays ahead of the index.

Two consequences to keep in mind. The manifest's root stands behind the journal
in normal running, where upstream leaves it there only after a crash, so read a
root through the journal, never out of the manifest; only a journal holding no
root record opens at its manifest's root (Patch 27). A read-only store that
opened before its journal existed does read the manifest's, and keeps it across
a rebase; lit's engines never rebase. And a writable open syncs only a tail it
cuts, so a root a killed writer wrote but never synced can be read at that open
and still be lost to a power cut before the next commit syncs it.

Durability is unchanged: a commit still returns after a full sync of the
journal. With `withStampedMutation` running `DOLT_COMMIT` in the mutation's own
transaction, a plain write issues exactly that one flush.

**Retire it when** upstream stops writing the manifest for a root-only change,
and the `require` line moves past that change. Dropping it without that puts
five flushes back on every write command.

#### Patch 20 — a failed teardown gc reaches its opener and leaves gc owed

`go/store/blobstore/git_blobstore.go`, plus
`go/store/blobstore/git_blobstore_close_ctx_test.go` (a new file, not
upstream's).

`GitBlobstore.Teardown` runs `git gc --prune=now` on its mirror at most once a
day, gated by a `.dolt-gc-last` marker. Upstream discards the gc's result and
writes the marker whether or not the gc completed, so a gc that fails leaves no
trace and the next one is skipped for a day, and a mirror whose gc keeps failing
grows without pruning.

- The gc runs on the opener's values (Patch 13) and ends when `Teardown`'s
  context does.
- `blobstore.WithGCFailureObserver(ctx, observe)` puts an observer on a
  context, the way `nbs.WithJournalWarningObserver` (Patch 16) does. A gc that
  fails, its timeout included, is handed to the opener's observer as a
  `blobstore.GCFailure`: the mirror's git dir, git's exit status and output
  (capped as `CmdError` prints it), and why the run ended. So is a gc lock
  `Teardown` could not take for a reason other than its being held, and a gc
  marker it could not write. A context without an observer drops the failure,
  as upstream does.
- `.dolt-gc-last`'s mtime plus a day is when gc is next owed. A gc that
  completed, or that gc's own timeout ended, sets it to now, so a gc too slow
  to finish costs a `Teardown` its timeout once a day. One that failed
  otherwise, including one the caller's context ended, backdates it, so a
  `Teardown` an hour later tries again.

lit installs the observer in `invocationContext` (`internal/cli/invocation_event.go`),
which records each failure as a `git.gc_failures` occurrence (`docs/events.md`).
`TestAStoreCloseWhoseGCFailedSaysSoOnItsEvent` in `internal/cli` fails without
the patch.

**Retire it when** upstream reports a failed gc to its caller and writes the
marker only for a gc that completed, and the `require` line moves past that
change. Dropping it without that hides a failing gc again and skips the next
one for a day.

#### Patch 21 — a git remote's object metadata comes from one listing, not one git per object

`go/store/blobstore/git_blobstore.go`,
`go/store/blobstore/internal/git/{api,impl,errors,tree_oid}.go` (`temp_index.go`
deleted), and the blobstore tests.

Upstream's GitBlobstore starts a git per object: `cat-file -s` for every blob
read whole, every chunk part on every read and every Concatenate source;
`rev-parse`+`cat-file -t` per committed table; one `update-index` per written
path. A lit sync pull runs over six minutes.

- The cache-filling `ls-tree -r -t -l -z` carries blob sizes.
- A write lists its parent once, and that listing fills the cache, answers
  CheckAndPut's version check, and is the base of a tree written through one
  `update-index -z --index-info` (WriteTree refuses a listing no tree can
  hold).
- A chunked key's tree id is computed in process (`git.TreeOID`, SHA-1 or
  SHA-256), so a write knows its version before it pushes, and nothing after a
  landed push can fail it.
- The cache takes remote heads in the order its syncs looked (`cacheEpoch`),
  so an older head never undoes a newer one, and reads never wait for a push.
  `Teardown` anchors the head the cache last took, which is none after a push a
  concurrent take overtook.
- Only a key of one path segment waits in the deferred-write queue.

`TestGitBlobstore_GitProcessesBesidesBlobBytesDoNotGrowWithObjects` fails
without the patch. In lit,
`TestAdoptingAGitRemoteStartsGitProcessesThatDoNotGrowWithItsObjectCount` in
`cmd/lit` fails without it: the adopt's `cat-file -s` grows with the remote.

**Retire it when** upstream's git blobstore answers sizes and types without a
git per object, writes a commit's index in one process, and never lets an
older head undo a newer one in its cache, and the `require` line moves past
that change. Dropping it without that brings back a pull whose git processes
grow with the remote's object count.

#### Patch 22 — an embedder can keep a database's git remote cache repos outside its root

`go/libraries/doltcore/dbfactory/git_remote.go`,
`go/libraries/doltcore/env/remotes.go`,
`go/libraries/doltcore/sqle/database_provider.go`,
`go/cmd/dolt/commands/engine/sqlengine.go`, plus
`go/libraries/doltcore/env/remotes_git_cache_test.go` and
`go/libraries/doltcore/sqle/git_cache_base_test.go` (new files, not
upstream's).

Git refuses a GIT_DIR longer than PATH_MAX-40, 220 characters on Git for
Windows. Upstream's engine keeps a database's git remote cache repos at
`<root>/.dolt/git-remote-cache/<64 hex>/repo.git`, so from a database a few
directories deep no git remote opens on Windows. Upstream's dbfactory takes
the directory as `GitCacheRootParam` (`git_cache_root`) and uses it as given —
`<git_cache_root>/<sha256(url|ref)>/repo.git`, with spools in
`<git_cache_root>/spools` — but nothing above dbfactory lets an embedder name
it.

- `engine.SqlEngineConfig.GitCacheBaseFor` names the cache directory for a
  database's root and reaches `DoltDatabaseProvider.SetGitCacheBaseFor`.
- The provider's git dialer (`remoteDialerWithGitCacheRoot`) implements
  `dbfactory.GitCacheBaseProvider`, and `env.Remote` passes the base it names
  as `GitCacheRootParam`. Unset, Dolt behaves as upstream.

lit keeps every store's mirrors in its base under the mirror root,
`<user cache dir>/lit/m/<16 hex>/` (`internal/store/mirrorbase.go`), naming it
through the driver's `Config.GitCacheBaseFor`, and, where it opens a remote
itself, through the dialer it hands `env.Remote.DBFactoryParams`, which passes
the base as `GitCacheRootParam` (`remoteDialer` in
`internal/store/remotecache.go`). lit does not build without the patch;
`TestASyncFromADeepRepositoryKeepsItsMirrorUnderTheMirrorRoot` in
`internal/store` checks where the mirror lands.

**Retire it when** upstream lets an embedder place a database's git remote
cache repos outside its root through the engine, and the `require` line moves
past that change. Dropping it without that puts the mirrors back inside the
repository, where sync fails on Windows from any repository a few directories
deep.

#### Patch 23 — an embedder can open git remotes that push no info branch

`go/libraries/doltcore/dbfactory/git_remote.go`,
`go/store/blobstore/git_blobstore.go`, `go/libraries/doltcore/env/remotes.go`,
`go/libraries/doltcore/sqle/database_provider.go`,
`go/cmd/dolt/commands/engine/sqlengine.go`, plus
`go/libraries/doltcore/dbfactory/git_remote_info_branch_test.go` (a new file,
not upstream's) and a test in `go/libraries/doltcore/sqle/git_cache_base_test.go`.

Upstream's GitBlobstore force-pushes a visible branch, `__dolt_remote_info__`
holding a `DOLT_REMOTE.md`, after every write. lit's remote is its users' own
repository, where a branch nobody asked for is noise.

- `dbfactory.DisableGitRemoteInfoBranchParam` opens a git remote with no info
  branch. The factory is the one place the info branch is resolved
  (`gitRemoteOptions`), and `GitBlobstore` takes `InfoBranch` as given, since
  re-resolving `DOLT_REMOTE_INFO_BRANCH` there would override an embedder's
  empty one.
- The engine route: `engine.SqlEngineConfig.DisableGitRemoteInfoBranch` →
  the provider's `SetDisableGitRemoteInfoBranch` → the dialer's
  `GitRemoteInfoBranchDisabled()` (`dbfactory.GitRemoteInfoBranchDisabler`) →
  `env.Remote.DBFactoryParams`.

lit turns it on through one value, `remoteDialer` in
`internal/store/remotecache.go`: it sets the driver's
`Config.DisableGitRemoteInfoBranch` for every engine lit opens, and is the
dialer `env.Remote.DBFactoryParams` reads for every remote lit opens itself.

**Retire it when** upstream lets an embedder open a git remote without its
info branch, and the `require` line moves past that change. Dropping it without
that pushes a Dolt branch into every user's repository on every sync.

#### Patch 24 — a git remote lives as long as its holds

`go/libraries/doltcore/dbfactory/git_remote.go`,
`go/store/blobstore/git_blobstore.go`, `go/store/nbs/store.go`,
`go/libraries/doltcore/sqle/database_provider.go`,
`go/libraries/doltcore/sqle/read_replica_database.go`,
`go/cmd/dolt/commands/engine/sqlengine.go`, `go/cmd/dolt/commands/clone.go`,
plus `go/libraries/doltcore/dbfactory/git_remote_holds_test.go`,
`go/libraries/doltcore/dbfactory/git_remote_init_lock_test.go`,
`go/libraries/doltcore/sqle/git_remote_holds_test.go`,
`go/libraries/doltcore/sqle/git_remote_drop_test.go` and
`go/store/nbs/git_store_abandon_test.go` (new files, not upstream's), and a test
in `go/libraries/doltcore/dbfactory/git_remote_test.go`.

Upstream keeps one store per git remote cache repo for the whole process, and
tears every one of them down at once with `TeardownGitRemotes`: one engine's
close tears down the remotes another engine in the same process is still
using, and nothing tears down a remote whose last user is gone. lit opens and
closes several engines in one process.

- `dbfactory` keeps a process-wide `gitRemoteStore` per cache key, and every
  open takes a `gitRemoteHold` on it. The last release tears the store down
  under the cache repo's `init.lock` (`withInitLock`), and an open that missed
  the cache checks it again under the same lock, so an open never builds a
  second store beside one being torn down. `TeardownGitRemotes` does not exist
  on the fork.
- `DoltDatabaseProvider` holds each git remote it opens until its `Teardown`,
  which, like its `Close`, returns what it failed on. The provider tells a git
  remote from another by Patch 8's `ErrNotGitRemote`. `DROP DATABASE` releases
  the provider's holds on the remotes cached under the dropped root
  (`releaseGitRemotesUnderRoot`) and closes what else holds them
  (`CloseGitRemotesUnderRoot`).
- `SqlEngine.Close` joins the provider's teardown and close errors into its
  own; the CLI clone fails on a teardown error; `ReadReplicaDatabase.Close`
  logs one.
- `abandonGitBlobstore` (`nbs/store.go`) tears down a git store whose build
  fails, so a cancelled open leaves no instance refs.
- `GitBlobstoreOptions.Now` is an injected clock for the read dedup window,
  which `TestGitRemoteFactory_TwoClientsDistinctCacheDirsRoundtrip` moves
  instead of sleeping.

**Retire it when** upstream ties a git remote's store to the opens that use it,
tearing it down when the last one releases it and not before, and the
`require` line moves past that change. Dropping it without that brings back
one engine's close tearing down a remote another engine is pushing through.

#### Patch 25 — a forced push adds no working set to a destination that ignores them

`go/libraries/doltcore/doltdb/doltdb.go`, plus
`TestForcedPushAddsNoWorkingSetToADestinationThatIgnoresThem` in
`go/libraries/doltcore/env/actions/push_lease_test.go`.

Upstream's `SetHead` creates a branch's working set when the destination has
none (for a sql-server receiving pushes through remotesapi), and a forced or
leased push always passes it the working-set path, so every forced push to a
git or file remote plants `workingSets/heads/<branch>`. lit's remote GC, and
every released lit's, refuses to drop a dataset it does not recognize, so that
working set stops the GC of every remote a forced push reached.
`doltdb.SetHeadAndWorkingSetToCommit` passes the working-set path only when the
destination asserts working sets on push (`chunks.GetPushConcurrencyControl`),
the rule `FastForwardWithWorkspaceCheck` already follows.

**Retire it when** upstream's forced push leaves a destination's working sets
alone where the destination does not assert them, and the `require` line moves
past that change. Dropping it without that puts a working set on every remote
a re-root force-pushes to, and every lit's remote GC refuses that remote.

#### Patch 26 — an embedder can cut a copied journal's tail as a writable open would

`go/store/nbs/journal_record.go`, plus `TestCutJournalTail` in
`go/store/nbs/journal_record_test.go`.

On Linux the journal writer pads 4 MiB of zeros past its last record while
it holds the file (`journalPadBufferSize`), and cuts them only at close or at
the next writable open. lit takes a recovery snapshot under the live store's
journal lock, so every snapshot's journal carried up to 4 MiB of zeros that
restoring never needs, counted against the store's size ceiling.
`nbs.CutJournalTail(ctx, nomsDir, store)` exports the cut a writable open
makes (`processJournalRecords` with `tryTruncate`): the padding or a torn tail
goes, and a tail that still parses as records is refused with
`ErrJournalDataLoss` and kept. It opens the journal in `nomsDir` and reports
what the records raise (the recovered warnings and `ErrJournalDataLoss`'s
journal path) under `store`, the chunk store `nomsDir` copies.
`dbsnapshot.Take` calls it on every chunk store in the copy, naming the live
store, so lit reads neither the journal's file name nor its record format,
and no warning names a copy the snapshot's rename retires.

**Retire it when** upstream exports a way to cut a journal file after its
last record, and the `require` line moves past it. Dropping it without that
leaves lit no way to cut the padding but to parse the record format itself.

#### Patch 27 — a manifest names a root only after the journal's chunk records are on disk

`go/store/nbs/journal.go`, `go/store/nbs/journal_writer.go`, plus
`go/store/nbs/journal_root_test.go`, the `EmptyJournal` case of
`TestChunkJournalBootstrapMissingRootRecord` in `go/store/nbs/journal_test.go`,
and `TestJournalWriterCloseReleasesTheFileWhenItsFlushFails` in
`go/store/nbs/journal_writer_test.go`.

`Update` wrote the manifest naming a commit's root before `commitRootHash` wrote
out the journal's buffered chunk records. A new store's first commit, killed
between the two, left a manifest naming the journal and a root no file held.
The open of that journal, which holds no root record, served the root, a
writable one recorded it, and every open after failed "root hash doesn't
exist".

- `flushToBackingManifest`, the path by which the journal writes every manifest
  that can name a root its records hold, first syncs the journal's chunk records
  (`journalWriter.syncChunks`), whatever this process wrote: a tail an earlier
  process wrote and was killed before syncing is no more durable than a record
  buffered here. `Close` writes the manifest before it closes the writer, so its
  write takes the same path. The writer's own `Close` closes its files when its
  flush fails, so a failed manifest write leaves no descriptor open.
- `requireManifestRootHeld` runs before an open serves the root of a manifest
  naming the journal, for a journal holding no root record, records it into a
  journal it creates, or, read-only, reports the journal file missing; a missing
  file holds no chunk. The root's chunk must be among the journal's records or
  in a table file the manifest names; otherwise the open fails with
  `ErrManifestRootNotHeld`, naming the journal and the root, writable or
  read-only. lit gives it the reason `store_root_missing`, exit 7, whose
  remediation names `lit snapshots restore` rather than a retry. A manifest
  naming no journal, a `DOLT_GC`'s, keeps its root in table files, of an older
  generation after `newgen-to-oldgen`, and is served.
- The open reads the manifest before the journal, so a reader that sees a
  manifest's root finds the chunks the writer synced before writing it.
- A writable open of a journal holding no root record reports once through the
  store's warnings callback; lit puts it on the command event
  (`dolt.journal_warnings`, Patch 16). A read-only open reports nothing: a live
  writer's first commit shows it the same shape.
- `bootstrapJournal` writes no index batch for a journal holding no root record,
  since a batch ends at one.

lit builds every database in staging and installs it by rename, so a first
commit lit kills never reaches its database path; the shape lit meets is the
`DOLT_GC` one. The tests copy the files a kill leaves, which reads the page
cache, so the syncs themselves are untested, and none has run against a real
power cut.

**Retire it when** upstream writes the journal's chunk records before a
manifest names their root and refuses a manifest root that a journal the
manifest names does not hold, and the `require` line moves past that change.
Dropping it without that brings back a store a killed first commit leaves
unopenable.

### promptctl/go-mysql-server

The `lit` branch is upstream `7d4864597635` plus the commits that carry the
patch below and the fork's `README.lit-fork.md`.

#### Patch 1 — replace `hashicorp/golang-lru` with `promptctl/primitives/lruany`

`sql/cache.go`, the module's sole importer of `github.com/hashicorp/golang-lru`
(MPL-2.0) and the single file that would put a second MPL coordinate into the
`lit` binary. The replacement carries the same method set, so the patch is the
import line, the `NOTICE` comment, and one deliberate behavioral change: both
`lru.New` call sites discard the constructor's error, which surfaces as a
panic at construction — at the call that owns the bad size — instead of a
failure at first use, far from its cause.

**Retire it never** — same standing as dolt's Patch 2 above.

## Apache-2.0 obligations

Both upstreams are Apache-2.0, and forking them puts `lit` under obligations it
would not otherwise owe. Section 4 of that license asks for four things when you
distribute a derivative work:

- **4(a), a copy of the license.** Each fork keeps upstream's `LICENSE` byte for
  byte. Release builds additionally bundle it into `THIRD_PARTY_LICENSES`, which
  `tools/licenses` generates from the linked module set.
- **4(b), prominent notice on modified files.** Every file a fork changes carries
  a `NOTICE` comment directly under its upstream copyright header, naming the
  modification and pointing, through the fork's `README.lit-fork.md`, at this
  ledger. Files a fork *adds* carry the same pointer, so a reader can tell fork
  code from upstream code without a diff.
- **4(c), retained attribution.** Upstream copyright headers are never edited,
  only appended to.
- **4(d), the NOTICE file.** **Neither upstream ships one.** Verified at the
  pinned base commits, `92f19680c734` of `dolthub/dolt` and `7d4864597635` of
  `dolthub/go-mysql-server`: both repository roots carry `LICENSE` and no
  `NOTICE`. There is therefore nothing to propagate. If an upstream merge pulls
  in a `NOTICE` file, 4(d) starts applying and it must travel with our
  distribution.

One consequence to know before you read a generated artifact: because `go.mod`
still `require`s the upstream coordinate, `tools/licenses` attributes these
modules to `github.com/dolthub/…` while reading their license text out of a
`promptctl/…` directory. Each component therefore keeps its upstream identity —
name, version and purl — in every artifact, and **declares the substitution
alongside it**. That split is deliberate: the identity answers *what does `lit`
depend on*, which is what `go.mod` says and what every advisory feed matches a
purl against, while the substitution answers *what did `lit` actually compile*.
Renaming the component to the fork would collapse the two questions into one
wrong answer and orphan the coordinate every vulnerability scanner keys on.

Where each artifact says it:

- **`SBOM.cdx.json`** — the component carries a CycloneDX `pedigree`. For the
  two forks that is a `pedigree.descendants` entry naming
  `github.com/promptctl/…` with its own version and a resolvable purl, plus
  `pedigree.notes` saying in words that the compiled code came from that fork
  and not from the component's own purl. The vendored driver is the other shape:
  `replace github.com/dolthub/driver/v2 => ./internal/vendor/dolthub-driver` has
  no published coordinate, so it gets notes naming the directory and stating why
  no component is recorded beside it — an unexplained empty list reads as an
  omission, which is the opposite of the truth.

  The fork goes under `descendants`, **not** `ancestors`, and the difference is
  a true statement against a false one. CycloneDX defines descendants as the
  forks of a component, which `promptctl/dolt` is with respect to
  `dolthub/dolt`. Filing it under `ancestors` — "the component this one was
  derived from" — would assert that `dolthub/dolt` derives from our fork,
  reversing the real genealogy inside a structured field that machines read
  without the notes beside it.
- **`LICENSE-REPORT.md`** — a `Source` column on every row. It reads `-` for
  every component built from its own named source, and names the substitute
  otherwise. Three of the rows name a substitute. (Deliberately not "the
  module the first column names": four rows are native C libraries whose first
  column is a bare name like `icu`, naming no module at all.)
- **`THIRD_PARTY_LICENSES`** — a `Source:` line directly under the module header
  of each substituted section. This is the file that legally accompanies the
  binary and it has no index, so a recipient has nothing but the section itself
  to consult.

`go run ./tools/licenses -graph` prints the same fact under `MODULES WHOSE
SOURCE COMES FROM SOMEWHERE OTHER THAN THE COORDINATE NAMING THEM`.

The license those artifacts report is correct either way — both forks are
Apache-2.0 at both ends. What the substitution adds is the fact that the source
is patched.

## Moving a fork onto a newer upstream

Do this in the fork, not here. Dolt is the example; go-mysql-server is identical
with its own URLs.

The fork's `lit` branch takes upstream by **merging** it, never by rebasing onto
it. The merge's upstream parent is the commit `go.mod` will require, so
`git diff <that commit>..lit` stays a complete answer to what the fork changes,
and `lit`'s history is never rewritten under a released pin.

```sh
git clone git@github.com:promptctl/dolt.git && cd dolt
git remote add upstream https://github.com/dolthub/dolt.git
git fetch upstream
git checkout -b merge-upstream origin/lit
git merge <new-upstream-commit>           # the commit you intend to require
git push origin merge-upstream            # PR into lit, landed as a merge commit
```

A fork patch lands the same way as any change: a pull request into `lit`,
rebase-merged, so each patch commit sits on `lit` as written.

When you resolve conflicts, keep the `NOTICE` comments — they are a license
obligation, not commentary, and a conflict resolution that takes upstream's
side of a header silently drops one. Then, back in this repository, point the
`require` line at the upstream commit the merge took and the `replace` at the
fork's new head:

```sh
go get github.com/dolthub/dolt/go@<new-upstream-commit>
go mod edit -replace=github.com/dolthub/dolt/go=github.com/promptctl/dolt/go@<new-fork-sha>
go mod tidy
```

`go mod tidy` rewrites the raw SHAs into pseudo-versions. Then move the
vendored driver's mirror of the fork replaces
(`internal/vendor/dolthub-driver/go.mod`) to the same pins and run
`go mod tidy` there; `TestVendoredDriverMirrorsForkReplaces` fails until you
do. A go-mysql-server pin that moved also moves the fork's own `go.mod` replace
(Patch 2). Finally, update this file: both pin tables, the `git diff` snippet,
and every patch whose retirement condition the move just met.
`TestForkLedgerQuotesEveryCurrentPin` fails until you do, so this is not a step
you can forget.

**Watch the go-mysql-server line while you move Dolt.** `lit` requires that
module only *indirectly*, and the `replace` names no old version, so the two can
come apart without anyone editing go.mod: a Dolt that wants a newer
go-mysql-server makes `go mod tidy` raise the require line on its own, while the
`replace` goes on substituting fork source built from the commit the fork branch
really holds. go.mod would then name an upstream commit the fork has never
seen, and the `git diff` above would return upstream churn tangled with lit's
patches. The same test catches it. The fix is to merge the commit go.mod now
names into the go-mysql-server fork — not to edit the table to match.

## Proving a move did not restore a copyleft import

```sh
go run ./tools/licenses -check
```

This classifies every module linked into `./cmd/lit` and exits non-zero on any
license outside `tools/licenses/policy.json`'s `allowed_licenses`. A merge that
reinstates an import the fork had removed brings that module's license back into
the linked set, and the gate fails on it. You do not have to remember to run it:
the same policy is asserted by `TestDependencyLicensesArePermitted`, which
`go test ./...` picks up on every merge, and `-check` itself runs again in
`release-validate`.

A green `-check` says the whole thing it appears to say: **every module
linked into the binary is under a permissive license, and every one of them was
identified.** Both halves took work to earn, and the first rests on an empty
array rather than on a rule. `module_exceptions` is empty, and
`TestLoadPolicyEmbedded` pins it staying empty, so no linked module is excused
by anything — and note that an exception is the one accept shape carrying no
permissiveness rule at all, deliberately, since naming a license the allowlist
refuses is the only reason to write one. So re-opening that array does not
merely add a row: it weakens this paragraph, which is a second reason it is the
owner's call. `allowed_licenses` names ten permissive licenses and nothing
else — nine that linked components actually carry, plus
`Apache-2.0 WITH LLVM-exception`, which nothing carries bare and which is there
only because compiler-rt's expression names it as an arm. No copyleft license
sits in the list for the gate to wave through, and one cannot be added quietly,
since the parse refuses an entry the license classifier types as restricted,
reciprocal or forbidden. And the classifier's `Unknown` verdict is a hard
failure with no route around it: not an allowlist entry, not an exception. A
policy naming it is refused at the parse, and every ruling refuses it again
regardless of what the policy says, so the guarantee does not depend on the
file having been read through the parse. A module whose license nobody can
read fails this gate, which is the row it would be easiest to talk past.

Read it as narrowly as it is written, though, on both axes.

`-check` rules on each linked module's own license grant — the file a
coordinate scanner reports. A copyleft text sitting deeper inside a linked
module's tree is a different question, and `-graph` below is where it gets
answered.

And it rules on the linked set of **the platform it runs on**. `go list -deps`
resolves a platform-dependent set, so "every module linked into the binary" is
a claim about *a* binary: linux/amd64 links 156 components where darwin links
155 (`github.com/klauspost/cpuid/v2`). CI runs Linux, which is the platform the
release artifacts are built for — but a merge that reinstates an import behind
a build tag for a third platform is not covered by a green run on either of
these two.

To check another platform, build the tool natively and then set the target on
the run — and set `CGO_ENABLED` with it:

```sh
go build -o /tmp/lic ./tools/licenses
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 /tmp/lic -check -pkg ./cmd/lit
```

Both halves matter. `GOOS=linux go run ./tools/licenses` cross-*builds* the
tool and dies with `exec format error`, because the tool takes its target from
the environment rather than a flag. And cross-compiling defaults `CGO_ENABLED`
to 0, which resolves a module set that is neither platform's — it drops
`github.com/dolthub/go-icu-regex`, which darwin links, and adds
`github.com/klauspost/cpuid/v2`, which darwin does not — and then prints a
green line with a component count that happens to match darwin's exactly. A
verification step whose whole purpose is catching a reinstated import must not
have a mode that quietly gates the wrong set.

What `-check` does *not* cover is anything outside the linked set: a copyleft
module that sits in the module graph without being linked passes. `go run
./tools/licenses -graph` is the wider audit over everything `go list -m all`
resolves, and it reports rather than gates; every non-permissive row it finds
is explained in [LICENSE-NOTES.md](LICENSE-NOTES.md).

It does cover more than Go modules, which is easy to assume otherwise: the four
native C libraries cgo static-links (ICU, zstd, musl, compiler-rt) are invisible
to `go list -deps`, so `tools/licenses/native.go` carries them as a curated
inventory and `-check` gates them alongside the modules. The component count it
reports is that combined set — linked modules plus the four native libraries —
so it moves whenever a dependency enters or leaves the link closure.

## Verifying a fork change end to end

```sh
just build && just test          # cgo; on macOS needs keg-only icu4c and zstd
go run ./tools/licenses -check
grep -n "dolthub/dolt/go\|dolthub/go-mysql-server" go.mod
```

The last command should show the `require` lines still naming upstream and the
`replace` lines naming `promptctl` — that pairing is the invariant at the top of
this file, and it is what keeps `git diff <require-commit>..lit` a complete
answer.
