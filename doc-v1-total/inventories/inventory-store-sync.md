# Behavioral inventory: sync / merge / migration / compaction / backup machinery

Repo: `/Users/bmf/code/links-issue-tracker`. Derived entirely from Go/SQL source and `_test.go` files. Every claim carries a `file:line` citation. Paths are absolute.

---

## PART 1 — Sync entry points (`internal/store/sync.go`)

### 1.1 `OpenSync` — the sync-capable store open

`OpenSync(ctx, doltRootDir, workspaceID) (*Store, error)` at `/Users/bmf/code/links-issue-tracker/internal/store/sync.go`. Exact sequence:

1. `validateOpenArgs(doltRootDir, workspaceID)` — shared argument-validation boundary (`sync.go`).
2. `acquireWorkspaceShared(ctx, doltRootDir)` (`sync.go`) — workspace shared lock acquired **before** database bootstrap. On any later failure the release is invoked and its error joined onto the returned error (`sync.go`).
3. `requireNoPendingAdopt(doltRootDir)` (`sync.go`) — refuses if an adopt marker is present while the workspace lock is held.
4. `ensureDoltDatabase(ctx, doltRootDir, workspaceID)` (`sync.go`) — same initializer `store.Open` uses.
5. `openStoreConnection(ctx, doltRootDir, workspaceID, engineWrite)` (`sync.go`) — eager write engine open; waits on Dolt's journal lock bounded by the run's `Deadlines.HolderWait()`, and records itself as the lock's holder for the engine's life.
6. `s.releaseWorkspaceLock = release` (`sync.go`).
7. `assessOperability(ctx)`, then `refuseUnwritable(ctx, op)` (`schema_operability.go`): the refusal the migrating open makes, with no migration; `s.migrated` is `Migrated{Bootstrap, SchemaAhead: op.schemaAhead()}`.
8. Branch normalization, when step 7 succeeded: `masterRenameSource(ctx, s.db)` is read lock-free; only when it returns a non-empty source is `ensureMasterDefaultBranch` run inside `s.withCommitLock` (`sync.go`). A read-only OpenSync therefore takes no commit lock.
9. On error in step 7 or 8: `wrapEngineOpenError(err, doltRootDir)`, then `s.closeEngine()` (retires the LOCK holder record once, closes the engine, normalizes `context.Canceled` on the close alone) whose error is joined; `s.releaseWorkspaceLock` is set to nil (`sync.go`).

`Deadlines.HolderWait()` (`internal/deadline/deadline.go`) is the connector's `holdWait` wait, read off the store's `s.env.Deadlines()`: 2.3s under `deadline.Shipped()`. It is derived from the longest routine hold on the live store: `HoldCeiling()` 1.5s shipped (= `MirrorHold()`, `mirrorHoldBudget` 1s shipped, + `mirrorHoldCancelLag` 500ms) + `coResidentWaitHeadroom` 800ms (8 × `deadline.LockPollInterval` 100ms). The wait counts from the last new holder record to appear under the lock (`holdWait`, `lock_holder.go`), so a queue of short holders is waited out and a holder standing still for the wait fails the contender naming it; the explicit push, which still holds the store across the network, is such a holder, and so is the automatic receive's landing of a fetch that brought much more than the usual few commits. The push the mirror runs from its clone has a separate chain (`internal/deadline/deadline.go`): `mirrorPushObservedTail` 20s × `mirrorPushStallFactor` 2 = `mirrorPushDeadline` 40s, the shipped `MirrorPush()`; a push it cuts takes up to about 21s more to unwind (measured, in `mirrorPushDeadline`'s comment), and no store wait is derived from it.

### 1.2 Remote management

- `SyncListRemotes` (`sync.go`): `SELECT name, url FROM dolt_remotes ORDER BY name`. Returns `[]storage.SyncRemote` (never nil — initialized to `[]` at `sync.go`). Errors: `"list dolt remotes: %w"`, `"scan dolt remote: %w"`, `"iterate dolt remotes: %w"`.
- Every store method that hands a remote's name to Dolt takes a `storage.RemoteName`, which only `storage.ParseRemoteName` builds (`storage/remote_name.go`); the parse refuses a name holding any of `InvalidRemoteNameCharacters`, Dolt's own set (`TestRemoteNameCharactersAreDolts` holds the copy to Dolt's), naming the character. `SyncRemoveRemote` alone takes any name Dolt holds. The fork-point functions take a `refOwner` (`fork_point.go`): the first `/` segment of a remote's name, which is how Dolt reads a tracking ref's remote, so every ref under `remotes/<owner>/` and `lit-fork-point/<owner>/` has one owner.
- `SyncAddRemote(ctx, name, url)` (`sync.go`): requires the url via `requireSyncArg` (`sync.go`), then under `runSyncMutation` calls `CALL DOLT_REMOTE(?, ?, ?)` with `"add", name, url` (`sync.go`). Error: `"add dolt remote %q: %w"`.
- `SyncRemoveRemote(ctx, name)` (`sync.go`): removes any remote Dolt holds, a name `DOLT_CLONE --remote` once took unchecked (`team/origin`, `upstream.old`) included. Its owner is `ownerOfHeld(name)`, the first `/` segment, empty for a name like `/x`, off whose refs Dolt reads no remote (`TestRefOwnerIsDoltsRemote` holds it to Dolt's `ref.RemoteRef`). When `dolt_remotes` holds no remote other than `name` named the owner, `dropForkPoints(owner, nil)` (§1.5d), its records appended to the store's `forkPoints`, and `dropTrackingRefs(owner)` (`DOLT_BRANCH -D -r <owner>/<branch>` for each ref under `remotes/<owner>/`, returning the count) run; then, only while `dolt_remotes` holds `name`, `CALL DOLT_REMOTE(?, ?)` with `"remove", name` (`sync.go`) — the remove last, and only while held, so an attempt retried after its remove landed, or a second reconcile planned before it, finds the removal done. Every attempt appends a `storage.RemoteRemovalRecord` to the store's `removals`, which `RemoteRemovals()` returns. So removing `origin` takes origin's refs, `team/origin` alone takes team's, and `a/b` beside `a` takes none: they are `a`'s branches `b/*`, left until `a`'s next fetch prunes them. Error `"remove dolt remote %q: %w"`.
- `SyncSetRemoteURL(ctx, name, url)` (`sync.go`): both args via `requireSyncArg`, then in one `runSyncMutation` `CALL DOLT_REMOTE` with `"remove", name` when `dolt_remotes` holds the name — so an attempt retried after its remove landed goes on — and with `"add", name, url` (Dolt has no set-url). Errors add `"re-point dolt remote %q: read it: %w"`. The fork points stay; the next fetch brings the tracking refs back before it drops orphaned fork points. Errors `"re-point dolt remote %q: remove: %w"`, `"re-point dolt remote %q: add %s: %w"`. The CLI's git-remote sync calls it for a remote whose URL changed (`internal/cli/sync.go`).
- `SyncFetch(ctx, remote)` (`sync.go`): args are always `["--prune", remote]`. Inside one `runSyncMutation`, each attempt runs `recordForkPoints` (§1.5d) and appends its records to the store's `forkPoints`, then `CALL DOLT_FETCH(...)` under `runRemoteIO`, then lists the owner's tracking refs and runs `dropForkPoints` keeping them (§1.5d), its records appended likewise; every tracking ref the first attempt listed (`trackingRefs`), before any fetch ran, that the last attempt's listing after its fetch lacks (`prunedRefs`) is appended to the store's `pruned` once the mutation ends, so an attempt retried after a fetch that landed still reports its prune, as a `storage.PrunedRef{Remote, Branch, Head}` read by `PrunedRefs()` and reported at session close as `fetch.pruned`. Error `"fetch remote %q: %w"`.
- Test: `TestSyncRemoteLifecycle` (`sync_test.go`), `TestSyncRemoteValidation` (`sync_test.go`).

`requireSyncArg(field, value)` (`sync.go`) trims whitespace and errors `"%s is required"` when the trimmed value is empty.

### 1.3 `GitBackedRemoteURL` — git remote → Dolt transport URL

`GitBackedRemoteURL(raw string) string` at `sync.go`:
1. Trim; empty input returns `""` (`sync.go`).
2. Try `doltenv.NormalizeGitRemoteUrl(trimmed)`; on `ok && err == nil` return the normalized value (`sync.go`).
3. Otherwise append a synthetic `".git"`, re-run the normalizer, and on success return the result with a trailing `".git"` stripped via `strings.TrimSuffix` (`sync.go`).
4. Otherwise return the trimmed input unchanged (`sync.go`).

Tests: `TestGitBackedRemoteURL` (`sync_test.go`), `TestGitBackedRemoteURLIsIdempotent` (`sync_test.go`), `TestGitBackedRemoteURLRoundTripsThroughDolt` (`sync_test.go`).

### 1.4 Freshness (`SyncFreshness`) — the divergence classifier

`SyncFreshness(ctx, remote, branch) (storage.SyncFreshness, error)` at `sync.go`. Pure local read; never touches the network.

1. Both args required (`sync.go`).
2. Tracking ref string is `fmt.Sprintf("remotes/%s/%s", remote, branch)` (`sync.go`).
3. Existence probe: `SELECT COUNT(*) FROM dolt_remote_branches WHERE name = ?` (`sync.go`). Count 0 → return with `Synced=false`, `Ahead=0`, `Behind=0`, `OldestDivergedUnix=0` — the never-synced state; the range queries are **not** run (`sync.go`).
4. `Synced = true`; read `SELECT ACTIVE_BRANCH()` (`sync.go`).
5. `readDoltHead` → local head, `commitHashOfRef(trackingRef)` → remote head; `Base = reconcileBase(remote, branch, localHead, remoteHead)` (§1.5d).
6. `ahead = commitRangeStats(localBranch, trackingRef[, Base.Commit])` — the base excluded when `Base.Found()`, so ahead is the folded chain the reconcile replays; `behind = commitRangeStats(trackingRef, localBranch)` (`sync.go`). Errors wrapped `"summarize commits ahead of %q: %w"` / `"summarize commits behind %q: %w"`.
7. `OldestDivergedUnix` is populated **only** when `State()` is `diverged`, as `earlierValidUnix(aheadOldest, behindOldest)` (`sync.go`). Ahead-only or behind-only leaves it 0.

`State()` (`internal/storage/sync.go`) is `behind` for `ahead == 0` only when `Base.Source` is not `fork_point`: heads that share no commit cannot fast-forward, so a fork-point base with nothing to replay is `diverged`. `Base` is not serialized.

`commitRangeStats(head, excluded...)` (`sync.go`) runs `SELECT COUNT(*), UNIX_TIMESTAMP(MIN(date)) FROM dolt_log(?, ^?...)` — `foldedChainQuery`'s spelling, every revision bound (`sync.go`). The timestamp is scanned as `sql.NullString` because the driver renders `UNIX_TIMESTAMP` of a Datetime3 column as a fractional decimal string (`sync.go`), then parsed by `parseUnixSeconds`.

`parseUnixSeconds(raw sql.NullString) (sql.NullInt64, error)` (`sync.go`): invalid/blank → `{}, nil`; `strconv.ParseFloat` failure → error (wrapped by caller as `"parse oldest commit time %q: %w"`, `sync.go`); otherwise `int64(secs)` — sub-second truncated. Test `TestParseUnixSeconds` (`sync_helpers_test.go`).

`earlierValidUnix(a, b sql.NullInt64) int64` (`sync.go`): both valid → min; one valid → that one; neither → 0. Test `TestEarlierValidUnix` (`sync_helpers_test.go`).

**State mapping** — `storage.SyncFreshness.State()` at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`:
- `!Synced` → `SyncNeverSynced` (`"never_synced"`)
- `Ahead==0 && Behind==0` → `SyncUpToDate` (`"up_to_date"`)
- `Behind==0` → `SyncAhead` (`"ahead"`)
- `Ahead==0` → `SyncBehind` (`"behind"`)
- else → `SyncDiverged` (`"diverged"`)

Constants at `storage/sync.go`. Test `TestSyncFreshnessStateClassification` (`sync_test.go`); `TestSyncFreshnessTracksAheadBehindAgainstRemote` (`sync_test.go`); `TestSyncFreshnessRequiresBranch` (`sync_test.go`).

### 1.5 `SyncReceive` — fetch + fast-forward only

`SyncReceive(ctx, remote, branch)` at `sync.go`. Both args required (`requireSyncArg`). Then, as separate holds:
1. `SyncFetch(remote)` — `recordForkPoints`, then `CALL DOLT_FETCH('--prune', ?)` under `runRemoteIO`, inside its own `runSyncMutation` (`sync.go`). Error `"fetch remote %q: %w"`.
2. `SyncSettleReceived(remote, branch)`: `followRemoteReRoot(..., SyncEntryReceive)` (§1.5c), then `settleReceived`, which runs `settleReceivedWithinLock` inside `runSyncMutation` (commit lock + GC retry; it joins a commit lock the caller already holds). On success `settleReceived` writes `settled.last` (`writeSettledLast`, `receive_episode.go`), its only writer; a write failure leaves the result and a nil error standing and prints `lit: the settle landed and stands, but this checkout's record of it (settled.last) was not written: <err>` to stderr. Every settle appends one `storage.SettledLastWrite` (`Err` empty when the record was written) to the engine's `SettledLastWrites()`. `settleReceivedWithinLock` (`sync.go`) is one `SyncFreshness` read; `Ahead`, `Behind`, `OldestDivergedUnix` are copied onto the result (`sync.go`).
3. Switch on `fresh.State()` (`sync.go`):
   - `SyncBehind` → `resetHardToRef(remotes/<remote>/<branch>)`, a reset rather than a `--ff-only` merge because behind includes a fork-point base whose heads share no commit; state `SyncReceiveFastForwarded`.
   - `SyncDiverged` → state `SyncReceiveDiverged`, **no merge performed**.
   - `SyncAhead` → `SyncReceiveAhead`.
   - `SyncNeverSynced` → `SyncReceiveNeverSynced`.
   - `SyncUpToDate` → `SyncReceiveUpToDate`.
   - any other state → error `"sync receive: unhandled freshness state %q"`.

Fast-forward is the only local-data-touching outcome. State constants and their string values at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`: `"up_to_date"`, `"fast_forwarded"`, `"ahead"`, `"diverged"`, `"never_synced"`. Test: `TestSyncReceiveFastForwardsWhenBehindAndDefersDivergence` (`sync_test.go`).

### 1.5a `LandFetchedHead` — a clone's fetch carried to the live store

`LandFetchedHead(ctx, env, stderr, doltRootDir, clone TakenClone, remote, branch, pruned) (LandedFetch, error)` at `fetched_head.go`; no network, no SQL engine. `clone` is `ReadTakenClone(ctx, cloneRootDir)` (`fetched_head.go`), read from the clone before any session opened on it: the clone's root and every tracking ref it held (`VisitRefsOfType` over `RemoteRefType`), which, the clone being a file copy taken under the take's hold, are the live store's as of the take (error `"read the tracking refs of the clone at %s as taken: %w"`). `pruned` is the clone session's `PrunedRefs()`. `LandedFetch` carries `Record` (`FetchedHeadRecord`: `moved` / `unchanged` / `absent` / `superseded`; `LandsTheFetch()` is false for `superseded` alone), `ForkPoints` (what it did to the tracking ref's fork point, as `storage.ForkPointRecord`s: one, or none when the live store holds no tracking ref), `Pruned` (the tracking refs it deleted), `ForkPointsDropped` (the fork points it deleted) and `Held`, the landing's work under the hold. Opens the clone's chunk store (`openCloneChunkStore` → `openStoreCopy`: journal on, singleton cache off, no lock wait; it reads the copy's branches at the open, which reaches the root chunk; error `"open the chunk store copied to %s: %w"`, with a journal that lost its manifest's root as `StoreRootMissingError`) and reads its `refs/remotes/<remote>/<branch>` (`readRefHead`), the fetched head. Then keeps of `pruned` only `remote`'s refs the clone does not hold (`clonePrunes`): a later fetch in the clone's session that brought a branch back undid its prune. Before any hold, `planRemoteCacheLanding` lists the cache keys in the clone's mirror base (`MirrorBase(mirrorRoot, clone.root)`) against the live store's (`mirrorBaseOf(mirrorRoot, root)`): a cache key the live store lacks is planned as a whole-directory move; a key both hold is planned as a forced copy of every clone anchor of the fetched remote, `refs/dolt/remotes/<remote>/<ref>/last` (`classifyMirrorRef`'s `refAnchor`), the live mirror lacks or holds at a different object (two `refsUnder` listings per key, under `refs/dolt/remotes/<remote>/`); instance refs and other remotes' anchors are never copied; a key whose anchors all match is skipped. Then, under the workspace shared lock, `requireInitializedWorkspace` and `requireNoPendingAdopt`, runs inside `holdForRefWrite` (`pushed_head.go`; the hold `RecordPushedHead` also takes: chunk-store open with LOCK waited out for `Deadlines.HolderWait()`, then a budget — here `env.Deadlines().Receive()`, for `RecordPushedHead` `MirrorHold()` — then the commit lock; a cut wraps `ErrHoldCut`):
1. `landingOf(clone.at(ref), live, fetched)` decides `Record` from where the take saw the live `refs/remotes/<remote>/<branch>`, where the live store holds it now (read here, error `"read the live %s: %w"`), and the fetched head, each a commit or absent: the live ref already at the fetched head → `unchanged`; the live ref not as the take saw it (another head, or present at one and absent at the other) → `superseded`, whether or not the fetch found the branch; the fetched head absent → `absent`; otherwise `moved`. `Record.moves(fetched)` is the fetched head for `moved` and nothing otherwise.
2. `PullChunks` from the clone into the live store for `moves`, temp files under `<db>/links/.dolt/temptf` (error `"copy the fetched chunks of %v into the live store: %w"`); none for any record but `moved`.
3. `recordLiveForkPoint`: when the live store holds `refs/remotes/<remote>/<branch>`, its fork point is recorded against the head that ref names now by `recordForkPoint`, the rule a fetch records by — `unchanged` when it already names that head, `recorded` (`NewBranchAtCommit`, with its working set) when the live local branch (`localBranchAt`: the head `<db>/links/.dolt/repo_state.json` names, which `active_branch()` reports) shares history with it (`doltdb.GetCommitAncestor`), else `kept` or `none`; no tracking ref, no record.
4. `moveRef` for each of `moves`: the head must read as a non-ghost commit, then `SetHead`, whatever the two heads' relation.
5. `landPrunes`: each kept prune whose ref the live store still holds where the take saw it (`clone.at`) is deleted (`deleteRef`); one moved or created since the take stands. Error `"land the prune of %s: %w"`.
6. `dropOrphanForkPointsAt`: every live `lit-fork-point/<remote>/` branch whose tracking ref the live store no longer holds (`orphanForkPoints`) is deleted with its working set (`deleteRef`), each a `dropped` record. Error `"drop fork point %s: %w"`.
7. The cache plan's `apply`, of the plan `landedBy(Record)` keeps — all of it, and none for `superseded`: `os.Rename` for each move; one `mirrorFetch(ctx, <live repo.git>, <clone repo.git>, +<ref>:<ref>…)` (forced) for each copy. A planning or apply failure is returned after the hold as `ErrRemoteCacheNotLanded` wrapping it, with the result.

A failure inside the hold returns the result as far as the hold got with the error, because each deletion stands once made.

### 1.5b `ReRoot` — the sync branch's history cut at a commit

`ReRoot(ctx, stderr, d, doltRootDir, branch, cut) (storage.ReRooted, error)` at `reroot.go`; no network, no SQL engine. `storage.ReRooted` (`internal/storage/reroot.go`) carries `Cut`, `Root` (the parentless commit carrying the cut's root value and metadata), `Head` (the branch's head after the move), `Height` (`Head`'s height), `Rewritten` (every kept commit, old hash to new), `Dropped` (the cut's ancestors) and `Elapsed`; `Kept()` is `len(Rewritten)`, and `EventRecord()` gives facts `reroot.cut`, `reroot.root`, `reroot.head`, `reroot.height`, `reroot.elapsed_ms` and counts `reroot.kept`, `reroot.dropped`. A cut that is not a Dolt commit hash is refused before any hold. Under `acquireLiveStoreHold` (workspace shared lock, `requireInitializedWorkspace`, `requireNoPendingAdopt`), runs inside `holdForRefWrite` under the run's re-root hold deadline (`d.ReRootHold()`, 15s shipped):
1. Reads every commit at or below the cut, then every commit the head reaches above it, through `readFullCommit` (a ghost commit is refused).
2. `planReRoot` orders the commits above the cut by height and keeps, for each, the parents that are the cut or above it. A cut the head does not reach is refused (`"the cut is not an ancestor of the branch head %s"`); a commit left with no kept parent is refused as `ErrSideLineAcrossCut`. Nothing is written before the plan stands.
3. `commitRoot` commits the cut's root value and metadata to `refs/internal/reroot` (a leftover of that ref is deleted first) and deletes the ref; each planned commit is recommitted, oldest first, onto its kept parents' rewrites with its own root value and metadata (`CommitDanglingWithParentCommits`).
4. `SetHeadToCommit` moves the branch. Only the branch moves; every other ref keeps its target. A move that returns an error is judged by re-reading the branch (`whereTheMoveLeft`).

A move that landed and a failure after it (the branch's read-back or a hold's release) returns the result with an error wrapping `ErrReRootLandedThenFailed`; any other failure returns only `Elapsed`. A cut at the budget wraps `ErrHoldCut`.

### 1.5c `followRemoteReRoot` — the local branch follows a remote another checkout re-rooted

`followRemoteReRoot(ctx, remote, branch, entry storage.SyncEntry) error` at `reroot_follow.go`: `moveOntoRemoteReRoot` (steps 1–4), then, when it returned no error, `collectOwedCut(entry)` (step 5); no network. Exported for the CLI as `SyncFollowReRoot`. Both args required (`requireSyncArg`). Then `refuseLOCKUnderCommitLock` on every run, before anything is read, wrapped `"follow a re-root of %s/%s: %w"`: a caller holding the commit lock is refused whether or not this run would follow.
1. `unrelatedToRemote` (in the engine): `trackingRefExists(remotes/<remote>/<branch>)` (the `dolt_remote_branches` count `SyncFreshness` also uses; absent → nothing to follow), `activeBranch`, then `mergeBase(active, trackingRef)`. A shared base, or no tracking ref, returns `false, nil` with nothing else run. The probe decides only whether to close the engine for a hold; step 3 reads the branch, the tracking ref and their relation again under the hold.
2. Steps 2–3 are `followUnderHold(ctx, remote, branch, entry)`. `withEngineClosed` (also the bound's re-root, §1.7a): `refuseLOCKUnderCommitLock` first — a held commit lock (`commitLockHeldSince`) is refused before the engine closes, `"the commit lock is held (since %s), and this write takes Dolt's LOCK, which is taken before the commit lock or not at all"`, and `holdForRefWrite` asks the same rule before it opens anything; then `closeEngine`, then `holdForRefWrite(doltRootDir, d.ReRootHold(), …)` (LOCK, then the commit lock), then `reopenEngine` under `context.WithoutCancel(ctx)` (`openEngine` under the store's own access, then `resumeCheckedOut` (§5.11); a failed open leaves the closed engine in place and a no-op holder release) whatever happened. Close, hold and reopen errors are joined; here they are wrapped `"follow a re-root of %s/%s: %w"`.
3. Inside the hold, the local branch is read from the repo state (`localBranchAt`), then `followReRoot` → `recognizeReRootCut`: resolve the branch; resolve the tracking ref (`resolveRefHead`), and a ref gone, as another writer's landed prune leaves it, → not followed, `no_tracking_ref`; read the tracking ref's whole history and the local history (`readHistory`); histories sharing any commit, as when another writer followed after the probe → not followed, `shared_history`. The tracking ref's history must have exactly one parentless commit, the remote root (else `not_one_remote_root`). Then every local commit whose `CommitMeta` equals the root's is rebuilt parentless with `commitRoot` and kept when the rebuild's hash equals the root's. Exactly one kept commit is the cut; zero or several → not followed, `not_one_rebuild`. Each not-followed reason above is returned as `storage.CutNotFound{Entry, Reason}`. Then `reRootBranch` at the cut; `ErrSideLineAcrossCut` → not followed, and the cut is returned declined as `storage.DeclinedReRoot{Entry, Cut, Reason}` (`Reason` is the refusal's text, naming the side line); any other error returned.
4. Steps 1–3 and this one are `moveOntoRemoteReRoot`, the follow on any store; it returns the record (`Head` set exactly when the branch moved) and the hold's error wrapped `"follow a re-root of %s/%s: %w"` beside a moved branch. A branch that moved is appended to the store's `followed` list as `storage.FollowedReRoot{Entry, ReRooted}`, whatever its error; `FollowedReRoots()` returns a copy, oldest first. `FollowedReRoot.EventValue()` is one map: `ReRooted.EventRecord()`'s facts and counts under their own keys, plus `reroot.follow` = the entry. A move with no error then moves the remote's fork points under one `runSyncMutation` (`moveForkPointsAcrossTheCut`: `trackingRefs`, then `recordForkPoints`, §1.5d, its records joining the store's) and sets the store's `owesCollection` when that move succeeded: a fork point left below the cut pins the history a collection would free there. A debt an earlier follow left stands either way. That failure is the follow's error, wrapped `"follow a re-root of %s/%s: move fork points across the cut: %w"` (`TestAFollowWhoseForkPointsDoNotMoveFailsAndCollectsNothing`, `reroot_follow_test.go`).
5. `collectOwedCut(ctx, entry) storage.Collection`: with no debt it returns the zero `Collection` and records nothing; otherwise it clears `owesCollection` before running, so a failed collection is not run again, runs `collectBelowTheCut` (§1.7a), sets `Entry`, and appends it to the store's `collections` list; `Collections()` returns a copy, oldest first. Its `Err` is its own and never the follow's error. `Collection.EventValue()` is one value of the event's `collection.records` list: `collection.entry`, `.ran`, `.bytes_before`, `.bytes_after`, `.sweep`, `.error`. A verb on the mirror's clone never calls it.
6. A declined cut is appended to the store's `declined` list, and the branch has not moved; `DeclinedReRoots()` returns a copy, oldest first. `DeclinedReRoot.EventValue()` keys `reroot.decline` (the entry), `reroot.cut`, `reroot.decline_reason`. A `CutNotFound` is appended to the store's `cutsNotFound` list; `CutsNotFound()` returns a copy, oldest first. `CutNotFound.EventValue()` keys `reroot.cut_not_found` (the entry) and `reroot.cut_not_found_reason`.

Callers, each before the commit-locked step that reads the result: `SyncSettleReceived` (entry `receive`), `SyncPull` (`pull`, after its fetch), `followThenReconcile` behind `SyncReconcile`, `SyncReconcileResolved` and `SyncReconcileCombine` (`reconcile`), `SyncResolveUnrelated` after its side check (`reconcile`), `retryPushAfterFollow` (`push`; `moveOntoRemoteReRoot` alone, §1.7), `publishBound` after its fetch (`bound`; `moveOntoRemoteReRoot` alone, §1.7a), and `lit sync fetch` through `SyncFollowReRoot` (`fetch`). Entry values (`internal/storage/reroot.go`): `pull`, `receive`, `reconcile`, `push`, `fetch`, `bound`. Tests: `reroot_follow_test.go`.

### 1.5d Fork points — the base of a divergence whose heads share no history

`forkPointBranch(remote, branch)` = `"lit-fork-point/" + remote + "/" + branch` (`fork_point.go`): the branch holding the fork point of `remotes/<remote>/<branch>`.

`recordForkPoints(ctx, remote, tracked) ([]storage.ForkPointRecord, error)` (`fork_point.go`), run by `SyncFetch` before `DOLT_FETCH` with the tracking refs it listed under `remotes/<remote>/` (`trackingRefs`: `refHeadsUnder` over `SELECT name, hash FROM dolt_remote_branches`):
1. `activeBranch`; the recorded fork points under `lit-fork-point/<remote>/` (`refHeadsUnder` over `SELECT name, hash FROM dolt_branches`). `refHeadsUnder` compares the prefix in Go, not with `LIKE`.
2. For each tracking ref, in branch order: the fork point already naming its head → `unchanged`. Otherwise `recordForkPoint`: `mergeBase(active, head)` sharing a commit → `CALL DOLT_BRANCH('-f', <fork point>, head)` → `recorded` (error `"record fork point %s at %s: %w"`); no shared commit → `kept` when a fork point is recorded, `none` when none ever was, nothing written. A failure returns the records written before it with the error.

`orphanForkPoints(tracked, recorded)` (`fork_point.go`) is the rule every fork-point deletion decides by: the recorded fork points whose branch has no tracking ref. `dropForkPoints(ctx, remote, tracked)`: every fork point under `lit-fork-point/<remote>/` that `orphanForkPoints` names → `CALL DOLT_BRANCH('-D', <fork point>)` → a `dropped` record carrying the head it held (error `"drop fork point %s: %w"`).

`forkPointBase(ctx, remote, branch, localHead, remoteHead) (storage.ReconcileBase, error)` (`fork_point.go`), called by `reconcileBase` when the heads share no commit:
1. No recorded fork point for the branch → `{Source: none}`.
2. `mergeBase(localHead, forkPoint)` sharing no commit → `{Source: none, ForkPoint}`.
3. `unaccountedRows(base, localHead, remoteHead)`: `issuesAtCommit` and `eventTicketsAtCommit` (`SELECT id, issue_id FROM issue_events AS OF`, `sync_unrelated.go`) at the base and at the remote head, `recordsAt(ctx, s.db, model.Purges(), commit)` at all three; `countUnaccounted` counts each base ticket the remote holds no row for with the same id and `created_at`, and each base event of a base ticket whose id the remote lacks, leaving out those whose ticket a purge record names (`Purge.Names`); an event whose ticket the base does not hold is not counted. Errors `"read the fork point's tickets: %w"`, `"read the remote's tickets: %w"`, `"read the fork point's ticket events: %w"`, `"read the remote's ticket events: %w"`, `"read the purge records at %s: %w"`. Either count nonzero → `{Source: none, ForkPoint, UnaccountedTickets, UnaccountedEvents}`.
4. Otherwise `{Source: fork_point, Commit: base, ForkPoint}`.

`ForkPointRecords()` and `ReconcileBases()` return copies of the store's `forkPoints` and `reconcileBases`, oldest first. Vocabulary (`internal/storage/fork_point.go`): `ForkPointRecord{Remote, Branch, Head string; Outcome ForkPointOutcome}` (`recorded`, `unchanged`, `kept`, `none`, `dropped`), `EventValue()` keys `fork_point.remote`, `fork_point.branch`, `fork_point.head`, `fork_point.outcome`; `ReconcileBase{Source ReconcileBaseSource; Commit, ForkPoint string; UnaccountedTickets, UnaccountedEvents int}` (`merge_base`, `fork_point`, `none`), `Found() (commit, ok)` (`ok` for `merge_base` and `fork_point` only, so a zero value has none), `EventValue()` keys `reconcile.base`, `reconcile.base_commit`, `reconcile.fork_point`, `reconcile.unaccounted_tickets`, `reconcile.unaccounted_events`. Tests: `fork_point_test.go`.

### 1.6 `SyncPull` — receive, then reconcile only on divergence

`SyncPull(ctx, remote, branch) (storage.SyncPullResult, error)` at `sync.go`. Both args required (`requireSyncArg`). `SyncFetch(remote)` and then `followRemoteReRoot(..., SyncEntryPull)` (§1.5c) run first, each under its own hold. The converge after them runs under **one** `s.withCommitLock` (`sync.go`); nested acquisitions short-circuit because `acquireCommitLock` is context-reentrant (`commit_lock.go`).

Converge sequence (`sync.go`):
1. `s.settleReceived` (§1.5 steps 2–3, without the follow). Copy `Ahead`, `Behind`, `OldestDivergedUnix`, and `Base` (the settle's base source: `merge_base`, `fork_point` or `none`) for every state.
2. Map receive state → pull state:
   - `SyncReceiveUpToDate` → `SyncPullUpToDate`
   - `SyncReceiveFastForwarded` → `SyncPullFastForwarded`
   - `SyncReceiveAhead` → `SyncPullAhead`
   - `SyncReceiveNeverSynced` → `SyncPullNeverSynced`
   - `SyncReceiveDiverged` → run `s.reconcile(ctx, remote, branch, autonomousSettle, detectOnly)` (the core behind `SyncReconcile`, without its follow), copy its `Ahead`, `Behind`, `Landing` and `WriterRecord`, and map its state:
     - `SyncReconcileLinearized` → `SyncPullLinearized`, then **re-read** `SyncFreshness` and overwrite `Ahead`, `Behind`, `OldestDivergedUnix` from it (`sync.go`).
     - `SyncReconcileProsePending` → `SyncPullProsePending`, `result.Pending = rec.Pending` (`sync.go`).
     - `SyncReconcileUnrelated` → `SyncPullUnrelated`, `result.Unrelated = rec.Unrelated`; the receive's ahead/behind and fork timestamp ride along unchanged (`sync.go`).
     - `SyncReconcileNotDiverged` → `SyncPullUpToDate` **and** `result.OldestDivergedUnix = 0` (`sync.go`).
     - any other reconcile state → error `"sync pull: unhandled reconcile state %q"` (`sync.go`).
   - any other receive state → error `"sync pull: unhandled receive state %q"` (`sync.go`).
3. On any error the zero `SyncPullResult` is returned (`sync.go`).

`SyncPull` deliberately does not call Dolt's native `DOLT_PULL`; the documented reason (`sync.go`) is that native pull's three-way working-set merge requires `autocommit` off and aborts with `"@autocommit must be disabled so that merge conflicts can be resolved"` under the driver's default.

Pull state constants at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`: `"up_to_date"`, `"fast_forwarded"`, `"linearized"`, `"prose_pending"`, `"unrelated_histories"`, `"ahead"`, `"never_synced"`. `SyncPullResult` fields and JSON tags at `storage/sync.go`.

Tests: `TestSyncPullStateTransitions` (`sync_reconcile_schema_skew_test.go`), `TestSyncPullHealsSchemaSkewDivergence` (`sync_reconcile_schema_skew_test.go`).

### 1.7 `SyncPush` and `SyncCompactAndPush`

`SyncPush(ctx, remote, branch, setUpstream, force)` (`sync_push_helper_test.go`) — `pushMutation` (`pushWithinLock` inside `runSyncMutation`), then `retryPushAfterFollow` on its outcome. **No compaction.** It is defined in a test file, so only the store's tests push with it, and no production push skips the history bound. The outcome is `joinFollowFailure(pushErr, followErr)`: a fetch or follow failure is joined as `"%w (and fetching and following the remote, which could explain the refusal, failed: %v)"`. Every check run after a refusal joins its failure by text (`%v`), never wrapped, so `errors.Is` and `errors.As` answer for the push's own failure: a check that met `ErrWorkspaceBusy` or a cancellation does not make the refusal busy or canceled (`TestAFailedCheckAfterARefusalDoesNotReclassifyIt`, `sync_test.go`).

`retryPushAfterFollow(ctx, remote, branch, setUpstream, pushed, pushErr) (result, pushErr, followErr)` (`sync.go`) takes the outcome of a push its caller ran. Only a `pushRefusedError` acts; a push that landed, and every failure that is not a refusal (an unreachable remote, a commit lock not acquired, a failed compaction), passes through with nothing fetched. A refusal runs `SyncFetch(remote)` and `moveOntoRemoteReRoot(..., SyncEntryPush)` (§1.5c steps 1–3), each under its own hold. A failed move returns its error as `followErr`. Otherwise `retryOverFollow` runs: `pushMutation` runs once more (no compaction, never forced: a forced push is never refused), judged on the tracking ref the fetch moved, and its outcome is the result unless it is refused. A retry refused on its lease (`refusedLeaseStale`) runs `SyncFetch(remote)` again; one refused as behind (`refusedBehind`) was judged on the fetch before it. The retry's refusal is returned by `judgeStandingRefusal(ctx, remote, branch, refusal)`: `SyncFreshness(remote, branch)`, and a `diverged` state returns it wrapped `"%w: %w"` in `storage.ErrPushDiverged` (`"the remote and this checkout each hold commits the other lacks; the remote's must be merged before a push can land"`), any other state unchanged. A failed freshness read, or a failed fetch after the retry's stale refusal, returns the refusal through `unjudgedRefusal` as `"%w (and whether the branch diverged from the remote could not be read: %v)"`. A failed fetch or follow before the retry is returned raw, beside the refusal, for the caller to word. Tests: `TestARetryRefusedOnItsLeaseIsJudgedOnTheRemoteAsItStandsNow` (`schema_contract_test.go`); `TestAPushRefusedOverAPeersCommitsIsDiverged` (`sync_push_from_clone_test.go`), through `SyncPushFromClone`, `SyncCompactAndPush` and `SyncPush`; `TestAPushTheRemotesStorageFailsIsNotARefusal` (`sync_push_refusal_storage_test.go`), an ahead-only push and a forced diverged push to a read-only remote, neither a refusal. The follow collects nothing, so the retry runs with the history below the cut still standing; `SyncCompactAndPush` and `SyncPush` collect after it (`collectOwedCut`), `SyncPushFromClone` never does. Test: `TestARefusedPushIsRetriedWithNothingCollected` (`reroot_follow_test.go`).

`SyncCompactAndPush(...)` (`sync.go`) — both args required (`requireSyncArg`) before anything runs, so a blank one is refused before the compaction (`TestSyncCompactAndPushRefusesABlankBranchBeforeAnyWork`, `sync_test.go`); then the first attempt is one `runSyncMutation`:
1. `depth, depthErr = s.chooseCompactionDepth()` measured **inside** the lock (`sync.go`).
2. `pass, swept, compactErr := s.compactWithinLock(ctx, depth)`; `attempt = attempt.Plus(pass)`; `sweep = sweep.plus(swept)` (`sync.go`).
3. `s.pushWithinLock(...)` (`sync.go`).
The attempt's outcome goes through `retryPushAfterFollow`, so a refused push runs again after its fetch and follow, without compacting, and any other failure stands with nothing fetched; the outcome is `joinFollowFailure(err, followErr)`.
After all attempts, whether or not they failed, and **outside** the commit lock (`sync.go`):
`maintenance := joinMaintenance(compactionReport(attempt, depthErr), sweep.Report(), s.pruneRemoteCache(ctx).Report())`. A failure returns `annotateWithMaintenance(err, maintenance)`; otherwise `result.Maintenance = maintenance`. Neither a sweep nor a prune failure fails the push (`sync.go`).
That is `compactAndPush`; `SyncCompactAndPush` then runs `keepHistoryBoundAfter` (§1.7a) on its outcome, and last `collectOwedCut(ctx, SyncEntryPush)` once, whether the retry's follow or the bound's left the debt: `collectionReport` of it joins `Maintenance`, or annotates the error (`annotateWithMaintenance`) when the push failed. Tests: `TestACompactingPushReportsItsFollowsCollection`, `TestACompactingPushCollectsOnceForItsRetryAndItsBound` (`reroot_follow_test.go`).

`pushWithinLock` (`sync.go`):
1. `requireSyncArg("branch", branch)` (`sync.go`).
2. A forced push is `pushForcedWithinLock`: R is `trackingHeadHash`; no R is `storage.ForcedPushLeaseError{Remote, Branch}`; otherwise `pushLeasedWithinLock(remote, "HEAD", branch, R)`, whose stale lease is `storage.ForcedPushLeaseError{Remote, Branch, Expected: R}` (`sync.go`).
3. A plain push is `pushFastForwardWithinLock`: R is `trackingHeadHash` (`""` with no tracking ref); `head` = `headCommitWithinLock` (`SELECT commit_hash FROM dolt_log() LIMIT 1`; error `"read head commit: %w"`); `headHolds(head, R)` (`mergeBase` shares exactly R; `""` is held by every head, and `takenHeadAt` runs the same test) false is `pushRefusedError{remote, refusedBehind}`, rendered `"push remote %q: the head does not hold the remote's head as of the last fetch"`, with nothing sent. Otherwise `pushLeasedWithinLock(remote, "HEAD", branch, R)`, whose stale lease is `pushRefusedError{remote, refusedLeaseStale}` (`"... the remote's branch is no longer the head this push leased"`) (`sync.go`). Test: `TestAPlainPushLandsOnlyOnTheRemoteHeadItJudged` (`schema_contract_test.go`).

`pushLeasedWithinLock(remote, source, branch, expected, setUpstream, raise)` (`push_lease.go`):
1. `requireSyncArg` for source and branch; `leaseOn(expected)`: `""` is the unknown remote schema and no lease argument; any other value must be a Dolt commit hash (`"leased push to %s/%s: %q is not a Dolt commit hash"`), the remote head is read at it, and the argument is `--force-with-lease=<branch>:<expected>` (`push_lease.go`).
2. `refuseSchemaSend(remote, branch, remoteHead, <source's commit>, raise)` before anything is sent (`sync.go`).
3. Args in order: the lease, `"--set-upstream"` if `setUpstream`, the remote, `<source>:<branch>`; `CALL DOLT_PUSH(...)` under `runRemoteIO`, scanned into `(Status, message)`; `Message` is `nullStringValue(message)` and `Head` the source's commit (`push_lease.go`).
4. `leaseOutcome(remote, pushErr)`: no error is `LeaseHeld` with the result; a `RemoteUnreachableError` is `LeaseUnsettled`, wrapped `"push remote %q: %w"`, whatever it wraps; `datas.ErrStaleInfo` or one of `pushRefusals` (`doltdb.ErrIsAhead`, `actions.ErrCantFF`, `datas.ErrMergeNeeded`, `doltdb.ErrNoCommonAncestor`, the fast-forward check, which only a lease on absence runs) is `LeaseStale` with no error; any other error is `LeaseUnsettled`, wrapped the same way. Any outcome but held returns a zero result (`push_lease.go`). Test: `TestOnlyARefusedPushIsFollowedAndRetried` (`sync_push_refusal_test.go`).

`SyncPushFromClone(ctx, boundLifetime, remote, branch, window, setUpstream, force)` (`sync.go`) — requires both remote and branch (`requireSyncArg`), then `pushMutation` and `retryPushAfterFollow` on its outcome, and collects nothing below the cut (`TestSyncPushFromCloneFollowsAReRootedRemote`, `reroot_follow_test.go`); a push that lands (first or after following) returns its result. A failure that is not a `pushRefusedError` fetched nothing and is returned as it failed. A refusal that stands has already had its fetch; a failed fetch or follow returns the push error joined as `"%w (and whether a concurrent push superseded it could not be checked — %v)"`. Otherwise, inside one `runSyncMutation`, `SyncFreshness(remote, branch)`; a failed read returns the push error joined as `"%w (and whether a concurrent push superseded it could not be checked: %v)"`. A state other than `up_to_date` or `behind` — the remote does not carry HEAD — returns the push error as `retryPushAfterFollow` returned it (wrapped in `storage.ErrPushDiverged` when diverged). Otherwise the result is `SyncPushResult{Head: <HEAD>, Superseded: <push error text>}` and no error. Test: `TestSyncPushFromCloneReportsARaceItLostAsSuperseded` (`sync_push_from_clone_test.go`).

Tests: `TestSyncPushDelivers` (`sync_test.go`), `TestSyncCompactAndPushDelivers` (`sync_test.go`), `TestSyncCompactAndPushDeepensOnAFragmentedOldGeneration` (`sync_test.go`).

### 1.7a `boundHistory` — a push past the history bound re-roots history

`boundHistory(ctx, remote, branch, window historywindow.Window) storage.HistoryBound` (`history_bound.go`). The window is the caller's: `historywindow.Window` (`internal/historywindow/window.go`), built by `historywindow.New(reRootAt, keep)`, which fails `"a history window keeps at least one commit and fewer than it re-roots at; re_root_at %d, keep %d is not one"` when `keep < 1 || keep >= reRootAt`; its fields are `reRootAt, keep uint64`; the zero value is the one window `New` never builds, and `ReRootAt()`, `Keep()` and `String()` (`re_root_at %d, keep %d`) panic on it (`historywindow: the zero Window read; every window is built by New`). The store holds no bound of its own. `performSyncPush` (`internal/cli/sync.go`) runs one `config.Load` before the push, sets `history_bound.window_error` to `telemetry.ErrorText` of its error, and passes the push verb `storage.BoundWindowRead(cfg.Sync.HistoryWindow, err)`. Each push verb ends in `keepHistoryBoundAfter(boundLifetime, remote, branch, window, pushed, pushErr)`: a push error returns as it is; an unread window joins `"history bound not kept: " + err` to `pushed.Maintenance` with `"; "` and runs no bound; otherwise it runs `boundHistory` under `s.env.Deadlines().HistoryBound()` taken from `boundLifetime`. `HistoryBound.Window` is the window; `Fired()` is `Height >= Window.ReRootAt()`. The result starts as `HistoryBound{Remote, Branch, Window}`; `keepHistoryBound` fills it in step by step; its error becomes `Err`, and the time it took `Elapsed`. `keepHistoryBoundAfter` runs it on the trimmed branch and returns `pushed` with the result as `Bound` and `historyBoundReport` joined to its `Maintenance` (`joinMaintenance`). Every result, whatever its error, is appended to the store's `bounds`; `HistoryBounds()` returns a copy, oldest first.
1. `requireSyncArg("branch", branch)`, then `refuseLOCKUnderCommitLock`, on every run and not only one that fires. Then `SELECT commit_hash, commit_order FROM dolt_log(?) LIMIT 1` on `remotes/<remote>/<branch>` into `Head` and `Height` (`commit_order` is the commit's height); a failure is `"read the height of %s: %w"`. `Fired()` is `Height >= Window.ReRootAt()`; below it nothing else runs.
2. `publishBound`. `reRootScratch(branch, Head, Window)` under `withEngineClosed`: read `Head` (`readHistoryCommit`), take the cut (`cutIn`: walking down from `Head` highest commit first, stopping below the last height that leaves `Head` under `ReRootAt`, the first commit every line is waiting at that leaves `Head` at height `Keep` or above; a window with none is `"no commit every line below %s passes through leaves it at a height from %d to %d; the lowest they meet at above that is %s, at height %d, where the bound cuts once the head is at height %d"`), point the branch `lit-reroot/<branch>` (`reRootScratchPrefix`) at `Head` (`SetHeadToCommit`), and `reRootBranch` it at that commit (§1.5b), timing `Elapsed`. A re-root that fails is `"re-root %s at %s: %w"`. The result is `ReRooted`.
3. Only if the re-root returned no error, `publishReRoot(remote, branch, Head)`: one `runSyncMutation` of `pushLeasedWithinLock(remote, "lit-reroot/<branch>", branch, Head)`. Across the mutation's retries it keeps the latest attempt's outcome, or an earlier attempt's when the latest has none (`cmp.Or`). `pushLeasedWithinLock` returns `held`, `stale`, `unsettled` with the classified error once `DOLT_PUSH` ran and reached no verdict, or no outcome with the error when it stopped before `DOLT_PUSH` (argument checks, `guardCommitSchemaAhead`), as `runSyncMutation` does when it cannot take the commit lock. The outcome is `Lease`. An empty `Lease` ends the bound there, with `Publication` left `ReRootNotPushed`; any other goes on to step 4, whatever the errors.
4. `collectRemote(remote, branch, ReRooted.Head)` (§1.7b), whatever `Lease` says, into `RemoteGC`. Its error is wrapped `"collect %s: %w"` with the tracking ref, joined with the bound's error after step 5, and stops nothing.
5. `SyncFetch(remote)` (`"fetch to learn whether %s carries the re-root: %w"`), then the reading: `mergeBase(ReRooted.Head, remotes/<remote>/<branch>)` (`"read whether %s carries the re-root %s: %w"`), which carries the re-root when the base is `ReRooted.Head` and lacks it otherwise, then `moveOntoRemoteReRoot(remote, branch, SyncEntryBound)` (§1.5c steps 1–4; it collects nothing, on any store), whatever `Lease` says and whether or not the fetch and the reading failed; their error is joined with the bound's. `Publication` = `publicationOf(Lease, reading)`: carries is `ReRootPublished`, lacks is `ReRootNotCarried`, and with no reading a `held` lease is `ReRootPublished` and `stale` or `unsettled` is `ReRootPossiblyPublished`. A follow error ends the bound. A branch that did not follow is read with `unrelatedToRemote` (`"read whether the branch still shares history with %s: %w"`): unrelated is `"%s carries a re-root the branch did not follow, so the branch is on history unrelated to it"`.
6. However `publishBound` ended, one `runSyncMutation` of `deleteBranchesUnder("lit-reroot/", "lit-reroot/<branch>")` (§5.11): its own re-root branch is deleted as `finished`, any other as `orphan`; its error is joined with the bound's.
`collectBelowTheCut(ctx) storage.Collection`, run by `collectOwedCut` (§1.5c): `BytesBefore = ChunkStoreBytes(doltRootDir)` (`bytesUnder` of the chunk store, `"measure the chunk store's size on disk: %w"`, 0 on a failed walk; an absent chunk store is a failed walk, never 0 bytes measured); then one `runSyncMutation`: `PruneCheckpoints(prefix, 0)` for `pre-migrate` and `pre-drift-repair`, `deleteBranchesUnder(prefix, "")` of every prefix in `scratchPrefixes` — `"links-reconcile-scratch-"`, `"lit-reroot/"` and `"lit-batch/"` (§5.11) — each failure returned before the GC; then `compactWithinLock(GCFull)` with `Ran = attempt.Ran` and its sweep accumulated with `plus`; then `BytesAfter = ChunkStoreBytes(...)`, whatever the mutation returned, and `Sweep` = the sweep's `Report()`. The mutation's error and both readings' errors are joined into `Err`.
`collectionReport(Collection)` joins with `joinMaintenance`: `"store %s -> %s"` (`storage.FormatBytes`) when `Ran`, `Sweep` when non-empty, `"history below the cut not collected: %v"` on `Err`; a zero collection is empty. Tests: `TestAFollowCollectsTheHistoryBelowTheCut`, `TestAFollowCarriesAFailedCollection`, `TestACollectionIsReportedWhole`, `TestACompactingPushReportsItsFollowsCollection` (`reroot_follow_test.go`); `TestABoundKeptOnTheMirrorsCloneCollectsNothing` (`history_bound_test.go`).

`historyBoundReport` joins with `joinMaintenance`: `"history bound: the remote head reached height %d (bound %d)"` when fired, `"re-root at %s, keeping %d commits and dropping %d: %s"` with `Publication` when `ReRooted.Head` is set, `"lease "` + the outcome when pushed, `"remote GC %s: %s of table files, %s collected, %d other branches dropped"` (the count of `DroppedBranches`) when `RemoteGC.Outcome` is set, `"history bound not kept: %v"` on `Err`; under the bound with no error it is empty. Tests: `TestAPushPastTheBoundReRootsWithNoCommandRun`, `TestABoundKeptOnTheMirrorsCloneCollectsNothing`, `TestAStaleLeaseLeavesTheBranchOnItsHistory`, `TestAStaleLeaseOverTheLandedReRootStillFollowsIt`, `TestAHeldLeaseTheBranchCannotFollowIsTheBoundsError`, `TestAReRootPushWithNoVerdictLeavesNoScratch`, `TestAReRootRefusedBeforeTheRemoteIsNotPushed`, `TestAReRootsPublicationIsTheReadingsElseTheLeases` (`history_bound_test.go`), each against a `git+file` remote (`gitRemote`, `remote_gc_test.go`).

### 1.7b `collectRemote` — the remote's GC after a re-root

`collectRemote(ctx, remote, branch, head) (storage.RemoteGC, error)` (`remote_gc.go`). Under `withCommitLock`, as every fetch and push runs, the scratch directory `lit-remote-gc` in `workspaceStorageDir(s.doltRootDir)`, beside the dolt root, is made empty by `emptyDir`: `Lstat`, `RemoveAll`, `Mkdir` `0o700` (`"create the remote GC's scratch store: %w"`). Whether one was already there, the scratch store of a GC killed before it removed it, is `RemoteGC.LeftoverScratch`. The directory is removed however the GC ended, its error joined. Then `openRemoteDB(remote)`: `SELECT url, params FROM dolt_remotes WHERE name = ?` (`"read remote %q: %w"`), `ensureMirrorBase`, then `openParams` (the params the engine's own open of the remote carries: the remote's name, the mirror base as `GitCacheRootParam`, and no info branch), and `loadDoltDB` (`fetched_head.go`: the singleton cache off, `"open remote %q (%s): %w"`). A git remote's store is one per process: the open is a hold on it, shared with the engine's own opens of the remote, and the caller's `Close` releases that hold (`remote_gc.go`). The view it opened goes to `collectRemoteView(remoteDB, scratch, branch, head)`, and is closed however that ended:
1. The remote's chunk store must be a `remoteTableStore` — a `chunks.ChunkStore` and `chunks.TableFileStore` with `ReplaceTableFiles`, as a git remote's store is, reached through the hold the open took: otherwise `"the remote's store is a %T; the remote's GC replaces the table files of a git remote's store"`. Its `Root()` is the view's root (`"read the remote's root: %w"`); its `Size()` is `BytesBefore` (`"measure the table files: %w"`).
2. `datasetsAt(viewRoot, branch)`: every dataset `DatasetsByRootHash` names (`"read the remote's datasets: %w"`). `branch`'s ref gives the commit it names; another id under `refs/` that parses as a branch is kept in a list; anything else is `"the remote holds %s, which is not a branch the remote's GC can drop"`, before any write. Unless `branch` names `head`, `moved` with nothing collected or written.
3. `buildCollectedSet(scratch, remoteDB, branch, head)`: a fresh store at `<scratch>/noms`, opened `file://` with the singleton cache off and no chunk journal (`"open the remote GC's scratch store: %w"`). `PullChunks` copies everything `head` reaches from the remote's view into it; then `SetHead(branch, head)`, so its root names `head` as `branch` and nothing else. A failure of either is `"copy what %s reaches into the remote GC's scratch store: %w"`. It must list table files (`chunks.TableFileStore`); its `Size()` is `CollectedBytes`.
4. `uploadTableFiles` writes each scratch table file (`Sources()`, `"list the collected table files: %w"`) to the remote with `WriteTableFile(FileID()+LocationSuffix(), SplitOffset(), NumChunks(), …)`, which does not touch the remote's manifest, refusing appendix files and anything that is not a table-file hash (the journal among them). Each write returns a handle that protects the written file from collection until it closes; the handles close once the GC has ended, on every path out of it, their errors joined into its error.
5. `pointRootAt`: the scratch store's root chunk is `Put` to the remote (its references read by `types.InsertAddrsFromNomsValue`), and `Commit(root, last)`, with `root` the scratch store's root and `last` the view's, makes it the remote's root only while the remote's root is still `last`; that one write drops every other branch. A refused `Commit` is `moved` with every branch kept; errors are `"read the collected root %s: %w"`, `"write the collected root %s to the remote: %w"`, `"point the remote's root at %s: %w"`. Once it lands, `DroppedBranches` is the list from step 2.
6. `replaceTableFiles`: the store's `ReplaceTableFiles` (`(*nbs.NomsBlockStore).ReplaceTableFiles`, promoted through the hold) points the remote's manifest at exactly the uploaded files under a new GC generation (dolt patch 10, `FORKS.md`), while its lock is still step 5's. `nbs.ErrConcurrentManifestWriteDuringOverwrite` is `dropped`; any other error is `dropped` with `"point the remote's manifest at the collected table files: %w"`; success is `replaced`.

Tests (`remote_gc_test.go`): `TestARemoteAPeerWroteToAfterTheReRootKeepsItsTableFiles`, `TestAPeerWriteAfterTheGCReadTheRemoteKeepsEveryBranch`, `TestAPushThatReadTheRemoteBeforeItsGCLandsAfterIt`, `TestAPeerWriteAfterTheRootWriteKeepsTheTableSet`, `TestARemoteHoldingATagKeepsEveryBranch`.

### 1.8 `SyncStatus`

`SyncStatus(ctx)` (`sync.go`) runs, in order:
- `SELECT DOLT_VERSION()` → `report.EngineVersion`; error `"read dolt version: %w"`.
- `SELECT ACTIVE_BRANCH()` → `report.Branch`; error `"read active branch: %w"`.
- `SELECT commit_hash, message FROM dolt_log() LIMIT 1` → `HeadCommit`, `HeadMessage` (NULL→`""` trimmed); error `"read head commit: %w"`.
- `SyncListRemotes`.
- `SELECT table_name, staged, status FROM dolt_status ORDER BY table_name, staged` → `[]SyncStatusRow` (initialized to `[]`, `sync.go`). Errors `"read dolt status: %w"`, `"scan dolt status row: %w"`, `"iterate dolt status rows: %w"`.

Report type at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`.

### 1.9 Reset / adopt primitives

- `LocalIssueCount(ctx)` (`sync.go`): first `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'issues'`; count 0 → returns `0, nil` (no error for a pristine store). Otherwise `SELECT COUNT(*) FROM issues`. Test `TestLocalIssueCountAcrossLifecycle` (`sync_test.go`).
- `SyncResetToRemoteHead(ctx, remote, branch)` (`sync.go`): the branch is required, and the remote arrives parsed; builds `remotes/<remote>/<branch>`; runs `resetHardToRef` under `runSyncMutation`. Destructive of local commits by design (`sync.go`). Tests `TestSyncResetToRemoteHeadAdoptsUnrelatedHistory` (`sync_test.go`), `TestSyncResetToRemoteHeadRequiresBranch` (`sync_test.go`).
- `resetHardToRef(ctx, db, ref)` (`sync.go`): `CALL DOLT_RESET('--hard', ref)`; error `"reset to %q: %w"`. Shared by the init-adopt, the take-remote resolution, `ResetToCheckpoint`, and a refused batch's reset (`batch.go`).

### 1.10 Procedure-call plumbing

- `callIntProcedure(ctx, db, procedure, args...)` (`sync.go`) — scans a single int64 status column.
- `execProcedureDiscard(ctx, db, procedure, args...)` (`sync.go`) — drains all rows and returns `rows.Err()`; column-count agnostic, used for `DOLT_MERGE`, `DOLT_CHECKOUT`, `DOLT_BRANCH`.
- `buildProcedureCall(procedure, argCount)` (`sync.go`) — `"CALL P()"` for zero args, else `"CALL P(?,?,…)"`.
- `stringArgsToAny` (`sync.go`), `nullStringValue` (`sync.go`).
- `runSyncMutation` (`sync.go`) = `withCommitLock` → `retryTransientGCContention(op, s.reconnect)`.

---

## PART 2 — Commit lock, transient-GC retry, and the commit boundary (`internal/store/commit_lock.go`)

### 2.1 Lock mechanics

- The commit lock is an **flock** via `acquireStoreLock` (`commit_lock.go`). Death of the holder releases it; there is no staleness/eviction heuristic.
- Path: `commitLockPathForDolt` (`commit_lock.go`) = `filepath.Join(filepath.Dir(filepath.Clean(databasePath)), ".links-commit-flock.lock")`. The historical name `.links-commit.lock` is deliberately not used because O_EXCL-era binaries unlink it, splitting the lock across inodes (`commit_lock.go`). Exported as `CommitLockPath` (`commit_lock.go`).
- Re-entrancy: `acquireCommitLock` (`commit_lock.go`) checks `commitLockHeldSince(ctx)`; if the marker is present it returns a no-op release. Otherwise it acquires and returns a ctx whose marker is the time the hold began.
- Budget: `commitLockWaiterBudget(d)` = `d.HolderWait()` + `rotationReserve(d)` (`commit_lock.go`) — 5.6s shipped of unchanged holders, sized for a mutation that suffered one GC-contention rotation and strictly above `rotationReserve(d)` (`commit_lock.go`).
- `wrapCommitLockContention` (`commit_lock.go`): only when `errors.Is(err, ErrWorkspaceBusy)` does it prepend `"another lit process is writing to this workspace (a concurrent mutation or snapshot still running); retry after it completes: %w"`. Every other error, cancellation included, passes through untouched.
- `LockCommitPath(ctx, stderr, d, databasePath)` (`commit_lock.go`) — the same primitive for callers with no open Store.
- `SettleCommitLockRelease(opErr, releaseErr)` (`commit_lock.go`): release error with no op error → printed to stderr as `"lit: commit lock release failed after the operation completed (the hold is gone; nothing to redo): %v"` and the operation returns **nil**; with an op error → `errors.Join`.

### 2.2 Transient online-GC contention

- Sentinel `ErrTransientGCContention = errors.New("transient online-gc contention")` (`commit_lock.go`).
- `retryTransientGCContention` (`commit_lock.go`): loop `attempt=1..30`. Run `classifyTransientGCError(operation(ctx))`. nil → return nil. If not transient, or last attempt → break. Else `sleep(ctx, delay)` (a sleep error is returned immediately), then `rotate(ctx)` (a rotate error is returned immediately). After the loop, `exhaustedContentionError(lastErr)`.
- `exhaustedContentionError` (`commit_lock.go`): if the surviving error `isManifestReadOnlyError`, promote to `WorkspaceWriteBlockedError{Cause: err}`; otherwise return unchanged.
- `WorkspaceWriteBlockedError.Error()` (`commit_lock.go`): `"another lit process is holding this workspace open for writing; the store stayed read-only across every retry, so this write could not proceed (backend detail: %v)"`. `Unwrap` preserves the cause (`commit_lock.go`).
- Classification predicates:
  - `isManifestReadOnlyError` (`commit_lock.go`): lowercased message contains **both** `"cannot update manifest"` and `"read only"`.
  - `isOnlineGCResetError` (`commit_lock.go`): lowercased message contains **both** `"online garbage collection"` and `"reconnect"`. The GC-specific phrase is required so the cluster-role transition error (which also says "please reconnect") is not misclassified.
  - `isTransientGCContentionError` (`commit_lock.go`) = either of the above.
- Tests: `TestReconnectRotatorRecoversPoisonedOperation` (`sync_test.go`), `TestStagedWorkingSetSurvivesReconnect` (`sync_test.go`), and `/Users/bmf/code/links-issue-tracker/internal/store/retry_test.go`.

### 2.3 `commitStamp` and the single commit boundary

`commitStamp` (`commit_lock.go`): `Message string`, `Date time.Time`, `Author string`, `AllowEmpty bool`.

`commitWorkingSetOnce(ctx, q, stamp)` (`commit_lock.go`) — the only function that hands a commit to Dolt, on whichever of `s.db` or a mutation's `tx` it is given:
1. Optional test hook `s.commitWorkingSetHookForTest` (`commit_lock.go`).
2. `strings.TrimSpace(stamp.Message)`; empty → default literal `"links mutation"` (`commit_lock.go`).
3. Args begin `["-Am", trimmed]` (`commit_lock.go`).
4. `--allow-empty` appended when `stamp.AllowEmpty` (`commit_lock.go`).
5. `--date <UTC RFC3339>` appended when `Date` is non-zero — **RFC3339 without fractional seconds; sub-second precision truncates** (`commit_lock.go`, documented at `commit_lock.go`).
6. `--author <Author>` appended when `Author != ""` (`commit_lock.go`).
7. `CALL DOLT_COMMIT(?…)` scanning one commit hash (`commit_lock.go`).
8. On error: if the lowercased message contains `"nothing to commit"` → return **nil** (success-with-no-commit) (`commit_lock.go`). Otherwise `wrapCommitWorkingSetError` (`commit_lock.go`) wraps as `"dolt commit working set: %w"` and, if transient, boxes it as `transientGCContentionError` so `errors.Is(err, ErrTransientGCContention)` is true (`commit_lock.go`).

`commitWorkingSet(ctx, message)` (`commit_lock.go`) = commit lock + transient retry around `commitWorkingSetOnce`.

`withStampedMutation` (`commit_lock.go`) runs the **whole** `attemptMutation`, `BeginTx → fn → commitWorkingSetOnce → tx.Commit`, inside the retry: `DOLT_COMMIT` runs on `fn`'s transaction, so a failed attempt rolls back and a retry **re-runs `fn`** on the state it first read (`commit_lock.go`). `withMutation` (`commit_lock.go`) is the message-only spelling.

---

## PART 3 — Compaction (`internal/store/compaction.go`)

### 3.1 Depth vocabulary

`GCMode` is a type alias for `storage.GCMode` (`compaction.go`); `GCNewGen`/`GCFull` re-exported (`compaction.go`). Contract definition at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`: `GCNewGen GCMode = iota` (0), `GCFull` (1). `Valid()` accepts exactly those two (`storage/sync.go`). `String()` returns `"newgen"`, `"full"`, else `fmt.Sprintf("unknown(%d)", int(m))` (`storage/sync.go`).

`gcProcedureArgs(m)` (`compaction.go`):
- `GCNewGen` → `nil, nil` (i.e. `CALL DOLT_GC()` with no args).
- `GCFull` → `[]string{"--" + cli.FullFlag}, nil` — the flag spelling comes from Dolt's own constant.
- anything else → error `"compaction depth %s has no Dolt spelling"`.
Tests: `TestGCProcedureArgsRendersEachDepth` (`compaction_test.go`), `TestGCProcedureArgsRefusesAnUnknownDepth` (`compaction_test.go`).

### 3.2 Thresholds and layout constants

At `compaction.go`:
- `journalDueBytes int64 = 16 << 20` (16 MiB). Rationale recorded in source: Dolt's own auto-GC thresholds at 128 MB; 16 MB bounds a shallow pass's stall below a second (measured 0.26s on a 5.9 MB journal), arrives roughly every 350 mutations, caps journal waste at ~11 MB.
- `archivesDueCount = 64` — count of old-generation archive files. Each shallow pass appends one archive and removes none, so this counts passes since the last deep collection.
- `archiveFileExt = ".darc"` — Dolt's old-generation archive suffix.
- `oldGenDirName = "oldgen"` — the old generation's directory inside the chunk store (Dolt exports no constant for it).

`nomsDir(doltRootDir)` (`compaction.go`) = `filepath.Join(doltRootDir, doltDatabaseName, dbfactory.DoltDir, dbfactory.DataDir)`.

### 3.3 `compactionSignals` and measurement

`compactionSignals{JournalBytes int64; OldGenArchives int}` (`compaction.go`): the two sizes the compaction policy decides on, read cheaply enough to sit on the push path inside the commit lock. The store's whole footprint is a different reading (§3.8).

`measureCompactionSignals(doltRootDir)` (`compaction.go`):
1. `os.Stat(filepath.Join(noms, chunks.JournalFileID))` — Dolt's own exported journal filename constant. `err == nil` → `JournalBytes = info.Size()`; `os.IsNotExist` → left 0; any other error → `"measure chunk journal: %w"` (`compaction.go`).
2. `os.ReadDir(filepath.Join(noms, "oldgen"))`. Count entries that are **not directories** and whose `filepath.Ext(name) == ".darc"` (`compaction.go`). `os.IsNotExist` → 0; any other error → `"measure old generation: %w"`.
A store directory that does not exist yields empty signals with no error.
`(*Store).measureCompactionSignals()` (`compaction.go`) delegates using `s.doltRootDir`.

Tests: `TestMeasureCompactionSignalsReadsJournalAndArchives` (`compaction_test.go`), `TestMeasureCompactionSignalsReadsAnAbsentStoreAsEmpty` (`compaction_test.go`), `TestMeasureCompactionSignalsCountsOnlyArchives` (`compaction_test.go`), `TestMeasureCompactionSignalsMatchesDoltsRealOldGenLayout` (`sync_test.go`).

### 3.4 The legality/due rule

`dueMode(signals) (GCMode, bool)` (`compaction.go`) — pure:
1. `OldGenArchives >= 64` → `(GCFull, true)`. **Tested first** because the deep pass subsumes the shallow one.
2. `JournalBytes >= 16 MiB` → `(GCNewGen, true)`.
3. otherwise → `(GCNewGen, false)`.
Test `TestDueModeSelectsDepthByFootprint` (`compaction_test.go`).

### 3.5 Compaction entry points

`compactWithinLock(ctx, mode)` (`sync.go`) — caller must already hold the commit lock:
1. `gcProcedureArgs(mode)`.
2. `CALL DOLT_GC(args…)`; error `"compact dolt store (%s): %w"`.
3. `s.rotateAfterGC(ctx)` — mandatory, because online GC poisons the active SQL connection: `replaceConnection` on an engine that reached no remote, `reconnect` on one that did, and neither cut by the caller's deadline or cancel (`sync.go`); a failure returns with an empty sweep outcome and no rotation recorded.
4. `s.sweepOrphanedRefs(ctx)` — the orphaned-ref sweep (`inventory-store-core.md` 7.7), returned as the second value (`sync.go`).

`SyncCompact(ctx, mode)` (`sync.go`):
1. **Door guard**: `!mode.Valid()` → `"compact: illegal depth %d (want %q or %q)"` with `storage.GCNewGen`/`storage.GCFull` named (`sync.go`). Test `TestSyncCompactRefusesAnIllegalDepth` (`sync_test.go`).
2. `before, beforeErr := s.measureCompactionSignals()` — **outside** the lock.
3. `runSyncMutation(compactWithinLock(mode))`, the passes of every run joined with `Plus` and their sweep outcomes with `plus`.
4. `after, afterErr := s.measureCompactionSignals()` — also outside the lock.
5. Returns `CompactionOutcome{Ran: true, Depth: mode, Detail: joinMaintenance(signalsDelta(before, after, errors.Join(beforeErr, afterErr)), sweep.Report())}`; a failure is annotated with `joinMaintenance(compactionReport(attempt, nil), sweep.Report())`.
Test `TestSyncCompactRunsCleanlyAndPreservesData` (`sync_test.go`).

`MaintainIfDue(ctx) (storage.MaintenanceOutcome, error)` (`sync.go`) — the backstop's entrypoint. Both steps run every time, neither is skipped for the other's failure, and their errors are joined:
1. `compactIfDue(ctx)`: `s.measureCompactionSignals()`; a measurement error returns `"measure compaction signals: %w"` (explicitly *not* "nothing due"). `mode, due := dueMode(signals)`; `!due` → zero `CompactionOutcome{}` and **nil error**; else `s.SyncCompact(ctx, mode)` (`sync.go`).
2. `s.pruneAutomaticSnapshots(ctx)` (§3.8).
3. Returns `MaintenanceOutcome{Compaction, SnapshotsPruned, Footprint}` from the two steps. The ceiling is never an input to compaction: a store over it with nothing to reclaim runs no pass it did not already owe.

`chooseCompactionDepth()` (`sync.go`) — the push path's depth selector:
1. Measurement failure → returns `(GCNewGen, err)` — a usable floor **and** the error. The push always compacts at least the new generation; the signals can only deepen, never cancel (`sync.go`).
2. `dueMode` due → that mode.
3. otherwise `GCNewGen, nil`.

### 3.6 Reporting vocabulary

- `signalsDelta(before, after, measureErr)` (`compaction.go`): on `measureErr != nil` → `"compaction signals not measured: %v"`. Otherwise exactly `"journal %s -> %s, old-generation archives %d -> %d"` with `storage.FormatBytes` for the two sizes.
- `compactionReport(mode, measureErr)` (`compaction.go`):
  - `measureErr != nil` → `"compaction: ran %s pass; could not measure whether a deeper one is due: %v"`.
  - `mode == GCFull` → `"compaction: ran full pass, rewriting the old generation"`.
  - default → `""` (a routine shallow pass says nothing).
  Test `TestCompactionReportSpeaksOnlyWhenItHasSomethingToSay` (`compaction_test.go`).
- `joinMaintenance(reports…)` (`compaction.go`): drops empty strings and joins the rest with `"; "`. Test `TestJoinMaintenanceDropsSilentReports` (`compaction_test.go`).
- `storage.FormatBytes(n)` (`internal/storage/footprint.go`): `< 1024` → `"%d B"`; otherwise `"%.1f %ciB"` over the unit table `"KMGTPE"`. Every size lit shows a person is spelled through it.
- `CompactionOutcome{Ran bool; Depth GCMode; Detail string}` at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`. `Detail` is empty **only** for the zero outcome that did nothing; a pass that ran but could not measure reports the failure in `Detail`.
- `MaintenanceOutcome{Compaction CompactionOutcome; SnapshotsPruned []string; Footprint Footprint}` (`internal/storage/sync.go`). `Footprint` is the zero value exactly when the closing measurement failed.

### 3.7 Remote-cache prune (the other half of push maintenance)

- Keys `remoteMirrorKeys(ctx)` (`remotecache.go`): each git-backed remote's name → the directory name of `dbfactory.GitRemoteCacheKey(url, params)`, Dolt's own path of the remote's cache repository, over `dolt_remotes`' `url` and `params` with the params `openParams` builds (`mirrorKeyOf`); a remote that is not git-backed (`dbfactory.ErrNotGitRemote`, fork patch 8, `FORKS.md`) has no entry.
- `isRemoteCacheKey(name)` (`remotecache.go`): exactly 64 chars (`sha256.Size*2`), all-lowercase, valid hex.
- `remoteCacheBase()` (`remotecache.go`) = `s.mirrorBase`, the store's `MirrorBase(mirrorRoot, doltRootDir)`: `<mirrorRoot>/<first 16 hex of sha256(<doltRootDir>/<database>)>`, under `MirrorRootOf(env)` = `LIT_MIRROR_ROOT` (absolute) or `<user cache dir>/lit/m`; each base holds a `root` file naming the database directory it serves (`mirrorbase.go`).
- `listRemoteCacheKeys(base)` (`remotecache.go`): a non-existent base returns `(nil, nil)`; otherwise directory entries that are dirs and pass `isRemoteCacheKey`.
- **The legality rule** `splitMirrors(keys, onDisk)` (`remotecache.go`): a directory is abandoned when no configured remote's key names it, and live otherwise; a configured remote with no directory changes neither. Both lists are sorted (`remotecache.go`).
- `remoteCachePruneOutcome`, a named type over `remoteCacheCollection{Removed int; Reclaimed int64; Problem string}` (`remotecache.go`). `Report()` (`remotecache.go`):
  `report("remote-cache prune", "abandoned mirror", "abandoned mirrors")` over `remoteCacheCollection.report(job, one, many)`:
  - problem + removals → `"%s: removed %d %s (%s), then failed: %s"`
  - problem only → `job + ": " + problem`
  - removals only → `"%s: removed %d %s, reclaimed %s"`
  - neither → `""`.
- `bytesUnder(root)` (`remotecache.go`) walks and sums the apparent sizes of the files under `root` for the `Reclaimed` figure. An absent root, or a file that vanishes mid-walk, reads zero; any other failure is returned, never a partial sum.
- Eligibility is **re-asked per directory** inside the deletion loop rather than trusted from the plan snapshot (`remotecache.go`).
- `pruneRemoteCache` joins (`joinPruneOutcomes`: counts and bytes summed, problems joined with `"; "`) the abandoned-mirror collection with `collectLegacyRemoteCache(doltRootDir)`, which removes `legacyRemoteCacheBase(doltRootDir)` = `<doltRootDir>/<database>/.dolt/git-remote-cache` as one removal (`"remove the in-repository git remote cache: %v"`), and `sweepOrphanedMirrorBases(mirrorRoot)`, which removes every base `readMirrorBases` lists whose Dolt root (the parent of the recorded database directory) no longer exists, one removal each (`"remove git mirror base %s of deleted %s: %v"`) (`remotecache.go`, `mirrorbase.go`).

### 3.8 The size ceiling and automatic-snapshot retention (`footprint.go`)

- **Parts.** `measureFootprint(doltRootDir, mirrorBase)` walks every part of the store with `bytesUnder`, reading the filesystem only, with no engine and no lock: the chunk store (`ChunkStoreBytes`, which fails on an absent chunk store, so an absent store's footprint is an error), the temp table files (`TempTableFilesDir`; `"measure temp table files: %w"`), the remote cache — the store's mirror base (`"measure the remote cache: %w"`) plus the in-repository `legacyRemoteCacheBase` until the prune removes it (`"measure the legacy remote cache: %w"`), and the snapshots directory (`measureSnapshots`). It runs in the backstop, in `Doctor`, and after an automatic snapshot's take, never on the push path.
- `measureSnapshots` sizes each entry of the snapshots directory once (`"measure snapshot %s: %w"`). A snapshot `automaticSnapshotKind` classifies — a name stamped with one of `automaticSnapshotLabels` (`pre-migrate`, `pre-reconcile`, `lit-downgrade`) — is itemized, newest first, as a `sizedSnapshot`; everything else in the directory (the user's snapshots, a take in flight) is one sum.
- `footprint.contract(ceiling)` renders `storage.Footprint` with five components, in order: `chunk store`, `temp table files`, `automatic snapshots`, `user snapshots` (all governed) and `remote cache` (not governed: its floor is the remote's reachable data, which no local action lowers).
- `storeSizeCeiling` is derived: (`designstore.CompactedBytesAllowance` + `designHistoryCommits` × `designstore.CommitBytesAllowance` + `journalDueBytes`) × (1 + `len(automaticSnapshotLabels)` + `designUserSnapshots`). That is room for a design-size store, the history the default window keeps (`designHistoryCommits` is the window's `re_root_at`) and a journal at the shallow-pass threshold, plus one snapshot of that store per automatic kind and the user snapshots `snapshot.retention_budget` keeps by default (`designUserSnapshots`). The allowances live in the dependency-free leaf `internal/store/designstore`: the design size (`Rows`, 2,800), the `just perf --sizes design` figures measured there, and `HeadroomPercent` (25) over each. `perfbench --sizes design`, run nightly, exits 2 when a re-measured figure passes its allowance. `Store.sizeCeiling` carries it into the retention rule as a value.
- `automaticSnapshotsPerKind = 10`.
- `snapshotsToPrune(f, ceiling)` — pure, the one retention rule. The newest snapshot of each kind always stays. The room the rest may take is the ceiling less the chunk store, the temp table files, the other snapshots and those newest ones. Newest first, each further snapshot stays while its kind holds fewer than `automaticSnapshotsPerKind` and it fits the room left; once one does not fit, it and every older one go. Test `TestSnapshotsToPrune` (`footprint_test.go`).
- `(*Store).pruneAutomaticSnapshots(ctx) (ceilingHold, error)` — the one enforcer: `measureFootprint` (`"measure store footprint: %w"`), then `dbsnapshot.Remove` of each snapshot `snapshotsToPrune` names, stopping at the first removal error or once `ctx` is done (`ctx.Err()`, checked before each removal; the next prune retires the rest). It returns the names removed and the footprint less what was removed, without a second walk. It takes no lock of its own: `migrate` (§8.3), the reconcile (§5.16, step 13), take-remote and `Downgrade` call it inside the commit lock they took their snapshot under, and `MaintainIfDue` (§3.5) calls it holding Dolt's LOCK through its write engine.
- `(*Store).footprint()` measures and renders. `overCeilingWarning(fp)` is `Doctor`'s warning for a store over its ceiling: `"store over its size ceiling: %s against %s; the largest part is the %s at %s"` — the governed bytes, the ceiling, and the largest governed part's name and size.
- Tests: `TestMeasureFootprintReadsEveryPart`, `TestMeasureFootprintOfAnAbsentStoreFails`, `TestTheCeilingBudgetsTheDefaults` (`footprint_test.go`); `TestTheCeilingAgainstOrdinaryUse` (one two-checkout fixture: the store comes back under its ceiling, then, its ceiling lowered below what lit may reclaim, names the part holding the bytes), `TestDoctorReportsAnUnreadableFootprintAndStillChecks` (`footprint_ceiling_test.go`).

---

## PART 4 — Schema guard (`internal/store/sync_schema_guard.go`)

### 4.1 `RemoteSchemaAheadError`

Fields (`sync_schema_guard.go`): `Remote`, `Branch`, and the embedded `storage.Operability` it refuses on (`Schema`, `MaxSupported`, `MissingShape`, `MinWriterSchema`, `MinWriterSchemaErr`, `LockingContract`; `internal/storage/capabilities.go`). It declares `SchemaAheadOfBinary()`, so it is a `model.SchemaAhead` (`sync_schema_guard.go`).

`Operability.Reasons()` (`capabilities.go`) lists each reason the lit may not write the store, the one wording both refusals render: `"its schema lacks tables or columns this binary reads: "` + the missing shape, comma-joined, when not `Readable()`; `"its minimum writer schema is %d, a write rule this binary predates"` when `MinWriterSchema > MaxSupported`; `"its minimum writer schema cannot be read (%v)"`. `Writable()` is `len(Reasons()) == 0`. `Why()` joins them with `"; "`. `StepBack()` is `(LockingContract, MinWriterSchema > MaxSupported && LockingContract > 0)`.

`Error()` (`sync_schema_guard.go`) renders ``"remote %s/%s is at schema version %d, which this binary (support up to %d) may not write: %s"`` (Remote, Branch, Schema, MaxSupported, `Why()`), then ``"; refusing to reconcile onto its head — run `lit upgrade` to install a lit that supports schema version %d"`` (Schema), then, when `StepBack()` is ok, ``", or have whoever owns the remote step it back below contract schema %d with `lit downgrade --schema %d`"``. `EventRecord()` is `Operability.EventRecord("schema_ahead.")` plus `schema_ahead.remote`, `.branch`, `.remote_schema` and `.running_schema_max`.

### 4.2 Guard paths

`refuseSchemaAhead(remote, branch, remoteHead)` (`sync_schema_guard.go`) is the **reconcile's** refusal alone, run by `replayUnderGuard` (`sync_reconcile.go`) on the plan's captured read of the remote head before any write. A push runs no schema-ahead refusal: `refuseSchemaSend` (`sync.go`) judges the head it sends against the remote head's schema (the ceiling on a raise, the raise rule, the lowering rule), so a head at the remote's own schema lands (`design-docs/schema-reversibility.md`). A never-synced branch has no remote head (`unknownRemoteSchema`), which is never ahead.

`headOperability(remoteHead)` (`sync_schema_guard.go`) is what this binary may do with the remote head the caller read, a `storage.HeadOperability` (`capabilities.go`), built only by `JudgedHead(verdict)` or `UnjudgedHead(schema, maxSupported, err)`, its verdict reached only through `Verdict()`, which returns the read's error for a head not judged: the zero value for a remote this store holds no head of, else `s.operability(ctx, atCommit(remoteHead.head), remoteHead.version, s.schemaSupport().Max)`, read AS OF the head, the judgement an open makes of a workspace. A failed `operability` read is not the settle's error: it returns `UnjudgedHead(remoteHead.version, max, err)`, a head not judged, so the landing proceeds (`TestAHeadWhoseVerdictCannotBeReadIsNotJudged`, `head_operability_test.go`). `HeadOperability.Writable()` is a judged verdict's `Writable()`, false for a head not judged; `SchemaAhead()` is known either way; `EventRecord(prefix)` is the verdict's `EventRecord(prefix)`, every value `nil` for a head not judged, plus `<prefix>schema_ahead` and `<prefix>read_error`. Every settle reports it as `RemoteOperability`, and only the settle and the reconcile plan read it; a push reads none.

`refuseSchemaAhead(remote, branch, head)` takes `head.Verdict()`: its error wrapped as `"judge remote %s/%s's head before replaying onto it: %w"` for a head not judged, nil for a writable verdict, else `&RemoteSchemaAheadError{Remote, Branch, Operability: verdict}`.

`trackingHeadHash` (`sync_schema_guard.go`): `SELECT COUNT(*) FROM dolt_remote_branches WHERE name = ?` on `remotes/<remote>/<branch>`; count 0 → `("", false, nil)`; else `commitHashOfRef`.

`remoteHeadSchema(commitHash)` (`sync_schema_guard.go`):
1. **Refuses** unless `isDoltCommitHash(commitHash)` — error `"remote head schema: %q is not a Dolt commit hash"` (`sync_schema_guard.go`). Necessary because `AS OF` cannot take a bound parameter and the hash is interpolated.
2. `schemaVersionAtCommit`.

`schemaVersionAtCommit` (`sync_schema_guard.go`): `SELECT MAX(version_id) FROM goose_db_version AS OF '<hash>'`.
- MySQL 1146 (missing table) → returns `0` (pre-goose remote, never ahead).
- NULL max (empty goose table) → `0`.
- any other error → `"read schema version at %q: %w"`.

`isMissingTableError(err)` (`sync_schema_guard.go`): `errors.As` to `*embedded.MySQLError` with `Number == 1146` — matched on the typed error, not message text.

`isDoltCommitHash(s)` (`sync_schema_guard.go`): exactly **32** characters, each in `0-9` or `a-v` (Dolt's base32 alphabet). Test `TestIsDoltCommitHash` (`sync_schema_guard_test.go`).

### 4.3 Who is and is not guarded

- A push (`pushWithinLock`, which requires its branch): not guarded (`sync.go`). A push at the remote's own schema lands; the ceiling, raise and lowering verdicts are the push's only schema refusals. Test `TestAPushAtTheRemotesOwnSchemaLands` (`sync_schema_guard_test.go`).
- Every reconcile that replays (three-way, combine, take-local, and take-remote carrying purge records): guarded inside `replayUnderGuard` before any write (`sync_reconcile.go`, `sync_unrelated_take.go`). Tests `TestSyncReconcileRefusesWhenRemoteSchemaAhead` (`sync_schema_guard_test.go`), `TestSyncResolveUnrelatedTakeLocalRefusesSchemaAheadRemote` (`sync_unrelated_test.go`).
- **take-remote with no purge records to carry is exempt** — it authors no commit and adopting an ahead head is a safe recovery (`sync_unrelated_take.go`).
- Other tests: `TestRemoteHeadSchemaReadsVersion` (`sync_schema_guard_test.go`), `TestGuardRemoteSchemaAheadDetects` (`sync_schema_guard_test.go`), `TestGuardRemoteSchemaNotAheadAtOrBelowMax` (`sync_schema_guard_test.go`).

---

## PART 5 — Reconcile (`internal/store/sync_reconcile.go`)

### 5.1 Commit message constants

- `reconcileCommitMessage = "reconcile: field-aware merge of remote divergence"` (`sync_reconcile.go`)
- `combineCommitMessage = "reconcile: combine unrelated histories (union of both backlogs)"` (`sync_reconcile.go`)
- `reconcileLiftCommitMessage = "reconcile: lift remote head to current schema"` (`sync_reconcile.go`)
- `takeLocalCommitMessage = "reconcile: take local backlog over unrelated remote history"` (`/Users/bmf/code/links-issue-tracker/internal/store/sync_unrelated_take.go`)
- `takeRemoteCarryMessage(records, carried)` = `"reconcile: carry local " + plurals + " over the adopted remote history"`, the plurals of the store-wide collections carried joined by `" and "` — with purge records alone, "reconcile: carry local purge records over the adopted remote history" (`sync_unrelated_take.go`)

### 5.2 Unrelated-history handling value

`type unrelatedHandling int` (`sync_reconcile.go`) with:
- `detectOnly` (=0, `sync_reconcile.go`): classify as `SyncReconcileUnrelated`, commit nothing.
- `unionCombine` (=1, `sync_reconcile.go`): union both sides via a two-way merge over an empty base.

### 5.3 Scratch branches

- Prefix `reconcileScratchPrefix = "links-reconcile-scratch"` (`sync_reconcile.go`).
- `reconcileScratchName()` = `fmt.Sprintf("%s-%d-%d", prefix, os.Getpid(), time.Now().UnixNano())` (`sync_reconcile.go`).
- `reconcileScratch{spine, read string}` (`sync_reconcile.go`); `newReconcileScratch()` derives `base+"-spine"` and `base+"-read"` from one unique base (`sync_reconcile.go`).
- Role split (`sync_reconcile.go`): `read` is hard-reset once per folded commit (nothing on it is kept); `spine` is hard-reset exactly once (to adopt the remote head) and thereafter only advances by commit.

### 5.4 Snapshot budget

- `reconcileSnapshotLabel = "pre-reconcile"` (`sync_reconcile.go`).
- Retention: `pruneAutomaticSnapshots` (§3.8), the one rule for every automatic kind.
- `IsReconcileSnapshotName(name)` (`sync_reconcile.go`) = `isStampedSnapshotName(name, "pre-reconcile")`.
- `formatReconcileSnapshotLabel(t)` = `fmt.Sprintf("%s-%d", "pre-reconcile", t.UTC().UnixNano())` (`sync_reconcile.go`).
- Test `TestIsReconcileSnapshotNameDisjoint` (`sync_reconcile_schema_skew_test.go`).

### 5.5 Settle policies (`settleFn`)

`type settleFn func(merge.MergeResult) (settlement, error)` (`sync_reconcile.go`); `settlement{export model.Export; pending []merge.ProsePending; proseRecorded int}`. `mergeAndReplay` returns a settle error as is, before the pending check.

- `autonomousSettle` (`sync_reconcile.go`): if `merged.Settled()` returns `ok` → that export, no pending. Otherwise the pending set, `merged.Pending`. **Prose is never auto-committed by picking a side.**
- `(*Store).resolvedSettle(resolutions, actor)` (`sync_reconcile.go`): first honor `merged.Settled()` (the divergence converged on its own between the agent reading and finalizing). Then `merge.MatchProseResolutions(merged, resolutions)` — accepted **only** when the resolutions are an exact bijection with the live pending set. A stale/partial set falls through to the pending set `merged.Pending`, re-surfacing the CURRENT pending. A matched set goes to `landProse(export, texts, actor)` (`sync_reconcile.go`): it copies the issue and event slices; per issue with texts, `storage.ApplyProseFields` (an error is wrapped `land merged text on <id>: …`); when it returns change rows, `newEvent(id, "", proseResolvedReason, actor, changes)` is appended to the events, the issue's `UpdatedAt` becomes the event's `CreatedAt`, and `proseRecorded` grows by the row count. `proseResolvedReason = "merged both sides' text in lit sync reconcile resolve"`. `mergeAndReplay` copies `proseRecorded` to `result.ProseRecorded`. Tests `TestSyncReconcileResolvedRecordsTheMergedText`, `TestSyncReconcileResolvedRecordsNothingForTheProvisionalText` (`sync_reconcile_test.go`). Test `TestSyncReconcileResolvedRejectsStaleResolutions` (`sync_reconcile_test.go`).

### 5.6 Public reconcile entry points

Each runs through `followThenReconcile` (`sync_reconcile.go`): `followRemoteReRoot(..., SyncEntryReconcile)` (§1.5c), then `reconcile`.
- `SyncReconcile(ctx, remote, branch)` (`sync_reconcile.go`) = `reconcile(..., autonomousSettle, detectOnly)`.
- `SyncReconcileResolved(ctx, remote, branch, resolutions, actor)` (`sync_reconcile.go`) = `reconcile(..., s.resolvedSettle(resolutions, actor), unionCombine)` — one finalize path serving both shared-history three-way and unrelated combine (`sync_reconcile.go`).
- `SyncReconcileCombine(ctx, remote, branch)` (`sync_reconcile.go`) = `reconcile(..., autonomousSettle, unionCombine)`. On a divergence **with** a common base it merges through that base like an ordinary reconcile (`sync_reconcile.go`).

### 5.7 `reconcilePlan` and its capture

`reconcilePlan{diverged bool; ahead, behind int64; dataBranch, localHead, remoteHead string; base storage.ReconcileBase}` (`sync_reconcile.go`).

`captureReconcilePlan(ctx, remote, branch)` (`sync_reconcile.go`), run under the already-held commit lock:
1. `SyncFreshness` → `ahead`, `behind`.
2. `fresh.State() != SyncDiverged` → return with `diverged=false` and **no anchors** (`sync_reconcile.go`).
3. `diverged = true`; `trackingRef = "remotes/<remote>/<branch>"`.
4. `activeBranch(ctx, s.db)` → `dataBranch` (`SELECT active_branch()`, `sync_reconcile.go`).
5. `readDoltHead(ctx, s.db)` → `localHead`; error `"read local head: %w"`.
6. `commitHashOfRef(ctx, s.db, trackingRef)` → `remoteHead` (`SELECT commit_hash FROM dolt_log(?) LIMIT 1`, `sync_reconcile.go`; error `"read head of %q: %w"`).
7. `base = fresh.Base`, appended to the store's `reconcileBases`. `reconcileBase(ctx, remote, branch, localHead, remoteHead)`, which freshness ran: `mergeBase(localHead, remoteHead)` sharing a commit → `{Source: merge_base, Commit}`; otherwise `forkPointBase` (§1.5d).

### 5.8 Merge-base and the unrelated-history discriminator

`mergeBaseResult{commit string; hasBase bool}` (`sync_reconcile.go`); `shared() (commit, ok)` (`sync_reconcile.go`).

`mergeBase(ctx, db, ref1, ref2)` (`sync_reconcile.go`):
1. `SELECT DOLT_MERGE_BASE(?, ?)` scanned as `sql.NullString`; the refs are bound and never NULL.
2. any error → `"merge-base of %q and %q: %w"`.
3. otherwise → `{commit: base.String, hasBase: base.Valid}`: a NULL answer is unrelated histories, `hasBase=false`.

### 5.9 The reconcile algorithm (`reconcile`)

`reconcile(ctx, remote, branch, settle, unrelated)` (`sync_reconcile.go`):
1. `requireSyncArg` on remote and branch.
2. Whole body inside `s.withCommitLock` (`sync_reconcile.go`).
3. `captureReconcilePlan`. Copy `Ahead`/`Behind` onto the result.
4. `!plan.diverged` → `result.State = SyncReconcileNotDiverged`, return (`sync_reconcile.go`).
5. `baseCommit, shared := plan.base.Found()`; set `result.LocalHead`, `result.RemoteHead`, `result.BaseCommit` (`sync_reconcile.go`).
6. **If `!shared` (unrelated histories)** (`sync_reconcile.go`):
   a. `s.unrelatedInventory(localHead, remoteHead)` — pure `AS OF` reads under the lock; assigned to `result.Unrelated`.
   b. `unrelated == detectOnly` → `result.State = SyncReconcileUnrelated`, **return before** the schema guard, the scratch sweep, the snapshot, and every reset. Both stores untouched (`sync_reconcile.go`).
   c. `unionCombine` → `replayUnderGuard(..., combineFromAnchors)`.
7. **Else (shared base)** → `replayUnderGuard(..., reconcileFromAnchors)` (`sync_reconcile.go`).
8. Any error → the zero `SyncReconcileResult` is returned (`sync_reconcile.go`).

### 5.10 `replayUnderGuard` — the mutation envelope

`replayUnderGuard(ctx, remote, branch, remoteHead, body)` (`sync_reconcile.go`), in order:
1. `s.guardCommitSchemaAhead(ctx, remote, branch, remoteHead)` — **before any write**, using the captured `remoteHead` so a concurrent fetch cannot shift the decision.
2. `s.deleteBranchesUnder(ctx, reconcileScratchPrefix+"-", "")` (§5.11); an error prints `"lit: reconcile could not sweep stale scratch branches: %v"` to stderr and the reconcile goes on.
3. `scratchBranch := newReconcileScratch()`.
4. `guard := newSnapshotGuard(s.doltRootDir, formatReconcileSnapshotLabel(time.Now()))` — **one** guard carried across all retries, so exactly one snapshot is taken however many attempts run.
5. `retryTransientGCContention(body, s.reconnect)`.

### 5.11 Scratch lifecycle (`runOnScratch`)

A batch (`withBatch`, `inventory-store-core.md` §4.5), a reconcile and the take-one resolvers run through one scratch lifecycle (`scratch_branch.go`). `scratchPrefixes` = `["links-reconcile-scratch-", "lit-reroot/", "lit-batch/"]`: every prefix a scratch branch is named under.

`runOnScratch(ctx, home, branches []string, commit, body)` (`scratch_branch.go`); a reconcile passes `dataBranch`, `[scratch.spine, scratch.read]` and `localHead`:
1. `var created []string`; the cleanup defer is armed **before** the first branch creation, so a failure creating the second branch does not strand the first (`scratch_branch.go`).
2. For each branch in order: `s.checkoutNewAt(branch, commit)` (`CALL DOLT_CHECKOUT('-B', branch, commit)`). `-B` recreates if a prior attempt left it behind. Failure → `"create scratch branch %q: %w"`. Each success appends to `created`.
3. `body()`.
4. Deferred `leaveScratch(context.WithoutCancel(ctx), home, created)` — the caller's cancellation or deadline cannot stop it; its error is joined to the return value with `errors.Join(err, cleanupErr)` (`scratch_branch.go`).

`leaveScratch(ctx, home, created)` (`scratch_branch.go`):
1. `s.checkout(home)`. On success → `deleteBranch(branch, finished)` for each created branch; a delete failure prints `"lit: could not delete scratch branch %q: %v"` to stderr and is **not** promoted.
2. On checkout failure → print `"lit: could not return to branch %q from a scratch branch (%v); rotating connection to recover"`, then `s.reconnect(ctx)` once, which resumes on `home` because `checkout` recorded it. If the rotation fails → return the unrecoverable error `"a scratch run left the store on its scratch branch and could not recover: checkout %q failed (%v); connection rotation failed: %w"`. After a successful rotation the created branches are left for the next sweep.

`deleteBranch(ctx, name, cause)` (`scratch_branch.go`): `CALL DOLT_BRANCH('-D', name)`, a failure wrapped `"delete branch %q: %w"`; every call appends a `storage.ScratchDelete{Branch, Cause, Err}` and marks the store as having looked. `ScratchDeletes()` returns them, oldest first, with whether anything looked; the CLI puts them on the event as `scratch.deletes` (`reportScratchDeletes`).

`deleteBranchesUnder(ctx, prefix, own)` (`scratch_branch.go`): lists through `refHeadsUnder` (`SELECT name, hash FROM dolt_branches`, the prefix compared literally in Go, never with `LIKE`, whose `_` and `%` would widen it; a failed list returns at once), marks the store as having looked, and deletes every match through `deleteBranch`: `own` (the caller's own run's branch, `""` when it made none) as `finished`, every other as `orphan`, since the caller holds the commit lock and no run that owns one is live. A failed delete is collected while every listed branch is still tried, and the collected errors are returned joined.

The branch a session is on is per-connection state, and a fresh connection opens on the database's default branch (`session_branch.go`). `checkout(branch)` and `checkoutNewAt(branch, commit)` record the branch in `s.checkedOut` before switching, and are the only switches of a session's branch; neither rotates on failure. `resumeCheckedOut` puts every fresh connection (`reconnect`, `reopenEngine`) on the recorded branch, `"resume branch %q on the fresh connection: %w"` on failure.

### 5.12 Reading exports at fixed anchors

`resetAndLift(ctx, at commitRead) ([]storage.Unlooped, error)` (`sync_reconcile.go`). `commitRead` is the commit, its role, and the hold bounding its lift: `fetchedHead.read()` for the remote head (its own hold), `unheldRead(role, commit)` for the base, local head, or a folded commit (unbounded). Every error names `at` as `the <role> "<commit>"`:
1. `resetExactlyToRef(commit)`; error `"reset scratch to %v: %w"`. The exact reset drops tables an earlier lift on the branch left untracked.
2. `s.liftWorkingSetToRegistry(ctx, at.hold)`; error `"lift %v to current schema: %w"`.
3. `cutParentLoops(ctx, s.db)`; error `"cut parent loops in %v: %w"`. Returns its cuts.
Only ever run on a scratch branch.

`cutParentLoops(ctx, db) ([]storage.Unlooped, error)` (`sync_reconcile.go`): `loadParentEdges` (every stored `parent-child` edge, no hydration), then `storage.Unloop` on it (`01-data-model.md`), then deletes each cut edge in the working set through `relationWrites.removeRow` (`row_writes.go`), which fails naming the table and the key unless it removed exactly that edge. A commit an older lit or a hand edit wrote can hold a loop, and every read of a commit hydrates, which refuses a loop (`storage.ParentCycleError`); the cut is what lets a sync read such a commit. Tests `TestSyncReconcileCutsALoopTheRemoteHeadHolds`, `TestSyncReconcileCutsALoopTheLocalHeadHolds`, `TestSyncReconcileReplaysALoopAnUnpushedCommitHeldAfterItsRepair` (`sync_parent_loop_test.go`).

`exportAtCommit(ctx, readBranch, at commitRead) (model.Export, []storage.Unlooped, error)` (`sync_reconcile.go`):
1. `s.checkout(readBranch)` — the branch is an **argument**, never inherited from session state; error `"switch to reconcile read branch %q to read %v: %w"`.
2. `resetAndLift(at)`, its error unwrapped.
3. `s.Export(ctx)`; error `"export %v: %w"`. Returned with the lift's cuts.

### 5.13 `mergeAndReplay` — the shared merge/settle/replay tail

`mergeAndReplay(ctx, result, settle, guard, dataBranch, scratch, localHead, remoteHead, remoteSide, base, message, settledState)` (`sync_reconcile.go`):
1. `ours, oursCut = exportAtCommit(scratch.read, localHead)`.
2. `theirs = exportAtCommit(scratch.read, remoteHead)`; its cuts are discarded, because the spine's lift of the same commit makes and reports them.
3. `merged := merge.ThreeWay(s.records, base, ours, theirs)`; a `merged.Conflicts` entry → `model.RecordConflictError{Conflicts: merged.Conflicts}`, with nothing committed (`sync_reconcile.go`).
4. `export, pending = settle(merged)`; then `landStatusSettles(export, merged.StatusSettles)` appends one event per status settle the merge made: action `settle` (`model.ActionSettle`), actor `lit sync`, reason `lit sync landed a status written under another config onto the statuses in force`, the changes `storage.StatusChanges(settle.Before, settle.After)` (a carry keeps the category, and so the close, so in practice the one `status` row), stamped past the newest event of the ticket's lane family in the merged history, the event's attribution naming this checkout (`sync_reconcile.go`). The landing reports them as `Landing.Settled`, `model.SettleRecords(merged.StatusSettles)` (`storage/landing.go`): the CLI prints `carried <n> ticket(s) in <backlog> onto the statuses its config puts in force:` then `  <id> moved <from> -> <to>` per ticket (`describeSettles`, ids quoted as remote), and the trace records `settled` and `settled_moves` (the same lines, comma-separated), zero included (`landing_report.go`).
5. **`len(pending) > 0`** → `result.State = SyncReconcileProsePending`, `result.Pending = pending`, **return with nothing committed**. The data branch is still at `localHead` (`sync_reconcile.go`).
6. `chain = readFoldedChain(ctx, s.db, localHead, remoteSide...)`.
7. `stepper = foldStepper{store, readBranch: scratch.read, chain, base, theirs}`.
8. `landing = commitReplayAndAdvance(guard, dataBranch, scratch, remoteHead, message, export, stepper, oursCut)`.
9. `result.State = settledState`; `result.Pending = nil`; `landing.report(result)`, which sets `Replayed`, `Landing` and `WriterRecord` from the landing.

`reconcileFromAnchors` (`sync_reconcile.go`) = `runOnScratch` + `base := exportAtCommit(scratch.read, baseCommit)` (its cuts discarded: what lands is read from the two heads) + `mergeAndReplay(..., []string{remoteHead, baseCommit}, base, reconcileCommitMessage, SyncReconcileLinearized)`.

`combineFromAnchors` (`sync_reconcile.go`) = `runOnScratch` + `mergeAndReplay(..., []string{remoteHead}, model.Export{}, combineCommitMessage, SyncReconcileCombined)` — the **empty export is the base**, which `merge.ThreeWay` reads as "both sides changed every field from empty", i.e. a two-way union (`sync_reconcile.go`).

### 5.14 Folded-chain provenance

`foldedCommit{hash, message, author string; date time.Time}` (`sync_reconcile.go`).

`foldedChainQuery(columns, head, remoteSide...)` (`sync_reconcile.go`) is `SELECT <columns> FROM dolt_log(?, …)` with `head` and `"^"+c` for each `c` of `remoteSide` bound: the commits `head` reaches that no `remoteSide` commit reaches. One spelling: on unrelated histories (`remoteSide` = the remote head) it is the entire local chain; on a shared base it is exactly the ahead commits; on a fork-point base it is the local commits since the base.

`readFoldedChain(ctx, db, localHead, remoteSide...)` (`sync_reconcile.go`):
1. `foldedChainQuery("commit_hash, committer, email, date, message", localHead, remoteSide...)`.
2. `author = fmt.Sprintf("%s <%s>", committer, email)` (`sync_reconcile.go`).
3. **Abort condition**: if the chain is non-empty and `chain[0].hash != localHead` → error `"folded chain starts at %q, want local head %q"` (`sync_reconcile.go`).
4. Reverse in place (dolt_log is newest-first; replay order is oldest-first) (`sync_reconcile.go`).
Errors: `"read folded chain of %s excluding %v: %w"`, `"scan folded chain commit: %w"`, `"iterate folded chain: %w"`.

`replayStep{export model.Export; stamp commitStamp}` (`sync_reconcile.go`). Two authorities are explicitly separated (`sync_reconcile.go`): the Go-side diff decides which **rows** to write; **Dolt** decides whether a commit exists (empty diff → no commit).

`foldStepper{store, readBranch, chain, base, theirs}` (`sync_reconcile.go`):
- `len()` = `len(chain)` (`sync_reconcile.go`).
- `step(ctx, i)` (`sync_reconcile.go`): `at := exportAtCommit(readBranch, chain[i].hash)`, its cuts discarded; `projected := merge.ThreeWay(f.store.records, f.base, at, f.theirs)`; a collision → `foldCollisionError`; `projected.Provisional()` not ok (a record conflict) → `fmt.Errorf("replay folded commit %s: %w", c.hash, model.RecordConflictError{Conflicts: projected.Conflicts})`; otherwise returns `replayStep{export: export, stamp: commitStamp{Message: c.message, Date: c.date, Author: c.author}}`. Every step reads its own commit including the newest — no special case for the last (`sync_reconcile.go`).

### 5.15 The spine writer

`spineWriter{store, branch, landed model.Export, writerEntry []metaRow}` (`sync_reconcile.go`). `landed` is **not** a parameter; the writer owns it.

`newSpineWriter(ctx, branch)` (`sync_reconcile.go`): `s.checkout(branch)` (error `"switch to reconcile spine branch %q: %w"`), then `s.Export(ctx)` to seed `landed` from a real read (error `"read reconcile spine base state: %w"`), then `s.writerStamp()` and `getMeta` of its key on the spine (error `"read this checkout's writer record entry on the spine: %w"`), seeding `writerEntry` with `stamp.over(held)` (`writer_record.go`): no rows and outcome current when the spine's entry is current, else the one row that says this run, outcome written or, over a row that is not an entry, replaced.

`settle(ctx, next, message) (storage.Landing, bool, error)` (`sync_reconcile.go`) lands the marker: `land` with `commitStamp{Message: message, AllowEmpty: true}` and the meta rows `w.writerEntry.rows`, returning `w.writerEntry.outcome` (not reached on an error). `land(ctx, next, stamp, meta []metaRow) (storage.Landing, error)`: replay steps pass no meta rows; unconditional `s.checkout(w.branch)` first, then `landed, landing, err := landExport(next)` (`rank_collisions.go`: `storage.BreakParentCycles`, then `storage.HomeStranded`, then `separateRankCollisions`; `01-data-model.md`, `04-store-operations.md`), a separation error returned as is, then `replayDeltaOnScratch(diffExports(w.store.records, w.landed, landed), stamp, meta)` (a `diffExports` error returned as is); `w.landed = landed` **only on success**, and `landing` is returned. Every sync write lands here, so no landing commits a parent loop, a ticket outside an epic or a rank key two issues hold. Test evidence: `TestALandingThatCutsAMergedParentCycleStrandsNothing` (`internal/storage/rehome_test.go`); `TestSyncReconcileHomesAChildOfAnEpicPurgedOnTheOtherSide` (`rehome_test.go`); `TestSyncReconcileSeparatesTheKeyTwoReplicasMintedAlike` (`rank_collisions_test.go`).

`replayDeltaOnScratch(ctx, delta, stamp, meta)` (`sync_reconcile.go`): inside `withCommitLock` (re-entrant): one `attemptMutation` (`commit_lock.go`) whose body is `applyExportDelta(ctx, tx, delta)`, then `setMetaRows(ctx, tx, meta)` (`store.go`). **A single attempt, deliberately without the self-rotating transient retry** — an inner retry would rotate a second time inside the outer retry's attempt, past the one rotation its budget is sized for (`sync_reconcile.go`). A transient failure bubbles to `replayUnderGuard`'s outer retry, the replay's one rotation, whose next attempt re-creates both scratch branches as its first op and rebuilds the whole spine from the fixed anchors. Error: `"begin %s tx: %w"`. Test evidence: `TestSyncReconcileCombineRecoversFromTransientFailureMidReplay` (`sync_unrelated_test.go`).

### 5.16 `commitReplayAndAdvance` — the safe replay, step by step

`commitReplayAndAdvance(ctx, guard, dataBranch, scratch, remoteHead, message, export, stepper, localCut) (replayLanding, error)` (`sync_reconcile.go`), where `replayLanding{replayed int; landing storage.Landing; writerRecord storage.WriterRecordOutcome}`:

1. `s.checkout(scratch.spine)`; error `"switch to reconcile spine branch %q: %w"`.
2. `remoteCut = s.resetAndLift(ctx, remoteHead.read())`; error `"adopt on spine branch %q: %w"`. This is the spine's **one and only** reset.
3. `s.commitWorkingSetOnce(ctx, s.db, commitStamp{Message: reconcileLiftCommitMessage})` — the schema-lift DDL, bookkeeping and parent-loop cut land as their own named commit, or **no commit at all** on a current-schema, loop-free head (empty diff). Error `"commit schema lift of %v: %w"` (the remote head's read) (`sync_reconcile.go`).
4. `liftedBase = readDoltHead(ctx, s.db)`; error `"read lifted base: %w"`.
5. `writer = newSpineWriter(ctx, scratch.spine)` — constructed **after** the lift commit.
6. Loop `i = 0 .. stepper.len()-1`: `step = stepper.step(ctx, i)`; `writer.land(step.export, step.stamp)`, its landing discarded; landing error wrapped `"replay folded commit %q: %w"` naming the step's message (`sync_reconcile.go`). One step is read and landed before the next is read — bounded memory.
7. `landing, writerRecord = writer.settle(ctx, export, message)` — the marker commit is **unconditional**, and carries this checkout's writer record entry when the remote head holds it not current (`sync_reconcile.go`). Then `landing.Unlooped = unionUnlooped(localCut, remoteCut, landing.Unlooped)`: each edge once, at its first sighting, compared by `IssueID` and `Parent`.
8. `replayedCommit = readDoltHead(ctx, s.db)`; error `"read replayed commit: %w"`.
9. `landed = countCommitsInRange(ctx, s.db, liftedBase, replayedCommit)`; `replayed = landed - 1` (subtracting the marker) (`sync_reconcile.go`). `countCommitsInRange` (`sync_reconcile.go`) = `foldedChainQuery("COUNT(*)", head, exclusiveBase)`; error `"count replayed commits %s..%s: %w"`.
10. **Snapshot-first**: `guard.ensure(ctx)`; failure → `"snapshot before reconcile: %w"`, aborting **before** the data branch moves (`sync_reconcile.go`).
11. `s.checkout(dataBranch)`; error `"return to data branch %q: %w"`.
12. `CALL DOLT_RESET('--hard', replayedCommit)` — **the single atomic advance of the data branch**; error `"advance %q to replayed commit: %w"` (`sync_reconcile.go`).
13. `s.pruneAfterLanding(ctx)`: `s.pruneAutomaticSnapshots(ctx)` (§3.8), recorded on `SnapshotPrunes`; a failure is **not** promoted — the replay already committed — and the sync session's close prints it and puts it on `reconcile.snapshot_prunes` (`sync_reconcile.go`, `internal/cli/sync.go`).
14. Return `replayLanding{replayed, landing, writerRecord}`.

Invariant: the data branch is at its pre-reconcile head before step 12 and at the complete replayed spine after — never in between.

### 5.17 Reconcile result vocabulary

`SyncReconcileResult` at `/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`: `State`, `Ahead`, `Behind`, `LocalHead`, `RemoteHead`, `BaseCommit`, `Pending []merge.ProsePending`, `Collisions []merge.Collision`, `Unrelated *UnrelatedInventory`, `Replayed int`, `Carried map[string]int`, the embedded `Landing` (`Rehomed []Rehomed`, `Rekeyed []Rekeyed`), `ProseRecorded int`.

States and their string values (`storage/sync.go`):
- `SyncReconcileNotDiverged = "not_diverged"`
- `SyncReconcileLinearized = "linearized"`
- `SyncReconcileProsePending = "prose_pending"`
- `SyncReconcileUnrelated = "unrelated_histories"`
- `SyncReconcileTookLocal = "took_local"`
- `SyncReconcileTookRemote = "took_remote"`
- `SyncReconcileCombined = "combined"`

`Replayed` counts folded commits that **actually landed** (read back off the spine), zero for non-mutating outcomes and for a fold whose every projection was already contained in the spine (`storage/sync.go`).

`Carried` counts, by store-wide collection name, the local records a take-remote carried onto the remote head; a count above zero means local is ahead of the remote by the commit carrying them, which the next push delivers; nil for every other outcome (`storage/sync.go`).

`Landing` names each parent edge the sync cut because it closed a loop, with the loop — cut by the lift of the local head (when its content lands), by the lift of the remote head, or by the settling landing (`storage.BreakParentCycles`) — each ticket it moved into an epic and the epic it now lives in (`storage.HomeStranded`), and each ticket it gave a new rank key, with the key it held and the key it holds now (`separateRankCollisions`); all empty when the backlog kept every rule and for every non-mutating outcome (`storage/sync.go`, `storage/landing.go`). `mergeAndReplay`, take-remote with carried records and take-local set it from the landing.

Tests: `TestSyncReconcileLinearizesDivergenceAndFastForwardPushes` (`sync_reconcile_test.go`), `TestSyncReconcileHoldsProseDivergenceForAgent` (`sync_reconcile_test.go`), `TestSyncReconcileResolvedFinalizesWithAgentText` (`sync_reconcile_test.go`), `TestSyncReconcileHealsSchemaSkew` (`sync_reconcile_schema_skew_test.go`), `TestSyncReconcileCombineIsBoundedOnALargeFoldedChain` (`sync_reconcile_scale_test.go`), `TestSyncReconcileCombinePreservesFoldedProvenance` (`sync_unrelated_test.go`).

---

## PART 6 — Unrelated histories: inventory and the "take" flow

### 6.1 Inventory (`internal/store/sync_unrelated.go`)

`unrelatedInventory(ctx, localHead, remoteHead) (*storage.UnrelatedInventory, error)` (`sync_unrelated.go`):
1. `issuesAtCommit(localHead)`; error `"read local issue inventory: %w"`.
2. `issuesAtCommit(remoteHead)`; error `"read remote issue inventory: %w"`.
3. `recordsAt(ctx, s.db, model.Purges(), localHead)`; error `"read local purge records: %w"`.
4. `recordsAt(ctx, s.db, model.Purges(), remoteHead)`; error `"read remote purge records: %w"`.
5. `records := slices.Concat(localPurges, remotePurges)` — no union, since which of two records of one ticket a union keeps does not change what either names; an id at either head is purged when some record `Names` that head's issue (same id and `created_at`).
6. Returns `{OnlyLocal: setDifference(localIDs, remoteIDs), OnlyRemote: setDifference(remoteIDs, localIDs), OnBoth: setIntersection(localIDs, remoteIDs), Purged: <the purged ids, sorted>}`, where `localIDs`/`remoteIDs` are each head's ids less the purged ones (`sync_unrelated.go`).

`queryAsOf(ctx, db, commitHash, queryFormat, scan)` (`sync_unrelated.go`) — the one AS OF reader; `queryFormat` carries one `%s` for the hash:
- **Refuses** unless `isDoltCommitHash(commitHash)`: `"read as of commit: %q is not a Dolt commit hash"` (`sync_unrelated.go`).
- The query runs with the hash interpolated as a literal; each row goes to `scan`.
- Missing table (MySQL 1146) → **no rows**, not an error — a commit from before the baseline holds no issues, and one from before migration v9 holds no purge records (`sync_unrelated.go`).
- Errors: `"read at %q: %w"`, `"scan at %q: %w"`, `"iterate at %q: %w"`.

`issuesAtCommit(ctx, db, commitHash) (map[string]model.Issue, error)` (`sync_unrelated.go`): `SELECT id, created_at FROM issues AS OF '%s'` through `queryAsOf`; each issue carries only `ID` and `CreatedAt` (`created_at` through `scanTime`), keyed by id.

`recordsAt(ctx, db, c, commitHash)` (`records_sql.go`) is one declared collection's rows at a commit: `selectStoredAt` reads each of its tables, `SELECT <declared columns> FROM <table> AS OF '%s' ORDER BY <key>`, through `queryAsOf`, and the declaration decodes them (`c.DecodeAll`); for purges, `model.Purges()`.

Pure `AS OF` reads: no branch moves, no schema lift — preserving the detection's no-write guarantee (`sync_unrelated.go`).

`UnrelatedInventory{OnlyLocal, OnlyRemote, OnBoth, Purged []string}` with JSON tags `only_local`, `only_remote`, `on_both`, `purged`, all `omitempty` (`/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`). The four slices are sorted and mutually disjoint by construction; `Purged` holds the ids a purge record on either side names, which every resolution drops (`storage/sync.go`). Tests `TestSyncReconcileUnrelatedInventoryPartitionsAllThreeSides` (`sync_unrelated_test.go`); `TestSyncResolveUnrelatedTakeLocalKeepsTheRemotesPurge` and `TestSyncResolveUnrelatedTakeRemoteCarriesTheLocalPurge` assert the `Purged` class (`sync_unrelated_purge_test.go`).

### 6.2 The owner-approval token

`takeApprovalToken(localHead, remoteHead, choice)` (`sync_unrelated_take.go`):
`hex.EncodeToString(sha256.Sum256([]byte("take:" + string(choice) + "\x00" + localHead + "\x00" + remoteHead))[:6])` — a **12-hex-character** digest (first 6 bytes). Deliberately unexported: the only way to obtain a token is to run the take and read its refusal (`sync_unrelated_take.go`). Any commit on either side, or approving one side and running the other, changes the token.

`OwnerApprovalRequiredError` (`sync_unrelated_take.go`): `Choice`, `ApprovalToken` (the token that WOULD authorize right now), `Stale bool`, `LocalHead`, `RemoteHead`, `Ahead`, `Behind`, `Inventory *storage.UnrelatedInventory`.
`Error()` (`sync_unrelated_take.go`):
- `Stale` → `"sync reconcile take %s: the supplied owner approval no longer matches this divergence (the backlog moved, or it was issued for the other side)"`
- else → `"sync reconcile take %s is destructive and requires explicit owner approval"`.

Test `TestSyncResolveUnrelatedOwnerApprovalBindsForkAndSide` (`sync_unrelated_test.go`).

### 6.3 `SyncResolveUnrelated` — the take gate

`SyncResolveUnrelated(ctx, remote, branch, choice storage.UnrelatedResolution, ownerApproval string)` (`sync_unrelated_take.go`):
1. `requireSyncArg` on remote and branch.
2. `!choice.Valid()` → `"resolve unrelated histories: unknown side %q (want %q or %q)"` naming `storage.TakeLocal`/`storage.TakeRemote` (`sync_unrelated_take.go`). `UnrelatedResolution` values: `TakeLocal = "local"`, `TakeRemote = "remote"` (`/Users/bmf/code/links-issue-tracker/internal/storage/sync.go`); `Valid()` at `storage/sync.go`. Test `TestUnrelatedResolutionValid` (`sync_unrelated_test.go`).
3. `followRemoteReRoot(..., SyncEntryReconcile)` (§1.5c), so a re-root this branch can follow reaches step 8 as shared history.
4. Everything below inside `s.withCommitLock` (`sync_unrelated_take.go`).
5. `captureReconcilePlan`; copy `Ahead`/`Behind`.
6. `!plan.diverged` → `SyncReconcileNotDiverged`, return (`sync_unrelated_take.go`).
7. Set `result.LocalHead`, `result.RemoteHead`.
8. **If the divergence HAS a base** → refuse: ``"sync reconcile take applies only to unrelated histories, but the local backlog has a base to merge %s/%s against (%s); run `lit sync reconcile` to field-merge it"``; the parenthesis names where the base came from (`merge_base` or `fork_point`) (`sync_unrelated_take.go`). Test `TestSyncResolveUnrelatedRefusesSharedHistory` (`sync_unrelated_test.go`).
9. `unrelatedInventory(localHead, remoteHead)` → `result.Unrelated` (read **before** the approval check so the refusal can name what would be destroyed).
10. `expected := takeApprovalToken(plan.localHead, plan.remoteHead, choice)`; if `ownerApproval != expected` → return `OwnerApprovalRequiredError{..., Stale: ownerApproval != ""}` with **nothing mutated** (`sync_unrelated_take.go`).
11. `s.applyUnrelatedTake(...)`.

### 6.4 `applyUnrelatedTake` dispatch

`applyUnrelatedTake` (`sync_unrelated_take.go`):
- `storage.TakeRemote` → `carried := s.recordsMissingAt(ctx, plan.remoteHead)` (error returned as is). When any count in `carried` is above zero → `s.replayUnderGuard(ctx, remote, branch, plan, …)` running `takeRemoteCarrying(…, takeRemoteCarryMessage(s.records, carried))` — the **full** envelope including the schema-ahead refusal, so a binary older than the remote head's schema that holds a purge the remote lacks is refused — and, on success, `result.Carried = carried`. Otherwise its **own** snapshot guard (`newSnapshotGuard(..., formatReconcileSnapshotLabel(time.Now()))`), tracking ref `remotes/<remote>/<branch>`, then `retryTransientGCContention(takeRemoteHead)`. **No scratch envelope, no schema-ahead refusal** on that path (`sync_unrelated_take.go`).
- `storage.TakeLocal` → `s.replayUnderGuard(ctx, remote, branch, plan, takeLocalOntoRemoteHead)` — the **full** envelope including the schema-ahead refusal (`sync_unrelated_take.go`).
- default → `"resolve unrelated histories: unhandled side %q"` (`sync_unrelated_take.go`). The combine resolution never reaches this dispatch; it lives on the reconcile boundary.

### 6.5 `takeRemoteHead`

`takeRemoteHead(ctx, result, guard, trackingRef)` (`sync_unrelated_take.go`):
1. `guard.ensure(ctx)`; failure → `"snapshot before take-remote: %w"`.
2. `resetHardToRef(ctx, s.db, trackingRef)`.
3. `s.pruneAfterLanding(ctx)` (step 13 of the reconcile landing); a failure is **not** promoted.
4. `result.State = SyncReconcileTookRemote`.
Idempotent under retry (cached snapshot, fixed ref). The session's working set is left at the adopted head's own schema; the next `Open` lifts it. Tests `TestSyncResolveUnrelatedTakeRemote` (`sync_unrelated_test.go`), `TestSyncResolveUnrelatedTakeRemoteAdoptsAPrePurgeRemote` "nothing to carry" (`sync_unrelated_purge_test.go`).

`takeRemoteCarrying(ctx, result, guard, dataBranch, scratch, localHead, remoteHead, message)` (`sync_unrelated_take.go`), inside `runOnScratch`:
1. `local = exportAtCommit(scratch.read, localHead)`; `theirs = exportAtCommit(scratch.read, remoteHead)` (each lifted to the current schema; both reads' cuts discarded, since only local's store-wide records land).
2. `terminal, err := s.records.Take(theirs, local)` — theirs with each store-wide collection's rows unioned with local's, settled by the collection's tie, cut by the purges that union holds; a conflict → `model.RecordConflictError` (`sync_unrelated_take.go`; `internal/model/records.go`).
3. `commitReplayAndAdvance(ctx, guard, dataBranch, scratch, remoteHead, message, terminal, foldStepper{store: s, readBranch: scratch.read, base: model.Export{}, theirs: theirs}, nil)` — an empty chain, so the spine is the lift commit (none on a current-schema head) and the marker.
4. `result.State = SyncReconcileTookRemote`; `landing.report(result)`.
Tests `TestSyncResolveUnrelatedTakeRemoteCarriesTheLocalPurge`, `TestSyncResolveUnrelatedTakeRemoteAdoptsAPrePurgeRemote` "a purge to carry" (`sync_unrelated_purge_test.go`).

`recordsMissingAt(ctx, commit) (map[string]int, error)` (`sync_unrelated_take.go`): `putRecords(ctx, s.db, s.records.StoreWide(), model.Export{})` (error returned as is), then `putRecordsAt(ctx, s.db, s.records.StoreWide(), commit, model.Export{})` (error → `"read the remote head's records: %w"`; a head with no `purges` table holds none), then `s.records.Missing(held, there)`: per store-wide collection, the count of records the take of the commit's records over local's would land that the commit does not hold as landed — a key the commit lacks, or one whose tie keeps local's record over the commit's — derived from the take's own union, so the count and the carry cannot disagree; a key the commit holds with different content that the collection's tie does not settle → `model.RecordConflictError`.

### 6.6 `takeLocalOntoRemoteHead`

`takeLocalOntoRemoteHead(ctx, result, guard, dataBranch, scratch, localHead, remoteHead)` (`sync_unrelated_take.go`), inside `runOnScratch`:
1. `local, localCut = exportAtCommit(scratch.read, localHead)`.
2. `theirs = exportAtCommit(scratch.read, remoteHead)`, its cuts discarded.
3. `chain = readFoldedChain(localHead, remoteHead)`.
4. `stepper = foldStepper{base: model.Export{}, theirs: theirs...}` — the **same no-base union projection combine uses**, so mid-chain history stays a whole backlog (`sync_unrelated_take.go`).
5. `commitReplayAndAdvance(guard, dataBranch, scratch, remoteHead, takeLocalCommitMessage, terminal, stepper, localCut)` with `terminal, err := s.records.Take(local, theirs)` — the terminal export is **local's content, not the union**, its store-wide records unioned with theirs, cut by both sides' purge records and carrying them, so the marker commit holds the remote's records and no row they name, and its diff is the discard of the remote-only issues (`sync_unrelated_take.go`).
6. `result.State = SyncReconcileTookLocal`; `landing.report(result)`.

Tests: `TestSyncResolveUnrelatedTakeLocal` (`sync_unrelated_test.go`), `TestSyncResolveUnrelatedTakeLocalPreservesFoldedProvenance` (`sync_unrelated_test.go`), `TestSyncResolveUnrelatedTakeLocalKeepsTheRemotesPurge` (`sync_unrelated_purge_test.go`).

### 6.7 Combine

Reached only via `SyncReconcileCombine` or `SyncReconcileResolved`. It is **non-destructive**, so unlike the takes it does not refuse shared history (`sync_reconcile.go`). Tests: `TestSyncReconcileCombineUnionsBothSides` (`sync_unrelated_test.go`), `TestSyncReconcileCombineHoldsAndFinalizesProse` (`sync_unrelated_test.go`).

Detection-only: `TestSyncReconcileDetectsUnrelatedHistories` (`sync_unrelated_test.go`).

---

## PART 7 — Export delta (what the replay actually writes) (`internal/store/export_delta.go`)

### 7.1 Delta types

`tableDelta[K comparable, R any]{remove []K; change []rowChange[R]; add []R}` (`export_delta.go`), where `rowChange[R]{was, now R}` is one row whose value changed under its key; `empty()` at `export_delta.go`.
`exportDelta{issues, relations, labels, records []recordDelta}` (`export_delta.go`), ordered so issues precede everything referencing them; `recordDelta{shape model.TableShape; rows tableDelta[model.RowKey, model.Row]}` is one declared record collection's, one per collection in declaration order. `exportDelta.empty()` at `export_delta.go`.

### 7.2 `diffTable` — the per-table comparison rule

`diffTable(live, wanted []R, key func(R) K, same func(a, b R) bool)` (`export_delta.go`):
1. Index `live` and `wanted` by key.
2. For each row in `live` **in slice order**: queue its key for removal when the key is absent from `wanted`.
3. For each row in `wanted` **in slice order**: queue the row for addition when the key is absent from `live`; otherwise, when `!same(have, row)`, queue `rowChange{was: have, now: row}` as a change.
A changed row is written in place, naming only this binary's columns, so a column a newer schema added keeps its value and no `ON DELETE CASCADE` fires on the row's children; only a row the wanted state lacks is deleted (`export_delta.go`).
Determinism: the input slices are walked, not the maps, so identical inputs produce an identical statement sequence (`export_delta.go`).
For issues, relations and labels `same` is the table writer's `same` (`issueWrites`, `relationWrites`, `labelWrites`; `row_writes.go`): `reflect.DeepEqual` over the value tuple the writer binds, so a row is changed exactly when its in-place write changes the stored row, which that write requires (`updateRow`: one changed row, or the replay fails naming the table and key).

### 7.3 Projections

- relations and labels compare `relationRowValues` and `labelRowValues`, the tuples their writers bind (`relations.go`; `import_export.go`).
- comments, events, purges and plan reviews compare by `sameStored`: `model.Stored.Equal` over the cells the record's tables hold, nested rows included. An event's change rows are part of its stored form, so an event whose changes differ is a changed row (`export_delta.go`).
- `issues` uses `issueRowValues(i)` because `model.Issue` is a hydrated view that also carries labels from another table and, for a container, a lifecycle derived from its children; comparing those made every label edit and every child status change look like an issue-row change (`export_delta.go`).

### 7.4 Keys

- issues: `i.ID` (`model.ID`) (`export_delta.go`)
- relations: `relationKey{srcID, dstID, kind: r.Type}` (`export_delta.go`)
- labels: `labelKey{issueID, name}` (`export_delta.go`)
- comments, events, purges, plan reviews: the row's stored key, `model.RowKey` — its main table's key columns' cells: the id, and for a purge record the issue id and the birth spelled in UTC RFC3339Nano (`export_delta.go`; `internal/model/stored.go`)
Primary-key types live in `internal/store/row_writes.go`, except `model.RowKey` in `internal/model/stored.go` (`export_delta.go`).

### 7.5 Cascade rule

`diffExports(records, prev, next)` (`export_delta.go`):
1. The **issues** diff is computed first.
2. `survivors = cascadeSurvivors(prev.Issues, issues.remove)` (`export_delta.go`, definition `export_delta.go`) — the complement of the removal list, read **off the issues diff** rather than recomputed. The removal list holds only the issues `next` lacks, so a changed issue survives, is written in place, and keeps its children (`export_delta.go`).
3. Each child table's `live` input is `prev`'s rows **filtered to post-cascade survivors**:
   - relations: kept when `survivors[r.SrcID] && survivors[r.DstID]` — a relation cascades away if **either** endpoint does (`export_delta.go`)
   - labels: `survivors[l.IssueID]` (`export_delta.go`)
   - comments, events, plan reviews: `records.Cut(prev, survivors)` keeps each owned record whose issue survives (`export_delta.go`; `internal/model/records.go`)
The schema fact this rests on: every child table is `ON DELETE CASCADE` from issues (and `issue_event_changes` from `issue_events`) (`export_delta.go`).
4. Purge records reference no issue row, so nothing cascades into them: the purge declaration is store-wide, the cut leaves it, and its rows diff against `prev`'s unfiltered (`export_delta.go`).

### 7.6 Application order

`applyExportDelta(ctx, tx, delta)` (`export_delta.go`) applies, in this exact order: issues, relations, labels, then each record collection in declaration order, comments, events, purges, plan reviews, through `deleteStored`, `updateStored` and `insertStored` (`export_delta.go`; `records_sql.go`), each via `applyTableDelta` (`export_delta.go`) which performs **all removals, then all in-place writes, then all additions** for that table (`export_delta.go`). Issues, relations and labels are written in place by `updateIssueTx`, `updateRelationTx` and `updateLabelTx`, whose UPDATE is built with the table's INSERT from one column list by `rowWritesOf` (`row_writes.go`); a changed record's `updateStored` writes its main row through `updateCells` and diffs its nested rows by their key with `diffTable`, applying them through `applyTableDelta` with `deleteStored`, `updateCells` and `insertCells` (`records_sql.go`). Row counts from deletions are deliberately ignored (`export_delta.go`).

---

## PART 8 — Migration runner (`internal/store/migration_runner.go`)

### 8.1 Constants and keys

- `migrationCheckpointPrefix = "pre-migrate"` (`migration_runner.go`)
- `migrationCheckpointRetention = 5` (`migration_runner.go`)
- `migrationDriftRepairCheckpointPrefix = "pre-drift-repair"` (`migration_runner.go`)
- `gooseVersionTable = "goose_db_version"` (`migration_runner.go`)
- `baselineVersion = migrations.Baseline` (`migration_runner.go`)
- `migrationSnapshotLabel = "pre-migrate"` (`migrate_snapshot.go`)

Test hooks: `migrationUpByOneForTest` (`migration_runner.go`) applies **only** to `applyPendingMigrations`, never the reconcile lift; `versionContentDriftRepairForTest` (`migration_runner.go`) replaces the drift repair; `failpointForTest func(at failpoint) error` (`convergence.go`) is consulted by `atFailpoint` before each `ConvergenceStep` run through `attempt` and each `pruneStep`, and an error it returns fails that point in place of its work; steps raised only through `failAt` (`migration`, `drift_repair`, `quarantine_table_shape`, `reconcile_prerequisites_missing`, `reconciled_shape_differs`) are never consulted. `failpoint` is sealed by an unexported method; its only implementations are `ConvergenceStep` and `pruneStep` (`migration_checkpoint_prune`, `drift_checkpoint_prune`, `snapshot_prune`).

### 8.2 Phases

`migrationPhase` (`migration_runner.go`) with `phaseFresh`(0), `phaseAdopt`(1), `phaseManaged`(2) (`migration_runner.go`).
`migrationState{phase; appliedVersion int64; support version.SchemaSupport}` (`migration_runner.go`).
`willMutate()` (`migration_runner.go`): `phaseManaged` → `appliedVersion < support.Max`; every other phase → **true**.

`classifyMigrationState(ctx)` (`migration_runner.go`) — reads only, in this order:
1. `version.CarriedSchemaSupport()` → `support`.
2. `tableExists("issue_history")` — the **legacy marker**. Present → `phaseAdopt` immediately, **regardless of what goose_db_version claims** (`migration_runner.go`). Rationale: `issue_history` is a pre-goose-only table the baseline never creates and `reconcileToBaseline` drops; its presence is conclusive evidence of a pre-goose canonical shape, and this re-routes "buggy older binary fabricated goose rows on a pre-goose workspace" back into `phaseAdopt` (`migration_runner.go`).
3. `tableExists("goose_db_version")` → present → `phaseManaged` with `appliedVersion = recordedMigrationVersion(ctx)`.
4. `verifyBaselineShape(ctx)` → `present == 0` → `phaseFresh`; otherwise `phaseAdopt`.

`recordedMigrationVersion` (`migration_runner.go`): goose `database.NewStore(goose.DialectMySQL, "goose_db_version").GetLatestVersion`; `database.ErrVersionNotFound` → `0, nil`.

`AppliedSchemaVersion(ctx)` (`migration_runner.go`) is a pure read over `classifyMigrationState`.

### 8.3 `migrate` — the outer boundary

`(*Store).migrate(ctx) (storage.Migrated, error)` (`migration_runner.go`):
1. `guard := newSnapshotGuard(s.doltRootDir, formatMigrationSnapshotLabel(time.Now()))`.
2. `op, pruneErr, fail := s.runMigration(ctx, guard)`.
3. On `fail != nil`: `fail.PruneErr = pruneErr`; return `fail`, a `*SchemaConvergenceError`.
4. On success: `Migrated{SchemaAhead: op.schemaAhead(), PruneErr: pruneErr}`. With no snapshot taken, return it. With one → `Snapshot: snap.Name`, then `prune(pruneMigrationSnapshots, "prune migration snapshots", …)` over `s.pruneAutomaticSnapshots(ctx)` (§3.8), joined into `PruneErr`. No prune failure is the returned error (`migration_runner.go`). `Open` keeps the report on the handle, read back through `(*Store).Migrated()`; a sync open reports its bootstrap and the newer schema it served, and a read open that migrated nothing reports only the newer schema it served (`store.go`, `sync.go`, `migration_runner.go`).

**`SchemaConvergenceError`** (`convergence.go`): `{Step ConvergenceStep; Snapshot *dbsnapshot.Taken; PruneErr error; Cause error}`; `Unwrap()` is `Cause`. `Error()`: `"schema convergence step %s failed: %v"` (step token, cause), then, when `Snapshot` is set, `"this open took recovery snapshot %s before migrating; it holds the workspace as it was then:\n  %s"` (name, path), then, when `PruneErr` is set, `"removing old migration checkpoints or snapshots also failed: %v"`. No restore instruction. `EventRecord()`: `storage.MigrationRecoveryFacts(recoverySnapshot(*Snapshot) or nil, PruneErr)` plus `migration.failed_step` = the step token.

**Steps** (`convergence.go`): `ConvergenceStep` int enum with sentinel `convergenceStepCount`; `convergenceSteps [convergenceStepCount]struct{token; act}` declares each step's token and `ConvergenceAct`. `ConvergenceAct`: 0 is no act; `ActClearCause`; `ActRestoreSnapshot`; `ActEscalate`. `String()`, `Act()`, `ConvergenceSteps()` (every step, in order). Tokens and acts, in order: `classify`, `verify_content`, `refuse_unwritable`, `undo_interrupted_step`, `refuse_unreleased`, `drift_checkpoint`, `drift_repair`, `drift_repair_reset`, `commit_standing_writes`, `ensure_quarantine_table` (ClearCause); `quarantine_table_shape` (Escalate); `commit_quarantine_table`, `check_quarantine`, `check_reconcile_prerequisites` (ClearCause); `reconcile_prerequisites_missing` (Escalate); `snapshot`, `reconcile`, `verify_reconciled_shape` (ClearCause); `reconciled_shape_differs` (Escalate); `adopt_drop_legacy_key`, `adopt_version_table` (ClearCause); `adopt_stamp` (RestoreSnapshot); `commit_adoption_stamp`, `migration_provider`, `migration_checkpoint`, `migration`, `commit_migration` (ClearCause); `migration_reset` (RestoreSnapshot); `commit_migration_reset`, `record_quarantine`, `commit_quarantine` (ClearCause).

Builders (`convergence.go`): `attempt(step, work)` = `failAt(step, atFailpoint(step, work))`; `failAt(step, err)` is nil for a nil err, passes a `*SchemaConvergenceError` found in err through unchanged (a callee that named a finer step for its own exit), else wraps err with step. `prune(at, label, work)` labels a failure `"<label>: %w"`. `snapshotted{snap}` has the same `attempt`/`failAt`, setting `Snapshot = &snap`.

### 8.4 `runMigration` — the full sequence

`runMigration(ctx, guard) (operability, error, *SchemaConvergenceError)` (`migration_runner.go`), in exact order:

1. `checkWritable(ctx)`: `classify` — `attempt(stepClassify, assessOperability)`, where `assessOperability` runs `classifyMigrationState`, then `op = s.operability(ctx, liveRevision, state.appliedVersion, state.support.Max)`, and `!op.Readable()` → `s.schemaAheadRefusal(ctx, op)` — then `attempt(stepRefuseUnwritable, refuseUnwritable(ctx, op))`, which refuses `!op.Writable()` with the same `schemaAheadRefusal` before any write. `OpenSync` calls `checkWritable` too; `OpenForRead` calls `assessMigration` (`classify`, then `assessContent`) and never refuses unwritable.
2. **Version-content drift check** — `assessContent(ctx, state, op)`: returns at once when `op.Ahead()` or `state.phase != phaseManaged`; otherwise **independently of `willMutate`** (`migration_runner.go`):
   - `attempt(stepVerifyContent, verifyAppliedVersionsMatchRegistry(ctx, state.appliedVersion))`, with a `*VersionContentMismatchError` taken as data (the drift), not a failure.
   - In `applyMigration`, a drift triggers `repairVersionContentDriftWithRollback(ctx, appliedVersion, mismatch)`; on clean repair, **no error reaches the caller**, and its prune failure is returned beside a nil failure.
3. `!state.willMutate()` → return (no snapshot, no writes).
4. `quarantineGate(ctx, state)` (`migration_runner.go`) — **before** the snapshot guard, so a permanently-quarantined workspace does not accumulate a snapshot per Open: `attempt(stepCommitStandingWrites, commitStandingWrites)` versions writes already standing in the working set under `standingWritesCommitMessage` (a clean working set commits nothing and records no look), then `attempt(stepEnsureQuarantineTable, ensureQuarantineTable)`, then `attempt(stepCommitQuarantineTable, commitWorkingSet(ctx, "migrate: ensure migration_quarantine table"))` — committed **before** `guard.ensure` so it survives a later checkpoint reset — then `attempt(stepCheckQuarantine, checkPendingQuarantine(ctx, effectiveApplied, state.support))`.
6. If `phaseAdopt`: `attempt(stepCheckReconcilePrerequisites, verifyIssuesReconcilable(ctx))` — also **before** the snapshot (`migration_runner.go`); its missing-prerequisites exit is `failAt(stepReconcilePrerequisitesMissing, …)` (`schema_reconcile.go`).
7. `attempt(stepSnapshot, guard.ensure(ctx))`, keeping the returned `dbsnapshot.Snapshot`.
8. `applySnapshotted(ctx, snapshotted{snap}, guard, state)`, whose every failure is built from the snapshot. If `phaseAdopt` (`migration_runner.go`):
    a. `p.attempt(stepReconcile, reconcileToBaseline(ctx, guard))`. Idempotent probe-driven forward migrator; explicitly a historical artifact to which no new operations get added (`migration_runner.go`).
    b. `p.attempt(stepVerifyReconciledShape, verifyBaselineShape(ctx))`. If any gaps remain → `p.failAt(stepReconciledShapeDiffers, "post-reconcile workspace shape still differs from baseline (remaining gaps: %s); reconcile cannot bring this workspace to v1 — the shape is structurally beyond what pre-goose reconcile can recover")` (`migration_runner.go`).
    c. `s.adoptPreGooseWorkspace(ctx, p)`: `p.attempt(stepAdoptDropLegacyKey, clearMetaRows("schema_version"))` (`store.go`); `p.attempt(stepAdoptVersionTable, …)` (construct the goose store, `"construct goose store: %w"`, then `CreateVersionTable`); `p.attempt(stepAdoptStamp, store.Insert(…baselineVersion))`.
    d. `p.attempt(stepCommitAdoptionStamp, commitWorkingSet(ctx, fmt.Sprintf("migrate: adopt pre-goose workspace at v%d", baselineVersion)))`.
9. `s.applyPendingMigrations(ctx, p)`.

### 8.5 `applyPendingMigrations` — the goose loop

`applyPendingMigrations(ctx, p) (pruneErr error, fail *SchemaConvergenceError)` (`migration_runner.go`):
1. `p.attempt(stepMigrationProvider, newGooseProvider(s.db))` — constructed **before** the checkpoint so a construction failure leaves no orphan branch (`migration_runner.go`).
2. `p.attempt(stepMigrationCheckpoint, s.CreateCheckpoint(ctx, "pre-migrate"))` (`migration_runner.go`).
3. `step` closure: uses `migrationUpByOneForTest` when set, else `s.upByOne(ctx, provider)` (`migration_runner.go`).
4. `pruneCheckpoints` closure: `prune(pruneMigrationCheckpoints, "prune migration checkpoints", s.PruneCheckpoints(ctx, "pre-migrate", 5))` (`migration_runner.go`).
5. Loop:
   - `errors.Is(gooseErr, goose.ErrNoNextVersion)` → return `pruneCheckpoints(context.WithoutCancel(ctx))` beside a nil failure: every migration committed, so a prune failure is reported, never the open's failure (`migration_runner.go`).
   - other `gooseErr != nil` → `recoverFrom(stepMigration, stepMigrationReset, result, gooseErr, earnsQuarantine(ctx, result, gooseErr))` (`migration_runner.go`).
   - success → `atFailpoint(stepCommitMigration, commitWorkingSet(ctx, migrationCommitMessage(result)))`; failure → `recoverFrom(stepCommitMigration, stepCommitMigrationReset, result, "commit migration v%d: %w", false)`, so the applied step is reset and earns no quarantine (`migration_runner.go`).
6. `recoverFrom(failed, reset, result, cause, quarantine)` closure: `recoveryCtx := context.WithoutCancel(ctx)`, `fail := s.handleMigrationFailure(recoveryCtx, p, failed, reset, result, cause, quarantine, checkpoint)`, then returns `pruneCheckpoints(recoveryCtx)` beside it: the prune failure rides on the failure's `PruneErr`, never in its cause (`migration_runner.go`).

`earnsQuarantine(ctx, result)` (`migration_runner.go`): false when goose identified no version or `ctx.Err() != nil` (the caller cancelled, so the next open runs the migration again); else true. `migrationIdentity(result)` gives `(result.Source.Version, filepath.Base(result.Source.Path))`, or zero values when `result` or `result.Source` is nil (`migration_runner.go`).

`upByOne(ctx, provider)` (`migration_runner.go`) is bare `provider.UpByOne(ctx)` — the ONE shared forward-step; the test hook wraps it only at the `applyPendingMigrations` call site (`migration_runner.go`).

`migrationCommitMessage(result)` = `fmt.Sprintf("migrate: v%d %s", result.Source.Version, filepath.Base(result.Source.Path))` (`migration_runner.go`).

`newGooseProvider(db)` = `goose.NewProvider(goose.DialectMySQL, db, migrations.FS)` (`migration_runner.go`).

### 8.6 Failure handling and quarantine

`handleMigrationFailure(ctx, p, failed, reset, result, cause, quarantine, checkpoint) *SchemaConvergenceError` (`migration_runner.go`), ordering **reset first, quarantine second**:
1. `version, name := migrationIdentity(result)`; `migration := &MigrationStepError{Version, Name, Cause}` (`migration_runner.go`).
2. `atFailpoint(reset, s.ResetToCheckpoint(ctx, checkpoint.Name))`. Failure → `p.failAt(reset, &CheckpointResetFailedError{Checkpoint, Cause: migration, ResetErr})` — `migration_reset` after a goose failure, `commit_migration_reset` after a commit failure (`migration_runner.go`).
3. `outcome := &CheckpointResetError{Checkpoint, Cause: migration}`. Not `quarantine` → `p.failAt(failed, outcome)`. A failure that earned no quarantine (unknown version, a cancelled caller, GC contention, or a failed step commit) skips quarantine insertion entirely (`migration_runner.go`).
4. `quarantined := migration.quarantine()`, the `&QuarantineBlockError{Version, Name, ErrorText: Cause.Error()}` of the `MigrationStepError`; `atFailpoint(stepRecordQuarantine, s.recordQuarantine(ctx, quarantined))`; failure → `outcome.QuarantineErr = err`, `p.failAt(stepRecordQuarantine, outcome)`, `outcome.Quarantine` nil.
5. `outcome.Quarantine = quarantined`, the value the row was written from — the row is in the working set, committed or not.
6. `atFailpoint(stepCommitQuarantine, s.commitWorkingSet(ctx, fmt.Sprintf("migrate: quarantine v%d %s", quarantined.Version, quarantined.Name)))`; failure → `outcome.QuarantineErr = fmt.Errorf("commit quarantine v%d: %w", quarantined.Version, err)`, `p.failAt(stepCommitQuarantine, outcome)` (`migration_runner.go`).
7. Return `p.failAt(failed, outcome)`.

`recordQuarantine(ctx, q *QuarantineBlockError)` (`migration_runner.go`): `INSERT INTO migration_quarantine (version, name, error_text, created_at) VALUES (?,?,?,?) ON DUPLICATE KEY UPDATE name = VALUES(name), error_text = VALUES(error_text), created_at = VALUES(created_at)` with `created_at = time.Now().UTC().Format(time.RFC3339Nano)`.

`quarantineGate(ctx, state)` (`migration_runner.go`): `effectiveApplied = state.appliedVersion`, but for `phaseAdopt` it is overridden to `baselineVersion` so a quarantine row for the baseline cannot block after adoption (`migration_runner.go`). The table is ensured and committed before it is read, inside the one function, so no caller reads without the ensure.

`checkPendingQuarantine(ctx, appliedVersion, support)` (`migration_runner.go`): `SELECT version, name, error_text FROM migration_quarantine WHERE version > ? AND version <= ? ORDER BY version LIMIT 2` (error `check pending quarantine: %w`). No row → nil. Otherwise `&QuarantineBlockError{...}` for the first row, its `Next` the second row's `QuarantinedMigration{Version, Name}`, nil when there is no second row.

`Unquarantine(ctx, doltRootDir, workspaceID) (Unquarantined, error)` (`unquarantine.go`): opens through `openInitialized(..., engineWrite)`, never calls `migrate()`, and runs `(*Store).unquarantine` under the commit lock: `blockingQuarantine` once — `checkWritable`, then nil when `!state.willMutate()`, else the `*QuarantineBlockError` `quarantineGate` returns, nil when it passes; nil → `NoQuarantineError{}` (`"no quarantine refuses this lit's opens of this workspace, so there is nothing to clear"`, `Satisfied() == true`, asserted as a `model.StateRequestError`). On a pending workspace the gate's ensure may already have committed the quarantine table. Otherwise `DELETE FROM migration_quarantine WHERE version = ?` (error `clear quarantine of v%d: %w`), then `commitWorkingSet(ctx, "unquarantine v%d %s")`; nothing is read after it. A failed commit → `*UnquarantineCommitError{Cleared QuarantineBlockError; Cause error}`, the clear in force because the working set is what the next open reads; `Error()` is `the clear is in force, but its commit did not land, so the next write commits it: %v` then the report. Success → `Unquarantined{Cleared QuarantineBlockError}`, whose `String()` is the report: `cleared the quarantine of migration v%d %q`, then `the next command that opens the store runs it again`, or, when `Cleared.Next` is set, ``migration v%d %q is still quarantined, so the next command that opens the store refuses on it; `lit unquarantine` clears it``. Both types' `EventRecord()` is `clearedFacts(Cleared)`: `unquarantine.cleared_version`, plus `unquarantine.next_version` when `Cleared.Next` is set.

### 8.7 The quarantine table and its self-heal

`quarantineTableStmt` (`migration_runner.go`), verbatim:
```
CREATE TABLE migration_quarantine (
	version    BIGINT NOT NULL,
	name       TEXT NOT NULL,
	error_text TEXT NOT NULL,
	created_at VARCHAR(64) NOT NULL,
	PRIMARY KEY (version)
)
```
`canonicalQuarantineColumns = []string{"version", "name", "error_text", "created_at"}` (`migration_runner.go`).

`ensureQuarantineTable(ctx)` (`migration_runner.go`):
1. `s.tableColumns(ctx, liveRevision, "migration_quarantine")`; error → `"ensure migration_quarantine table: %w"`.
2. `len(cols) == 0` → execute `quarantineTableStmt`.
3. `quarantineShapeMatches(cols)` → nil.
4. else `recreateQuarantineTable(ctx, cols)`.

`quarantineShapeMatches` (`migration_runner.go`): exact set equality — **neither a subset nor a superset** passes.

`recreateQuarantineTable` (`migration_runner.go`):
1. `SELECT COUNT(*) FROM migration_quarantine`; error → `"ensure migration_quarantine table: count rows in stale-shape table: %w"`.
2. `count > 0` → **refuse**: `"migration_quarantine has a non-canonical shape (columns: %s) and %d row(s) of history; refusing to recreate automatically — this needs manual triage, not self-heal"` with the columns sorted (`migration_runner.go`).
3. `count == 0` → `DROP TABLE migration_quarantine` (error `"...: drop stale-shape table: %w"`), then re-execute `quarantineTableStmt` (error `"...: recreate: %w"`).

### 8.8 Version-content drift detection

`alterAddColumnRe` (`migration_runner.go`), verbatim:
`(?is)ALTER\s+TABLE\s+`?([A-Za-z_][A-Za-z0-9_]*)`?\s+ADD\s+COLUMN\s+`?([A-Za-z_][A-Za-z0-9_]*)`?`

`sqlKeywordAfterAddColumn = map[string]bool{"if": true}` (`migration_runner.go`) — discards the `IF` of `ADD COLUMN IF NOT EXISTS` so it registers as unparsed rather than as a bogus column named `if`.

Documented deliberate gap (`migration_runner.go`): MySQL's `ADD <col> <type>` with no `COLUMN` keyword contains no `"ADD COLUMN"` text for the literal count to catch, and is ambiguous with `ADD CONSTRAINT`/`ADD INDEX`/`ADD KEY`/`ADD UNIQUE`. No migration in this registry uses it.

`parseAddColumnTargets(name, up)` (`migration_runner.go`):
1. For each regex match: lowercase the column; skip if it is in `sqlKeywordAfterAddColumn`.
2. `terminatedStatement(up, m[0])`; `!ok` → error `"migration %q: ADD COLUMN statement starting at byte %d has no terminating ';' — cannot isolate it for repair"`.
3. Append `tableColumnTarget{table: lowercased, column, stmt}`.
4. **Loud gate**: `strings.Count(strings.ToUpper(up), "ADD COLUMN") > len(adds)` → error `"migration %q: found %d \"ADD COLUMN\" occurrence(s) in its Up section but alterAddColumnRe recognized only %d — a form such as \"ADD COLUMN IF NOT EXISTS\" or a parenthesized multi-column list is not parsed; widen alterAddColumnRe or rewrite the migration to the plain ADD COLUMN <name> <type> shape"` (`migration_runner.go`).

Tests: `TestParseAddColumnTargetsRecognizesPlainForm` (`migration_runner_test.go`), `...CapturesEachStatementSeparately`, `...ToleratesSemicolonInStringLiteral`, `...RejectsUnrecognizedForm`, `...RejectsMultiColumnForm`.

`terminatedStatement(s, start)` (`migration_runner.go`): scans forward tracking single-quote state; returns the trimmed text through the first **unquoted** `;`. Recognizes only doubled-quote (`''`) escaping, **not** backslash escapes (`migration_runner.go`).

`tableColumnTarget{table, column, stmt string}` (`migration_runner.go`) — `stmt` is the exact statement text, re-executed verbatim by the repair.
`migrationColumnAdds{version int64; name string; adds []tableColumnTarget}` (`migration_runner.go`).

`registryColumnAddsThroughVersion(maxVersion)` (`migration_runner.go`):
1. `migrations.Embedded()`; its error is returned as is.
2. Walk the registry's migrations, already in ascending version order (`bounds.go`).
3. **Skip `v <= baselineVersion` and `v > maxVersion`** (`migration_runner.go`).
4. Read the file, `parseAddColumnTargets(name, gooseUpSection(string(data)))`.

`missingVersionContent(ctx, appliedVersion)` (`migration_runner.go`): for each registered target, look up (and cache per table) `s.tableColumns(ctx, liveRevision, target.table)`; a target whose column is absent becomes a `missingContentTarget{version, name, table, column, stmt}` (`migration_runner.go`). Returned in ascending version order with each version's targets contiguous.

`verifyAppliedVersionsMatchRegistry(ctx, appliedVersion)` (`migration_runner.go`): reports only the **earliest** mismatched version — it walks the leading run of targets sharing `missing[0].version` and names them as `"<table>.<column>"` — returning `&VersionContentMismatchError{Version, Name, Missing}`.

`VersionContentMismatchError.Error()` (`migration_runner.go`):
`"migration v%d %q is recorded as applied, but its registered content is missing from this workspace's live schema: %s\n\nthis usually means the version number was reused for different historical content after this workspace last migrated — the recorded applied version does not reflect what actually ran here"`.

### 8.9 Version-content drift repair

`repairVersionContentDrift(ctx, appliedVersion)` (`migration_runner.go`): executes **every** missing target's captured `stmt` verbatim, in the returned (ascending-version) order — not just the earliest version's. An `ExecContext` failure → `"repair v%d %q: apply %q: %w"`. Each success appends `fmt.Sprintf("%s.%s (v%d %s)", table, column, version, name)`.

**Documented scope limit** (`migration_runner.go`): only `ADD COLUMN` targets are ever tracked or repaired. A version's `ADD CONSTRAINT` or data-backfill statements — explicitly naming `00003_add_resolution.sql`'s `issues_resolution_check` and `00004`'s `redirect_target` backfill — are **never re-applied**, even when the column they depend on was just repaired. `CREATE TABLE`, `ADD CONSTRAINT`-only, `DROP`/`RENAME COLUMN`, and data-only migrations are not tracked as content to verify or repair.

`repairVersionContentDriftWithRollback(ctx, appliedVersion, mismatch)` (`migration_runner.go`):
Returns `(pruneErr error, fail *SchemaConvergenceError)`:
1. `attempt(stepDriftCheckpoint, s.CreateCheckpoint(ctx, "pre-drift-repair"))`.
2. `repairVersionContentDrift`, or `versionContentDriftRepairForTest(ctx)` when that test hook is set; on success, `s.commitWorkingSet(ctx, migrationDriftRepairCommitMessage(repaired))`, whose failure becomes the repair's failure as `"commit version-content drift repair: %w"`. Either failure is wrapped `"repair version-content drift (detected at v%d %q): %w"`, and the reset runs on `context.WithoutCancel(ctx)` through `atFailpoint(stepDriftRepairReset, …)`:
   - reset also fails → `failAt(stepDriftRepairReset, &CheckpointResetFailedError{Checkpoint, Cause: repairErr, ResetErr})` (`migration_runner.go`).
   - reset succeeds → `failAt(stepDriftRepair, &CheckpointResetError{Checkpoint, Cause: repairErr})` (`migration_runner.go`).
3. `prune(pruneDriftCheckpoints, "prune version-content drift repair checkpoints", s.PruneCheckpoints(context.WithoutCancel(ctx), "pre-drift-repair", 5))`, returned as `pruneErr` beside a nil failure — the repair committed, so it never fails the open.

`migrationDriftRepairCommitMessage(repaired)` = `fmt.Sprintf("migrate: repair version-content drift (%s)", strings.Join(repaired, ", "))` (`migration_runner.go`).

Tests: `TestOpenRepairsVersionSlotReuseContentMismatch` (`migration_runner_test.go`), `TestRepairVersionContentDriftWithRollbackResetsOnFailure` (`migration_runner_test.go`), `TestAFailedDriftRepairIsRepairedByTheNextOpen` (`convergence_recovery_test.go`).

### 8.10 Baseline shape verification

`baselineSchema()` (`migration_runner.go`): `migrations.BaselineFileName()` → `migrations.FS.ReadFile(name)` (error `"read baseline migration %q: %w"`) → `parseCreateTableColumns(gooseUpSection(string(data)))`. Zero tables → error `"baseline migration %q defines no tables"`.

`gooseUpSection(sql)` (`migration_runner.go`): finds the case-insensitive index of `"-- +goose up"`; if absent returns the whole input. Otherwise takes from that index, and truncates at the case-insensitive index of `"-- +goose down"` when present.

`parseCreateTableColumns(sql)` (`migration_runner.go`): repeatedly finds `"create table"` case-insensitively, reads the first identifier as the table name, finds the `(`, extracts the balanced paren block, and maps lowercased table name → `columnNames(body)`. `CREATE INDEX` and everything else is ignored. ASCII lowercasing preserves byte indices so the keyword scan and the original-text slicing stay aligned (`migration_runner.go`).

`columnNames(body)` (`migration_runner.go`): for each top-level item, take the first identifier; skip empty and `isConstraintKeyword`; lowercase.

`isConstraintKeyword(token)` (`migration_runner.go`) — uppercased match against exactly: `CONSTRAINT`, `PRIMARY`, `FOREIGN`, `KEY`, `CHECK`, `UNIQUE`, `INDEX`.

`splitTopLevel(body)` (`migration_runner.go`): splits at depth-0, unquoted commas; tracks `'` quoting and `(`/`)` depth.
`parenBlock(s)` (`migration_runner.go`): quote- and depth-aware; unbalanced input yields an empty body and consumes `len(s)`.
`firstIdentifier(s)` (`migration_runner.go`): skips leading whitespace, consumes `isIdentByte` bytes and backticks, then strips backticks.
`isIdentByte(b)` (`migration_runner.go`): `_`, `a-z`, `A-Z`, `0-9`.

`verifyBaselineShape(ctx)` (`migration_runner.go`) is `shapeGaps(ctx, liveRevision, baselineSchema())`. `shapeGaps(ctx, r, schema)` (`migration_runner.go`): for each table in `sortedKeys(schema)` (deterministic, `migration_runner.go`): `tableColumns(ctx, r, table)`; empty → append `"<table>"` to `missing` and continue (`present` NOT incremented); otherwise `present++` and for each expected column absent from the actual set append `"<table>.<column>"`. **Column NAMES only** are compared — not types, constraints, or indexes (`migration_runner.go`).

`tableColumns(ctx, r, table)` (`migration_runner.go`): a zero-row `SELECT * ... LIMIT 0` from `r.table(table)` (the table, or the table `AS OF` r's commit), lowercasing each name `rows.Columns()` returns. An absent table (MySQL error 1146, `isMissingTableError`) yields an empty set. Errors: `"probe columns of %q: %w"`, `"read columns of %q: %w"`.
`tableExists(ctx, table)` (`migration_runner.go`): `SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ? LIMIT 1`; `sql.ErrNoRows` → `false, nil`.

`operability(ctx, r, workspaceSchema, maxSupported)` (`schema_operability.go`) returns a `storage.Operability{Schema: workspaceSchema, MaxSupported: maxSupported}`: at or below `maxSupported`, with nothing read; otherwise `verifyConvergedShape(ctx, r)` (`converged_shape.go`: `shapeGaps` at r against `convergedSchema()`, the embedded `schema_snapshot.sql` with its `--` lines stripped, less the tables `quarantineTableStmt` creates) sets `MissingShape`, and with it empty, `minWriterSchema(ctx, r)` reads `SELECT meta_value FROM meta WHERE meta_key = ?` (`min_writer_schema`), naming `meta` at r: no row → 0; a value `strconv.ParseInt` rejects sets `MinWriterSchemaErr` to `"meta %s = %q is not a schema version: %w"`, and a failed read is the open's error; then `lowestContractAbove(ctx, r, maxSupported)` (`schema_contract.go`) sets `LockingContract`. `Readable()` is `len(MissingShape) == 0`; `Writable()` is `len(Reasons()) == 0`; `SchemaAhead()` is `Schema` when ahead, else 0 (`internal/storage/capabilities.go`).

`schemaAheadRefusal(ctx, op)` (`schema_operability.go`): `&UnsupportedSchemaVersionError{Operability: op, SnapshotName, SnapshotLookupErr, SnapshotsExamined, SnapshotsUnreadable}` from `s.searchRollbackSnapshot(ctx)`. **Performs no write.**

Tests: `TestOpenToleratesAheadOfRegistryWhenBaselineIntact` (`migration_runner_test.go`), `TestOpenToleratesGooseLogWithOnlyAheadRow`, `TestOpenRefusesAheadOfRegistryWhenBaselineCorrupt`, `TestOpenAllowsWorkspaceExactlyAtMax`, `TestOpenToleratesHealthyManagedWorkspace`, `TestWriteOpenRefusesAWorkspaceWhoseWriteRulesItPredates` (`schema_operability_test.go`), `TestWriteOpenWritesAWorkspaceAheadWhoseWriteRulesItKeeps`, `TestAMinWriterSchemaThatIsNotAVersionRefusesWritesOnly`, `TestSyncOpenMeetsTheMinimumWriterSchema`.

### 8.11 Adoption

`adoptPreGooseWorkspace(ctx)` (`migration_runner.go`), in order:
1. `database.NewStore(goose.DialectMySQL, "goose_db_version")`; error `"adopt: construct goose store: %w"`.
2. `store.CreateVersionTable(ctx, s.db)`; error `"adopt: create version table: %w"`.
3. `store.Insert(ctx, s.db, database.InsertRequest{Version: baselineVersion})`; error `"adopt: stamp baseline version: %w"`.
4. `clearMetaRows(ctx, nil, "schema_version")` (`store.go`); error `"adopt: drop legacy schema_version key: %w"`.

Tests: `TestPreGooseAdoptionStampsWithoutRerunningBaseline` (`migration_runner_test.go`), `TestAdoptionDeletesLegacySchemaVersionKey`.

### 8.12 Rollback snapshot search

`searchRollbackSnapshot(ctx, maxSupported)` (`migrate_snapshot.go`) returns a `rollbackSearch{snapshot string; examined, unreadable int; err error}`. `dbsnapshot.List(s.doltRootDir)`; a listing error → `err: "list snapshots: %w"`. For each entry passing `IsMigrationSnapshotName`, newest first: `snapshotWritable`; then a canceled `ctx` → `"stopped looking for a rollback snapshot: %w"` ends the search, counting nothing for that entry; otherwise `examined++`, and an error → `unreadable++`, `"read the schema snapshot %s holds: %w"` kept, the entry passed over; the first writable entry is the `snapshot`. The kept errors are joined into `err`.

`snapshotWritable(ctx, snapshotPath, workspaceID, maxSupported)` (`migrate_snapshot.go`): `openStoreConnection(ctx, snapshotPath, workspaceID, engineRead)` on the snapshot in place, then `classifyMigrationState`: `phaseFresh` → false; otherwise `operability(ctx, liveRevision, appliedVersion, maxSupported).writable()`. The store is closed and a close error joined. The read engine writes nothing to the snapshot's chunk store; it adds only the empty `.dolt/temptf` directory the snapshot omits.

### 8.13 Migration error types

`MigrationStepError{Version int64; Name string; Cause error}` (`migration_runner.go`): a goose step, or its commit, that failed. `Error()` is `migration v%d %q failed: %v`, or `migration (version unknown) failed: %v` when `Version == 0`; `Unwrap() error` is `Cause`. `EventRecord()` records `migration.failed_version`.

`CheckpointResetError{Checkpoint storage.Checkpoint; Cause error; Quarantine *QuarantineBlockError; QuarantineErr error}` (`migration_runner.go`): checkpointed work (the migration run or a drift repair) that failed, after which the reset to `Checkpoint` held. `Quarantine` is the quarantine in force, nil when none; `QuarantineErr` is why recording it did not complete. `Error()` (`migration_runner.go`) is `"%v\n\nthe working set was automatically reset to Dolt checkpoint %q"`, then a line `recording its quarantine failed: %v` when `QuarantineErr` is set, then `"\nthe quarantine is in force; to retry after fixing the migration, clear it:\n  lit unquarantine"` when `Quarantine` is set, else a line `no quarantine is in force, so the next open runs it again` when `QuarantineErr` is set, else a line `the next open runs it again`. `Unwrap() []error`: `[Cause]`, plus `QuarantineErr` and `Quarantine` when set.

`CheckpointResetFailedError{Checkpoint storage.Checkpoint; Cause error; ResetErr error}` (`migration_runner.go`): checkpointed work that failed, after which the reset failed too. `Error()` is `"%v\n\nresetting the working set to Dolt checkpoint %q failed too: %v\nthe working set may still hold the failed work's changes"`; `Unwrap() []error` is `[ResetErr, Cause]`.

Both reset outcomes' `EventRecord()` is `checkpointRecoveryFacts(Checkpoint, recoveryErr)`: `migration.checkpoint` and `migration.recovery_error`, the latter `QuarantineErr` or `ResetErr` (`migration_runner.go`).

`QuarantineBlockError{Version, Name, ErrorText; Next *QuarantinedMigration}` (`migration_runner.go`), `Next` the quarantine the open is refused on once this one is cleared; `EventRecord()` records `migration.quarantine_version`. `Error()` (`migration_runner.go`):
`"migration v%d %q is quarantined after a previous failure:\n  %s\n\nto recover, either:\n  (a) restore from a dbsnapshot: lit snapshots restore <name>\n  (b) clear the quarantine (if transient): lit unquarantine"`.

`UnsupportedSchemaVersionError{storage.Operability; SnapshotName string; SnapshotLookupErr error; SnapshotsExamined, SnapshotsUnreadable int}` (`migration_runner.go`). `Error()` (`migration_runner.go`) composes:
1. `"please upgrade lit ("`, then the clauses joined by `"; "`: `"your workspace is at schema version %d"` (`Schema`), `"this binary supports up to %d"` (`MaxSupported`), each of `Reasons()`, and, when `Readable() && !Writable()`, `"so this binary reads this workspace but does not write to it or sync it"`.
2. `")"`.
3. Always: ``"\n\nto operate this workspace, install a lit that supports schema version %d:\n  lit upgrade\n\n(this is the supported path — `lit upgrade` runs even from this too-old binary, installs the latest release, and refuses a release that cannot operate this workspace.)"`` (`Schema`).
4. If `StepBack()` is ok: ``"\n\nwhoever owns the shared remote can step it back below contract schema %d, so this lit writes to it again, with a lit that carries that contract:\n  lit downgrade --schema %d"`` (the contract, the contract less 1).
5. If `SnapshotName != ""` → `"\n\nif you are stuck and need to roll back this workspace to match this binary:\n  lit snapshots restore %s\n\nthis is a LOSSY recovery — any data written under the newer binary will be discarded."`; else if `SnapshotLookupErr == nil` → `"\n\nno migration snapshot holds this workspace's data in a shape this binary writes; lossy rollback is not possible from this workspace."`.
6. If `SnapshotLookupErr != nil`, after either: `"\n\nsome snapshots could not be read while looking for one to roll this workspace back to: %v"`.
Tests: `TestUnsupportedSchemaVersionMessageShape` (`migration_runner_test.go`), `TestRefusalSurfacesRecoveryDataFromWorkspace`, `TestRefusalReportsUnreadableSnapshots`.

### 8.14 The transient schema lift

`liftWorkingSetToRegistry(ctx)` (`migration_runner.go`):
1. `newGooseProvider(s.db)`; failure → `"construct schema-lift provider: %w"`.
2. Infinite loop calling the **bare** `s.upByOne(ctx, provider)` (never the test hook):
   - `goose.ErrNoNextVersion` → return nil.
   - other error → `"lift working set to registry schema: %w"`.
   - `result == nil` with nil error → **fails loud** rather than spinning: `"lift working set to registry schema: goose returned no result and no error"` (`migration_runner.go`).
It **commits nothing to Dolt, takes no checkpoint, and takes no snapshot** (`migration_runner.go`). Its only caller is the reconcile, on a throwaway scratch branch. Test `TestLiftWorkingSetToRegistryRecoversDowngradedSchema` (`sync_reconcile_schema_skew_test.go`).

---

## PART 9 — Migration snapshot guard (`internal/store/migrate_snapshot.go`)

### 9.1 Snapshot naming and classification

Snapshot names follow dbsnapshot's `<unix-ns>[-<label>]` scheme; the system stamps the label as `"<label>-<unix-ns>"` (`migrate_snapshot.go`).

`isStampedSnapshotName(name, label)` (`migrate_snapshot.go`) — the shared shape rule:
1. Find the first `'-'`; absent → false.
2. `head` (before it) must be all digits.
3. `rest` must have prefix `label + "-"`.
4. The remainder after that prefix must be all digits.
So the full shape is `<unix-ns>-<label>-<unix-ns>`.

`isAllDigits(s)` (`migrate_snapshot.go`): non-empty and every rune in `'0'..'9'`.

Three disjoint classifiers share it: `IsMigrationSnapshotName` (label `"pre-migrate"`, `migrate_snapshot.go`), `IsDowngradeSnapshotName`, and `IsReconcileSnapshotName` (label `"pre-reconcile"`, `sync_reconcile.go`). Because the labels differ, retention (§3.8) counts each automatic snapshot against its own kind, and a name none of them stamped is the user's, which it never removes (`footprint.go`).

Tests: `TestIsMigrationSnapshotNameRejectsUserCollisions` (`migrate_snapshot_test.go`), `TestMigrationPruneSparesUserSnapshots` (`migrate_snapshot_test.go`), `TestRollbackSnapshotIsOneTheOlderLitOpens` (`migrate_snapshot_test.go`), `TestRollbackSnapshotPassesOverAnUnreadableSnapshot` (`migrate_snapshot_test.go`), `TestRollbackSnapshotSearchStopsWhenCanceled` (`migrate_snapshot_test.go`), `TestIsReconcileSnapshotNameDisjoint` (`sync_reconcile_schema_skew_test.go`).

### 9.2 `snapshotGuard`

`snapshotGuard{databaseDir, label string; taken *dbsnapshot.Taken}` (`migrate_snapshot.go`); `newSnapshotGuard` (`migrate_snapshot.go`).

`ensure(ctx)` (`migrate_snapshot.go`): if `taken != nil` return the cached snapshot. Otherwise `dbsnapshot.Take(ctx, stderr, databaseDir, label, RefuseCopyWithoutRoot)`; failure → `"snapshot before migration: %w"`. **Idempotent within one invocation** — this is what makes exactly one snapshot per reconcile survive N GC-contention retries.

`took()` (`migrate_snapshot.go`): `(Snapshot, bool)` discriminating "we have a recovery point" from "no mutation happened".

Helpers must not call `dbsnapshot.Take` directly (`migrate_snapshot.go`).

### 9.3 Paths and labels

`dbsnapshot.DirFor(databaseDir)` (`internal/dbsnapshot/snapshot.go`) = `filepath.Join(filepath.Dir(filepath.Clean(databaseDir)), "snapshots")` — a **sibling** of the dolt directory, matching the commit-lock's sibling convention.

`formatMigrationSnapshotLabel(t)` (`migrate_snapshot.go`) = `fmt.Sprintf("pre-migrate-%d", t.UTC().UnixNano())`.

### 9.4 The snapshot on a failed open

A failure after `guard.ensure` is built by `snapshotted{snap}` from the snapshot `ensure` returned, so its `SchemaConvergenceError.Snapshot` is set; a failure before it carries none (§8.3). The message names the snapshot by name and path as a fact; only the `migration_partially_applied` remediation (`internal/cli/error_output.go`) says to run `lit snapshots restore <name>`.

Tests: `TestMigrateSnapshotFreshDBOpenTakesExactlyOneSnapshot` (`migrate_snapshot_test.go`), `TestMigrateSnapshotNoOpOpenTakesNoSnapshot`, `TestMigrateSnapshotFailureNamesTheSnapshot`, `TestMigrateSnapshotRestoreRoundTripsPreMutationState`, `TestMigrateSnapshotPruneEnforcesRetention`, `TestDataSurvivesFailedMigrationSnapshotRestore`.

---

## PART 10 — Dolt checkpoints (`internal/store/checkpoint.go`)

- `CreateCheckpoint(ctx, prefix)` (`checkpoint.go`): `readDoltHead` → commit SHA (error `"checkpoint: %w"`); `ts := time.Now().UTC()`; `name := fmt.Sprintf("%s-%d", prefix, ts.UnixNano())`; `CALL DOLT_BRANCH(?)` with that name (error `"checkpoint: create branch %q: %w"`). Returns `storage.Checkpoint{Name, Prefix, CreatedAt: ts, Anchor: commitSHA}`.
- `ResetToCheckpoint(ctx, name)` (`checkpoint.go`): `resetHardToRef(ctx, s.db, name)`; error `"checkpoint: %w"` around its `"reset to %q: %w"`. Discards working-set changes **and** any Dolt commits made after the checkpoint.
- `ListCheckpoints(ctx, prefix)` (`checkpoint.go`): `SELECT name, hash FROM dolt_branches WHERE name LIKE ? ORDER BY name` with `prefix+"-%"`. Names failing `parseCheckpointName` are **skipped silently**. `Anchor` set from `hash`. Final sort is by `CreatedAt` ascending (oldest first).
- `PruneCheckpoints(ctx, prefix, retain)` (`checkpoint.go`): `retain < 0` → `"checkpoint: retain must be non-negative, got %d"`. `len(cps) <= retain` → nil. Otherwise deletes `cps[:len(cps)-retain]` (the oldest) with `CALL DOLT_BRANCH('-d', '-f', ?)`; error `"checkpoint: delete branch %q: %w"`. `retain=0` deletes all.
- `parseCheckpointName(name, prefix)` (`checkpoint.go`): requires the exact prefix + `'-'`, and the suffix must round-trip through `%d` unchanged (`fmt.Sprintf("%d", ns) != suffix` → reject). `CreatedAt = time.Unix(0, ns).UTC()`.

Retention in use: `migrationCheckpointRetention = 5` for both `"pre-migrate"` and `"pre-drift-repair"` prefixes (`migration_runner.go`).

---

## PART 11 — `internal/merge`: every merge and conflict rule

Files: `/Users/bmf/code/links-issue-tracker/internal/merge/merge.go`, `collision.go`, `resolve.go`, `resolve_prose.go`.

### 11.1 Signatures

merge.go: `MergeResult struct{ export model.Export; Pending []ProsePending; Collisions []Collision; Conflicts []model.Conflict }` (merge.go; `Collision` is declared at collision.go); `(MergeResult) Settled() (model.Export, bool)`, ok only when `Pending`, `Collisions` and `Conflicts` are all empty (merge.go); `(MergeResult) Provisional() (model.Export, bool)`, ok only when `Collisions` and `Conflicts` are both empty (merge.go); `side uint8`; `issueScope map[string]side` with `admits`; `sidedRows[T any]`; `bothSidesOf[T any]`; `ThreeWay(records model.Registry, base model.Export, local model.Export, remote model.Export) MergeResult` (merge.go); `mapIssues`; `optionalIssuePtr`; `unionIssueIDs`; `issueChanged`; `issueEqual`; `issueProjection` struct; `issueProjectionFrom`; `mergeMembers`; `mergeRelations`; `enforceSingleParent`; `mergeOwned`; `mergeLabels`.

collision.go: `Collision{IssueID string; Ours model.Issue; Theirs model.Issue}` with JSON tags `issue_id/ours/theirs`; `SameEntity{base *model.Issue; ours, theirs model.Issue; oursWS, theirsWS string}` — every field unexported, so outside the package `Classify` is the only way to obtain one; `Classify(base *model.Issue, ours, theirs model.Issue, oursWS, theirsWS string) (SameEntity, *Collision)`; `ancestorOf(base *model.Issue, ours model.Issue) *model.Issue`; `SortCollisions(collisions []Collision) []Collision`.

resolve.go: `ProseField string` with `ProseTitle="title"`, `ProseDescription="description"`, `ProsePrompt="agent_prompt"`, `ProsePlan="plan"`; `ProsePending{IssueID,Field,Base,Ours,Theirs}` with JSON tags `issue_id/field/base/ours/theirs`; `IssueResolution{merged model.Issue; Pending []ProsePending}` with `Settled() (model.Issue, bool)` and `Provisional() model.Issue`; `ResolveIssue(in SameEntity) IssueResolution`; `resolver` struct; `twoTier[T comparable]`; `(*resolver).prose`; `(*resolver).resolveStatus`; `(*resolver).tiebreak`; `typedTiebreak[T ~string]`; `resolveClosePayload`; `closePayload`; `closePayloadOf`; `(*resolver).derivedFlagTime`; `higher[T cmp.Ordered]`; `stateRank`; `stateFromRank`; `boolBase`; `mergeLabelNames`; `presentOr`; `nameSet`; `unionNameSet`; `latest`; `earliestTime`; `cloneTimePtr`.

resolve_prose.go: `type Fingerprint string`; `fingerprintBytes = 6`; `(ProsePending) Fingerprint() Fingerprint`; `ParseFingerprint(text string) (Fingerprint, bool)`; `ProseResolution{Fingerprint, Text}` — **no JSON tags**; `proseKey{IssueID, Field}`; `type ProseTexts map[ProseField]string`; `MatchProseResolutions(result MergeResult, resolutions []ProseResolution) (model.Export, map[string]ProseTexts, bool)`; `SortPending`.

### 11.2 `ThreeWay` — export-level algorithm

Before step 1, after step 0: the merged config in force is `model.InForce(merged.ConfigApplies)`, and every side is carried onto its status set by `carryOnto` (`status.go`): `model.CarryBetween(merged.ConfigApplies, <the side's own config in force>, <the merged one>)` composes each ticket's carry, applied through `Issue.Carried`, and each ticket's carry is kept as a `model.Settle` (the leaf before the carry and after it, `carriedSide.carries`). A status one side's apply renamed is then one status on both sides. `newestStatusEvents` takes each side's newest event (by `model.EventOrdering`) with a `status` change, per issue.

0. `conflicts := records.MergeStoreWide(&merged, base, local, remote)` — each store-wide collection's rows unioned across the three sides by stored key, a key the sides hold with different content settled by the collection's tie (the purge declaration's `Earliest`: the earlier purge, then the actor) or, under a `Conflicting` tie, reported in `Conflicts` — then `base, local, remote = records.ApplyPurges(base, merged.Purges), records.ApplyPurges(local, merged.Purges), records.ApplyPurges(remote, merged.Purges)` — before any row is compared, so a purged ticket (an issue some record `Names`: same id and `created_at`) and every row belonging to it are absent from all three sides and no branch below can keep it; an issue under a purged id with a different `created_at` is kept (merge.go; `Registry.MergeStoreWide` in `internal/model/records.go`, `Registry.ApplyPurges` in `internal/model/purge.go`). Test `TestThreeWayAPurgeOutranksAConcurrentEdit` (`purge_test.go`): local purged/remote edited, remote purged/local edited, and no common ancestor all yield only the unpurged issue (with its edit), no relation, comment, or label of the purged one, and the purge record carried in the merged export. Test `TestThreeWayKeepsAnotherTicketUnderAPurgedID` (`purge_test.go`): with no base, one side holding a record of `x` and the other a ticket `x` born at another instant, the merge keeps that ticket and its comment beside the record.
1. Three id→issue maps from `base.Issues`, `local.Issues`, `remote.Issues`; a duplicate id within one export lets the **last row in slice order** win (merge.go).
2. Candidate id set = union of all three, **sorted ascending** (merge.go).
3. Per id, a copied `*model.Issue` per side, `nil` when absent (merge.go).
4. `localChanged := issueChanged(basePtr, localPtr)`, `remoteChanged := issueChanged(basePtr, remotePtr)` (merge.go).

The four-way presence/change branch (merge.go):

| Condition | Result |
|---|---|
| neither changed | append `baseIssue` if `hasBase`; else nothing (merge.go) |
| only local changed | append `localIssue` if present; else nothing — local deleted, remote untouched → row dropped (merge.go) |
| only remote changed | append `remoteIssue` if present; else nothing (merge.go) |
| both changed, both present, `Classify` returns a `*Collision` | append the collision to the collision list and append `localIssue` unchanged; `ResolveIssue` is not called and no pending entry is added (merge.go) |
| both changed, both present, `Classify` returns a `SameEntity` | `ResolveIssue(same)`; append `resolution.Provisional()` and append its `Pending...` to the export pending list (merge.go) |
| both changed, local only | append `localIssue` — remote removed it, local edited → the surviving edit is preserved (merge.go). Reached only for a row removed **without** a purge record; a purged ticket was dropped from all three sides in step 0 |
| both changed, remote only | append `remoteIssue` (merge.go) |
| both changed, neither present | append nothing — converged removal (merge.go) |

`Classify` is called as `Classify(basePtr, localIssue, remoteIssue, local.WorkspaceID, remote.WorkspaceID)` (merge.go), so `ours` = local, `theirs` = remote, `oursWS = local.WorkspaceID`, `theirsWS = remote.WorkspaceID`. Deletion here is whole-row absence; soft deletion is a `DeletedAt` stamp on a present row and travels through the retention field instead, and a purge travels as a purge record applied in step 0 (merge.go). The result's `Collisions` is `SortCollisions(collisions)` (merge.go).

**`Classify`** (collision.go): when `ours.CreatedAt.Equal(theirs.CreatedAt)` is false it returns `(SameEntity{}, &Collision{IssueID: ours.ID, Ours: ours, Theirs: theirs})`; otherwise it returns a `SameEntity` carrying `ours`, `theirs`, both workspace ids and `ancestorOf(base, ours)`, with a nil `*Collision`. The test is `time.Time.Equal`, so two encodings of one instant in different offsets compare equal (collision.go). The base row takes no part in deciding a collision.

**`ancestorOf`** (collision.go): returns `nil` when `base` is nil or `base.CreatedAt` is not `Equal` to `ours.CreatedAt`; otherwise returns `base`. A base row whose `CreatedAt` differs from the shared instant reaches `ResolveIssue` as no base.

**`SortCollisions`** (collision.go): copies the slice and sorts it by `IssueID`; the input is not mutated.

Collision tests (`collision_test.go`), fixture `plantCollision` = a shared `epic.1` plus an `epic.16` created at a different instant on local (workspace id `"wsA"`) and remote (workspace id `"wsB"`), with different titles and descriptions:
- — `ThreeWay` reports one collision on `epic.16` carrying both rows whole; `Settled()` and `Provisional()` both return `ok=false`; the provisional export's `epic.16` is the local row with its own title and description.
- — identical title and description on both sides, different `CreatedAt`, empty base → zero pending, one collision, `Settled()` `ok=false`.
- — one `CreatedAt` on both sides and no base → `Classify` reports no collision, and `ThreeWay` returns no collisions with `Settled()` `ok=true`.
- — base and ours share `CreatedAt`, theirs differs → collision.
- — ours and theirs share `CreatedAt`, base differs → no collision, and the `SameEntity` has a nil base.
- — base, ours and theirs share `CreatedAt` → no collision, and the base is kept.
- — base, ours and theirs carry three different instants → collision carrying both rows whole.
- — a collided `epic.16` with one relation, comment, label and event per side → the provisional export holds exactly the local side's four rows.

### 11.3 Change detection

`issueChanged = !issueEqual` (merge.go). `issueEqual`: both nil → true; exactly one nil → false; else `reflect.DeepEqual` of the two `issueProjection`s (merge.go).

`issueProjection` (merge.go), built by `issueProjectionFrom` (merge.go), captures: `ID`, `Title`, `Description`, `Prompt`, `Plan`, `Priority`, `IssueType`, `Topic`, `Assignee` (via `issue.AssigneeValue()`), `Rank`, `Lane`, `Labels` (copied via `append([]string{}, issue.Labels...)`, normalizing `nil` and `[]string{}` to the same value), `FollowsUp`, `CreatedAt`, `UpdatedAt`, `Retention` (via `issue.Retention()`), `Capabilities` (via `issue.Capabilities()`).

`Capabilities` carries the whole leaf lifecycle payload — status value, `closed_at`, `resolution`, `redirect_target` (`model.StatusView`, `/Users/bmf/code/links-issue-tracker/internal/model/capabilities.go`) — so a change to any of those four registers as "this side moved" (merge.go). `issue.Capabilities()` returns the empty `Capabilities{}` for containers (`/Users/bmf/code/links-issue-tracker/internal/model/model.go`); for an unhydrated leaf it **panics** through `mustLifecycle` (`model.go`), so `ThreeWay` panics on an unhydrated leaf issue.

Tests: `merge_test.go` (nil vs empty `Labels` compare equal, so JSON round-trip drift does not synthesize changes); `merge_test.go` (`issueChanged` is true for a resolution-only re-close `wontfix`→`duplicate` at identical status and `closed_at`); `merge_test.go` (a JSON-round-tripped hydrated **epic** compares clean); `resolve_test.go` (a `Prompt`-only or `Lane`-only edit is detected and survives).

### 11.4 Merged export assembly (merge.go)

- `mergedIssues` sorted ascending by `ID` (merge.go).
- `scope` is an `issueScope` (`map[string]side`, where `side` is the bit set `fromLocal = 1`, `fromRemote = 2`, `bothSides = 3`, merge.go). Every surviving issue id is set to `bothSides` (merge.go); each collided id is then set to `fromLocal` (merge.go). `scope.admits(id, from)` is `scope[id]&from != 0`, so an id absent from the merged issues admits no side (merge.go). The scope gates every side-table.
- `Version = model.ExportVersion` (merge.go).
- `WorkspaceID = local.WorkspaceID` — remote's is discarded (merge.go).
- `ExportedAt = local.ExportedAt` — remote's is discarded (merge.go).
- `Relations = mergeRelations(scope, base.Relations, local.Relations, remote.Relations)` (merge.go).
- `Labels = mergeLabels(scope, base.Labels, local.Labels, remote.Labels)` (merge.go).
- `Purges` — the union `MergeStoreWide` computed in step 0 of §11.2, sorted by issue id, then birth (merge.go).
- `Comments`, `Events`, `PlanReviews` — `mergeOwned(records, scope, base, local, remote, merged)`: each owned collection's rows by the membership rule, keyed by owning issue and stored key, each side admitted by the scope for the owning issue (merge.go). Test `plan_test.go`: reviews held by base and both sides, plus one only local and one only remote, merge to all three ids once each, in id order (they share one instant).
- `Conflicts = conflicts` — the store-wide keys step 0 could not settle (merge.go).
- `StatusSettles = statusSettles(mergedIssues, local, remote)` — every merged leaf standing in a status other than the one the side its status came from stored before the carry (the local side when its carried status matches the merged one, else the remote side), as that side's own `model.Settle{Before, After}` — its leaf before the carry and after it, from `carriedSide.carries` (merge.go, `status.go`).

`Settled()` returns `(export, len(Pending)==0 && len(Collisions)==0 && len(Conflicts)==0)` (merge.go); `Provisional()` returns `(export, len(Collisions)==0 && len(Conflicts)==0)` (merge.go). Both return the export value alongside `ok`, including when `ok` is false. The export field is unexported, so those two methods are the only access. Tests `resolve_test.go` (pending prose → `Settled()` `ok=false`; a clean merge → `ok=true`) and `collision_test.go` (a collision → `Settled()` and `Provisional()` both `ok=false`).

### 11.5 Side-table rules

**Membership rule** (`mergeMembers`, merge.go), shared by relations, labels and every owned record collection, each supplying its key and the scope question: candidate keys are base ∪ local ∪ remote; a key no single side admits has no row; a side that does not admit a key presents the base's presence for it, so the admitting side decides alone; membership is `twoTier(true, inBase, inLocal, inRemote, presentOr)` — the base always supplied, so an empty base makes every present row an add; a surviving key keeps the row the admitting sides supplied, read in `bothSidesOf` order — locals, then remotes — so on a key both hold the **remote row wins**; a key only in base contributes nothing (merge.go).

**Relations** (`mergeRelations`, merge.go): key is the triple `{Src, Dst, Type}`; a side counts for a key only when `scope` admits **both** `SrcID` and `DstID` from it, so a relation touching a collided id is decided by the local side, and one whose endpoints are held by different sides has no row (merge.go). Then `enforceSingleParent` (merge.go), then sort by `SrcID`, `DstID`, `Type` (merge.go). `Type` values: `"blocked-by"`, `"parent-child"`, `"related-to"` (`/Users/bmf/code/links-issue-tracker/internal/model/relation_type.go`). `blocked-by` and `related-to` are purely additive — test `resolve_test.go` asserts a local `blocked-by` edge and a remote `related-to` edge both survive (2 relations).

**Single parent** (`enforceSingleParent`, merge.go): non-`parent-child` relations pass straight through (merge.go). Parent-child edges are keyed by `SrcID` (the child); the child keeps exactly one edge — the one with the **lexicographically greatest `DstID`** (`!seen || relation.DstID > existing.DstID`) (merge.go). Order-independent. The survivors are appended (merge.go); the caller sorts. Test `resolve_test.go`.

**Parent loops**: the merge applies no acyclicity rule. Two sides that each moved a different ticket under the other (local `a→b`, remote `b→a`) are two children each keeping its one edge, so the merged export holds both — a loop. The landing every merged export goes through cuts it (`storage.BreakParentCycles`, called first by `landExport`; see `land` above). A loop already stored in a commit the sync reads is cut earlier, by that commit's lift (`cutParentLoops`, 5.12). Test: `TestALoopTwoClonesMergeIntoIsCutOnLanding` (`internal/storage/parent_cycle_test.go`: `ThreeWay(...).Provisional()` holds both edges; `BreakParentCycles` keeps `a→b` and returns `Unlooped{IssueID: "b", Parent: "a", Cycle: [a b]}`).

**Comments, events and plan reviews** (`mergeOwned`, merge.go): every owned collection of the registry, read through `OwnedCollection.Held` and written back through `Set` (`internal/model/records.go`), goes through `mergeMembers` — the presence rule labels use — keyed by owning issue and stored key (its id), so a record one side deleted since the base stays deleted, and when both sides carry one id the **remote row wins** (merge.go); a side's row counts only when the `scope` admits the owning issue from that side (merge.go); sorted in each declaration's order (`model.CommentOrdering`, `model.EventOrdering`, `model.PlanReviewOrdering`: the `created_at` instant, then id). Tests `resolve_test.go`, `plan_test.go`.

**Labels table** (`mergeLabels`, merge.go): key `{IssueID, Name}`; a side counts for a key only when `scope` admits its `IssueID` from it (merge.go). Sorted by `IssueID`, `Name` (merge.go). Test `resolve_test.go`: base `[a,b]`, local `[a]`, remote `[a,b]` → merged table is `[a]`; `b` is not resurrected.

Test `collision_test.go` pins the side filter on all four side-tables: for a collided id, only the local side's relation, comment, label and event survive, and none of the local rows is dropped.

### 11.6 `ResolveIssue` — per-row field merge

`ResolveIssue(in SameEntity) IssueResolution` (resolve.go). `base, ours, theirs := in.base, &in.ours, &in.theirs`; `hasBase = base != nil`, and `r.base` is assigned only when `hasBase` (resolve.go). `r.id = ours.ID` (resolve.go). `ours` and `theirs` point at values inside the `SameEntity`, so neither is nil. Outside the package a `SameEntity` comes only from `Classify` (collision.go), so `ours.CreatedAt` and `theirs.CreatedAt` are `Equal`, and `base` is nil unless its `CreatedAt` is `Equal` to that instant too (collision.go).

**The one merge primitive — `twoTier`** (resolve.go):
```
oursChanged   := !hasBase || ours != base
theirsChanged := !hasBase || theirs != base
```
| Case | Result |
|---|---|
| ours moved, theirs didn't | `ours` (resolve.go) |
| theirs moved, ours didn't | `theirs` (resolve.go) |
| neither moved | `ours` (resolve.go) |
| both moved | `tier2(ours, theirs)` (resolve.go) |

With `hasBase == false`, both sides count as changed, so **every field goes straight to Tier 2** (resolve.go). Tier 2 is entered even when both sides moved to the same value, so every tier2 function must be idempotent on equal inputs — all of them are (`higher`, `tiebreak`, `presentOr`, the prose closure).

**Type resolution and basis selection**: `mergedType := twoTier(hasBase, base.IssueType, ours.IssueType, theirs.IssueType, typedTiebreak[model.IssueType](&r))` (resolve.go), assigned with `merged.IssueType = mergedType` (resolve.go). The merged row is built by copying **`ours`**, except when the resolved type differs from `ours.IssueType` and equals `theirs.IssueType`, in which case **`theirs`** is the basis (resolve.go). Consequence: every field `ResolveIssue` does not explicitly re-merge is inherited verbatim from that basis side — lifecycle, and (for containers) status/assignee/close payload.

**Field-by-field** (resolve.go):

| Field | Base operand | Tier 2 policy | Line |
|---|---|---|---|
| `IssueType` | `base.IssueType` | symmetric workspace tiebreak |, |
| `Title` | `base.Title` | prose → `ProsePending{Field:"title"}`, returns `ours` provisionally | |
| `Description` | `base.Description` | prose → `ProsePending{Field:"description"}` | |
| `Prompt` | `base.Prompt` | prose → `ProsePending{Field:"agent_prompt"}` | |
| `Plan` | `base.Plan` | prose → `ProsePending{Field:"plan"}`; pinned by `plan_test.go` (two sides rewriting one plan hold one pending entry carrying base, ours and theirs) | |
| `Priority` | `base.Priority` | `higher` — numerically greater wins; `PriorityUrgent=1` beats `PriorityNormal=0` (`/Users/bmf/code/links-issue-tracker/internal/model/priority.go`) | |
| `Topic` | `base.Topic` | symmetric workspace tiebreak | |
| `Lane` | `base.Lane` | symmetric workspace tiebreak | |
| `Rank` | `base.Rank` | symmetric workspace tiebreak | |
| `Labels` | `base.Labels` | per-name two-tier, `presentOr` at Tier 2 | |
| `ID` | — | always `ours.ID`; never merged | |
| `CreatedAt` | — | `base.CreatedAt` when `hasBase`; else `ours.CreatedAt`, which `Classify` has proven `Equal` to `theirs.CreatedAt` | |
| `UpdatedAt` | — | always `latest(ours.UpdatedAt, theirs.UpdatedAt)`; never two-tier | |
| retention | per-flag booleans | `presentOr`, timestamp slaved | |
| status/assignee/closed_at/resolution/redirect_target | see below | leaves only | |

When `hasBase == false`, `r.base` is the zero `model.Issue`, so all base operands are zero values — and they are ignored anyway since both sides count as changed (resolve.go).

**Prose** (`(*resolver).prose`, resolve.go): Tier 1 takes whichever single side moved the text off base, with **no** agent involvement and no pending entry. Tier 2 (both moved): if `ours == theirs`, the agreed text is returned with **no** pending entry (resolve.go). Otherwise a `ProsePending{IssueID: r.id, Field: field, Base: base, Ours: ours, Theirs: theirs}` is appended and **`ours` is returned as a provisional value** (resolve.go). The engine never picks a prose winner. Pending entries are appended in field order title → description → prompt (resolve.go).

**Label names** (`mergeLabelNames`, resolve.go): converts base/ours/theirs to sets, iterates the union, applies `twoTier(hasBase, inBase, inOurs, inTheirs, presentOr)` per name. Semantics: added by either → kept; removed by exactly one while the other left it → **stays removed**; removed by both → removed; both add → kept. Returns `nil` (not an empty slice) when nothing survives; else sorted ascending. Tests `resolve_test.go` (base `[keep]`, ours `[keep,ours]`, theirs `[keep,theirs]` → `[keep, ours, theirs]`), `resolve_test.go` (base `[a,b]`, ours `[a]`, theirs `[a,b]` → `[a]`).

**Leaf lifecycle** (`resolveStatus`, resolve.go) — runs only when `!mergedType.IsContainer()` (resolve.go; `IsContainer()` is true only for `epic`, `/Users/bmf/code/links-issue-tracker/internal/model/issue_type.go`):
- Both sides arrive carried onto the merged status set, so each status is a name of that set or a name it does not define, which a carry leaves where it stands. Base operands read only when `hasBase`; else `baseStatus = ""`, `baseAssignee = ""` (resolve.go).
- **status**: `twoTier(hasBase, baseStatus, ours.StatusName(), theirs.StatusName(), statusRule.pick)` (resolve.go). Tier 2 is `statusRule.pick` (`status.go`): each side ranked by its leaf's `Category()`, the side in the further category (not started < active < finished) wins; within one category, the side whose newest status event (`newestStatusEvents`, which skips an event that is not `Decided()`, a `settle`) is the later one (`newerSide`, `model.EventOrdering`, merge.go); with neither deciding, the symmetric tiebreak.
- **assignee**: `twoTier(hasBase, baseAssignee, ours.AssigneeValue(), theirs.AssigneeValue(), r.tiebreak)` written to `merged.Assignee` (resolve.go).
- **closed_at / resolution / redirect_target**: computed on every merge: `closedAt = earliestTime(ours.ClosedAtValue(), theirs.ClosedAtValue())` — earliest non-nil, cloned (resolve.go); `resolution, redirectTarget = resolveClosePayload(ours, theirs, r.tiebreak)` (resolve.go). `HydrateStatus` keeps them on a finished merged status and drops them on any other.
- Re-hydration via `model.HydrateStatus(merged, model.StatusView{...}, set)` on the merged status set (resolve.go); a returned error **panics** (resolve.go).
- A merged **container** inherits its lifecycle, status, assignee, and close payload untouched from the basis side — never merged.

Status table test `TestResolveIssueStatusTwoTier` (resolve_test.go), all asserting zero pending (default set unless noted; the custom set is `todo`, `icebox` / `doing`, `qa` / `shipped`, `dropped`):

| base | ours | theirs | newer side | want |
|---|---|---|---|---|
| plan | plan | plan | — | plan |
| closed | open | closed | — | **open** (reopen via Tier 1) |
| open | open | plan | — | plan |
| plan | plan | review | ours | review (only theirs moved) |
| open | plan | closed | ours | closed (further category) |
| closed | open | plan | ours | plan (both moved off closed; further category) |
| plan | impl | review | ours | impl |
| plan | impl | review | theirs | review |
| plan | impl | review | — | review (workspace tiebreak) |
| todo | qa | dropped | ours | dropped (custom) |
| doing | icebox | qa | ours | qa (custom) |
| doing | todo | icebox | theirs | icebox (custom) |

Status-carry tests (`status_test.go`): `TestThreeWayStatusBothMovedTakesTheFurtherCategory`, `TestThreeWayStatusSameCategoryTakesTheNewerStatusEvent`, `TestThreeWayStatusWrittenUnderARenamedConfigLandsInTheNewName`, `TestThreeWayStatusUnderConcurrentAppliesLandsInTheWinnersName`.

Also: `resolve_test.go` (priority base normal / ours urgent / theirs normal → urgent); `resolve_test.go` (both closed at t2/t1 → `closed_at` = t1; reopen → `closed_at` **nil** even though theirs carries one); `resolve_test.go` (`ID` stays `i1` and `CreatedAt` is the shared instant `t0`, both with a base carrying `t0` and with a base carrying `t2`, which `Classify` drops); `resolve_test.go` (`base = nil`: `plan` vs `closed` → closed, the further category, and the diverged title yields exactly one `ProseTitle` pending).

**Tiebreak** (`(*resolver).tiebreak`, resolve.go): if `oursWS != theirsWS`, the value from the **lexicographically greater workspace id** wins (`oursWS > theirsWS` → `ours`, else `theirs`). If the workspace ids are equal (the code calls this "defensive"), the **lexicographically greater value** wins (`ours >= theirs` → `ours`, else `theirs`). Symmetric by construction. `typedTiebreak[T ~string]` wraps it for named string types (resolve.go). Tests `resolve_test.go` (topic base `root`, ours `alice`@wsA, theirs `bob`@wsB → `bob`, same under argument swap), `resolve_test.go` (same for `Assignee`).

**Close payload atom** (`resolveClosePayload`, resolve.go; `closePayloadOf`, resolve.go): `closePayloadOf` projects a side to `{resolution, target}`; if `ResolutionValue()` is nil the whole payload is empty and `target` is read only under a non-nil resolution — so `{resolution:"", target:"x"}` is unconstructible. Branch order (resolve.go):
1. `o == t` (struct equality) → that payload.
2. `o.resolution == ""` → `t` wins.
3. `t.resolution == ""` → `o` wins.
4. resolutions differ → `tiebreak(o.resolution, t.resolution)`; the winning resolution's **own** payload, target included, is taken whole.
5. same resolution, `o.target == ""` → `t`.
6. same resolution, `t.target == ""` → `o`.
7. same resolution, two real targets → `tiebreak(o.target, t.target)` selects the whole payload.
Return `(nil, nil)` when the winning resolution is empty; else `(*model.Resolution, *string)` with `target` nil when the winner's target is empty. It never mixes one side's resolution with the other side's target.

`TestResolveClosePayloadAtomicity` (resolve_test.go) runs each row in **both** argument orders with a "larger string wins" stand-in tiebreak:

| ours | theirs | want resolution | want target |
|---|---|---|---|
| closed, none | closed, none | `""` | `""` |
| closed, none | duplicate/`links-canon` | `duplicate` | `links-canon` |
| obsolete/`""` | duplicate/`links-canon` | `obsolete` | `""` |
| duplicate/`""` | duplicate/`links-canon` | `duplicate` | `links-canon` |
| duplicate/`links-aaa` | duplicate/`links-bbb` | `duplicate` | `links-bbb` |
| duplicate/`links-canon` | duplicate/`links-canon` | `duplicate` | `links-canon` |

End-to-end guard `resolve_test.go`: open-vs-redirecting-close → closed with `redirect_target = links-canon`; a reopen winning on state → `RedirectTargetValue() == nil`.

**Retention** (resolve.go): each side's retention is projected to the two-timestamp wire pair via `model.RetentionTimestamps` (resolve.go; encoder at `/Users/bmf/code/links-issue-tracker/internal/model/lifecycle/retention.go`). Each flag merges independently through `derivedFlagTime(base bool, ours, theirs *time.Time)`: `set := twoTier(hasBase, base, ours != nil, theirs != nil, presentOr)`; `!set` → `nil`; else `earliestTime(ours, theirs)` (resolve.go). The timestamp is **derived** from the resolved flag, never merged on its own. `boolBase(t, hasBase) = hasBase && t != nil` (resolve.go). The pair is folded back via `model.RetentionFromTimestamps`, whose rule is `deletedAt != nil → Deleted; archivedAt != nil → Archived; else Live` — **deletion dominates** (`/Users/bmf/code/links-issue-tracker/internal/model/lifecycle/retention.go`). Retention merges for containers as well as leaves — it runs before the `IsContainer` gate (resolve.go).

`TestResolveIssueRetentionRaces` (resolve_test.go):

| scenario | result |
|---|---|
| no base; ours Archived@t1, theirs Deleted@t2 | `Deleted{At: t2}` |
| live base; ours Archived@t1, theirs Deleted@t2 | `Deleted{At: t2}` |
| no base; Deleted@t2 vs Deleted@t1 | `Deleted{At: t1}` (earliest) |
| Deleted@t1 base; ours restored, theirs unchanged | `Live` |
| Archived@t1 base; ours unarchived, theirs unchanged | `Live` |
| Archived@t1 base; both unarchived | `Live` (convergent clear via Tier 2) |
| Deleted@t1 base; both restored | `Live` |

Plus `resolve_test.go`: both archive (t2 vs t1) off a live base → `Archived{At: t1}`; only ours archives at t2 → `Archived{At: t2}`.

**Time helpers**: `latest(a,b)` = `a.After(b) ? a : b`, ties yield `b` (resolve.go). `earliestTime(a,b *time.Time)`: `a == nil` → clone of `b`; `b == nil` → clone of `a`; `a.Before(*b)` → clone of `a`; else clone of `b`, so ties yield `b`; every result is a fresh pointer via `cloneTimePtr`, which returns nil for nil (resolve.go). `higher[T cmp.Ordered]` = `ours >= theirs ? ours : theirs` (resolve.go).

`IssueResolution.Settled()` → `(merged, len(Pending)==0)` (resolve.go); `Provisional()` → `merged` unconditionally (resolve.go); `merged` is unexported. Test `resolve_test.go`.

### 11.7 Prose resolution surface (`resolve_prose.go`)

**There is no text-diff machinery in this package.** No line-level or hunk-level diffing, no `<<<<<<<`/`=======`/`>>>>>>>` conflict markers, no diff3, no similarity heuristics. A prose conflict is whole-field: the three complete strings travel in `ProsePending{Base, Ours, Theirs}` (resolve.go, populated by `resolver.prose` at resolve.go, the append at resolve.go), and the agent's answer is one complete replacement string `ProseResolution.Text` (resolve_prose.go) assigned wholesale to the field (resolve_prose.go).

**`Fingerprint()`** (resolve_prose.go): `Fingerprint(hex.EncodeToString(sha256.Sum256([]byte(p.IssueID + "\x00" + string(p.Field) + "\x00" + p.Base + "\x00" + p.Ours + "\x00" + p.Theirs))[:fingerprintBytes]))` with `fingerprintBytes = 6` (resolve_prose.go) — a **12-lowercase-hex-character** truncation of SHA-256 over the issue id, the field name and the three texts joined by NUL bytes. The same field text diverged identically on two issues yields two different fingerprints.

**`ParseFingerprint(text)`** (resolve_prose.go): returns `(Fingerprint(text), true)` only when `hex.DecodeString(text)` succeeds, yields exactly `fingerprintBytes` bytes, and `hex.EncodeToString` of those bytes equals `text`, so only exactly 12 lowercase hex characters pass; anything else returns `("", false)`.

**`MatchProseResolutions(result, resolutions) (model.Export, map[string]ProseTexts, bool)`** (resolve_prose.go):
1. Builds `pendingByFingerprint map[Fingerprint]proseKey` from `result.Pending`: live `Fingerprint()` → `{IssueID, Field}` (resolve_prose.go). Pending fields that share a fingerprint collapse to one entry (last wins).
2. Per supplied resolution, looked up by `resolution.Fingerprint`:
   - **Reject** (`return model.Export{}, nil, false`) if the fingerprint is not in `pendingByFingerprint` (resolve_prose.go).
   - **Reject** if the looked-up `{IssueID, Field}` already has a text in this call — a second resolution for one field (resolve_prose.go).
   - Else record `resolvedByKey[key] = resolution.Text` (resolve_prose.go).
3. **Reject** if `len(resolvedByKey) != len(result.Pending)` — the completeness gate, counted against the pending slice rather than `pendingByFingerprint`, so pending fields that collapsed to one fingerprint entry fail it (resolve_prose.go).
4. **Reject** if `result.Provisional()` returns `ok=false`, which it does when the merge holds an id collision (resolve_prose.go; merge.go).
5. On success: returns the provisional export unchanged, the texts regrouped from `resolvedByKey` as `map[issueID]ProseTexts`, and `true` (resolve_prose.go). Nothing is written into the export.
6. Pure — no IO, no clock (resolve_prose.go).

Every rejection returns the **zero** `model.Export{}` and nil texts paired with `false` (resolve_prose.go).

**`SortPending`** (resolve_prose.go): copies the slice and sorts by `IssueID`, then `Field` (raw string, so `"agent_prompt" < "description" < "plan" < "title"`). Does not mutate the input. Not called anywhere inside the package.

Prose tests (`resolve_prose_test.go`), fixture `prosePendingFixture` = one issue `i1` with concurrent title *and* description rewrites → exactly 2 pending; `fingerprintOf` returns a pending field's live fingerprint:
- — exact bijection with live fingerprints returns `{title: merged-title, description: merged-desc}` for `i1` alone, and the export's title is the provisional one.
- — one resolution for a two-field pending set → rejected.
- — fingerprint `"deadbeefcafe"`, which names no live conflict, plus a valid description resolution → whole set rejected.
- — two resolutions carrying the title's fingerprint plus the description's → rejected; the comment notes the count gate alone cannot catch this.
- — issues `i1` and `i2` with the same title rewrite on each → 2 pending fields; resolving each by its own fingerprint succeeds and returns each issue its own merged text.
- — `ParseFingerprint` returns a live fingerprint unchanged and refuses `""`, `"deadbeef"`, `"deadbeefcafe00"`, `"DEADBEEFCAFE"`, `"deadbeefcafg"`, and `"i1:title:<live fingerprint>"`.
- — fixture `proseAndCollisionFixture` holds one pending title and one id collision; an exact bijection is rejected, the texts are nil, and the returned export has no issues.

### 11.8 Errors, sentinels, aborts in `internal/merge`

The package declares **no** error type, no sentinel `var Err...`, and **no function returns `error`**. Every failure is a `bool` second return: `MergeResult.Settled` (merge.go), `MergeResult.Provisional` (merge.go), `IssueResolution.Settled` (resolve.go), `ParseFingerprint` (resolve_prose.go), `MatchProseResolutions` (resolve_prose.go).

The only explicit abort is `panic(err)` when `model.HydrateStatus` returns an error inside `resolveStatus` (resolve.go). Implicit panics reachable from this package: `issueProjectionFrom → issue.Capabilities() → mustLifecycle` on an unhydrated non-container (`/Users/bmf/code/links-issue-tracker/internal/model/model.go`), reached from `issueChanged` for every id (merge.go); `model.RetentionTimestamps` on an illegal retention variant (`/Users/bmf/code/links-issue-tracker/internal/model/lifecycle/retention.go`), called at resolve.go; `merged.SetRetention(...)` on an illegal retention variant (`model.go`), called at resolve.go. `ResolveIssue` dereferences no caller-supplied pointer that can be nil: `ours` and `theirs` are addresses of `SameEntity` fields, and `base` is dereferenced only when `hasBase` (resolve.go).

### 11.9 Ordering and determinism

- Candidate issue ids sorted ascending before iteration (merge.go) — pending order, collision discovery order and merge order are deterministic.
- Merged issues sorted by `ID` (merge.go); collisions by `IssueID` (merge.go, collision.go); relations by `(SrcID, DstID, Type)` (merge.go); comments by `ID` (merge.go); events by `ID` (merge.go); label table by `(IssueID, Name)` (merge.go); label names on a row ascending (resolve.go); `SortPending` by `(IssueID, Field)` (resolve_prose.go).
- Every Tier-2 policy is symmetric in its two inputs — `higher` (resolve.go), `presentOr` (resolve.go), workspace `tiebreak` (resolve.go), `resolveClosePayload` (resolve.go, verified in both orders at resolve_test.go) — so both machines compute the same winner without a clock and without knowing which side is "ours".
- Causality comes from the merge-base, not timestamps: `UpdatedAt` is never consulted to pick a field winner and is itself an output (resolve.go). `CreatedAt` is consulted only by `Classify` and `ancestorOf`, to decide whether two rows are one ticket and whether the base row is its ancestor (collision.go); the merged `CreatedAt` is an output (resolve.go). The merge-base rule is stated at resolve.go.
- The single-parent winner (`max DstID`, merge.go) is an order-independent function of the data.
- Non-deterministic residue: map-iteration order feeds `enforceSingleParent` (merge.go); it is followed by an order-independent selection rule and a final sort.

### 11.10 Additional test-pinned merge behaviors

- `merge_test.go` — concurrent title rewrite through `ThreeWay` yields exactly one pending with `IssueID="i1"`, `Field=ProseTitle`, `Base="issue"`, `Ours="local-change"`, `Theirs="remote-change"`.
- `merge_test.go` — with a completely **empty base** `model.Export{}`, `ThreeWay` degrades to a two-way union: `only-local`, `only-remote`, and `shared` all appear; the shared id's diverged title is held with `Base=""`, `Ours="from-B"` (local, wsB), `Theirs="from-A"` (remote, wsA), never auto-picked. *(This is exactly the combine path's projection — see §5.13.)*
- `merge_test.go` — a lone-side resolution-only re-close (`wontfix` base, local `duplicate`, remote unchanged) merges to `duplicate` with zero pending.
- `merge_test.go` — disjoint edits (local changed `i1`, remote changed `i2`) both survive, zero pending.
- `resolve_test.go` — Tier-1 prose: only ours rewrote the title (`a`→`b`) → title `b`, zero pending.
- `resolve_test.go` — Tier-2 prose is limited to the field that actually diverged: title and prompt identical, description divergent → exactly one pending carrying all three description versions.
- `resolve_test.go` — local removed the whole row, remote edited it → the remote edit survives (`Title == "edited"`).
- `resolve_test.go` — a base-only id absent on both sides → zero issues; no zero-value row is appended.
- Fixtures/clocks: `issueWithStatus` (merge_test.go), `jsonRoundTripIssue` (merge_test.go), `provisional` (merge_test.go), `leaf` (resolve_test.go), `open` (resolve_test.go), `same` (resolve_test.go; routes a fixture through `Classify` and fails the test if it is a collision), `closedLeaf` (resolve_test.go), `issueClosedWith` (merge_test.go), `plantCollision` (collision_test.go); `t0 = 2026-01-01`, `t1 = 2026-02-01`, `t2 = 2026-03-01` UTC (resolve_test.go).

## PART 12 — The migration registry (`internal/store/migrations/`)

Base: `/Users/bmf/code/links-issue-tracker/internal/store/migrations/`.

### 12.1 Registry-wide conventions

**Directive syntax.** All eleven `.sql` files are goose migrations delimited by SQL line comments:
- `-- +goose Up` begins the up section (`00001_baseline.sql`, `00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00007_every_ticket_inside_a_container.sql`, `00008_blocked_by_edge.sql`, `00009_purges.sql`, `00010_history_can_be_re_rooted.sql`, `00011_plans_and_plan_reviews.sql`).
- `-- +goose Down` begins the down section (`00001_baseline.sql`, `00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00007_every_ticket_inside_a_container.sql`, `00008_blocked_by_edge.sql`, `00009_purges.sql`, `00010_history_can_be_re_rooted.sql`, `00011_plans_and_plan_reviews.sql`).
- `-- +goose StatementBegin` / `-- +goose StatementEnd` wrap each individual statement (e.g. `00001_baseline.sql`, `00005_add_event_attribution.sql`). **Every executable statement in every file, in both sections, is inside exactly one such pair** — there are no bare statements (`00001_baseline.sql`, `00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00007_every_ticket_inside_a_container.sql`, `00008_blocked_by_edge.sql`, `00009_purges.sql`, `00010_history_can_be_re_rooted.sql`, `00011_plans_and_plan_reviews.sql`).

**Naming/numbering.** `<NNNNN>_<name>.sql`, 5-digit zero-padded, `00001_baseline.sql` … `00011_plans_and_plan_reviews.sql`; the accept-shape is enforced by `bounds.go`. `embed.go` states subsequent migrations append with strictly ascending versions and that only SQL migrations are wired — the embed (`//go:embed *.sql`) and `ParseRegistry` (`bounds.go`) both read only `*.sql` entries.

**Idempotency, per statement.**
- **Up sections: no DDL is guarded.** Every `CREATE TABLE` is bare, no `IF NOT EXISTS` (`00001_baseline.sql`, `00009_purges.sql`, `00011_plans_and_plan_reviews.sql`), and so is the one `CREATE TEMPORARY TABLE` (`00006_add_follows_up.sql`). Every `CREATE INDEX` is bare (`00001_baseline.sql`). Every `ALTER TABLE ... ADD COLUMN` is bare (`00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00011_plans_and_plan_reviews.sql`). Every `ADD CONSTRAINT` is bare (`00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00008_blocked_by_edge.sql`). Two migrations guard data instead: `00006_add_follows_up.sql` moves no child onto an edge it already holds, and `00007_every_ticket_inside_a_container.sql` mints the unfiled epic only when no row holds its id and writes no edge a child already holds.
- **`00001_baseline.sql` down section: every statement uses `IF EXISTS`** — all seven `DROP TABLE IF EXISTS` (`00001_baseline.sql`).
- **Down sections of 00002–00011: no `IF EXISTS` on any statement** (`00002_add_lane.sql`; `00003_add_resolution.sql`; `00004_add_redirect_target.sql`; `00005_add_event_attribution.sql`; `00006_add_follows_up.sql`; `00007_every_ticket_inside_a_container.sql`; `00008_blocked_by_edge.sql`; `00009_purges.sql`; `00010_history_can_be_re_rooted.sql`; `00011_plans_and_plan_reviews.sql`).
- The one insert-conflict tolerance in the registry is `INSERT IGNORE INTO relations(...)` in the 00004 down section (`00004_add_redirect_target.sql`).

### 12.2 `00001_baseline.sql`

Header declares "FROZEN FILE — DO NOT EDIT", "the immutable definition of schema v1", that structural changes go in a new numbered file, that the gate is `TestBaselineFileIsFrozen` and updating the pinned hash is **not** the correct response including for comment-only or whitespace edits. records that a fresh workspace applies the file while a pre-goose workspace already at this shape is adopted (stamped v1) without re-running it, that CHECK constraints carry explicit deterministic names for `SHOW CREATE TABLE` stability, and that priority bounds mirror `model.PriorityNormal` (0) and `model.PriorityUrgent` (1).

On-disk sha256: `e86c1aa36ebe70ddbaa2b18f18ee310c33dfce1f07fb3c2811a1d76385ad1fbb` (matches `baseline_frozen_test.go`).

**Up section.**

`meta`: `meta_key VARCHAR(191) PRIMARY KEY`; `meta_value TEXT NOT NULL`.

`issues`:

| column | type | null | default | key | line |
|---|---|---|---|---|---|
| `id` | `VARCHAR(191)` | — | none | `PRIMARY KEY` | |
| `title` | `TEXT` | `NOT NULL` | none | | |
| `description` | `TEXT` | `NOT NULL` | none | | |
| `agent_prompt` | `TEXT` | `NULL` | none | | |
| `status` | `VARCHAR(32)` | `NULL` | none | | |
| `priority` | `INT` | `NOT NULL` | none | | |
| `issue_type` | `VARCHAR(32)` | `NOT NULL` | none | | |
| `topic` | `VARCHAR(191)` | `NOT NULL` | none | | |
| `assignee` | `TEXT` | `NOT NULL` | none | | |
| `created_at` | `VARCHAR(64)` | `NOT NULL` | none | | |
| `updated_at` | `VARCHAR(64)` | `NOT NULL` | none | | |
| `closed_at` | `VARCHAR(64)` | `NULL` | none | | |
| `archived_at` | `VARCHAR(64)` | `NULL` | none | | |
| `deleted_at` | `VARCHAR(64)` | `NULL` | none | | |
| `item_rank` | `TEXT` | `NOT NULL` | `DEFAULT ''` | | |

Named CHECK constraints on `issues`:
- `CONSTRAINT issues_status_check CHECK ((issue_type IN ('epic') AND status IS NULL) OR (issue_type NOT IN ('epic') AND status IS NOT NULL AND status IN ('open','in_progress','closed')))`
- `CONSTRAINT issues_priority_check CHECK (priority >= 0 AND priority <= 1)`
- `CONSTRAINT issues_type_check CHECK (issue_type IN ('task','feature','bug','chore','epic'))`

`relations`: `src_id VARCHAR(191) NOT NULL`; `dst_id VARCHAR(191) NOT NULL`; `type VARCHAR(32) NOT NULL`; `created_at VARCHAR(64) NOT NULL`; `created_by TEXT NOT NULL`; `PRIMARY KEY (src_id, dst_id, type)`; `FOREIGN KEY (src_id) REFERENCES issues(id) ON DELETE CASCADE`; `FOREIGN KEY (dst_id) REFERENCES issues(id) ON DELETE CASCADE`; `CONSTRAINT relations_type_check CHECK (type IN ('blocks','parent-child','related-to'))`.

`comments`: `id VARCHAR(191) PRIMARY KEY`; `issue_id VARCHAR(191) NOT NULL`; `body TEXT NOT NULL`; `created_at VARCHAR(64) NOT NULL`; `created_by TEXT NOT NULL`; `FOREIGN KEY (issue_id) REFERENCES issues(id) ON DELETE CASCADE`.

`labels`: `issue_id VARCHAR(191) NOT NULL`; `label VARCHAR(191) NOT NULL`; `created_at VARCHAR(64) NOT NULL`; `created_by TEXT NOT NULL`; `PRIMARY KEY (issue_id, label)`; `FOREIGN KEY (issue_id) REFERENCES issues(id) ON DELETE CASCADE`.

`issue_events`: `id VARCHAR(191) PRIMARY KEY`; `issue_id VARCHAR(191) NOT NULL`; `action VARCHAR(64) NULL`; `reason TEXT NOT NULL`; `actor TEXT NOT NULL`; `created_at VARCHAR(64) NOT NULL`; `FOREIGN KEY (issue_id) REFERENCES issues(id) ON DELETE CASCADE`.

`issue_event_changes`: `event_id VARCHAR(191) NOT NULL`; `field VARCHAR(64) NOT NULL`; `from_value TEXT NULL`; `to_value TEXT NULL`; `PRIMARY KEY (event_id, field)`; `FOREIGN KEY (event_id) REFERENCES issue_events(id) ON DELETE CASCADE`.

Indexes, in file order:
1. `CREATE INDEX idx_issues_status_priority ON issues(status, priority, updated_at);`
2. `CREATE INDEX idx_issues_rank ON issues(item_rank(191));` — prefix index of length 191 on the `TEXT` column
3. `CREATE INDEX idx_relations_src_type ON relations(src_id, type);`
4. `CREATE INDEX idx_relations_dst_type ON relations(dst_id, type);`
5. `CREATE INDEX idx_comments_issue_created ON comments(issue_id, created_at);`
6. `CREATE INDEX idx_labels_issue ON labels(issue_id, label);`
7. `CREATE INDEX idx_labels_name ON labels(label, issue_id);`
8. `CREATE INDEX idx_issue_events_issue_created ON issue_events(issue_id, created_at);`

No backfill `INSERT`/`UPDATE` exists in this file.

**Down section** — seven `IF EXISTS` drops, child-tables first, each in its own statement pair: `issue_event_changes`, `issue_events`, `labels`, `comments`, `relations`, `issues`, `meta`. No index drops (indexes go with their tables). No data preservation.

### 12.3 `00002_add_lane.sql`

sha256 `9126cd9e9c3a01137898fb9023c50b3f8741950f1e5d943dad521852939a4b75`.

**Up** — one statement: `ALTER TABLE issues ADD COLUMN lane text NOT NULL DEFAULT '';` — column `lane`, type lowercase `text`, `NOT NULL`, `DEFAULT ''`. No index, no constraint, no backfill statement (the default populates existing rows). Comment: lane partitions an epic's children into parallel rank-ordered sub-sequences; children sharing a lane are sequenced by rank, different lanes run in parallel; the empty-string default is "one lane value like any other"; lane is meaningful only within an epic and the gate predicate enforces that scoping, not the column.

**Down** — one statement: `ALTER TABLE issues DROP COLUMN lane;`. Before it, the Down stashes every lane into `schema_stash`; the next Up's replay writes each back. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.4 `00003_add_resolution.sql`

sha256 `47b50dea1a1e2b7e31ba6b0fa95f5f77c6411b81ee525b04e1ff5e5fdb469563`.

**Up** — two statements:
1. `ALTER TABLE issues ADD COLUMN resolution VARCHAR(32) NULL;` — nullable, no default.
2. `ALTER TABLE issues ADD CONSTRAINT issues_resolution_check CHECK (resolution IS NULL OR resolution IN ('duplicate','superseded','obsolete','wontfix'));`

No index, no backfill. Comment: resolution is the sealed close reason; NULL on every non-closed row and on a `done` close; the CHECK seals the value set at the DB boundary, mirroring `relations_type_check`, with `ParseResolution` as the primary gate and this as defense in depth.

**Down** — two statements, constraint first: `ALTER TABLE issues DROP CONSTRAINT issues_resolution_check;`, then `ALTER TABLE issues DROP COLUMN resolution;`. Before them, the Down stashes every recorded resolution; the next Up's replay writes each back. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.5 `00004_add_redirect_target.sql`

sha256 `e171b9a18f13d67967e6c235499fc35254125ac23b36f9a687eddc7c411b590d`.

**Up** — four statements:

1. `ALTER TABLE issues ADD COLUMN redirect_target VARCHAR(191) NULL;`. Nullable, no default, **no foreign key** — explicitly noted.
2. `ALTER TABLE issues ADD CONSTRAINT issues_redirect_target_check CHECK (redirect_target IS NULL OR resolution IN ('duplicate','superseded'));`. The comment at states the CHECK is one-directional on purpose: a redirecting resolution with an unknown target stays representable; the write boundary requires a target for every new redirecting close.
3. Backfill UPDATE, verbatim:
```sql
UPDATE issues i
SET redirect_target = (
  SELECT IF(r.src_id = i.id, r.dst_id, r.src_id)
  FROM relations r
  WHERE r.type = 'related-to' AND (r.src_id = i.id OR r.dst_id = i.id)
)
WHERE i.resolution IN ('duplicate','superseded')
  AND (
    SELECT COUNT(*)
    FROM relations r2
    WHERE r2.type = 'related-to' AND (r2.src_id = i.id OR r2.dst_id = i.id)
  ) = 1;
```
For issues whose `resolution` is `'duplicate'` or `'superseded'` **and** which have exactly one incident `related-to` edge (counting both directions), `redirect_target` is set to that edge's counterpart id. Rows with any other edge count are left NULL with edges intact.
4. Backfill DELETE, verbatim:
```sql
DELETE r FROM relations r
JOIN issues i ON i.redirect_target IS NOT NULL
  AND ((r.src_id = i.id AND r.dst_id = i.redirect_target)
    OR (r.dst_id = i.id AND r.src_id = i.redirect_target))
WHERE r.type = 'related-to';
```
Deletes only `related-to` edges whose endpoints are exactly (issue, its redirect_target) in either direction.

**Down** — three statements, re-materialize first:
1., verbatim:
```sql
INSERT IGNORE INTO relations(src_id, dst_id, type, created_at, created_by)
SELECT LEAST(i.id, i.redirect_target), GREATEST(i.id, i.redirect_target), 'related-to', COALESCE(i.closed_at, i.updated_at), 'unknown'
FROM issues i
WHERE i.redirect_target IS NOT NULL;
```
`src_id` = lexicographic min of the pair, `dst_id` = max, `type` literal `'related-to'`, `created_at` = `closed_at` falling back to `updated_at`, `created_by` = literal `'unknown'`.
2. `ALTER TABLE issues DROP CONSTRAINT issues_redirect_target_check;`
3. `ALTER TABLE issues DROP COLUMN redirect_target;`

Before them, the Down stashes every `redirect_target` and every `related-to` edge; the next Up's replay writes each redirect back onto a ticket still closed as a duplicate or superseded, gives a live edge under a stashed key its stashed stamps, and inserts each stashed edge whose two issues still exist. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left. `INSERT IGNORE` tolerates two enumerated benign classes — (a) a manual edge already linking the same pair, (b) an FK-gap row: since `redirect_target` has no FK, a redirect whose canonical row was hard-deleted cannot re-materialize (relations' FK would reject it) and is silently skipped. The comment explicitly calls this "a silent skip, accepted here only because a migration has no per-row reporting channel".

### 12.6 `00005_add_event_attribution.sql`

sha256 `ed625b2817365ed357ad477cd0691994a93a65a7ab1005d1b05456c39d159a70`.

**Up** — two statements: `ALTER TABLE issue_events ADD COLUMN stream_id VARCHAR(64) NULL;` and `ALTER TABLE issue_events ADD COLUMN workspace_id VARCHAR(191) NULL;`. Both nullable, no default, no index, no constraint, **no backfill** — the comment states attribution "is historical fact, never backfilled", so a freshly upgraded repository derives zero claims. Claims are DERIVED from these stamps at read time with no claim table, and "Nothing user-, host-, or path-shaped may ever enter these columns; the database syncs to shared remotes".

**Down** — `ALTER TABLE issue_events DROP COLUMN stream_id;` and `ALTER TABLE issue_events DROP COLUMN workspace_id;`. Before them, the Down stashes every `stream_id` and `workspace_id`; the next Up's replay writes each back. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.6a `00006_add_follows_up.sql`

sha256 `f01b4b1ef42071526c8c97bc0acf4bfa4451e0b95981576e63d8170080441b45`.

**Up** — seven statements:
1. `ALTER TABLE issues ADD COLUMN follows_up VARCHAR(191) NULL;` — nullable, no default, **no foreign key**: the followed-up ticket may later be purged and the link stays true. The comment states the column is written once at creation and never edited, NULL on every ticket not filed as a follow-up.
2. Backfill UPDATE: every issue holding a `parent-child` edge onto a closed non-epic parent gets `follows_up` = that parent's id, the lowest such id when it has several (`ORDER BY r.dst_id LIMIT 1`). Single-table with correlated subqueries; the comment records that a join onto a second `issues` alias makes the engine check `issues_status_check` against the joined row and refuse the statement.
3. `CREATE TEMPORARY TABLE followup_dest (child VARCHAR(191) PRIMARY KEY, src VARCHAR(191) NOT NULL, anc VARCHAR(191) NOT NULL);` — the engine accepts a recursive query feeding an INSERT and refuses one feeding an UPDATE.
4. `INSERT INTO followup_dest … WITH RECURSIVE climb (child, anc, depth)`: starts at each child's `follows_up` and climbs `parent-child` edges while the ancestor is a closed non-epic, cut at `depth < 64`. The destination is the lowest-id ancestor at the deepest depth reached. Rows are kept only when the destination is not itself a closed non-epic (the walk ended on an epic or an open ticket) and the child does not already hold an edge to it.
5. `UPDATE relations r SET r.dst_id = <followup_dest.anc>` on the child's `parent-child` edge whose `dst_id` is its recorded `follows_up` — only that edge moves, so a two-parent child keeps its other edge for statement 6.
6. `DELETE FROM relations` every `parent-child` edge from a child with a non-NULL `follows_up` onto a closed non-epic: a walk that ended on a parentless closed leaf (the follow-up becomes top-level), a duplicate of an edge the child already held, or a restored second parent that is itself finished work.
7. `DROP TEMPORARY TABLE followup_dest;`

Rank keys are untouched: a moved row sorts among its new siblings by the key it has. Test: `TestFollowsUpMigrationBackfill` (`internal/store/migration_follows_up_backfill_test.go`).

**Down** — three statements: `DELETE FROM relations` every `parent-child` edge of an issue whose `follows_up` names an existing issue; `INSERT INTO relations(src_id, dst_id, type, created_at, created_by) SELECT i.id, i.follows_up, 'parent-child', i.created_at, 'links'` for the same issues; `ALTER TABLE issues DROP COLUMN follows_up;`. Before them, the Down stashes every `follows_up` and the `parent-child` edges of every ticket that has one; the next Up's replay writes each `follows_up` back and makes each stashed ticket's parent edges exactly the stashed ones. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.6b `00007_every_ticket_inside_a_container.sql`

sha256 `2eb2ae5ab7a43df7116e4dd9137901d8272f03f89a7569bb67b7437182101458`.

No column change. Brings stored data under containment: every task, bug, feature and chore has a parent and every parent is an epic. The comment records why nothing is materialized in a temporary table: the engine corrupts a temporary table that a modifying statement reads through a join or a correlated `EXISTS` (a later join returns each row many times while `COUNT(*)` stays right), which once wrote one edge twenty-six times on a real store.

**Up** — seven statements:
1. `SET @unfiled := CONCAT(<prefix>, '-unfiled-', LEFT(SHA2(CONCAT(<prefix>, '-unfiled'), 256), 4))`. `<prefix>` is the prefix most top-level ids carry, read back by stripping the `-<topic>-<hash>` tail from ids whose tail matches `^[0-9a-z]{3,8}$` (the reading `issueid.PrefixOf` does), ties to the lower prefix, `'lit'` when no id reads that way. Nothing in the id varies by store, so two checkouts mint one id.
2. `SET @minted :=` true when no issue holds `@unfiled` and either a non-epic has no `parent-child` edge or some `parent-child` edge points at a non-epic.
3. `UPDATE issues SET lane = id` on every non-epic with no parent, and on every child of a non-epic that holds no epic parent — a lane of one stays one rather than joining its new epic's default lane.
4. `INSERT INTO issues (…) SELECT @unfiled, 'Unfiled tickets', <description>, NULL, NULL, 0, 'epic', 'unfiled', '', <rank>, '', '2026-10-12T00:00:00Z', '2026-10-12T00:00:00Z', NULL, … FROM (SELECT 1) one WHERE @minted;` — `<rank>` is `CONCAT(MIN(item_rank), '0')` over the undeleted, ranked, parentless non-epics, `''` when there are none. `created_at` is the authoring date, fixed so two checkouts write one row.
5. `INSERT INTO relations … WITH RECURSIVE climb` — starts at every child of a non-epic that holds no epic parent and climbs non-epic ancestors, `UNION` (a set, so a fork inside a loop of leaves does not multiply), cut at `depth < 64`. Destination: the nearest epic reached, lowest id at that depth, picked through grouped CTEs (`reached`, `nearest`, `dest`) because a subquery correlated on the recursive member and joined to `issues` returns no rows on this engine. A child that reached no epic goes to `@unfiled` if it is a leaf, and to itself (no edge) if it is an epic; every parentless non-epic goes to `@unfiled`. Each edge is stamped with the child's `created_at` and `'links'`, and is skipped when the child already holds it.
6. `DELETE r FROM relations r JOIN issues p ON p.id = r.dst_id WHERE r.type = 'parent-child' AND p.issue_type <> 'epic';`
7. `DELETE FROM issues WHERE id = @unfiled AND @minted AND NOT EXISTS (<a parent-child edge into it>);` — an epic this run minted that nothing landed in is removed; one a peer sent is never removed.

Tests: `TestContainmentMigrationHomesEveryLeaf` and `TestContainmentMigrationIsIdempotentAcrossCheckouts` (`internal/store/migration_containment_test.go`).

**Down** — three statements: `UPDATE issues SET lane = '' WHERE lane = id;`; `DELETE r FROM relations r` every `parent-child` edge onto an epic with `topic = 'unfiled'` and `title = 'Unfiled tickets'`; `DELETE FROM issues` the epics matching the same three columns. Before them, the Down stashes the unfiled epic whole with its comments, labels, events, event changes and edges, the lane of each of its children, and every lane spelled as its ticket's id; the next Up's replay gives the epic the Up minted again under the stashed id the stashed values, inserts what is missing, writes each lane back onto a ticket whose lane is still empty or its own id, and removes an unfiled epic the Up minted at another id only when every child it holds is a stashed ticket, so a ticket filed under one after the Down stays filed. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.6c `00008_blocked_by_edge.sql`

sha256 `2ab61664b7a73c4e36dc0a11d37e2f5b86b261a97aebf67ffa364ae9596e9deb`.

No column change; renames the dependency relation type. The edge was stored as `'blocks'` with `src` the ticket that waits, so the row read the opposite of what it meant; `'blocked-by'` reads the way it means. Every row keeps its `src_id` and `dst_id`.

**Up** — six statements:
1. ``SET @drop_relations_check = (SELECT CONCAT('ALTER TABLE relations DROP CONSTRAINT `', tc.constraint_name, '`') FROM information_schema.table_constraints tc WHERE tc.table_schema = DATABASE() AND tc.table_name = 'relations' AND tc.constraint_type = 'CHECK');`` — found by table, not name, because a pre-goose store declared the CHECK inline and the engine named it per store (`relations_chk_<suffix>`).
2. `PREPARE drop_relations_check FROM @drop_relations_check;` — with no CHECK the variable is NULL and the PREPARE fails; with more than one, the scalar subquery in statement 1 already failed ("the subquery returned more than 1 row"). Either way the migration fails. The file's own comment says both cases fail the PREPARE; the file is frozen by its sha256 pin (`version_reuse_test.go`), so the comment stays.
3. `EXECUTE drop_relations_check;`
4. `DEALLOCATE PREPARE drop_relations_check;`
5. `UPDATE relations SET type = 'blocked-by' WHERE type = 'blocks';` — no row can already hold `'blocked-by'`, so the rewritten primary keys cannot collide.
6. `ALTER TABLE relations ADD CONSTRAINT relations_type_check CHECK (type IN ('blocked-by','parent-child','related-to'));`

**Down** — the same six in inverse: the four-statement CHECK drop, `UPDATE relations SET type = 'blocks' WHERE type = 'blocked-by';`, and `ALTER TABLE relations ADD CONSTRAINT relations_type_check CHECK (type IN ('blocks','parent-child','related-to'));`. Lossless: the rename is a bijection on the type column. Test: `TestMigrationRenamesBlocksEdgesKeepingTheirMeaning` (`internal/store/migration_blocked_by_test.go`).

### 12.6d `00009_purges.sql`

sha256 `f3af8e534e5b7fd3d09b310574f4b8925ca281bb942e040c83d25ebd64fdf852`.

**Up** — one statement: `CREATE TABLE purges (issue_id VARCHAR(191) NOT NULL, issue_created_at VARCHAR(64) NOT NULL, purged_at VARCHAR(64) NOT NULL, purged_by TEXT NOT NULL, PRIMARY KEY (issue_id, issue_created_at));`. Bare (no `IF NOT EXISTS`), no index beyond the primary key, no constraint, **no foreign key**, no backfill. The comment states one row per purged issue — the id and the instant the issue was created, which together name the ticket, and when and by whom it was purged, never the content — kept so that a merge drops the ticket from every side, a restore does not bring it back, and id minting never hands its id out again; neither key column carries a foreign key because the issue it names no longer exists.

**Down** — `DROP TABLE purges;` (no `IF EXISTS`). Before it, the Down stashes every `purges` row; the next Up's replay inserts each one back. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.6e `00010_history_can_be_re_rooted.sql`

sha256 `1203641ecfc7404f23b8153497df136bd3f23d90194e92ff91b959c2aa168fec`.

**Up** — one statement, `DELETE FROM meta WHERE meta_key = 'producer_binary_version';`. The comment states that it is the first version past v9, the newest any lit that wrote `meta.producer_binary_version` supports, so the `lit upgrade --to <row>` that lit v0.1.0.1 through v0.14.0.1 print from that row would name a lit that refuses the workspace too; and that a store at this version or above can be re-rooted by a push past the history bound (§1.7a) and that every lit supporting it follows a re-rooted remote at every sync entry point, while a lit whose support stops below it meets a re-rooted remote as unrelated histories and refuses to write to a remote whose head records a version above its own (`guardCommitSchemaAhead`), so once the shared remote carries this version no such lit can push over a re-root, force-push it, combine with it or take a side against it.

**Down** — `SELECT 1;`. LOSS CONTRACT: the row is not restored; no lit since v0.18.0 writes or reads it, and the version it named is not recoverable from the store.

### 12.6f `00011_plans_and_plan_reviews.sql`

sha256 `285fb3de85af1b19f541b4093af21a6c7c924b838cebeae09c8bc034b49e528e`.

**Up** — two statements, both bare: `ALTER TABLE issues ADD COLUMN work_plan text NOT NULL DEFAULT '';` and `CREATE TABLE plan_reviews (id VARCHAR(191) NOT NULL, issue_id VARCHAR(191) NOT NULL, plan_digest VARCHAR(64) NOT NULL, verdict VARCHAR(16) NOT NULL, laws TEXT NOT NULL, created_at VARCHAR(64) NOT NULL, created_by TEXT NOT NULL, PRIMARY KEY (id), KEY idx_plan_reviews_issue_created (issue_id, created_at), CONSTRAINT plan_reviews_issue FOREIGN KEY (issue_id) REFERENCES issues (id) ON DELETE CASCADE, CONSTRAINT plan_reviews_verdict_check CHECK (verdict IN ('pass','fail')));`. No backfill. The comments state that `work_plan` is the ticket's plan — how its work will be done, written before the work starts so a reviewer can judge it against the laws — that the empty text is a ticket with no plan, that each edit is recorded in the history like any field's and those recorded texts are the plan's versions, and that the column is not named `plan` because PLAN is a reserved word in the SQL dialect; and that `plan_reviews` holds one row per law review of a ticket's plan, `plan_digest` the hex SHA-256 of the plan text the review judged — naming the text rather than its version number because the numbers follow the history's order and a sync that merges in an older edit renumbers the versions after it — `laws` the cited law tokens sorted and joined by commas (a token holds no comma), a review never edited, and cascading away with its issue on a purge.

**Down** — `DROP TABLE plan_reviews;` then `ALTER TABLE issues DROP COLUMN work_plan;` (no `IF EXISTS`). Before them, the Down stashes every `work_plan` and every `plan_reviews` row; the next Up's replay writes each plan back and inserts each review whose issue still exists. The stash and its replay are `migrations.Restores` (`internal/store/migrations/stash.go`); the replay runs after the version's Up and deletes every entry it read; a replay that runs late, after an Up that did not replay, writes a column only where it still holds the value the Up left.

### 12.6g `00013_statuses_are_named.sql`

**Up** — the status CHECK is dropped through a prepared statement built from `information_schema.table_constraints` joined to `check_constraints` where the clause is `LIKE '%status%'`, so a store created before goose (an inline, unnamed check) is found too; none, or more than one, fails the `PREPARE` and the migration. Then `DROP INDEX idx_issues_status_priority`, `ALTER TABLE issues RENAME COLUMN status TO status_name` (a rename, so the column keeps its place, which the Down's exact shape depends on). Placement: one single-table `UPDATE` per phase (`impl`, `review`, `merge`) moves a non-epic `in_progress` ticket to the phase of the newest event that set one — a `status` change to `in_progress` set `plan`, a `phase` event's `phase` change set the phase it names, one outside the four reading as `plan` — picked through grouped CTEs joined back on an ordering key (the event's instant in UTC, fraction padded to nine digits, then its id: `model.EventOrdering`), then every remaining `in_progress` ticket becomes `plan`. History: a `status` change from `in_progress` takes the phase in force strictly before its event (else `plan`) as `from_value`; a `status` change to `in_progress` gets `to_value = 'plan'`; a `phase` event's `phase` change becomes a `status` change and the event's action `move`. Finally `ADD CONSTRAINT issues_status_name_check CHECK ((issue_type IN ('epic') AND status_name IS NULL) OR (issue_type NOT IN ('epic') AND status_name IS NOT NULL))` and `CREATE INDEX idx_issues_status_name_priority ON issues(status_name, priority, updated_at)`. The Up sets no `min_writer_schema`: a released lit checks every baseline column before it touches a store, and `issues.status` is gone, so it refuses the store. `(*model.Export).upgradeNamedStatuses` (`internal/model/status_upgrade.go`) states the same carry for an export, and `TestNamedStatusUpgradeAgreesWithTheMigration` holds the two to one answer.

**Down** — stashes every non-epic `status_name` other than `open` and `closed` (a NULL included) and every `status` change row naming `in_progress` or a phase that is not on a `move` event (`namedStatuses`, `internal/store/migrations/stash.go`), then drops `issues_status_name_check` and `idx_issues_status_name_priority`; turns `move` events back into `phase` events with `phase` changes; folds every phase in a `status` change onto `in_progress`; folds each ticket's status onto `open`/`in_progress`/`closed` (no status → `open`; a close time → `closed`; a default-set phase → `in_progress`; any other name by its newest `start`/`done`/`close`/`reopen`: `start` → `in_progress`, `done` or `close` → `closed`, otherwise `open`); renames the column back to `status`; drops every `issues` CHECK and re-adds the baseline's five in order; recreates `idx_issues_status_priority`. The next Up's replay (`migrations.Restores`) writes the stashed values back over what it rederives.

### 12.7 `embed.go`

Package `migrations` (`embed.go`), imports `"embed"`. Embed directive `//go:embed *.sql` on `var FS embed.FS`. The glob is `*.sql` only — non-`.sql` files in the directory are not embedded. `FS` is the only exported symbol in the file, described as "the embedded goose migration registry… the one source the runner reads from; nothing applies schema outside this set". The package doc records that only SQL migrations are wired and that adding a Go migration would require registering it with goose and widening the embed pattern.

### 12.8 `bounds.go`

`const Baseline int64 = 1` (`bounds.go`) — the only literal version constant. Doc: the version `00001_baseline.sql` stamps; a pre-goose workspace already at the baseline shape is adopted by recording this version without re-running the CREATE TABLEs; the baseline is a property of the embedded registry (the lowest version in FS), not a parallel constant in consumer packages.

`ParseVersion(name string) (int64, bool)` (`bounds.go`):
1. `base := filepath.Base(name)` — directory components stripped.
2. `idx := strings.IndexByte(base, '_')`; `idx <= 0` → `(0, false)` — no underscore, or underscore at position 0, rejects.
3. Every byte of `base[:idx]` must be in `'0'..'9'`, else `(0, false)`.
4. `strconv.ParseInt(digits, 10, 64)`; on error, or a version below 1, `(0, false)`.
5. `(version, true)`.
The doc justifies the exactness against `fmt.Sscanf("%d")`, which would accept leading whitespace, signs, or `"00001a"`, and the floor of 1 against goose's `NumericComponent`, which refuses lower versions.

`Migration{Version int64; Name string}` and `Registry` (`bounds.go`): a `Registry` holds unexported `[]Migration`; `ParseRegistry` is its only constructor, and the zero `Registry` holds no migrations.

`ParseRegistry(names []string) (Registry, error)` (`bounds.go`): skips names without the `.sql` suffix. A remaining name `ParseVersion` rejects is a **hard error**: `"migration file %q does not begin with a version (a number of at least 1, then '_')"`. No `.sql` names → `errors.New("migration registry is empty")`. Sorts ascending by version, then name; two names sharing a version is a **hard error**: `"migration version %d is claimed by both %q and %q"` (lower name first). The doc states it refuses every registry goose's provider refuses. `Registry.Migrations()` returns a copy of that list; `Registry.MaxVersion()` returns the last version.

`Embedded() (Registry, error)` (`bounds.go`): `FS.ReadDir(".")` (error wrapped `"read migration registry: %w"`), then `ParseRegistry` over the entry names. The store's registry readers (`registryColumnAddsThroughVersion`, `scanMigrationDrops`) and `tools/schema-release-check` read the embedded registry through it.

`MaxVersion() (int64, error)` (`bounds.go`): `Embedded()`, then `Registry.MaxVersion()`. With the current registry: **11**.

`BaselineFileName() (string, error)` (`bounds.go`): `Embedded()`; returns the first migration whose version equals `Baseline` — currently `00001_baseline.sql`. Not found → `"no baseline migration (v%d) found in registry"`.

Nothing in `bounds.go` enforces monotonicity or gap-freeness; version identity is enforced entirely by the tests below.

### 12.9 `baseline_frozen_test.go`

`const baselineFrozenHash = "e86c1aa36ebe70ddbaa2b18f18ee310c33dfce1f07fb3c2811a1d76385ad1fbb"` — equals the current file's sha256.

`TestBaselineFileIsFrozen`: reads `FS.ReadFile("00001_baseline.sql")` — the filename is **hardcoded**, not obtained via `BaselineFileName()`; read error → `"read embedded 00001_baseline.sql: %v"`. Computes `sha256.Sum256(data)` hex-encoded. Passes iff the hex equals the constant exactly. **The invariant is exact byte equality of the whole file**, comments and whitespace included — not a parsed-schema comparison. On mismatch, `t.Fatalf` with `want sha256:` / `got sha256:`, the instruction to revert and add `00002_<your-change>.sql` "(or the next free number)", an explicit statement that non-structural edits (comment, whitespace, typo) are also forbidden and belong in "a sibling .md, the package doc in embed.go, or schema_reconcile.go", and `DO NOT update baselineFrozenHash to match the new bytes.`. Design notes: one enforcer not two; one copy of the hash in Go rather than a duplicate in a workflow yaml; pin bytes rather than a parsed shape.

### 12.10 `down_section_test.go` — the invertibility gate

`hasDownSection(data []byte) bool`. Contract: reports whether the file contains a `+goose Down` section followed by at least one non-empty, non-comment SQL statement before EOF or the next `+goose Up`. Algorithm: splits on `"\n"`, tracks `inBlock` (block-comment carry) and `downSeen`; per line computes `content, exitedBlock := lineContent(line, inBlock)`. If not `inBlock` and `isGooseDirective(line,"down")` → `downSeen = true`, carry, continue. If not `inBlock` and `isGooseDirective(line,"up")` → **if `downSeen` already, return `false`** (the Down section ended without executable content); else carry and continue. Otherwise carry; skip while `!downSeen`; once `downSeen`, return `true` on the first line whose stripped content is non-blank after `TrimSpace`. Falls through to `false`.

`isGooseDirective(line, kind)`: trims surrounding whitespace; requires the prefix `"-- "` (two dashes plus one space) on the lowercased trimmed line; the body after `"-- "` is trimmed and compared with `strings.EqualFold(body, "+goose "+kind)` — **the whole remaining line must be exactly `+goose <kind>`**, case-insensitively. Directives with extra trailing text are rejected.

`lineContent(line string, inBlock bool) (string, bool)`: if `inBlock` on entry, search `*/`; absent → `("", true)`; else continue after the closer. Loop: find the earliest of `--`, `#`, `/*` via `earliest`; none → append remainder and return `(out, false)`; emit text before the marker; for `--` or `#` return immediately with `inBlock=false`; for `/*` skip to `*/`, and if there is no closer on this line return `(out, true)`, else continue after it. Documented limitation: quote-string awareness is out of scope; the gate is deliberately conservative — extra stripping means reject.

`earliest(a, b, c int) (int, string)`: smallest non-negative index among the three, tagged `"--"`, `"#"`, or `"/*"`; ties resolve to the first in the fixed order `{a,"--"}, {b,"#"}, {c,"/*"}` because the comparison is strict `<`. All negative → `(-1, "")`.

`TestEveryMigrationHasDownSection`: `Embedded()`, error → Fatal; each of its migrations must satisfy `hasDownSection`, failure being a `t.Errorf` stating the Down section must contain at least one non-empty non-comment SQL statement between `-- +goose Down` and EOF (or the next `-- +goose Up`), that the Down must be lossless, putting dropped user data in the stash carrier first, and that "The presence of the Down section itself is non-negotiable". **No count is pinned to a specific number.** Its runtime sibling is `TestEveryMigrationRoundTripsLosslessly` in `internal/store`, which runs every Down from v2 up and checks both the schema and the data after the round trip.

`TestHasDownSectionRejectsMissingShapes` — fifteen fixtures:

| # | fixture | body (escaped) | want |
|---|---|---|---|
| 1 | up only — no down marker | `-- +goose Up\nCREATE TABLE x (id INT);\n` | false |
| 2 | down marker, empty body | `…\n-- +goose Down\n` | false |
| 3 | down + line comments only | `…-- +goose Down\n-- nothing here\n-- still nothing\n` | false |
| 4 | hash comments only | `…-- +goose Down\n# nothing here\n# still nothing\n` | false |
| 5 | block comments only | `…-- +goose Down\n/* placeholder\n   spanning lines */\n` | false |
| 6 | mix of all comment styles | `…-- +goose Down\n-- line\n# hash\n/* block */\n` | false |
| 7 | only goose statement markers | `…-- +goose Down\n-- +goose StatementBegin\n-- +goose StatementEnd\n` | false |
| 8 | real DROP | `…-- +goose Down\nDROP TABLE x;\n` | true |
| 9 | statement-block-wrapped DROP | `…-- +goose Down\n-- +goose StatementBegin\nDROP TABLE x;\n-- +goose StatementEnd\n` | true |
| 10 | directive substring in block comment | `/* this block mentions -- +goose Down but is not a directive */` | false |
| 11 | directive substring in longer comment | `-- TODO: someday add a -- +goose Down section` | false |
| 12 | block-comment-spliced fake directive | `-- +goose D/*x*/own\nDROP TABLE x;\n` | false |
| 13 | unterminated block after down marker | `…-- +goose Down\n/* unterminated\nDROP TABLE x;\n` | false |
| 14 | multi-line block then DROP after closer | `…-- +goose Down\n/* multi\n line block */\nDROP TABLE x;\n` | true |
| 15 | case-insensitive markers | `-- +GOOSE UP\nCREATE TABLE x (id INT);\n-- +Goose Down\nDROP TABLE x;\n` | true |

Each runs as a subtest; mismatch is `t.Errorf("hasDownSection() = %v, want %v\nbody:\n%s", …)`.

### 12.11 `version_reuse_test.go` — the version-slot-reuse gate

Types: `pinnedMigration{file, sha256 string}`; `migrationFile{version int64; name, sha256 string}`; `reuseKind int` with, in iota order, `kindContentChanged`=0 (a pinned version's bytes no longer match its pin), `kindRenamed`=1 (content matches, filename changed), `kindUnpinned`=2 (an on-disk non-baseline version has no pin), `kindDeleted`=3 (a pinned version is gone from disk); `reuseFinding{kind; version int64; pinned pinnedMigration; onDisk migrationFile}`.

The literal pins, `pinnedVersionContent` — all ten verified against the on-disk sha256s:
```go
2: {file: "00002_add_lane.sql",              sha256: "9126cd9e9c3a01137898fb9023c50b3f8741950f1e5d943dad521852939a4b75"},
3: {file: "00003_add_resolution.sql",        sha256: "47b50dea1a1e2b7e31ba6b0fa95f5f77c6411b81ee525b04e1ff5e5fdb469563"},
4: {file: "00004_add_redirect_target.sql",   sha256: "e171b9a18f13d67967e6c235499fc35254125ac23b36f9a687eddc7c411b590d"},
5: {file: "00005_add_event_attribution.sql", sha256: "ed625b2817365ed357ad477cd0691994a93a65a7ab1005d1b05456c39d159a70"},
6: {file: "00006_add_follows_up.sql", sha256: "f01b4b1ef42071526c8c97bc0acf4bfa4451e0b95981576e63d8170080441b45"},
7: {file: "00007_every_ticket_inside_a_container.sql", sha256: "2eb2ae5ab7a43df7116e4dd9137901d8272f03f89a7569bb67b7437182101458"},
8: {file: "00008_blocked_by_edge.sql", sha256: "2ab61664b7a73c4e36dc0a11d37e2f5b86b261a97aebf67ffa364ae9596e9deb"},
9: {file: "00009_purges.sql", sha256: "f3af8e534e5b7fd3d09b310574f4b8925ca281bb942e040c83d25ebd64fdf852"},
10: {file: "00010_history_can_be_re_rooted.sql", sha256: "1203641ecfc7404f23b8153497df136bd3f23d90194e92ff91b959c2aa168fec"},
11: {file: "00011_plans_and_plan_reviews.sql", sha256: "285fb3de85af1b19f541b4093af21a6c7c924b838cebeae09c8bc034b49e528e"},
```
Version 1 is deliberately absent — `baseline_frozen_test.go` is its content enforcer.

`detectVersionReuse(pinned, onDisk) []reuseFinding` — pure; `onDisk` holds one file per version (the doc cites `ParseRegistry` refusing a version claimed twice); precedence in order:
1. Index on-disk files by version.
2. Version absent from `pinned` → `kindUnpinned`.
3. `f.sha256 != pin.sha256` → `kindContentChanged`; **takes priority over a filename difference on the same version**.
4. `f.name != pin.file` with content matching → `kindRenamed`.
5. Every pinned version with no on-disk file → `kindDeleted`.
6. Findings sorted by version ascending, ties by `kind` ascending.

`(reuseFinding).explain()` — one message per kind, all naming the version. Key literal steering text: `kindContentChanged` — "version %d has been REUSED under different content." with `released as:` / `now on disk:` lines, "goose keys migrations by version NUMBER, not by content", and "DO NOT change this version's pin in pinnedVersionContent to match the new bytes". `kindRenamed` — "version %d kept its content but was RENAMED: %s -> %s.", instructing restore-the-name or update-the-pin's-`"file"`-field in the same PR. `kindUnpinned` — "version %d (%s) is not pinned in pinnedVersionContent." plus the exact line to add, `  %d: {file: %q, sha256: %q},`. `kindDeleted` — "version %d was released as %s (sha256 %s) but is now MISSING from the registry." / "A released migration must never be deleted". `default` — `"unhandled reuse finding kind %d for version %d — add a message in reuseFinding.explain"`.

`TestReleasedMigrationsAreContentPinned`: `Embedded()`, error → Fatal; `v == Baseline` skipped entirely; each remaining file sha256'd into a `migrationFile`; every `detectVersionReuse` finding becomes a `t.Errorf(finding.explain())`.

`TestDetectVersionReuse` — base pins `2:{"00002_add_lane.sql","aaa"}`, `3:{"00003_add_resolution.sql","bbb"}`, `4:{"00004_add_redirect_target.sql","ccc"}`; `clean` mirrors them. Eight cases, compared by **kind + version only**:

| case | on-disk deviation | expected |
|---|---|---|
| clean | none | nil |
| content reuse | v2 sha `"DIFFERENT"` | `{kindContentChanged, 2}` |
| content reuse under rename | v3 renamed to `00003_renamed.sql` **and** sha `"DIFFERENT"` | `{kindContentChanged, 3}` (drift wins over rename) |
| pure rename | v3 named `00003_renamed.sql`, sha `"bbb"` | `{kindRenamed, 3}` |
| unpinned new migration | extra `00005_new.sql`/`"eee"` at v5, no pin | `{kindUnpinned, 5}` |
| clean append | v5 present AND pinned as `00005_new.sql`/`"eee"` | nil |
| deleted | v4 missing from disk | `{kindDeleted, 4}` |
| combined | v2 sha `"DIFFERENT"`, v4 absent | `[{kindContentChanged,2},{kindDeleted,4}]` in that order |

Length mismatch → `t.Fatalf`; per-index kind/version mismatch → `t.Errorf`.

`TestEveryReuseKindHasMessage`: fixture pin `{file:"00007_x.sql", sha256:"cafef00d"}`; `one = {7,"00007_x.sql","deadbeef"}`. Constructs one finding per declared kind shaped exactly as `detectVersionReuse` would produce it — notably `kindUnpinned` with **no** `pinned`, `kindDeleted` with **no** `onDisk`. Asserts for each that `explain()` does not contain `"unhandled reuse finding kind"` and does contain `"7"`.

### 12.12 `bounds_test.go`

`TestParseVersionShape` — thirteen cases asserting `(want, ok)`:

| input | want | ok | note |
|---|---|---|---|
| `"00001_baseline.sql"` | 1 | true | |
| `"00042_add_foo.sql"` | 42 | true | |
| `"00002_x.sql"` | 2 | true | |
| `"path/to/00003_nested.sql"` | 3 | true | `filepath.Base` strips the dir |
| `"_no_digits.sql"` | 0 | false | missing leading digits |
| `"baseline.sql"` | 0 | false | no underscore |
| `"abc_baseline.sql"` | 0 | false | non-numeric prefix |
| `"00001.sql"` | 0 | false | no underscore (`idx <= 0`) |
| `"00001a_foo.sql"` | 0 | false | `Sscanf("%d")` would accept (returns 1) |
| `"-1_foo.sql"` | 0 | false | leading sign; Sscanf would return -1 |
| `" 1_foo.sql"` | 0 | false | leading whitespace |
| `"+1_foo.sql"` | 0 | false | explicit `+` sign |
| `"00000_foo.sql"` | 0 | false | version 0; goose refuses versions below 1 |

ok-mismatch → `t.Errorf("ParseVersion(%q) ok = %v, want %v")` then `continue`; value mismatch when ok → `t.Errorf("ParseVersion(%q) = %d, want %d")`.

`TestParseRegistryShape`: a 7-row table over `ParseRegistry` — names out of order come back ascending; `README.md` and `bounds.go` are not migrations; `00000_z.sql` and `notes.sql` are each an error naming the file; `00002_b.sql` and `00002_a.sql` are an error naming version 2 and both files; no `.sql` names, or none at all, is `"registry is empty"`. Each accepted row also asserts `MaxVersion()` is the last version.

`TestEmbedHoldsTheRegistryDirectory`: `ParseRegistry` over `os.ReadDir(".")` (the source directory) must not error and must equal `Embedded()`'s migrations. The doc ties it to `tools/schema-release-check` reading a release tag's registry as git lists the directory and the tree's from `FS`.

`TestBaselineFileNameMatches`: `BaselineFileName()` must not error; its result must be accepted by `ParseVersion`; the parsed version must equal `Baseline`; `FS.ReadFile(name)` must succeed.

### 12.13 Registry invariant summary

| invariant | enforcer | literals |
|---|---|---|
| `00001_baseline.sql` bytes never change | `TestBaselineFileIsFrozen` (`baseline_frozen_test.go`) | sha256 `e86c1aa3…d1fbb` |
| v2+ bytes never change; filename never changes; never deleted; always pinned | `TestReleasedMigrationsAreContentPinned` (`version_reuse_test.go`) via `detectVersionReuse` | ten pins at `version_reuse_test.go` |
| every `.sql` has a non-empty non-comment Down section | `TestEveryMigrationHasDownSection` (`down_section_test.go`) | none pinned; registry must be non-empty |
| filename → version parse shape | `TestParseVersionShape` (`bounds_test.go`) over `ParseVersion` (`bounds.go`) | 13-row table |
| registry rule over file names: `.sql` only, every one versioned at least 1, no version twice, at least one, ascending | `TestParseRegistryShape` (`bounds_test.go`) over `ParseRegistry` (`bounds.go`) | 7-row table |
| the source directory and `FS` parse to the same registry | `TestEmbedHoldsTheRegistryDirectory` (`bounds_test.go`) | — |
| `BaselineFileName()` round-trips to `Baseline` and is readable | `TestBaselineFileNameMatches` (`bounds_test.go`) | — |
| `explain()` is exhaustive over `reuseKind` | `TestEveryReuseKindHasMessage` (`version_reuse_test.go`) | version `7`, shas `cafef00d`/`deadbeef`/`beefcafe` |

## PART 13 — `internal/dbsnapshot`: snapshot format and lifecycle

Base: `/Users/bmf/code/links-issue-tracker/internal/dbsnapshot/`.

### 13.1 Files and build tags

| File | Build constraint | Ref |
|---|---|---|
| `snapshot.go` | none | `snapshot.go` |
| `residue.go` | none | `residue.go` |
| `clone_darwin.go` | `//go:build darwin` | `clone_darwin.go` |
| `clone_linux.go` | `//go:build linux` | `clone_linux.go` |
| `clone_other.go` | `//go:build !darwin && !linux` | `clone_other.go` |
| `snapshot_unix_test.go` | `//go:build unix` | `snapshot_unix_test.go` |

Each `clone_*.go` defines exactly one function, `cloneTree(ctx context.Context, src, dst string, omit omission) (leftOut []string, err error)` — Darwin `clone_darwin.go`, Linux `clone_linux.go`, other `clone_other.go`. Platform variance is link-time file selection, not a runtime branch.

External dependency `github.com/promptctl/primitives/filelock` (`snapshot.go`, `residue.go`): `Acquire(ctx, lockPath string, exclusive bool, maxAttempts int, delay time.Duration) (func() error, bool, error)` returns `(release, true, nil)` on acquisition, `(nil, false, nil)` on contention, `(nil, false, err)` on real failure; `maxAttempts == 1` is a non-blocking probe.

### 13.2 Exported surface

- ``type Snapshot struct { Path string `json:"path"`; Name string `json:"name"`; Created time.Time `json:"created"` }`` — `snapshot.go`
- `var ErrSnapshotMissing = errors.New("dbsnapshot: snapshot not found")` — `snapshot.go`
- `var ErrSnapshotsBusy = errors.New("snapshot producer beacon busy")` — `snapshot.go`
- `func DirFor(databaseDir string) string` — `snapshot.go`
- `type Taken struct { Snapshot; LeftOut []string }` — `snapshot.go`: a snapshot `Take` just made and the root-relative paths its copy left out (`[]` when none). A listed snapshot is a `Snapshot`, never a `Taken`.
- `func Take(ctx context.Context, stderr io.Writer, databaseDir, label string, refuse func(ctx context.Context, copyRoot string) error) (Taken, error)` — `snapshot.go`
- `func List(databaseDir string) ([]Snapshot, error)` — `snapshot.go`
- `func Restore(databaseDir, name string) (string, error)` — `snapshot.go`
- `func Prune(databaseDir string, keep int) error` — `snapshot.go`
- `func PruneMatching(databaseDir string, keep int, match func(name string) bool) error` — `snapshot.go`
- `func Remove(snapshot Snapshot) error` — `snapshot.go`
- `func IsProducerArtifactName(name string) bool` — `snapshot.go`

Unexported: `reservedPaths{created time.Time; name, finalPath, tmpPath, reservePath string}` (`snapshot.go`); `producerBeaconPath`; `reserveSnapshotPaths`; `pathFree`; `formatName`; `validateSnapshotName`; `isCollectibleResidue`; `isCollectibleArtifactName`; `isCollectorCondemnedName`; `parseName`; `parsePositiveDigits`; `isMintableLabel`; `sanitizeLabel`; `omission` (`[]string`, with methods `omits` and `removeFrom`); `cloneOmits`, `snapshotOmits`, `nomsTail` (vars); `cutJournalTails`; `walkAndCopy`; `plainFileCopy`; `copyWithContext`; `collectOrphanedResidue`, `condemnResidue` (`residue.go`); `ficloneOrCopy` (Linux, `clone_linux.go`).

### 13.3 Constants

| Identifier | Value | Ref |
|---|---|---|
| `RemoteCacheDirName` (exported) | `"git-remote-cache"` | `snapshot.go` |
| `TempTableFilesDirName` (exported) | `"temptf"` | `snapshot.go` |
| `producerBeaconName` | `".links-snapshot-producer.lock"` | `snapshot.go` |
| `producerBeaconRetryAttempts` | `20` | `snapshot.go` |
| `producerBeaconRetryDelay` | `50 * time.Millisecond` | `snapshot.go` |
| `maxReserveAttempts` | `1024` | `snapshot.go` |
| `tmpSuffix` | `".tmp"` | `snapshot.go` |
| `reserveSuffix` | `".reserve"` | `snapshot.go` |
| `condemnedSuffix` | `".condemned"` | `snapshot.go` |
| `producerArtifactSuffixes` | `[]string{tmpSuffix, reserveSuffix, condemnedSuffix}` | `snapshot.go` |
| `maxLabelBytes` | `128` | `snapshot.go` |
| `copyContextChunk` | `32 << 20` (32 MiB) | `snapshot.go` |

### 13.4 On-disk layout

A snapshot is a **directory** directly under `DirFor(databaseDir)` (`snapshotsDir` below), named `<unix-ns>` or `<unix-ns>-<label>`:
- Base component is `strconv.FormatInt(t.UnixNano(), 10)` — decimal nanoseconds since the Unix epoch, no padding (`snapshot.go`).
- `t` is `time.Now().UTC()` at reservation, possibly incremented by whole nanoseconds on collision (`snapshot.go`).
- Non-empty sanitized label → `base + "-" + clean` (`snapshot.go`).
- Contents are a tree copy of `databaseDir`'s contents, rooted at `databaseDir` itself, so `<snap>/<x>` corresponds to `<databaseDir>/<x>` (`snapshot.go`; asserted `snapshot_test.go`, round trip `snapshot_test.go`).

Sibling artifact names in the same directory:
- `<name>.reserve` — a directory created by `os.Mkdir(reservePath, 0o755)`, the atomic slot claim (`snapshot.go`).
- `<name>.tmp` — the in-flight clone destination (`snapshot.go`, written by `cloneTree` at `snapshot.go`).
- `<artifact>.<unix-ns>.condemned` — a corpse severed by the collector, minted as `fmt.Sprintf("%s.%d%s", path, time.Now().UnixNano(), condemnedSuffix)` (`residue.go`), so the full form is e.g. `1700000000000000000-label.tmp.1700000000000000005.condemned`.
- `.links-snapshot-producer.lock` — the flock beacon file (`snapshot.go`).

Restore-time artifact, created next to the database dir (**not** in `snapshotsDir`): `<databaseDir>.pre-restore-<unix-ns>` via `fmt.Sprintf("%s.pre-restore-%d", databaseDir, time.Now().UTC().UnixNano())` (`snapshot.go`).

Where `snapshotsDir` comes from: no exported function takes a snapshots directory; each one that touches it takes `databaseDir` and derives `snapshotsDir = DirFor(databaseDir)` — the sibling of `databaseDir` named `snapshots` — itself (`internal/dbsnapshot/snapshot.go`); no caller passes a snapshots directory.

### 13.5 Name grammar — mint side

`sanitizeLabel` (`snapshot.go`) is a lossy normalizer that never errors:
1. Each rune in `[a-z A-Z 0-9 _ -]` is written through; every other rune (multi-byte included) becomes a single `'-'` **byte**.
2. Truncated to the first `maxLabelBytes` = 128 **bytes**.
3. `strings.Trim(clean, "-")` strips leading and trailing dashes.
4. May be empty ⇒ `formatName` emits the bare timestamp.

`snapshot_test.go` asserts a 300-`x` label yields a name beginning `"1700000000000000001-xxx"`, that the worst derived form `len(name)+len(".reserve")+len(".1700000000000000001")+len(".condemned")` is ≤ 255 bytes, and that the truncated name still parses. `snapshot_test.go` asserts label `"pre-migration #5 / foo!"` yields a name containing `"-"` and an existing directory at `snap.Path`.

### 13.6 Name grammar — parse side

`parseName(name) (time.Time, bool)` (`snapshot.go`):
1. Reject immediately if `IsProducerArtifactName(name)`.
2. Split at the **first** `'-'` (`strings.IndexByte`): `head` before, `label` after, `dashed = true`.
3. `head` must satisfy `parsePositiveDigits`.
4. If dashed, `label` must satisfy `isMintableLabel`.
5. Return `time.Unix(0, ns).UTC()`.

`parsePositiveDigits(s)` (`snapshot.go`): `strconv.ParseInt(s, 10, 64)` must succeed, `ns > 0`, and `strconv.FormatInt(ns,10) == s` — the round-trip rejects sign prefixes and leading zeros that `ParseInt` tolerates. The comment records that `"+123.tmp"` was previously classified as lit-minted residue and destroyed.

`isMintableLabel(label)` (`snapshot.go`): rejects empty, rejects `label[0]=='-'`, rejects `label[len-1]=='-'`; every remaining **byte** must be in `[a-zA-Z0-9_-]`. **No length bound** — deliberately accepts labels minted by pre-cap binaries.

`IsProducerArtifactName(name)` (`snapshot.go`): true if `strings.HasSuffix(name, s)` for any of `.tmp`, `.reserve`, `.condemned`. This is the broad rejection predicate `parseName` uses.

`snapshot_test.go` pins parse results exactly: `1700000000000000000` true; `1700000000000000000-label` true; `1700000000000000000-pre-migration-foo` true; `snap-1700000000-abc` false; `abc-def` false; `""` false; `0` false; `+1700000000000000000` false; `01700000000000000000` false; `1700000000000000000-my.backup` false; `1700000000000000000-` false; `1700000000000000000--edges-` false; `1700000000000000000.tmp` false; `1700000000000000000-label.tmp` false; `1700000000000000000.reserve` false; `1700000000000000000-label.reserve` false; `1700000000000000000.tmp.condemned` false; `1700000000000000000.tmp.1755250000000000000.condemned` false. `snapshot_test.go` asserts `formatName`/`parseName` round-trip for `2026-05-14T12:00:00.123456789Z` with an empty label, compared via `parsed.Equal(created)`.

### 13.7 `Take` — full ordered behavior

`Take(ctx, stderr, databaseDir, label, refuse)` (`snapshot.go`):

1. **ctx gate.** `if ctxErr := ctx.Err(); ctxErr != nil { return Snapshot{}, ctxErr }` — the raw ctx error, unwrapped. Exists so Darwin's single-syscall `Clonefile` path cannot mint a snapshot a pre-canceled call should refuse. `snapshot_test.go` asserts `errors.Is(err, context.Canceled)` and that `snapshotsDir` was **not created**.
2. **Stat source.** `os.Stat(databaseDir)`; error → `"stat database dir: %w"`. `snapshot_test.go` asserts a missing source errors and leaves no `.tmp` entry.
3. `!info.IsDir()` → `"database dir is not a directory: %s"`.
4. `snapshotsDir := DirFor(databaseDir)`; `os.MkdirAll(snapshotsDir, 0o755)`; error → `"create snapshots dir: %w"`.
5. **Residue collection.** `collectOrphanedResidue(snapshotsDir)`; on error prints to **stderr** `"lit: could not collect orphaned snapshot residue (the take proceeds; collection retries next take): %v\n"` and continues — never fails the take. Runs **before** the beacon is held, because holding it shared would make the collector's exclusive probe self-skip. Pinned by `residue_test.go`.
6. **Acquire beacon SHARED.** `filelock.Acquire(ctx, producerBeaconPath(snapshotsDir), false, 20, 50ms)`.
   - Real error → `"acquire snapshot producer beacon: %w"`.
   - Contention after 20 attempts → `"dbsnapshot: residue collection is holding the snapshots directory at %s and did not finish within its budget; retry: %w"` wrapping `ErrSnapshotsBusy`. Total wait bound ≈ 20 × 50 ms = 1s.
   - Held **shared**, so concurrent Takes coexist: `residue_test.go` asserts a Take succeeds while another shared holder exists and that residue is spared in that window.
7. **Deferred beacon release.** Release error → stderr `"lit: could not release snapshot producer beacon (residue collection defers until this process exits): %v\n"`, never converted into a returned error.
8. `reserveSnapshotPaths(snapshotsDir, label)`; error returned verbatim.
9. **Deferred `os.Remove(reserved.reservePath)`** — LIFO after the beacon-release defer, so the `.reserve` dir is removed *before* the beacon drops.
10. `cloneTree(ctx, databaseDir, reserved.tmpPath, snapshotOmits)`; on error `os.RemoveAll(reserved.tmpPath)` (error discarded) then `"clone tree: %w"`.
11. **Journal tails.** `cutJournalTails(ctx, databaseDir, reserved.tmpPath)` walks the copy; at each directory ending in `nomsTail` (the database's and the stats sidecar's chunk store) it calls `nbs.CutJournalTail(ctx, dir, live)` (`live` = `<databaseDir>/<rel>`), which truncates the journal after its last record (a writer's zero padding: up to 4 MiB on Linux while a writer holds the journal), and skips the directory. Dolt reports the warnings it recovers from, and builds `nbs.ErrJournalDataLoss`'s journal path, under `live`, the live store's noms dir, not the copy's. A cut error with `ctx.Err()` nil goes to `nbs.JournalWarningsCb(ctx, live)` wrapped as `"a snapshot could not cut the journal in its copy of this store: %w"`, and the take proceeds; a refused journal (`nbs.ErrJournalDataLoss`) is untouched. A ctx error, a walk error, or a `filepath.Rel` error ends the walk; on any returned error `os.RemoveAll(reserved.tmpPath)` (discarded) and the error is returned unwrapped. `journal_tail_test.go` asserts a padded journal is copied as its writer left it at close; a journal holding records past a gap is copied byte for byte with one warning naming the live noms dir, wrapping `nbs.ErrJournalDataLoss`, whose text names the live journal and nothing under the snapshots dir; and Dolt's warning for a torn record names the live noms dir.
12. **The refusal.** `refuse(ctx, reserved.tmpPath)`; on error `os.RemoveAll(reserved.tmpPath)` (discarded) then `"no snapshot of the store at %s was taken: %w"`. Both callers pass `store.RefuseCopyWithoutRoot` (`fetched_head.go`), which opens the copy read-only (`openStoreCopy` with `dbfactory.JournalReadOnlyParam`) and refuses it only as `StoreRootMissingError`, a copy of a store whose journal lost its manifest's root; any other open failure, a journal with records past a gap among them, lists the copy.
13. `os.Rename(reserved.tmpPath, reserved.finalPath)`; on error `os.RemoveAll(reserved.tmpPath)` (discarded) then `"rename tmp to final: %w"`.
14. Return `Snapshot{Path: reserved.finalPath, Name: reserved.name, Created: reserved.created}`. `Created` is the reservation candidate time (UTC), identical to the timestamp encoded in the name.

Documented (not enforced) preconditions in the package doc (`snapshot.go`): callers must not hold an open Dolt connection on the destination when calling `Restore`; `Take` on a live workspace requires the caller to hold the workspace SHARED lock, Dolt's journal lock, and the commit lock for the whole call. The package cannot import `store`, so these are documentation only.

### 13.8 `reserveSnapshotPaths` — slot reservation

`snapshot.go`: `candidate := time.Now().UTC()`; loop up to 1024; per attempt `name = formatName(candidate, label)`, `finalPath = snapshotsDir/name`, `reservePath = finalPath + ".reserve"`, `tmpPath = finalPath + ".tmp"`. `os.Mkdir(reservePath, 0o755)` is the atomic claim:
- **nil** → check `pathFree(finalPath)` and `pathFree(tmpPath)`. A stat error on either → `os.Remove(reservePath)` (discarded) and return the stat error. Either path occupied → `os.Remove(reservePath)`, `candidate += 1ns`, continue. Otherwise return the populated `reservedPaths`.
- **`fs.ErrExist`** → `candidate += 1ns`, continue.
- **any other error** → `"reserve %s: %w"`.
Exhaustion → `"dbsnapshot: no free snapshot name after 1024 attempts"`.

`pathFree(p)`: `os.Stat` nil → `(false,nil)`; `fs.ErrNotExist` → `(true,nil)`; other → `(false, "stat %s: %w")`.

The `.reserve` sentinel sits at a **sibling** path specifically so Darwin's `Clonefile` (which requires the destination not to exist) is unaffected.

Tests: `snapshot_test.go` (reserve, materialize `finalPath`, reserve again → different `finalPath`); `snapshot_test.go` (50 rapid consecutive Takes → 50 distinct names, `List` length 50); `snapshot_test.go` (20 concurrent goroutine Takes → no error, 20 distinct names, `List` length 20).

### 13.9 Copy engine, syscalls, exclusions, permissions

**`cloneTree` per platform.**
- **Darwin** (`clone_darwin.go`): `unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)` — a single APFS clonefile syscall over the whole tree. On nil, `omit.removeFrom(ctx, dst)` is the result: it walks `dst` with `filepath.WalkDir`, returns `ctx.Err()` at the first entry after cancellation, and for every entry whose `rel` (relative to `dst`) `omit.omits`, `os.RemoveAll`s it (a directory then returns `fs.SkipDir`) and appends `rel`, slash-separated, to what it returns. `dst`'s own path is never read as a pattern, and the walk follows no symlink inside the copy. **Any** clonefile error falls back to `walkAndCopy(ctx, src, dst, omit, plainFileCopy)`. The `Clonefile` call is uncancelable; `ctx` governs the removal and the fallback walk.
- **Linux** (`clone_linux.go`): always `walkAndCopy(ctx, src, dst, omit, ficloneOrCopy)` — per-file `FICLONE`.
- **Other** (`clone_other.go`): `walkAndCopy(ctx, src, dst, omit, plainFileCopy)`.

**`walkAndCopy`** (`snapshot.go`) — `filepath.WalkDir(src...)`, returning the `rel` paths it left out, slash-separated, in walk order; per entry:
1. A walk error is returned as-is.
2. `ctx.Err()` is checked **per entry** and returned if non-nil.
3. `rel = filepath.Rel(src, srcPath)`, error returned. If `omit.omits(rel)`: `rel` is appended to what the walk returns, then a directory returns `fs.SkipDir` (left out whole), anything else returns nil. Otherwise `dstPath = filepath.Join(dst, rel)`.
4. **Directory**: `d.Info()` (error returned), `os.MkdirAll(dstPath, info.Mode().Perm())`, then `os.Chmod(dstPath, info.Mode().Perm())` to defeat umask filtering.
5. **Symlink** (`d.Type()&os.ModeSymlink != 0`): `os.Readlink` then `os.Symlink` — the link is recreated, **never followed**.
6. **Regular file**: `copyFile(ctx, srcPath, dstPath)`.
7. **Anything else** (FIFOs, sockets, devices) → `"dbsnapshot: unsupported file type at %s: %v"`.

**What a copy leaves out — `omission`.** An `omission` is a list of slash-separated path tails; `omits(rel)` is true when `"/" + filepath.ToSlash(rel)` ends in `"/" + tail` for some tail, so a tail matches at a segment boundary at any depth, and the stats sidecar's `links/.dolt/stats/.dolt/noms/LOCK` is left out with `links/.dolt/noms/LOCK`. Both engines ask this one matcher. `nomsTail = path.Join(dbfactory.DoltDir, dbfactory.DataDir)` (`.dolt/noms`). `cloneOmits = {path.Join(nomsTail, "LOCK"), path.Join(dbfactory.DoltDir, RemoteCacheDirName)}`: Dolt's journal LOCK, contentless, recreated at every engine open, and on Windows held by a mandatory `LockFileEx` that a second read handle would fail or drop; and the in-repository remote cache, which nothing a clone runs reads, since the mirrors live in the store's mirror base. `snapshotOmits` = `cloneOmits` plus `path.Join(dbfactory.DoltDir, TempTableFilesDirName)`. `Take` copies with `snapshotOmits`; `CloneTree` copies with `cloneOmits`. `omission_test.go` runs both values through three engines on every platform — the platform's `cloneTree`, `walkAndCopy`, and a whole copy followed by `removeFrom` (Darwin's Clonefile path) — into a destination whose path holds `[`, over a tree holding noms, both `LOCK`s, a remote-cache mirror and a temp file, and checks what each copy holds and what each engine reports it left out. The beacon lives in `snapshotsDir`, not `databaseDir`, so it is never part of a copy.

**`plainFileCopy`** (`snapshot.go`): `os.Open(src)` + `defer srcF.Close()`; `srcF.Stat()`; `os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())` — **`O_EXCL`**, so an existing destination fails; `copyWithContext` with `_ = dstF.Close()` on error; `dstF.Chmod(info.Mode().Perm())` to force exact source perms past umask, closing on error; `return dstF.Close()` — the close error is part of the copy's outcome, deliberately **not** deferred, because a failed write-back-at-close (NFS commit-on-close, delayed-allocation ENOSPC) is the only signal the file is truncated. Ownership and timestamps are **not** propagated — only permission bits.

**`copyWithContext`** (`snapshot.go`): infinite loop checking `ctx.Err()` then `io.CopyN(dst, src, 32<<20)`. `io.EOF` ends with nil; any other error is returned. `io.CopyN` is used specifically so `*os.File.ReadFrom` unwraps the `LimitedReader` and keeps kernel fast paths (`copy_file_range`/`sendfile`) live.

**`ficloneOrCopy`** (Linux, `clone_linux.go`): `os.Open(src)` + `defer Close` + `Stat`; `os.OpenFile(dst, O_WRONLY|O_CREATE|O_EXCL, perm)`; `unix.IoctlFileClone(int(dstF.Fd()), int(srcF.Fd()))` — the `FICLONE` ioctl. On success: `Chmod(perm)` (close+return on error) then `return dstF.Close()`. On FICLONE failure: `copyWithContext`, then `Chmod`, then `Close`, each closing and returning on error.

**Permission evidence**: `snapshot_test.go` (a 0640 source produces a 0640 destination); `snapshot_unix_test.go` (with the process umask forced to `0o077`, `cloneTree` produces `dst/nested` at `0755` and `dst/nested/f` at `0644` — umask must not affect the snapshot; not parallel because `syscall.Umask` is process-wide; unix-only because `syscall.Umask` is undefined on Windows).

**Cancellation evidence**: `residue_test.go` — `walkAndCopy` over `src/a` and `src/z` where the copy callback cancels after the first file; asserts `errors.Is(err, context.Canceled)`, exactly 1 file copied (WalkDir order is lexical), and `dst/z` absent.

**Unsupported-entry-type evidence**: `snapshot_unix_test.go` — source has a regular file plus a FIFO from `syscall.Mkfifo(..., 0o644)`. The test tolerates either outcome (Darwin's `Clonefile` clones FIFOs wholesale and the Take succeeds, logged; walk-based paths refuse) and asserts only the residue contract: no entry in `snapshotsDir` satisfies `IsProducerArtifactName`.

### 13.10 `List`

`snapshot.go`: `snapshotsDir := DirFor(databaseDir)`; `os.ReadDir(snapshotsDir)`; `fs.ErrNotExist` → `([]Snapshot{}, nil)` (empty, non-nil slice); any other error → `"read snapshots dir: %w"`. Skips **non-directory** entries — so the beacon file and any regular file is skipped. Skips entries where `parseName(name)` is not ok. Builds `Snapshot{Path: filepath.Join(snapshotsDir, name), Name: name, Created: created}`. Sorts **newest-first** by `Created.After` via non-stable `sort.Slice`.

Tests: `snapshot_test.go` (3 takes, newest-first); `snapshot_test.go` (`snap-old-junk` dir, `backup_2024` dir, `README.txt` file → 0 results); `snapshot_test.go` (`1700000000000000000.tmp` and `.reserve` dirs → 0 results).

### 13.11 `Restore`

`snapshot.go`, in order:
1. `validateSnapshotName(name)`; error returned.
2. `databaseDir = filepath.Clean(databaseDir)` — so a trailing separator cannot make the step-5 rotation path a child of the directory it renames.
3. `snapshotPath = filepath.Join(DirFor(databaseDir), name)`.
4. **`os.Lstat`**, not `Stat` — a symlink is not followed. `fs.ErrNotExist` → **bare `ErrSnapshotMissing`**, not wrapped; other error → `"stat snapshot: %w"`.
5. `!info.Mode().IsDir()` → `"snapshot is not a directory: %s"` — this is what rejects a symlink.
6. **Rotate the existing database dir.** `os.Stat(databaseDir)`:
   - exists → `rotatedPath = fmt.Sprintf("%s.pre-restore-%d", databaseDir, time.Now().UTC().UnixNano())`, then `os.Rename(databaseDir, rotatedPath)`; rename error → `("", "rotate existing database dir: %w")`.
   - `fs.ErrNotExist` → no rotation, `rotatedPath` stays `""`.
   - other stat error → `("", "stat database dir: %w")`.
7. `os.Rename(snapshotPath, databaseDir)` — this **moves** the snapshot directory; **the snapshot no longer exists in `snapshotsDir` afterwards**. Error → `(rotatedPath, "install snapshot at database dir: %w")` — note the rotated path *is* returned alongside the error so the caller can undo.
8. Return `(rotatedPath, nil)`.

`validateSnapshotName` (`snapshot.go`): empty → `"dbsnapshot: snapshot name is empty"`; `name != filepath.Base(name)` → `"dbsnapshot: snapshot name must be a single path component: %q"`; `parseName` not ok → `"dbsnapshot: snapshot name does not match the <unix-ns>[-<label>] scheme: %q"`.

Tests: `snapshot_test.go` (round trip — source mutated after the snapshot, subtree deleted, file rewritten; after restore `top.txt`=="top", `sub/deep.txt`=="deep", the rotated dir holds the mutated `top.txt`=="MUTATED", rotated path non-empty); `snapshot_test.go` (source removed before restore ⇒ rotated == `""`, content restored); `snapshot_test.go` (all of `""`, `"."`, `".."`, `"../sibling"`, `"sub/dir"`, `"/etc/passwd"`, `"1700000000-../etc"`, `"snap-1700000000-abc"`, `"1700000000000000000.tmp"`, `"1700000000000000000-label.tmp"`, `"trailing/"` are rejected); `snapshot_test.go` (a symlink named `1700000000000000000` inside `snapshotsDir` pointing outside is refused; the database dir still exists — no rotation happened — and the symlink is still present, not moved); `snapshot_test.go` (nonexistent snapshots dir + canonical name → `errors.Is(err, ErrSnapshotMissing)`).

### 13.12 `Prune` / `PruneMatching`

`Prune(databaseDir, keep)` = `PruneMatching(databaseDir, keep, nil)` (`snapshot.go`).

`PruneMatching` (`snapshot.go`):
1. `keep <= 0` → `"dbsnapshot: keep must be > 0"`.
2. `List(databaseDir)`; error propagated verbatim.
3. `match == nil` ⇒ every snapshot matches; otherwise filter by `match(s.Name)` **preserving newest-first order**.
4. `len(matched) <= keep` → nil, nothing removed.
5. For each `matched[keep:]` (the oldest), `Remove(snapshot)`; every one is attempted, and the errors are joined.

`Remove(snapshot)` (`snapshot.go`) renames the snapshot out of the snapshot namespace to `<created-ns>.<now-ns>.condemned`, then `os.RemoveAll`s that. A rename of an already-absent snapshot is success. A failed rename is `"retire snapshot %s: %w"` and leaves the snapshot whole. A `RemoveAll` that fails part-way is `"remove retired snapshot %s (no longer listed or restorable; the next snapshot take collects it): %w"`: the remains are no longer listed or restorable, and the next `Take`'s collector retries them. Every retention policy retires a snapshot through it.

Non-matching snapshots are never removed regardless of age. Residue collection deliberately does **not** run here.

Tests: `snapshot_test.go` (7 takes, keep=3 ⇒ `List` len 3 and on-disk non-`.tmp` dir count 3); `snapshot_test.go` (keep=0 and keep=-1 both error); `snapshot_test.go` (empty dir, keep=5, no error); `snapshot_test.go` (6 `kind-a` + 5 `kind-b` takes, `PruneMatching(dir, 2, contains "-kind-a")` ⇒ 2 matching remain, all 5 non-matching untouched); `snapshot_test.go` (`PruneMatching(..., 2, nil)` over 5 → 2 remain).

`PruneMatching` is the user-snapshot budget's mechanism (`lit snapshots new`). The automatic kinds are retired through `Remove` by `pruneAutomaticSnapshots` (§3.8).

### 13.13 Residue: what counts, what is destroyed, what is spared

**Destruction predicates.** `isCollectibleResidue(name)` (`snapshot.go`) = `isCollectorCondemnedName(name) || isCollectibleArtifactName(name)`.

`isCollectibleArtifactName(name)` (`snapshot.go`): for suffix in `[".tmp", ".reserve"]` — note **not** `.condemned` — if `strings.CutSuffix` matches, return whether the remaining head satisfies `parseName`; returns on the first matching suffix. Otherwise false.

`isCollectorCondemnedName(name)` (`snapshot.go`): strip `".condemned"` (must be present); find `strings.LastIndexByte(head, '.')` (must exist); the segment after that dot must satisfy `parsePositiveDigits`; and `head[:dot]` must satisfy `isCollectibleArtifactName`. So the **only** collectible condemned shape is `<unix-ns>[-<label>].{tmp|reserve}.<positive-ns>.condemned`.

The design rule stated in-code (`snapshot.go`): **reject broadly (`IsProducerArtifactName`), delete narrowly (`isCollectibleResidue`)** — a foreign `backup.tmp` or `backup.condemned` an operator parked in the directory is untouchable, because a suffix is never provenance over a directory lit does not own.

**`collectOrphanedResidue(snapshotsDir)`** (`residue.go`; its one caller is `Take`):
1. `os.Stat(snapshotsDir)`: `fs.ErrNotExist` → `nil` (no-op; probing the beacon would otherwise create the directory as a side effect); other error → `"stat snapshots dir: %w"`.
2. `filelock.Acquire(context.Background(), producerBeaconPath(snapshotsDir), true /*exclusive*/, 1 /*attempt*/, 0 /*delay*/)` — a single non-sleeping probe.
   - Real error → `"probe snapshot producer beacon: %w"`.
   - **Contention → `return nil`, silently skipping collection**. Rationale: a live producer exists; its own later take collects.
3. `condemned, condemnErr := condemnResidue(snapshotsDir)`.
4. `release()`; if `relErr != nil || condemnErr != nil` → `errors.Join(condemnErr, relErr)` and **the RemoveAll pass is skipped entirely**.
5. The beacon is released **before** the deletion pass so a multi-gigabyte corpse delete does not extend the window producers retry against.
6. Per condemned path: `os.RemoveAll(path)`; failures collected as `"remove condemned residue %s: %w"`; returns `errors.Join(removeErrs...)`.

**Liveness discriminator**: no age thresholds, no PID files — every live `Take` holds the beacon shared for its whole reserve→copy→rename window, so an exclusive acquire proves all producer artifacts present are orphaned (`residue.go`). Documented caveat: a still-running **pre-beacon** binary's Take holds no beacon and reads as dead.

**`condemnResidue`** (`residue.go`): `os.ReadDir(snapshotsDir)`, error → `"read snapshots dir: %w"`; for every entry — **directories and regular files alike, no `IsDir` filter** — skip unless `isCollectibleResidue(name)`; if the name does not already end in `.condemned`, rename to `fmt.Sprintf("%s.%d%s", path, time.Now().UnixNano(), condemnedSuffix)`, with a rename error aborting the whole classification as `"condemn residue %s: %w"`; already-`.condemned` entries (which reached here only by passing `isCollectorCondemnedName`) are added as-is. The fresh nanosecond stamp guarantees a rename can never collide with a corpse from an earlier interrupted collection, even if a producer reuses the exact original stamp.

**Residue tests.**
- `residue_test.go` `fabricateDeadResidue` plants `<stamp>.tmp/nested/partial` (0644 file, 0755 dirs) plus a `<stamp>.reserve` dir — the exact shape a killed Take leaves.
- `residue_test.go`: after a real Take (label `keep-me`), plus fabricated residue at `1700000000000000001`, plus a leftover `1700000000000000002.tmp.1700000000000000005.condemned`, plus `snap-old-junk`. Collection removes every `IsProducerArtifactName` entry; the real snapshot and the legacy directory survive.
- `residue_test.go`: with a simulated live producer holding the beacon shared, collection returns nil and leaves `.tmp` and `.reserve` untouched; after `release()`, the same call removes both.
- `residue_test.go`: a never-created directory is a no-op, returns nil, and collection must **not** create the directory.
- `residue_test.go`: `Take` collects residue at entry and still succeeds.
- `residue_test.go` — the exact **spared** set: `backup.tmp`, `backup.condemned`, `backup.tmp.1700000000000000001.condemned`, `1700000000000000006.tmp.condemned` (stampless), `+1700000000000000006.tmp` (signed head), `1700000000000000006.tmp.+1.condemned` (signed collector stamp), `1700000000000000006-my.backup.tmp` (dotted label), plus a foreign **regular file** `notes.reserve`. Simultaneously **collected**: `1700000000000000006.tmp`/`.reserve` and `1700000000000000007.reserve.1700000000000000002.condemned`.
- `residue_test.go`: residue whose label is 300 `x` (truncated by `formatName`) is still condemnable and collected — the condemnation rename stays inside NAME_MAX.
- `residue_test.go`: stamp reuse — a fresh `<stamp>.tmp` plus an old `<stamp>.tmp.1700000000000000001.condemned` are both removed by one collection.
- `residue_test.go`: with `nested` chmod'd to `0555` so the corpse cannot be removed, `Take` still succeeds and the snapshot exists (skipped when `os.Getuid() == 0`).
- `residue_test.go`: the same unremovable-corpse setup makes `collectOrphanedResidue` return a non-nil error whose text contains `"condemned"`; after fixing permissions, the next collection succeeds (convergence). Also skipped as root.
- `residue_test.go` `restoreCondemnedPerms` re-chmods `*.condemned/nested` and `*.tmp/nested` back to 0755 for TempDir cleanup.

### 13.14 Complete error/abort catalog for `dbsnapshot`

| Site | Condition | Result |
|---|---|---|
| `snapshot.go` | ctx already canceled/expired | raw `ctx.Err()` |
| `snapshot.go` | `os.Stat(databaseDir)` fails | `stat database dir: %w` |
| `snapshot.go` | source not a directory | `database dir is not a directory: %s` |
| `snapshot.go` | `MkdirAll(snapshotsDir,0755)` fails | `create snapshots dir: %w` |
| `snapshot.go` | collection error | stderr only; Take proceeds |
| `snapshot.go` | beacon acquire real error | `acquire snapshot producer beacon: %w` |
| `snapshot.go` | beacon contention after 20×50ms | wraps `ErrSnapshotsBusy` |
| `snapshot.go` | beacon release fails | stderr only |
| `snapshot.go/215` | stat of final/tmp path fails | `stat %s: %w`; reservation aborts, `.reserve` removed |
| `snapshot.go` | `Mkdir(.reserve)` non-EEXIST error | `reserve %s: %w` |
| `snapshot.go` | 1024 attempts exhausted | `dbsnapshot: no free snapshot name after 1024 attempts` |
| `snapshot.go` | `cloneTree` fails | `.tmp` RemoveAll'd; `clone tree: %w` |
| `snapshot.go` | rename `.tmp`→final fails | `.tmp` RemoveAll'd; `rename tmp to final: %w` |
| `snapshot.go` | `ReadDir` fails (not ENOENT) | `read snapshots dir: %w` |
| `snapshot.go` | empty restore name | `dbsnapshot: snapshot name is empty` |
| `snapshot.go` | multi-component restore name | `dbsnapshot: snapshot name must be a single path component: %q` |
| `snapshot.go` | name fails `parseName` | `dbsnapshot: snapshot name does not match the <unix-ns>[-<label>] scheme: %q` |
| `snapshot.go` | snapshot path absent | `ErrSnapshotMissing` (bare) |
| `snapshot.go` | Lstat other error | `stat snapshot: %w` |
| `snapshot.go` | snapshot path not a dir (incl. symlink) | `snapshot is not a directory: %s` |
| `snapshot.go` | rotate rename fails | `rotate existing database dir: %w`, rotated returned as `""` |
| `snapshot.go` | stat databaseDir other error | `stat database dir: %w` |
| `snapshot.go` | install rename fails | `(rotatedPath, install snapshot at database dir: %w)` |
| `snapshot.go` | `keep <= 0` | `dbsnapshot: keep must be > 0` |
| `snapshot.go` | rename of a snapshot to its retired name fails | `retire snapshot %s: %w` (loop goes on) |
| `snapshot.go` | `RemoveAll` of a retired snapshot fails | `remove retired snapshot %s (no longer listed or restorable; the next snapshot take collects it): %w` (loop goes on) |
| `snapshot.go` | unsupported file type in walk | `dbsnapshot: unsupported file type at %s: %v` |
| `residue.go` | stat snapshotsDir other error | `stat snapshots dir: %w` |
| `residue.go` | beacon probe real error | `probe snapshot producer beacon: %w` |
| `residue.go` | beacon contention | `nil` (silent skip) |
| `residue.go` | condemn or release error | `errors.Join(condemnErr, relErr)`; delete pass skipped |
| `residue.go` | ReadDir fails | `read snapshots dir: %w` |
| `residue.go` | condemnation rename fails | `condemn residue %s: %w` (aborts classification) |
| `residue.go` | RemoveAll of a corpse fails | joined `remove condemned residue %s: %w` |
