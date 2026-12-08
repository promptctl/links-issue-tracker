# Behavioral Inventory — `internal/store` core (Dolt-backed store)

Repository: `/Users/bmf/code/links-issue-tracker` (the `lit` issue tracker CLI).
Branch at time of review: `links-storage-bd8w.2-compaction-backstop`, HEAD `ddc0673`.

## Scope and method

This document is a raw behavioral inventory of the **core** of `internal/store` — the Dolt-backed storage engine — plus the vendored Dolt SQL driver at `internal/vendor/dolthub-driver`. It is derived **entirely from Go source and `_test.go` files** (plus `.sql` DDL and the vendored `filelock` primitive in the module cache). No Markdown, no `docs/`, no `design-docs/`, no README, CHANGELOG, or CONTRIBUTING content was read or used.

Every claim carries a `file:line` citation. Line numbers refer to the files as of the commit above.

### Files covered

| Area | Files |
|---|---|
| Engine core & contract | `store.go`, `contract.go`, `doc.go`, `dolt_output.go` |
| SQL schema | `schema_reconcile.go`, `schema_snapshot.sql`, DDL under `migrations/` |
| Shapemap | `shapemap.go`, `shapemap_json.go`, `shapemap_known.go` |
| Domain persistence | `issue_ids.go`, `labels.go`, `relations.go`, `issue_graph.go`, `ranking.go`, `purge.go` |
| Import / export | `import_export.go`, `import_bulk.go`, `import_tree.go`, `export_delta.go` |
| Integrity & dumps | `verify.go`, `recover.go`, `rawdump.go`, `row_writes.go`, `checkpoint.go` |
| Workspace bootstrap | `adopt.go`, `candidate.go`, `promote.go`, `downgrade.go` |
| Coordination & cache | `workspace_lock.go`, `commit_lock.go`, `remotecache.go` |
| Vendored driver | `internal/vendor/dolthub-driver/*.go` |

### Explicitly out of scope

`sync*.go`, `compaction.go`, `migrations/` runner mechanics, `migrate_snapshot.go`, `migration_runner.go` — covered separately. Where a covered file calls into one of these, the call site is noted and the trail stops there.

---


---

## `internal/store/store.go` — raw behavioral inventory

All citations are `path:line`. Paths are relative to `/Users/bmf/code/links-issue-tracker`.
Where `store.go` depends on a symbol another file owns, the definition site is cited and the
behavior is stated only as far as `store.go`'s contract requires. `commit_lock.go` is cited in
full for commit semantics because every `store.go` mutation routes through it.

---

### 1. Package-level constants, variables, and types

#### 1.1 `doltDatabaseName`

`const doltDatabaseName = "links"` (`internal/store/store.go`). Used as:
- the `Database` field of the embedded-driver config for every non-bootstrap pool (`store.go`);
- the `CREATE DATABASE IF NOT EXISTS links` argument (`store.go`);
- the on-disk directory probed for existence: `<doltRoot>/links/.dolt` (`store.go`).

Tests derive the journal-lock path from it as `<doltRoot>/links/.dolt/noms/LOCK` (`internal/store/engine_open_contract_test.go`) and the chunk journal as `<doltRoot>/links/.dolt/noms/<chunks.JournalFileID>` (`internal/store/dolt_journal_hold_test.go`).

#### 1.2 `engineAccess`

```go
type engineAccess int
const (
    engineRead engineAccess = iota
    engineWrite
)
```
(`store.go`). Two values only. Semantics:
- `engineWrite`: connector is given a `BackOff` (`store.go`), and `openStoreConnection` pings eagerly (`store.go`).
- `engineRead`: no `BackOff`, `JournalReadOnly` set; `openStoreConnection` pings eagerly for both values (`store.go`), and a read engine opens Dolt read-only without trying the journal lock (doc at `store.go`).

#### 1.3 `Store` struct — every field

`store.go`:

| Field | Type | Set where | Meaning per code |
|---|---|---|---|
| `db` | `*sql.DB` | `store.go`; replaced by `reconnect` at `store.go` | the one pooled embedded-Dolt connection |
| `workspaceID` | `string` | `store.go` | the workspace id passed to `Open`/`OpenForRead`; also the Dolt commit author basis (`store.go`) |
| `doltRootDir` | `string` | `store.go` (raw arg, not cleaned) | Dolt root dir |
| `mirrorRoot` | `string` | `store.go` = `MirrorRootOf(env)` | the directory every store's git mirror base lives under (§7.1) |
| `mirrorBase` | `string` | `store.go` = `MirrorBase(mirrorRoot, doltRootDir)` | this store's git mirror base, which `remoteCacheBase()` returns (§7.1) |
| `access` | `engineAccess` | `store.go` | reused verbatim by `reconnect` (`store.go`) |
| `commitLockPath` | `string` | `store.go` = `commitLockPathForDolt(doltRootDir)` | flock path, `filepath.Join(filepath.Dir(filepath.Clean(doltRootDir)), ".links-commit-flock.lock")` (`commit_lock.go`) |
| `telemetryDir` | `string` | `store.go` = `filepath.Join(filepath.Clean(doltRootDir), "telemetry")` | never read inside `store.go` |
| `releaseWorkspaceLock` | `func() error` | `store.go` (Open), `store.go` (openInitialized, which OpenForRead, DumpRaw and Unquarantine open through); cleared to `nil` on failure at `store.go`, and in `Close` at `store.go` | the workspace shared-lock release |
| `attribution` | `model.Attribution` | only by `AttributeTo` (`store.go`) | stamped on every event `newEvent` mints (`store.go`) |
| `planReadsHookForTest` | `func()` | nil in production; fired at `store.go` | test seam amid a write's plan reads, with the commit lock held and no tx open: in `Apply` after `GetIssue`, in `CreateIssue` after `newestFiledUnder` |
| `commitWorkingSetHookForTest` | `func() error` | nil in production; fired at `commit_lock.go` | test seam at the top of every `commitWorkingSetOnce` |

Both hooks are per-`Store` instance state, not package globals (`store.go`).

#### 1.4 `Deadlines.HolderWait()`

`func (d Deadlines) HolderWait() time.Duration { return d.HoldCeiling() + coResidentWaitHeadroom }` (`internal/deadline/deadline.go`), where `HoldCeiling()` = `MirrorHold()` + `mirrorHoldCancelLag` (500ms) and `coResidentWaitHeadroom` = 8 × `deadline.LockPollInterval` (100ms). Derived from the run's deadlines, which the store reads off its `environ.Env` (`s.env.Deadlines()`) or takes as a `d deadline.Deadlines` parameter: under `deadline.Shipped()` (mirror hold `mirrorHoldBudget` = 1s) it is 1.5s + 800ms = 2.3s. A test shortens it by handing its runs a short hold (`suiteenv.WithHold(suiteenv.ContentionHold)`). It is the wait of every store lock acquisition (`acquireStoreLock`, `workspace_lock.go`), of the write-open backoff (`newLockHold`, `lock_hold.go`), of the chunk-store open `RecordPushedHead` runs (`pushed_head.go`), and a term of `commitLockWaiterBudget(d)` (`commit_lock.go`).

#### 1.5 `newLockHold`

`lock_hold.go`. `newHoldWait(stderr, operatorNotices(), storageDir, lockPath, judgedByCoResidentHolder(), time.Now)` per connector, keyed by Dolt's `LOCK` (`DoltJournalLockPath(doltRootDir)`): `holdWait` (`lock_holder.go`) polls every `deadline.LockPollInterval` = 100ms and returns `backoff.Stop` once no holder-record name it has not seen before has appeared under the lock's holder directory for the allowance its patience (`lockPatience`) gives. `judgedByCoResidentHolder` is `judgedByHolder` with the shipped `HolderWait` for an unstated holder; `judgedByHolder` gives the longest stand-still allowance a holder whose record still stands stated on the lock's arrival file (`holderStatement`, written as `<name> <heartbeat> <stand-still>`), and its unstated allowance when none did or the records could not be listed (the failure is `LockWait.ListErr`); a record stands from before its holder announces until it lets go; the hold states `lockHoldStatement(d, access)`: `d.HolderWait()`, and `holdHeartbeatInterval(d)` as its heartbeat when routine. `Reset` starts the clock and takes the first reading. Each `NextBackOff` (called only after a refused attempt) that does not return `backoff.Stop` also prints `lit: still waiting for <lock> after <d>; <holder account>` to the stderr the store was opened with (`holdWait.stderr`) once the schedule's grace has passed since `Reset`, then every interval; `operatorNotices()` is `lockWaitNoticeGrace` = 2s and `lockWaitNoticeInterval` = 30s (`lock_holder.go`). Only attached for `engineWrite` and `engineWriteRoutine` (`store.go`).

#### 1.6 `wrapEngineOpenError`

`store.go`. If `errors.Is(err, nbs.ErrDatabaseLocked)`, returns exactly:

```
fmt.Errorf("another process is holding this workspace's Dolt store open, %s; retry after it completes: %w (%w)", describeLockHolders(workspaceStorageDir(doltRootDir), DoltJournalLockPath(doltRootDir)), ErrWorkspaceBusy, err)
```

so the result satisfies both `errors.Is(err, ErrWorkspaceBusy)` and `errors.Is(err, nbs.ErrDatabaseLocked)`. Every other error goes through `wrapStoreRootMissing` (`store.go`): if `errors.Is(err, nbs.ErrManifestRootNotHeld)` (the fork's refusal of a store whose journal lost its manifest's root) it returns `StoreRootMissingError{Err: err}`, whose `Error()` is `err`'s message and which unwraps to `err`, and otherwise `err` unchanged. `wrapStoreRootMissing` is also what `openStoreCopy` (`fetched_head.go`), the engine-free open of a copy of the store, applies; a remote's open does not. `ErrWorkspaceBusy` is defined at `internal/store/workspace_lock.go` as `errors.New("workspace busy")`.

Call sites: `store.go` (eager write ping), `store.go` (reconnect ping), `store.go` (`ensureMasterDefaultBranch` inside Open), `store.go` (bootstrap CREATE DATABASE), `store.go` (bootstrap branch normalization).

Test evidence: a foreign holder of `<doltRoot>/links/.dolt/noms/LOCK` makes `Open` fail with `nbs.ErrDatabaseLocked` in the chain (`engine_open_contract_test.go`) and bounded (< 10s under a `suiteenv.ContentionHold` hold, `engine_open_contract_test.go`). `OpenSync` under the same holder carries **both** `ErrWorkspaceBusy` and `nbs.ErrDatabaseLocked` (`engine_open_contract_test.go`).

#### 1.7 Other free helpers defined in store.go

- `dirExists(path string) bool` — `os.Stat` + `IsDir` (`store.go`).
- `scanTime(value string) (time.Time, error)` = `time.Parse(time.RFC3339Nano, value)` (`store.go`). Single parse boundary for every timestamp column.
- `scanNullableTime(sql.NullString) (*time.Time, error)` — invalid → `(nil, nil)` (`store.go`).
- `nullableTime(*time.Time) any` — nil → `nil`, else `RFC3339Nano` string (`store.go`).
- `nullableString(string) any` — `""` → SQL `NULL`, else the string (`store.go`).
- `closeColumns(model.Issue) (closedAt, resolution, redirectTarget any)` — the close payload as the columns store it, each nil → `NULL`, `closedAt` as RFC3339Nano; every write of a status, and the import row, projects it here (`store.go`).
- `formatNullableTime(*time.Time) string` — nil → `""` (`store.go`).
- `formatNullableResolution(*model.Resolution) string` — nil → `""` (`store.go`).
- `formatNullableString(*string) string` — nil → `""` (`store.go`).
- `timesEqual(a, b *time.Time) bool` — both nil equal; one nil unequal; else `a.Equal(*b)` (`store.go`).
- `resolutionsEqual(a, b *model.Resolution) bool` — same nil discipline, `*a == *b` (`store.go`).
- `stringPointersEqual(a, b *string) bool` — same (`store.go`).
- `retentionColumns(issue model.Issue) (archivedAt, deletedAt any)` — projects `model.RetentionTimestamps(issue.Retention())` through `nullableTime` (`store.go`). Sole feeder of the `archived_at`/`deleted_at` column pair.
- `statusForStorage(issue model.Issue) sql.NullString` — if `issue.Capabilities().Status != nil` returns `{String: string(status.Value), Valid: true}`, else the zero `NullString` (SQL NULL) (`store.go`). Containers therefore store NULL status.
- `retentionWord(model.Retention) string` — `"live"` / `"archived"` / `"deleted"`; **panics** `fmt.Sprintf("illegal Retention value %T", r)` on anything else (`store.go`).

---

### 2. Open / OpenForRead / EnsureDatabase / Close lifecycle

#### 2.1 `validateOpenArgs` and `validateDoltRootDir`

`validateDoltRootDir(doltRootDir string) (string, error)` (`store.go`):
- `strings.TrimSpace(doltRootDir) == ""` → `errors.New("dolt root dir is required")`
- otherwise returns `filepath.Clean(doltRootDir)`.

`validateOpenArgs(doltRootDir, workspaceID string) error` (`store.go`):
- calls `validateDoltRootDir`, propagating its error;
- `strings.TrimSpace(workspaceID) == ""` → `errors.New("workspace id is required")`;
- performs **no** filesystem I/O (doc `store.go`).

#### 2.2 `Open(ctx, doltRootDir, workspaceID) (*Store, error)`

`store.go`. Ordered steps:

1. `validateOpenArgs` (`store.go`).
2. `acquireWorkspaceShared(ctx, doltRootDir)` (`store.go`; defined `internal/store/workspace_lock.go`). Acquired **before** database bootstrap.
3. `success := false` plus a deferred release-on-failure that `errors.Join`s the release error into the named return (`store.go`).
4. `requireNoPendingAdopt(doltRootDir)` (`store.go`; defined `internal/store/adopt.go`) — runs **after** the lock.
5. `ensureDoltDatabase(ctx, doltRootDir, workspaceID)` (`store.go`).
6. `openStoreConnection(ctx, doltRootDir, workspaceID, engineWrite)` (`store.go`).
7. `s.releaseWorkspaceLock = release` (`store.go`).
8. Under `s.withCommitLock` (`store.go`): `ensureMasterDefaultBranch(ctx, s.db)` wrapped by `wrapEngineOpenError`, then `s.migrate(ctx)` (`internal/store/migration_runner.go`), then, when the migrate succeeded, `s.recordWriter(context.WithoutCancel(ctx))` (`writer_record.go`), which first lands writes standing in the working set in a commit of their own (`commitStandingWrites`, `migration_runner.go`) and whose answer is `Migrated.WriterRecord`: the migration run has settled the open's outcome, so the caller's cancel does not stop it.
9. On failure of step 8: `s.db.Close()` — a `context.Canceled` close error is dropped, any other is `errors.Join`ed (`store.go`); `s.releaseWorkspaceLock = nil` (`store.go`) so the deferred release still fires; returns `(nil, err)`.
10. `success = true`; return the store.

Behavioral evidence:
- A second concurrent `Open` on the same root blocks while the first store is live and then succeeds after the first `Close` (`engine_serialization_test.go`); it must still be blocked after a 300 ms window (`engine_serialization_test.go`) and must complete within 5 s of the release (`engine_serialization_test.go`).
- `OpenSync` waits on a live foreground `Open` the same way (`engine_serialization_test.go`).
- Re-`Open` on a current schema adds **no** Dolt commit (`store_test.go`, HEAD read in process before and after).
- Migration is idempotent across opens: a second `Open` leaves HEAD where the first put it (`store_test.go`, HEAD read in process).
- `Open` preserves an existing `meta.schema_version` value (`store_test.go`).
- A second `Close` of a write store returns nil and writes no notice: the holder record is retired once (`store_test.go`).
- After a SIGKILL delivered inside `commitWorkingSetOnce`, a fresh-process `Open` on the same path succeeds, the commit lock is free, and none of the killed mutation's write is visible (`process_kill_test.go`).
- After a SIGKILL inside a goose migration step, `Open` still completes and the schema is usable (`process_kill_test.go`).
- Opening a read-only (frozen) directory fails and mutates nothing (`fixture_residue_test.go`).

#### 2.3 `OpenForRead(ctx, doltRootDir, workspaceID) (*Store, error)`

`store.go`. Steps:

1. `openInitialized(ctx, doltRootDir, workspaceID, engineRead)` (`store.go`), the open `DumpRaw` and `Unquarantine` share:
   - `validateOpenArgs` (`store.go`);
   - `acquireLiveStoreHold` (`pushed_head.go`): `acquireWorkspaceShared` **before** the existence stat, then `requireInitializedWorkspace(doltRootDir)` — `os.ErrNotExist` → the package sentinel `ErrWorkspaceNotInitialized` (`workspace_initialized.go`), whose text begins `lit workspace is not initialized`; any other stat error → `stat database dir: %w` — then `requireNoPendingAdopt`; either refusal is joined with the release;
   - `openStoreConnection(..., access)` (`store.go`) — pinged eagerly like a write engine; its failure is joined with the release;
   - `s.releaseWorkspaceLock = release` (`store.go`), so `Close` releases the hold.
2. `s.assessMigration(ctx)` (`migration_runner.go`) with **no** commit lock: classify, the schema-ahead baseline check, and applied-version content verification, all reads. On error: `s.Close()` (which releases the workspace hold) joined beside it (`store.go`).
8. `assessment.needsWrite()` false (managed, at registry max, no content drift) → return the read store.
9. Otherwise the read store is closed (`s.Close()`, releasing the workspace hold) and the call returns `Open(ctx, doltRootDir, workspaceID)` — the write open migrates under the commit lock (and normalizes the default branch, as every write open does) and serves the read; its failure is wrapped as `this read open found <assessment> and handed off to the write open to bring it forward: %w` (`store.go`). A read open never applies DDL itself.

Behavioral evidence:
- On a missing directory, `OpenForRead` errors and creates nothing — `<doltRoot>/links` still does not exist (`store_test.go`).
- A read open beside a foreign journal-lock holder succeeds and serves reads (count = 1) (`engine_open_contract_test.go`; `dolt_journal_hold_test.go`).
- A read open, a read and a close leave every file under the Dolt root unchanged, by bytes and mtime (`TestAReadOpenWritesNothing`), and a write open beside an open reader opens without waiting, while the reader keeps answering from its own root (`TestAWriteOpensBesideAnOpenReader`).
- A read open does not wait on a live write engine — it completes inside a 1-second context (`engine_serialization_test.go`).
- A read open under a held commit lock serves reads (count = 1) inside a 30-second context (`read_open_lock_free_test.go`).
- A read open on a workspace one migration behind brings it to registry max through `Open` (`read_open_lock_free_test.go`); one whose applied-version content drifted (`lane`/`resolution` dropped) is repaired the same way (`read_open_lock_free_test.go`).
- A read open with a **pending migration** under a held journal lock fails with `ErrWorkspaceBusy` (the write open's contention refusal, its runs handed `suiteenv.ContentionHold` as their hold), and the same open succeeds — applying the migration — once the holder releases (`dolt_journal_hold_test.go`).
- A read open on a current schema creates no Dolt commit (`store_test.go`).
- Under a held `LockDoltJournalExclusive`, a read open performs **no** journal crash-recovery I/O — the dirtied journal stays byte-identical; with the lock free the same open truncates it (`dolt_journal_hold_test.go`).
- On an unreconcilable schema (`issues` with only an `id` column) `OpenForRead` fails with an error naming the missing `status` column (`store_test.go`).

#### 2.4 `EnsureDatabase(ctx, doltRootDir, workspaceID) (bool, error)`

`store.go`. `validateOpenArgs` → `acquireWorkspaceShared` (deferred unconditional release, `errors.Join`ed into the named return, `store.go`) → `requireNoPendingAdopt` → `ensureDoltDatabase`. Returns `ensureDoltDatabase`'s `storage.Bootstrap`. Doc states `Open`/`OpenSync` do **not** call it because they already hold the lock (`store.go`).

#### 2.5 `ensureDoltDatabase(ctx, doltRootDir, workspaceID) (storage.Bootstrap, error)`

`store.go`:
1. `root := filepath.Clean(doltRootDir)` (`store.go`).
2. With no bootstrap lock, under the caller's shared workspace lock: `doltDatabaseExists(root)` runs `os.Lstat` on `root/links`, then `root/links/.dolt`. Both real directories → returns `(storage.Bootstrap{}, nil)`; nothing at either → `buildDatabaseOnce`, steps 3–7; another stat error → `check for a database: %w`; anything else, a symlink included → `check for a database: %s is not a directory` (`store.go`).
3. `acquireBootstrapLock(ctx, root)`: `acquireStoreLock` exclusive on `.links-bootstrap.lock` beside the dolt root, no stand-still bound: the builder states `noStandStillBound` and the racer is `judgedByHolder(noStandStillBound)`, so it waits for as long as a builder holds the lock, and only the caller's context ends the wait, with `<ctx err> waiting for <lock>, <holders>` (`workspace_lock.go`). Released by a deferred call whose error is `errors.Join`ed into the named return (`store.go`).
4. Under the lock: `doltDatabaseExists(root)` again; present → returns `(storage.Bootstrap{}, nil)`, a failure → that error (`store.go`).
5. `discardDeadStaging(staging)` with `staging` = `.links-bootstrap` beside the dolt root (`workspace_lock.go`): `os.Lstat` — present → `os.RemoveAll` (`remove a dead build's leftover: %w`); another stat error → `stat a build's path for a dead build's leftover: %w`. Then `buildDoltRoot`: `os.MkdirAll(staging, 0o755)` (`create bootstrap staging root: %w`); first pool `openDoltPool(staging, workspaceID, "", engineWrite)` closed inside a closure before the next open, running `CREATE DATABASE IF NOT EXISTS links` (failure → `create dolt database: %w`, then `wrapEngineOpenError`); second pool `openDoltPool(staging, workspaceID, "links", engineWrite)`, then `ensureMasterDefaultBranch` wrapped in `wrapEngineOpenError` (`store.go`).
6. `setAsideDatabaseWithoutDolt(root)`: `os.ReadDir(root/links)` — absent → nothing set aside; another error → `read a database directory with no .dolt before installing: %w`; empty → `os.Remove` (`remove an empty database directory before installing: %w`); otherwise `displaceDatabaseDir(root, "bootstrap")`: `evictSingleton`, `os.Rename` to `<root>.bootstrap-displaced-<unixnano>` (`set aside a database directory with no .dolt before building: %w`). A `.dolt` now inside the set-aside (restored during the build) → `restoreSetAside` and staging removed, returning `storage.Bootstrap{}`; an install failure after a set-aside runs `restoreSetAside` too (`move the database directory back from %s after a failed install (it is still there): %w`). Then `installDoltRoot(staging, root)`: `forgetReceivedRefs(root)`; then `os.Rename(staging, root)` when `dirExists(root)` is false, else `os.Rename(staging/links, root/links)` (`install bootstrapped database: %w`); then `os.RemoveAll(staging)` (`remove emptied bootstrap staging root: %w`) (`store.go`).
7. A `discardDeadStaging` failure is returned as is; a `buildDoltRoot` or step-6 failure is `errors.Join`ed with `os.RemoveAll(staging)`. After install, a set-aside prints a `warning:` line on stderr naming both paths. Returns `storage.BuiltDatabase(discarded, setAside)`.

The two pools run strictly sequentially — the explicit close of the first is the ordering owner (`store.go`).

#### 2.6 `openStoreConnection(ctx, doltRootDir, workspaceID, access) (*Store, error)`

`store.go`, through `openEngine(ctx, doltRootDir, workspaceID, access) (*sql.DB, func() error, error)`, which `reopenEngine` also uses after a re-root follow closed the engine (`reroot_follow.go`):
- `openDoltPool(doltRootDir, workspaceID, doltDatabaseName, access)` (`store.go`);
- `wrapEngineOpenError(db.PingContext(ctx), doltRootDir)` for both access values; on failure returns `errors.Join(err, db.Close())` (`store.go`); a write engine's hold published its LOCK holder record via `recordLockHolder` with a no-op release the instant Dolt took `LOCK` (`lockHold.taken`, before it announces its arrival), and `lockHold.retire` is returned as the holder release (`store.go`), which `lockHold.end` also runs for an open that let `LOCK` go inside itself;
- builds the `Store` with the field assignments listed in §1.3 (`store.go`). `doltRootDir` is stored **unmodified**; only `commitLockPath` and `telemetryDir` clean it.

A read engine opens Dolt read-only without trying the journal lock, so its ping never waits; being read-only costs a reader nothing because a read open never applies DDL (`store.go`).

#### 2.7 `newDoltConnector` / `openDoltPool`

`newDoltConnector(env environ.Env, doltRootDir, workspaceID, database string, hold *lockHold) (*embedded.Connector, error)` (`store.go`):
- `author := strings.TrimSpace(workspaceID)`; if empty → `"links"` (`store.go`);
- `author = strings.ReplaceAll(author, "@", "_")` (`store.go`);
- `mirrorRoot := MirrorRootOf(env)` (§7.1); a failure → `fmt.Errorf("open dolt: %w", err)` (`store.go`);
- `embedded.Config{ Directory: filepath.Clean(doltRootDir), CommitName: author, CommitEmail: fmt.Sprintf("%s@links.local", author), Database: database, DisableGitRemoteInfoBranch: true, GitCacheBaseFor: func(string) string { return mirrorBaseOpenedBy(mirrorRoot, doltRootDir) } }` (`store.go`), so no git remote the engine opens pushes an info branch;
- by `hold.access`: `engineRead` sets `cfg.JournalReadOnly = true`; `engineWrite` and `engineWriteRoutine` set `cfg.BackOff = hold.wait`, the `lockHold`'s `holdWait`; any other value → `open dolt: unknown engine access %d` (`store.go`);
- connector construction failure → `fmt.Errorf("open dolt: %w", err)` (`store.go`).

**Dolt commit identity** therefore comes entirely from `workspaceID`: name = workspace id with `@`→`_`, email = `<name>@links.local`. The driver opens every database past Dolt's in-process singleton cache (`connector.go`), which ties engine (and journal-lock) lifetime to the pool's lifetime.

`openDoltPool(env, doltRootDir, workspaceID, database, hold)` (`store.go`): `sql.OpenDB(executingConnector{inner: connector, hold: hold})` — the decorator that tells the `lockHold` when its engine works, over the connector and every conn, statement, row set and transaction it hands out (`lock_hold.go`) — then `SetMaxOpenConns(1)`, `SetMaxIdleConns(1)`, `SetConnMaxLifetime(0)` — exactly one connection per Store.

#### 2.8 `reconnect(ctx) error`

`store.go`. Unconditional rotation:
1. `openDoltPool(s.doltRootDir, s.workspaceID, doltDatabaseName, s.access)`; failure → `fmt.Errorf("reopen dolt: %w", err)` (`store.go`).
2. `prev := s.db; s.db = next` (`store.go`) — swap **before** closing.
3. `prev.Close()`; a `context.Canceled` is tolerated, anything else → `fmt.Errorf("close prior dolt connection after reconnect: %w", err)` (`store.go`).
4. `wrapEngineOpenError(next.PingContext(ctx), s.doltRootDir)`; failure → `fmt.Errorf("reopen dolt: %w", err)` (`store.go`).
5. `s.resumeCheckedOut(ctx)` (`session_branch.go`): a fresh connection opens on the database's default branch, so when `checkout` or `checkoutNewAt` has recorded a branch (`s.checkedOut`), the new connection is switched to it with `DOLT_CHECKOUT`; failure → `"resume branch %q on the fresh connection: %w"`. Before any switch it does nothing.

Doc: must be called under the commit lock; it is the one site where the journal lock is taken while the commit lock is held, bounded by `HolderWait()` (2.3s shipped) against the commit-lock waiter budget `commitLockWaiterBudget(d)` = `d.HolderWait()` + `rotationReserve(d)` (`store.go`). `reconnect` is the `connectionRotator` passed to every call of the transient-GC retry (`commit_lock.go`).

#### 2.9 `Close() error`

`store.go`:
1. `err := s.db.Close()`; if `errors.Is(err, context.Canceled)` → `err = nil` (`store.go`).
2. If `s.releaseWorkspaceLock != nil`: capture, set field to `nil`, call it, `errors.Join` any release error onto `err` (`store.go`).
3. Return `err`.

Ordering: `db.Close()` (which releases Dolt's journal lock) runs before the workspace release (`store.go`).

#### 2.10 `AttributeTo(streamToken string)`

`store.go`: `s.attribution = model.NewAttribution(streamToken, s.workspaceID)`. No return value, no validation here — a blank token yields an absent attribution by `NewAttribution`'s contract (`store.go`).

Evidence:
- An unattributed store writes SQL `NULL` in both `stream_id` and `workspace_id` for every event kind (`event_attribution_test.go`).
- After `AttributeTo(token)`, **every** event kind (created, field update, start) carries `model.NewAttribution(token, workspaceID)` (`event_attribution_test.go`).
- `AttributeTo("")` writes no half pair — `workspace_id` stays NULL (`event_attribution_test.go`).
- Replaying an export preserves the producer's attribution rather than re-stamping the restorer's (`event_attribution_test.go`).

#### 2.11 `ExecRawForTest(ctx, query string, args ...any) error`

`store.go`: `s.db.ExecContext(ctx, query, args...)`, returning only the error. No commit lock, no `commitWorkingSet` (doc `store.go`). Used by tests to probe schema CHECK constraints (`store_test.go`) and to hard-delete a row (`store_test.go`).

---

### 3. Commit semantics (owned by `commit_lock.go`, reached from every store.go mutation)

#### 3.1 `withMutation` / `withStampedMutation`

`func (s *Store) withMutation(ctx context.Context, message string, fn func(ctx context.Context, tx *sql.Tx) error) error` (`commit_lock.go`) delegates to `withStampedMutation(ctx, commitStamp{Message: message}, fn)`.

`withStampedMutation` (`commit_lock.go`) runs `attemptMutation` under `withCommitLock`, inside `retryTransientGCContention`:
1. `s.db.BeginTx(landing, nil)`, where `landing` is `context.WithoutCancel(ctx)`, so a commit that applied cannot read the caller's cancel and report a landed write as not landed — failure → `fmt.Errorf("begin %s tx: %w", stamp.Message, err)` (`commit_lock.go`);
2. `defer tx.Rollback()` (`commit_lock.go`);
3. `fn(ctx, tx)`, with `ctx` carrying this attempt's own `hearingKey` queue — its error is returned verbatim (`commit_lock.go`);
4. `ctx.Err()`, the last point a cancel stops the attempt, then `s.commitWorkingSetOnce(landing, tx, stamp)`, on `fn`'s transaction, so the writes, the branch head and the working set land in one root update and one journal flush (`commit_lock.go`);
5. `tx.Commit()`, which ends the transaction the DOLT_COMMIT left empty and writes nothing — the commit step has finished, so a failure prints to stderr (`lit: %s: ending its transaction failed after its commit (nothing to redo): %v`) and the attempt still succeeds (`commit_lock.go`);
6. `hear(ctx, heard...)`, so an attempt that rolled back is heard by nobody (`commit_lock.go`).

A failed attempt rolls back, so a retry **re-runs `fn`** on the state it first read (`commit_lock.go`).

`commitStamp` (`commit_lock.go`) fields: `Message string`, `Date time.Time` (rendered as `--date` RFC3339 UTC; second granularity), `Author string` (rendered `--author`), `AllowEmpty bool`. `store.go` mutations always use the zero-beyond-Message form.

#### 3.2 `commitWorkingSetOnce` — the exact Dolt commit

`commit_lock.go`:
- fires `s.commitWorkingSetHookForTest` first if non-nil, returning its error (`commit_lock.go`);
- `trimmed := strings.TrimSpace(stamp.Message)`; if empty → `"links mutation"` (`commit_lock.go`);
- `args := []any{"-Am", trimmed}` (`commit_lock.go`) — i.e. **`DOLT_COMMIT('-Am', <message>)`**, the `-A` doing the staging so there is no separate `DOLT_ADD` call anywhere on this path;
- appends `"--allow-empty"` when `stamp.AllowEmpty` (`commit_lock.go`);
- appends `"--date", stamp.Date.UTC().Format(time.RFC3339)` when `Date` is non-zero (`commit_lock.go`);
- appends `"--author", stamp.Author` when non-empty (`commit_lock.go`);
- executes `buildProcedureCall("DOLT_COMMIT", len(args))` via `QueryRowContext(...).Scan(&commitHash)` (`commit_lock.go`);
- `err == nil` → success (`commit_lock.go`);
- if `strings.Contains(strings.ToLower(err.Error()), "nothing to commit")` → returns `nil` (success-with-no-commit) (`commit_lock.go`);
- otherwise `wrapCommitWorkingSetError(err)` (`commit_lock.go`).

There is **no `--skip-empty`** flag anywhere; "nothing to commit" is absorbed by the string check above.

**Commit message format strings actually used by store.go mutations** (the literal passed to `withMutation`):
- `"create issue"` (`store.go`)
- `"apply update"` (`store.go`)
- `"add comment"` (`store.go`)
- `"delete comment"` (`store.go`)
- `"purge issue"` (`purge.go`)
- `"add plan review"` (`plan_review.go`)

Each is used verbatim as the Dolt commit message (`commit_lock.go`) and inside tx error text (`commit_lock.go`).

`commitWorkingSet(ctx, message)` (`commit_lock.go`) is the standalone version: `withCommitLock` → `retryTransientGCContention` → `commitWorkingSetOnce(ctx, s.db, commitStamp{Message: message})`. Exercised at `store_test.go`.

Test evidence for one-commit-per-mutation: a combined transition+field `Apply` adds exactly **1** row to `dolt_log()` (`update_atomicity_test.go`, count query at `update_atomicity_test.go`).

#### 3.3 `withCommitLock`, re-entrancy, release settlement

`withCommitLock(ctx, operation retryOperation) (err error)` (`commit_lock.go`): acquire → `defer func(){ err = SettleCommitLockRelease(err, release()) }()` (fires on panic too) → `operation(lockedCtx)`.

`acquireCommitLock` (`commit_lock.go`): if `commitLockHeldSince(ctx)` finds the marker, returns the same ctx and a no-op release (re-entrant short-circuit); otherwise `acquireCommitLockAtPath(ctx, s.commitLockPath)` and returns `context.WithValue(ctx, commitLockContextKey{}, time.Now())`, the marker's value being when the hold began.

`acquireCommitLockAtPath` (`commit_lock.go`): `acquireStoreLock(ctx, stderr, storageDir, lockPath, true /*exclusive*/, commitLockWaiterBudget(d))`, errors passed through `wrapCommitLockContention`.

Budget (`commit_lock.go`): `commitLockWaiterBudget(d)` = `d.HolderWait()` + `rotationReserve(d)`, where `rotationReserve(d)` = `d.HolderWait()` + `d.EngineCloseReserve()` (1s shipped) → 5.6s shipped of unchanged holders.

`wrapCommitLockContention` (`commit_lock.go`): when `errors.Is(err, ErrWorkspaceBusy)` returns
```
fmt.Errorf("another lit process is writing to this workspace (a concurrent mutation or snapshot still running); retry after it completes: %w", err)
```
Every other error, cancellation included, passes through.

`SettleCommitLockRelease(opErr, releaseErr error) error` (`commit_lock.go`): `releaseErr == nil` → `opErr`; both non-nil → `errors.Join(opErr, releaseErr)`; op succeeded but release failed → prints to stderr
```
lit: commit lock release failed after the operation completed (the hold is gone; nothing to redo): %v
```
and returns `nil`.

Test evidence:
- Two `withCommitLock` calls serialize; the second cannot enter within a 25 ms window while the first holds (`retry_test.go`).
- A panic inside a `withMutation` fn releases the lock, and a subsequent `CreateIssue` succeeds (`crash_safety_test.go`).
- A panic inside `withCommitLock`'s operation releases the lock (`crash_safety_test.go`).
- Nested `withCommitLock` short-circuits and the inner ctx still carries the commit-lock marker (`crash_safety_test.go`).
- A cancelled ctx against a live holder returns `context.Canceled` rather than burning the budget (`crash_safety_test.go`).
- Ten concurrent `CreateIssue` goroutines all succeed with unique ids, all readable, and the lock is free afterwards (`concurrent_test.go`).
- Mixed concurrent creates/comments/priority-updates/transitions all persist and the lock is free (`concurrent_test.go`).

#### 3.4 Retry classification and budgets

- `ErrTransientGCContention = errors.New("transient online-gc contention")` (`commit_lock.go`).
`retryTransientGCContention(ctx, stderr, d, operation, rotate)` (`commit_lock.go`), straight-line, no sleep:
- a ctx without the commit lock's marker is refused before the operation runs;
- `classifyTransientGCError(operation(ctx))`; not `ErrTransientGCContention` (nil included) → returned as is;
- if `time.Since(heldSince) + rotationReserve(d) + firstRun >= commitLockWaiterBudget(d)` → `exhaustedContentionError(err)`, no rotation (`heldSince` is when the commit lock was taken, from `commitLockHeldSince(ctx)`; `firstRun` projects the second run's cost);
- print `lit: the store connection failed (<error>); reopening it and retrying once` to stderr;
- `rotate(ctx)` — its error is returned immediately;
- final: `exhaustedContentionError(classifyTransientGCError(operation(ctx)))`.

Retryable/not:
- `isManifestReadOnlyError`: lowercased message contains both `"cannot update manifest"` and `"read only"` (`commit_lock.go`).
- `isOnlineGCResetError`: lowercased message contains both `"online garbage collection"` and `"reconnect"` (`commit_lock.go`).
- `isTransientGCContentionError` = either of those (`commit_lock.go`).
- `exhaustedContentionError` (`commit_lock.go`): if the exhausted error is manifest-read-only → `WorkspaceWriteBlockedError{Cause: err}`; otherwise unchanged.
- `WorkspaceWriteBlockedError.Error()` (`commit_lock.go`):
```
another lit process is holding this workspace open for writing; the store stayed read-only across every retry, so this write could not proceed (backend detail: %v)
```
with `Unwrap() → Cause` (`commit_lock.go`).
- `wrapCommitWorkingSetError` (`commit_lock.go`): always `fmt.Errorf("dolt commit working set: %w", err)`; marks it transient only when `isTransientGCContentionError`.

Test evidence:
- One transient then success = 2 calls (`retry_test.go`).
- Two transient failures return the second, still `ErrTransientGCContention`, after exactly 2 calls (`retry_test.go`).
- Exhausted manifest-read-only promotes to `WorkspaceWriteBlockedError` naming "another lit process" while keeping the transient cause chain (`retry_test.go`).
- Exhausted GC-reset does **not** promote (`retry_test.go`).
- A non-transient error is not retried — exactly 1 call (`retry_test.go`).
- One rotation before the retry, none after the succeeding call (1 rotation for 2 calls) (`retry_test.go`).
- A rotation that would carry the hold past `commitLockWaiterBudget(d)` is refused, with the open, the close, the projected second run and the hold spent before the call each weighted by a row; one that fits runs (`retry_test.go`).
- A ctx without the commit lock's marker is refused before the operation runs (`retry_test.go`).
- The rotation is announced on stderr, naming the failure (`retry_test.go`).
- A failing rotator aborts the loop with its error and no re-attempt (`retry_test.go`).
- A rotator blocked on ctx returns `context.Canceled` on cancellation (`retry_test.go`).
- Cluster-role "please reconnect" is **not** misclassified as GC contention (`retry_test.go`).
- `wrapCommitWorkingSetError(errors.New("permission denied")).Error() == "dolt commit working set: permission denied"` (`retry_test.go`).

---

### 4. Issue creation

#### 4.1 `CreateIssue(ctx, in storage.CreateIssueInput) (model.Issue, error)`

`store.go`. Pre-transaction (pure/validation) phase:
1. `in.Title.Text()` and `in.Lane.Text()` — the parsed `storage.Title` / `storage.Lane` (`internal/storage/title.go`); a zero `Title` → `model.ValidationError{Message: "title is required"}`, a `Lane` no parser made → an error (`store.go`).
2. `issueType := in.IssueType`; if `""` → `model.TypeTask` (`store.go`).
3. `now := time.Now().UTC()` (`store.go`).
4. `model.CanonicalizeLabels(in.Labels)` (`store.go`; `internal/model/label.go`) — error propagated.
5. `issueid.NormalizeTopicForCreate(in.Topic)` (`store.go`) — error propagated. Missing topic yields an error containing `"topic is required"` (`store_test.go`).
6. `createdBy := storage.Actor(in.Actor)` — the event actor, the label creator, the parent-edge creator, and the id hash's creator (`store.go`).
7. Builds `model.Issue` with **`strings.TrimSpace` applied to** Title, Description, Prompt, Plan, Lane, Assignee; `Priority`, `IssueType`, `Topic`, `Labels` copied; `CreatedAt = UpdatedAt = now` (`store.go`).
8. `model.HydrateRow(issue, model.StatusView{Value: set.First(model.CategoryNotStarted)}, nil, set)` — a new ticket enters the first not-started status of the status set in force (`open` by default) (`store.go`). An invalid issue type is rejected here or downstream (`store_test.go`).
9. `parentID := strings.TrimSpace(in.ParentID)` (`store.go`).
10. `storage.RejectLeafWithoutParent(issueType, parentID)` (`internal/storage/containment.go`) → `model.ValidationError` for a leaf with no parent (`store.go`).

Under one `withCommitLock` hold (`store.go`): `newestFiledUnder(ctx, parentID)` reads the newest instant in the history filed under the parent, `planReadsHookForTest` fires if set, and `s.stamps.Stamp(s.clock, filed)` takes the instant the issue is created at, so no write lands between the reading and the row stamped past it. Then, re-entrant on that hold, inside `withMutation(ctx, "create issue"...)` (`store.go`):
1. `frame, parentType, err := filingParentTx(ctx, tx, parentID)` (`store.go`; defined `internal/store/ranking.go`): an empty `parentID` → `storage.TopLevel` and the empty type; otherwise `SELECT issue_type, deleted_at FROM issues WHERE id = ?`, the type then judged by `storage.RejectParentThatIsNotAContainer(parentID, parentType)` → `model.ValidationError` for a parent that is not an epic (`store.go`), with `sql.ErrNoRows` → `storage.NotFoundError{Entity: "issue", ID: parentID}`, other error → `fmt.Errorf("lookup parent issue %q: %w", parentID, err)`, a non-NULL `deleted_at` → `storage.TopLevel`, and a live parent → `storage.Frame(parentID)`.
2. `issueid.NormalizeConfiguredPrefix(in.Prefix)`; failure → `fmt.Errorf("normalize issue prefix: %w", err)` (`store.go`).
3. `issue.ID, err = newIssueID(ctx, tx, prefix, issue.Topic, issue.Title, issue.Description, createdBy, issue.CreatedAt, parentID)` (`store.go`; defined `internal/store/issue_ids.go`).
4. `issue.Rank, err = nextRankForPlacement(ctx, tx, in.Placement, frame)` (`store.go`).
5. The row is written by `issueWrites.insertRow(ctx, tx, issue)` (`store.go`), the issues whole-row insert every create, restore and replay uses: every issues column, bound with `issueRowValues(issue)` (§ ROW_WRITES; the column list and normalizations are under the import section below). A new issue has no `closed_at`, `resolution` or `redirect_target`, so they bind NULL. Failure → `"insert issues [<id>]: <err>"` (`row_writes.go`).
6. If `parentID != ""`: builds `model.Relation{SrcID: issue.ID, DstID: parentID, Type: model.RelParentChild, CreatedAt: issue.CreatedAt, CreatedBy: createdBy}` and routes it through `relationWrites.insertRow` (`store.go`; `internal/store/relations.go`).
7. `writeLabelsTx(ctx, tx, issue.ID, nil, issue.Labels, createdBy, now)` — every label is new, so each is inserted (`store.go`; `internal/store/labels.go`).
8. Event: `createChanges := []model.FieldChange{}`; for **non-container** types appends `{Field:"status", From:"", To: issue.StatusValue()}` (the first not-started status); containers get none (`store.go`). Then `s.recordEvent(ctx, tx, issue.ID, "created", "issue created", "links", createChanges)` (`store.go`) — action `"created"`, reason `"issue created"`, actor `"links"`.
9. `smoothRanksIfNeededTx(ctx, tx, issue.Rank)` (`store.go`; `internal/store/ranking.go`).
10. `issue.Rank` is read back from the row, since a respace can replace the key that set it off.

Returns the **in-memory** `issue` value, its rank re-read and nothing else (`store.go`).

Defaults, restated as a table for every column the create path touches:

| Column | Value on create |
|---|---|
| `id` | `newIssueID(...)` — `<prefix>-<topic>-<3..8 base36>` for roots (`store_test.go`), `<parentID>.<hash>`, the hash carrying no dot, for children (`store_test.go`) |
| `title` | trimmed input, required non-empty |
| `description` | trimmed input |
| `agent_prompt` | trimmed prompt, `""` stored as SQL NULL |
| `work_plan` | trimmed plan, `""` stored as `""` |
| `status` | `"open"` for leaves; SQL NULL for containers (`store_test.go`) |
| `priority` | `model.CanonicalPriority(in.Priority)` (no default beyond the Go zero value) |
| `issue_type` | `in.IssueType`, `""` → `task` |
| `topic` | normalized, required |
| `assignee` | trimmed input via `AssigneeValue()` |
| `item_rank` | `nextRankForPlacement` |
| `lane` | trimmed input |
| `created_at`/`updated_at` | same `time.Now().UTC()` RFC3339Nano |
| `closed_at` | NULL |
| `archived_at`/`deleted_at` | `retentionColumns` of a Live issue → both `NULL` |
| `resolution`/`redirect_target` | NULL |

Evidence: id shape `^test-renderer-[0-9a-z]{3,8}$` (`store_test.go`); prefix `"Renderer Platform Team"` normalizes/clamps to `renderer-pla-` (`store_test.go`); child ids hang exactly one segment under `parent.ID+"."` and two siblings differ (`store_test.go`); id collisions advance a nonce so a second identical input yields a different id (`store_test.go`); labels come back canonicalized and sorted (`{"Renderer","gpu"}` → `["gpu","renderer"]`, `store_test.go`); prompt round-trips and is searchable (`store_test.go`); the schema CHECK rejects a non-NULL status on an epic and a NULL status on a leaf (`store_test.go`).

#### 4.2 Rank placement

`nextRankForPlacement(ctx, tx, p storage.RankPlacement, f storage.Frame) (string, error)` (`store.go`): `edgeFor(p)` resolves the end — `storage.RankTop` → `topEdge`; `storage.RankBottom` → `bottomEdge`; anything else → `fmt.Errorf("unknown rank placement: %d", p)` (`internal/store/ranking.go`) — then `rankBetweenTx` returns a key between the bounds `edge.filingBoundsTx(ctx, tx, f)` reads (`internal/store/ranking.go`), and it owes the `RankObserver` `Wrote(len(key))`, since the create's INSERT does not go through `writeRanksTx`. `filingBoundsTx` reads that end's filing rank — frame `f`'s leading rank for the top (`frameEdgeRankTx`), the whole workspace's last rank for the bottom (`workspaceEdgeRankTx`) — and hands it to `e.roomBesideTx(ctx, tx, anchorRank, "")`, which pairs it with the nearest rank the **whole workspace** holds on its far side; a create vacates no key, so it passes `""`, which no issue id is, and the read's `id != ?` excludes nothing. A create at the top therefore takes the midpoint between the frame's leading rank and the nearest rank below it anywhere in the workspace; with no rank below it that read comes back `""` and the lower bound is open. An **empty** filing rank — a frame with nothing ranked in it — never reaches that read: `roomBesideTx` refuses an empty anchor outright with `fmt.Errorf("no room beside the %s of this frame: the key it was read from is empty", e.name)`, and `filingBoundsTx` routes the case to `firstInFrameBoundsTx(ctx, tx, f)` instead. For a frame other than `storage.TopLevel` that reads the rank of the issue `f` names — `SELECT item_rank FROM issues WHERE id = ? AND deleted_at IS NULL AND item_rank != ''`, error → `fmt.Errorf("query the rank of frame %q: %w", f, err)` — and a non-empty result returns `bottomEdge.roomBesideTx(ctx, tx, containerRank, "")`, so the frame's first issue lands just past its container's own key. Everything else — the top level, which names no containing issue, and a container carrying no rank of its own — falls through to one shared arm at the end: `workspaceEdgeRankTx(ctx, tx, storage.TopLevel, bottomEdge)`, then `("", "")` when that read is empty, otherwise `bottomEdge.roomBesideTx(ctx, tx, lastRank, "")`. That workspace read excludes nothing: it comes back empty only when nothing at all is ranked, the one case where open bounds hold and `"V"` is a key no issue holds.

The **zero value** of `storage.RankPlacement` behaves as bottom/append: consecutive default creates keep authoring order, and an explicit `RankTop` create sorts ahead of them (`store_test.go`).

---

### 5. Reads

#### 5.1 The issue projection

`issueColumns` (`store.go`), the single ordered projection, 20 columns:
```
id, title, description, agent_prompt, work_plan, status, priority,
issue_type, topic, assignee, item_rank, lane, created_at,
updated_at, closed_at, resolution, redirect_target, follows_up, archived_at, deleted_at
```
`projection(columns, alias)` (`store.go`) joins `columns` with `", "`, prefixing `alias+"."` when alias is non-empty. Derived once: `issueColumnsBare = projection(issueColumns, "")` and `issueColumnsQualified = projection(issueColumns, "i")` (`store.go`).

`stateColumns` (`store.go`), the projection an issue's state is read from, 8 columns: `id, issue_type, status_name, closed_at, resolution, redirect_target, archived_at, deleted_at`, built by `columnsNamed(...)`, which panics at package load with `store: %q is not a column of issueColumns` for a name `issueColumns` does not hold. Derived once: `stateColumnsBare = projection(stateColumns, "")` and `stateColumnsQualified = projection(stateColumns, "i")` (`store.go`).

#### 5.2 Row scanners

`issueScanner interface{ Scan(dest ...any) error }` (`store.go`).

`issueRow struct { Issue partialIssue; Status model.StatusView }` (`store.go`).

`partialIssue` (`store.go`): `ID, Title, Description, Prompt, Plan string; Priority model.Priority; IssueType model.IssueType; Topic, Assignee, Rank, Lane string; Labels []string; CreatedAt, UpdatedAt time.Time; Retention model.Retention`.

`scanIssue(row)` (`store.go`) scans the 20 columns positionally in `issueColumns` order, `work_plan` straight into `issue.Plan`, with `prompt`, `status` (the `status_name` column), `closedAt`, `resolution`, `redirectTarget`, `followsUp`, `archivedAt`, `deletedAt` as `sql.NullString`; sets `issue.Prompt = prompt.String` and `issue.FollowsUp = followsUp.String` (NULL → `""`); delegates to `parsedIssueRow`.

`scanState(row, lead ...any) (storage.StateRow, error)` (`store.go`) scans `lead` (the columns a query selects ahead of `stateColumns`) and then the 8 `stateColumns` positionally, `status_name`, `closed_at`, `resolution`, `redirect_target`, `archived_at`, `deleted_at` as `sql.NullString`; builds `Status` through `parsedStatusView` and `Retention` through `parsedRetention` (errors propagate).

`parsedIssueRow(...)` (`store.go`):
- parses `created_at`/`updated_at` via `scanTime` (errors propagate);
- builds the row's status through `parsedStatusView` and its retention through `parsedRetention` (errors propagate);
- `issue.Labels = []string{}` (`store.go`).

`parsedRetention(archivedAt, deletedAt) (model.Retention, error)` (`store.go`): each valid column parsed via `scanTime` into a `*time.Time` (errors propagate) and folded through `model.RetentionFromTimestamps`.

`parsedStatusView(id, issueType, status, closedAt, resolution, redirectTarget) (model.StatusView, error)` (`store.go`), the one parse of an issue's status columns for `scanIssue` and `scanState` alike:
- for a leaf, `statusView.Value` is `model.ParseStatusName(status.String)`; a name it refuses → `issue <id>: <parse error>`. An epic's status (NULL, which the issues CHECK requires) is not read, and `HydrateRow` never reads it as a status;
- valid `closed_at` → parsed into `statusView.ClosedAt`;
- valid `resolution` → `model.Resolution(resolution.String)` raw-converted (no re-parse) into `statusView.Resolution` (`store.go`);
- valid `redirect_target` → `statusView.RedirectTarget` (`store.go`).

#### 5.3 `hydrateIssues(ctx, rows []issueRow, set model.StatusSet) ([]model.Issue, error)`

`store.go`. Each row is hydrated whole; a container among them is handed only its children's states (`model.State`). Query count is **fixed per hierarchy level**, not per epic:
1. Empty input → `([]model.Issue{}, nil)` with no query (`store.go`).
2. One `loadLabelsByIssueIDs(ctx, s.db, issueIDs)` query for all ids (`store.go`).
3. One `childStatesUnder(ctx, containers, set)` call, `containers` being every row as a `storage.StateRow{ID, IssueType, Status, Retention}` (`store.go`).
4. `inheritedLabels(ctx, s.db, issueIDs)` — the labels each row inherits from the epics above it (`internal/store/inherited.go`).
5. Per row, `rowFields(row.Issue, labelsByID[id])` copies every `partialIssue` field, `SetRetention(row.Issue.Retention)`, `Labels` defaulted to `[]string{}` when the map has no entry; `Inherited = inherited[id]`; then `model.HydrateRow(base, row.Status, childStates[id], set)` under the status set in force (`store.go`).
6. Post-condition: `!issue.IsHydrated()` → `fmt.Errorf("hydrateIssues: produced unhydrated issue %s", issue.ID)` (`store.go`).

`loadLabelsByIssueIDs(ctx, q, issueIDs)` (`store.go`) is `scanLabels` over:
```sql
SELECT l.issue_id, l.label FROM JSON_TABLE(?, '$[*]' COLUMNS (id VARCHAR(191) PATH '$')) AS named JOIN labels l ON l.issue_id = named.id ORDER BY l.label ASC
```
`scanLabels(ctx, q, query, args...)` (`store.go`) runs a query selecting `(issue_id, label)` and groups the labels by issue in the order returned; query failure → `fmt.Errorf("load labels: %w", err)`.

`inheritedLabels(ctx, q, ids)` (`internal/store/inherited.go`): `epicChains(ctx, q, ids)`, then `loadLabelsByIssueIDs` over every epic on any chain, then `model.InheritedLabels(chain, …)` per id. `epicChains` climbs one batched level at a time — `queryParentByChild` over the ids reached (failure → `fmt.Errorf("climb to the epics above: %w", err)`) and `issueTypesByIDs` over their parents — climbing again only from a container parent not yet reached; each id's chain is `storage.EpicsAbove(id, storage.ParentsOf(parents, typeOf))`, which refuses a loop with `storage.ParentCycleError`.

`childStatesUnder(ctx, rows []storage.StateRow, set) (map[model.ID][]model.State, error)` (`store.go`) is `storage.ContainerStates(rows, childrenOf, set)` (`internal/storage/issue_graph.go`), whose `childrenOf` is `childStatesOf(ctx, newIDSet(containers))`: the descent asks for one level of the hierarchy at a time, so this engine reads a level with one query whatever the number of containers on it. The descent applies `storage.VisibleUnder` and refuses a container that is its own descendant with `storage.ParentCycleError`, naming the loop from the container nearest the child up to the child. Tests: `TestAReadRefusesAStoredLoopOfEpicsByName` (`ListIssues` and `GetIssue` over a two-epic loop return `ParentCycleError` naming exactly those two; `hierarchy_cycle_test.go`), `TestListRefusesAStoredLoopByName` (`lit ls`: exit 7, reason `parent_cycle`; `internal/cli/parent_cycle_test.go`).

`childStatesOf(ctx, containers idSet) (map[model.ID][]storage.StateRow, error)` (`store.go`) — the container ids joined as an `idSet` (an empty set is a join against no rows); only the children their container counts are read, the WHERE clause being `storage.VisibleUnder` rendered for the planner (parent archived or deleted, or child neither), so a damaged child its container does not count fails no read of the container:
```sql
SELECT r.dst_id, <stateColumnsQualified>
FROM JSON_TABLE(?, '$[*]' COLUMNS (id VARCHAR(191) PATH '$')) AS epics
JOIN relations r ON r.dst_id = epics.id
JOIN issues i ON i.id = r.src_id
JOIN issues p ON p.id = r.dst_id
WHERE r.type = 'parent-child'
	AND (p.archived_at IS NOT NULL OR p.deleted_at IS NOT NULL OR (i.archived_at IS NULL AND i.deleted_at IS NULL))
ORDER BY r.dst_id ASC, i.item_rank ASC
```
failure → `fmt.Errorf("load child states: %w", err)`. Rows are scanned with `scanState(rows, &parent)` and grouped by parent in rank order.

Evidence: listing query count for 1 epic equals that for 40 epics, measured by a counting `driver.Conn` that forces every query through `Prepare` (`lifecycle_hydration_query_count_test.go`, wrapper). An active epic's `Progress()` excludes archived children (`Total == 0`); the same epic once archived includes them (`Total == 1, Open == 1`) (`store_test.go`). A live epic's listing, the live set and Doctor answer over an archived child and a deleted child whose timestamps do not parse, and over a damaged top-level archived row (`TestADamagedRowOutOfTheFlowFailsNoReadOfLiveWork`, `damaged_frozen_rows_test.go`).

#### 5.4 `GetIssue(ctx, id) (model.Issue, error)`

`store.go`:
```sql
SELECT <issueColumnsBare> FROM issues WHERE id = ?
```
`sql.ErrNoRows` → `storage.NotFoundError{Entity: "issue", ID: id}`; any other scan error is returned raw; then `storage.StatusesInForce(ctx, s)`, `hydrateIssues(ctx, []issueRow{scanned}, set)` and `hydrated[0]`. Queries: the row, the labels, one `childStatesOf` per hierarchy level below a container (none for a leaf), and the `inheritedLabels` climb.

#### 5.5 `getIssuesByIDs(ctx, ids) (map[string]model.Issue, error)`

`store.go`. Empty input → empty map, no query. Otherwise one query:
```sql
SELECT <issueColumnsQualified> FROM JSON_TABLE(?, '$[*]' COLUMNS (id VARCHAR(191) PATH '$')) AS named JOIN issues i ON i.id = named.id
```
Errors: `"load issues by id: %w"`, `"scan loaded issue: %w"`, `"iterate loaded issues: %w"`. Missing ids are simply absent from the map (`store.go`).

#### 5.6 `GetIssueDetail(ctx, id) (model.IssueDetail, error)`

`store.go`, in order:
1. `GetIssueAdjacency(ctx, id)`, below.
2. `listComments(ctx, id)` (`store.go`).
3. `ListEvents(ctx, id)` (`store.go`).
4. `ListPlanReviews(ctx, id)` — the issue's plan reviews, oldest first by the parsed `created_at` instant, then id (`model.PlanReviewOrdering`, applied in Go) (`internal/store/plan_review.go`).
5. `followUpsOf(ctx, id)` (`store.go`): `followUpIDsOf`, the `follows_up` scan, then `getIssuesByIDs`, then `sortInTreeOrder`.
6. `adjacency.Detail(comments, events, planReviews, followUps)` assembles `model.IssueDetail` (`internal/storage/edges.go`).

`GetIssueAdjacency(ctx, id) (storage.IssueAdjacency, error)`, `store.go`, in order:
1. `GetIssue(ctx, id)` (`store.go`).
2. `listRelations(ctx, id)` (`store.go`).
3. `collectRelatedIssueIDs(id, relations)` (`store.go`; defined `store.go`) — distinct counterparties of both `SrcID` and `DstID`, excluding `""` and the focal id, in first-seen order.
4. If `issue.RedirectTargetValue()` or `issue.FollowsUp` is set and not already in the list, it is appended (`store.go`).
5. `getIssuesByIDs(ctx, relatedIDs)` — one batch hydrate (`store.go`).
6. `storage.BucketRelations(id, relations, relatedByID)` → `structural` with `Parent`, `BlockedBy`, `Blocks`, and `Children` in sibling order (`internal/storage/issue_graph.go`).
7. `related := relatedFrom(id, relations, relatedByID)` (`internal/store/relations.go`).
8. `sortInTreeOrder(ctx, s.db, structural.BlockedBy, structural.Blocks, related)` (`internal/store/ranking.go`), which reads the ancestry only of groups holding two or more issues.
9. If `structural.Parent != nil`: `childrenOf(ctx, structural.Parent.ID)` — `childIDsOfParents`, then `getIssuesByIDs`, then `storage.SortSiblings`, so the parent's children in every retention state on their own keys — then `siblingsOf(id, parentChildren)`; otherwise the empty slice (`store.go`).
10. `redirectTarget` and `followsUp` are set only if the id is present in `relatedByID`; a vanished target hydrates as absent (`store.go`).

Evidence: `BlockedBy`, `Blocks`, `Children`, `Related` all come back in rank order (`store_test.go`); relation counterparties are fully hydrated including container progress and label slices (`store_test.go`); siblings are the parent's other children in rank order excluding self, and empty for parentless issues and only children (`store_test.go`); the redirect target is exposed via `detail.RedirectTarget` with **no** `related-to` edge written (`store_test.go`).

#### 5.7 `ListIssues(ctx, filter storage.ListIssuesFilter) ([]model.Issue, error)`

`store.go`. Base query: `SELECT <issueColumnsQualified> FROM issues i` (`store.go`).

WHERE clauses, appended in this exact order:

| Condition | Clause | Line |
|---|---|---|
| `!filter.IncludeArchived` | `i.archived_at IS NULL` | `store.go` |
| `!filter.IncludeDeleted` | `i.deleted_at IS NULL` | `store.go` |
| `len(filter.IssueTypes) > 0` | `i.issue_type IN (?...)` | `store.go` |
| `len(filter.ExcludeIssueTypes) > 0` | `i.issue_type NOT IN (?...)` | `store.go` |
| `len(filter.Assignees) > 0` (blank entries skipped; clause omitted if all blank) | `i.assignee IN (?...)` | `store.go` |
| `filter.UpdatedAfter != nil` | `i.updated_at >= ?` bound with `.UTC().Format(time.RFC3339Nano)` | `store.go` |
| `filter.UpdatedBefore != nil` | `i.updated_at <= ?` same formatting | `store.go` |
| `filter.HasComments != nil`, true | `EXISTS (SELECT 1 FROM comments c WHERE c.issue_id = i.id)` | `store.go` |
| `filter.HasComments != nil`, false | `NOT EXISTS (SELECT 1 FROM comments c WHERE c.issue_id = i.id)` | `store.go` |
| the canonicalized labels in `filter.LabelsAll` | no clause of its own: `selectedIssueIDs` resolves them, when any are named, to the issues that have every one, carried or inherited (`labelHolders`), and intersects that into the id filter below — AND semantics | `store.go`, `inherited.go` |
| `len(filter.ParentIDs) > 0` (after `requireIssues(ctx, filter.ParentIDs)` passes) | no clause of its own: `selectedIssueIDs` resolves the parents to their children's ids and folds them into the id filter below | `store.go` |
| `selectedIssueIDs` reports the ids restricted (even to none) | no clause: the scan's row source becomes the `idSet` joined to `issues i ON i.id = sel.id`, so the listing is one query however many ids it names | `store.go` |
| each non-blank `filter.SearchTerms` term, lowercased & trimmed | `(LOWER(i.title) LIKE ? OR LOWER(i.description) LIKE ? OR LOWER(COALESCE(i.agent_prompt, '')) LIKE ? OR LOWER(i.work_plan) LIKE ? OR LOWER(i.topic) LIKE ?)` with `%term%` bound five times | `store.go` |

Clauses are joined with `" AND "` (`store.go`).

**Status and resolution are NOT filtered in SQL.** Before the query, `storage.CheckStatusCriteria(set, filter.Statuses)` under the status set in force (`storage.StatusesInForce`) refuses a status name the set does not define (`model.UnknownStatusError`); the actual filtering happens post-hydration (`store.go`).

Ordering is not SQL. `listingOrdering(ctx, filter.SortBy, selected, restricted)` (`ranking.go`) runs after `requireIssues` and `selectedIssueIDs`. A listing restricted to known rows reads the framing edges above them through `loadRankAncestryAbove`, one query a level; any other reads them all through `loadRankAncestry`: `SELECT r.src_id, r.dst_id, p.item_rank FROM relations r JOIN issues p ON p.id = r.dst_id WHERE r.type = 'parent-child' AND p.deleted_at IS NULL` — `frameColumn`'s rule for every issue at once. Either way the rows are scanned into `storage.ParentLink`s and handed to `storage.NewRankAncestry`; a query or scan error is returned. Then `storage.IssueOrdering(filter.SortBy, ancestry, set)` (`internal/storage/ordering.go`, called from `ranking.go`) is parsed before the listing query, so an unsupported sort field (`model.ValidationError{Message: fmt.Sprintf("unsupported sort field %q", spec.Field)}`) costs those reads and not the listing query; it yields a comparator over hydrated issues:
- no specs → `rank`;
- sort keys (`sortKeys(ancestry, set)`, `internal/storage/ordering.go`, the table both engines share): `id`, `title`, `status` (the derived category in work order, then the set's declared order), `priority`, `rank` (`ancestry.Compare` — tree order), `type`, `topic`, `assignee`, `created_at`, `updated_at`;
- `Desc` negates a key's comparator;
- ascending `id` is always the final tiebreaker.

Execution and post-processing:
- each id batch's query runs through `scanListRows`; failure → `fmt.Errorf("list issues: %w (query=%s)", err, query)` — the full SQL is included (`store.go`);
- rows scanned via `scanIssue`, `rows.Err()` checked (`store.go`);
- `hydrateIssues` (`store.go`);
- `slices.SortStableFunc(hydrated, ordering)`, then return `capLimit(filterByResolution(storage.FilterByStatus(hydrated, filter.Statuses), filter.Resolutions), filter.Limit)` (`store.go`).

`storage.FilterByStatus` (`internal/storage/selects.go`): no criteria passes everything; otherwise keeps issues any criterion matches — a category against the **derived** `issue.Category()`, a name against a ticket's `StatusName()` (`internal/storage/status_criteria.go`).
`filterByResolution` (`store.go`): empty allow-list passes everything; otherwise drops every issue whose `ResolutionValue()` is nil and keeps only matching resolutions.
`capLimit` (`store.go`): `limit <= 0` means uncapped; else truncates to the first `limit`.

Evidence: epic state is filtered by derived lifecycle, not the dead `i.status` column, across open/mixed/closed epic shapes (`store_test.go`); all advanced filters combine correctly to a single result (`store_test.go`); archived issues disappear from the default list and reappear with `IncludeArchived` (`store_test.go`).

#### 5.8 `ListTopics(ctx) ([]string, error)`

`store.go`:
```sql
SELECT DISTINCT topic FROM issues WHERE deleted_at IS NULL AND topic <> '' ORDER BY topic ASC
```
failure → `fmt.Errorf("list topics: %w", err)`. Returns `[]string{}` (never nil) plus `rows.Err()`.

`ListIssueIdentities(ctx) ([]storage.IssueIdentity, error)` (`store.go`):
```sql
SELECT id, topic FROM issues ORDER BY id ASC
```
failure → `fmt.Errorf("list issue identities: %w", err)`. Returns `[]storage.IssueIdentity{}` (never nil) plus `rows.Err()`. No hydration, so it never reaches `storage.ContainerStates`, which refuses a parent loop of epics with `storage.ParentCycleError`.

#### 5.9 Relation, comment, and label reads

`queryRelations(ctx, q, from, args...)` (`relations.go`) is every read that returns relation rows: it writes `SELECT src_id, dst_id, type, created_at, created_by FROM ` and appends the caller's `from` (the FROM clause onward), scans by position, parses `created_at` via `scanTime`, and sorts in Go by `storage.RelationOrdering` (the instant, then `src_id`, `dst_id`, `type`) — never in SQL, `created_at` being a varchar. Error → `fmt.Errorf("list relations: %w", err)`. `q` is a `rowQueryer`, so the bulk transaction's `edgeWriterTx.Edges` reads through it too (`relations WHERE src_id = ? AND type = ?`, wrapped `"%s relations of %s: %w"`, `import_bulk.go`).

`listRelations(ctx, issueID)` (`store.go`): `queryRelations` over `relationsBySrc` and `relationsByDst`, one query per endpoint column, then `mergeRelations`.

`listComments(ctx, issueID)` (`store.go`): `recordsWhere(ctx, s.db, model.Comments(), "WHERE issue_id = ?", issueID)` — `selectStored` over the declaration's columns `id, issue_id, body, created_at, created_by`, ordered by `id` in SQL, then decoded and sorted in Go by `model.CommentOrdering` (the instant, then `id`) (`records_sql.go`); a read error names the table (`"read %s: %w"`).

`listAllLabels(ctx)` (`store.go`):
```sql
SELECT issue_id, label, created_at, created_by FROM labels ORDER BY issue_id ASC, label ASC
```
error → `"list all labels: %w"`.

#### 5.10 Event reads

`ListEvents(ctx, issueID)` (`store.go`): `queryEvents(ctx, issueEventsQuery, issueID)`; error → `fmt.Errorf("list issue events: %w", err)`.

`ListAllEvents(ctx)` (`store.go`): `recordsWhere(ctx, s.db, model.Events(), "")` — the `issue_events` rows and the `issue_event_changes` rows read by `selectStored`, each change grouped under its event (`records_sql.go`); error → `fmt.Errorf("list all issue events: %w", err)`. Doc explains no recency cutoff is applied because claim derivation needs arbitrarily old establishing events (`store.go`).

The joined event statements take their columns from the events declaration (`eventShape`, `changeShape`, read off `model.Events().Shape()`; a declaration nesting other than one table panics when the package loads, `eventTables`). `issueEventsQuery` (`store.go`):
```sql
SELECT /*+ LOOKUP_JOIN(e, c) */ e.id, e.issue_id, e.action, e.reason, e.actor, e.created_at, e.stream_id, e.workspace_id, c.event_id, c.field, c.from_value, c.to_value
    FROM issue_events e LEFT JOIN issue_event_changes c ON c.event_id = e.id
    WHERE e.issue_id = ?
```
`queryEvents(ctx, selection string, args ...any)` (`store.go`) runs `selection` with ` ORDER BY id, field` appended (`eventRowOrder`: the event's key, then the change's key less its parent column, naming the result's columns so a UNION is ordered whole). Exactly one query. Nullable columns: `action`, `stream_id`, `workspace_id`, and every `c.` column. Collapsing rules:
- each row is scanned as cells (`scanCells`, `records_sql.go`); an event is kept on the first sight of its key (`seen`) (`store.go`);
- a change row is kept only when its `event_id` is not NULL (`store.go`);
- the kept rows are grouped (`groupStored`) and decoded by `model.Events().DecodeAll`: a NULL column reads as `""`, so a NULL `action`, `from_value` or `to_value` is `""`; `Attribution` is `model.NewAttribution(stream_id, workspace_id)`, which collapses a half pair to absent; an event with no change row carries an empty, non-nil `Changes`; the events come back in `model.EventOrdering` (`internal/model/record_collections.go`, `internal/model/records.go`).
The `field` sort is deliberate so two reads of an unchanged event compare identical (`store.go`).

#### 5.11 `ReadIssueGraph(ctx) (storage.IssueGraph, error)`

`internal/store/issue_graph.go`. Reads the whole store with no id set to join against, every error wrapped `fmt.Errorf("read issue graph: %w", err)`, in order:
1. `storage.StatusesInForce(ctx, s)`.
2. `scanIssueRows(ctx, "SELECT <issueColumnsBare> FROM issues", nil)` — every issue, archived and deleted included (`store.go`).
3. `scanLabels(ctx, s.db, "SELECT issue_id, label FROM labels ORDER BY label ASC")` (`store.go`).
4. `queryRelations(ctx, s.db, "relations WHERE type IN (?,?)", ...)` over `storage.StructuralRelationTypes()` (`relations.go`).
5. Each row becomes `storage.StoredIssue{Issue: rowFields(row.Issue, labels[id]), Status: row.Status}`, and `storage.NewIssueGraph(stored, relations, set, report)` builds the graph. `report` passes the framing-edge count and the ancestry shape to the rank observer on `ctx` (`ReadParentEdges`, `Ancestry`), as `loadRankAncestry` reports them; `NewIssueGraph` calls it before hydrating any row, so a read refused for a parent loop has still reported.

---

### 6. Update path

#### 6.1 `Apply(ctx, id string, plan storage.ChangePlan) (storage.Applied, error)`

`store.go`, the single execution path for issue-record changes. Every step below runs under ONE `withCommitLock` hold, so no write lands between the plan's reads and its write; the reads run on `s.db` before the mutation's tx opens (the pool has one connection):
1. `current, err := s.GetIssue(ctx, id)` — a not-found id fails here; then `c, err := plan.PlanChange(current)` decides the change on it, and a plan's refusal returns before any write (`store.go`).
2. `planReadsHookForTest` fires here if set (`store.go`).
3. `newest := s.newestInLaneFamily(ctx, current.ID)`; `at := s.stamps.Stamp(s.clock, newest)` (`store.go`).
4. `actor := storage.Actor(c.Actor)` — trimmed; empty → `"unknown"` (`store.go`).
5. `baseline := current` (`store.go`).
6. If `c.Action != nil`: `history := s.ListEvents(ctx, current.ID)`, then `lw, err = s.planLifecycleAction(current, history, at, actor, strings.TrimSpace(c.Reason), c.Action)`; on error, returns immediately with **no** writes; then `baseline = lw.postIssue()` so a following field write diffs against the post-action issue, and `handover = lw.handover()` (`store.go`).
7. `fw, err := planFieldUpdate(baseline, c.Fields, actor)` — a validation error returns before any write; `hasFields := len(fw.changes) > 0` (`store.go`).
8. `needsActionWrite := lw != nil && !lw.isNoop()` (`store.go`).
9. If `needsActionWrite || hasFields`: one `withMutation(ctx, "apply update"...)`, re-entrant on the hold, running `lw.applyTx` then `s.applyFieldsTx`, both in the **same** tx and therefore one Dolt commit (`store.go`).
10. `storage.Applied{Issue: s.GetIssue(ctx, id), Handover: handover, Fields: fw.changes}` — the issue a fresh re-read, always (`store.go`). The hold is released, then each observer is called with the change and that issue.

Evidence: a start attempted amid another Apply's plan reads waits on its hold rather than landing, and each start's assignee change and handover name the holder that held when it landed (`store_test.go`, `TestNoWriteLandsBetweenAPlanAndItsWrite`); a start attempted amid a create's plan read waits likewise and is stamped past the create (`store_test.go`, `TestNoWriteLandsWhileACreateIsPlanned`). Evidence: transition + field lands as exactly one Dolt commit with both halves visible (`update_atomicity_test.go`); an invalid field (empty title) paired with a valid transition leaves state, title, and event count **wholly** unchanged (`update_atomicity_test.go`); the full IssueType × flag-combination matrix shows container transitions rejected with `model.ContainerActionError` and nothing written, field writes succeeding on every type, and zero transition events for field-only cells (`update_matrix_test.go`).

#### 6.2 `planLifecycleAction`

`store.go`. Type switch on `model.Action`:
- `model.StatusAction` → `s.planStatusTransition(...)`;
- `model.RetentionAction` → `planRetentionTransition(...)` (a free function, no store);
- anything else → **panic** `fmt.Sprintf("illegal Action value %T", action)` (`store.go`).

`lifecycleWrite` interface (`store.go`): `applyTx(ctx, s *Store, tx *sql.Tx) error`, `postIssue() model.Issue`, `isNoop() bool`, `handover() *claims.Handover` (nil for every write but a status transition whose plan set one).

#### 6.3 The guard: `Issue.Apply`

`planStatusTransition` calls `issue.Apply(action)` (`model.go`) and propagates its refusals: `ContainerActionError` for a container, then `FrozenIssueError` for an archived or deleted issue. The Dolt store adds no guard of its own; the memory engine's `planStatus` calls the same method, so both engines refuse with one error.

Evidence: conformance case `apply_to_frozen_names_the_thaw` (`conformance.go`).

#### 6.4 `transitionWrite` and `planStatusTransition`

`transitionWrite` fields (`store.go`): `issueID, toStatus, postAssignee string; now time.Time; closedAtArg, resolutionArg, redirectTargetArg any; action model.ActionName; reason, actor string; changes []model.FieldChange; post model.Issue; noop bool; claimHandover *claims.Handover` (`prior.HandoverTo(post)`, left nil on a no-op). Methods at `store.go`.

`planStatusTransition(ctx, issue, actor, reason, action) (transitionWrite, error)` (`store.go`):
1. `issue.Apply(action)` → `updated` or the rejection.
2. `priorAssignee := issue.AssigneeValue()`; `postAssignee := priorAssignee` unless the action is `model.Start`, in which case `postAssignee = strings.TrimSpace(start.Assignee)` (`store.go`). Only `Start` rewrites the assignee.
3. `fromStatus := issue.StatusValue()`, `toStatus := updated.StatusValue()` (`store.go`).
4. **No-op rule**: `toStatus == fromStatus && postAssignee == priorAssignee` → `transitionWrite{noop: true, post: issue}` — no write, no event (`store.go`).
5. `now := time.Now().UTC()` (`store.go`).
6. `closedAtArg` = `updated.ClosedAtValue().Format(time.RFC3339Nano)` when non-nil, else nil (`store.go`).
7. `resolutionArg` = `string(*updated.ResolutionValue())` when non-nil, else nil (`store.go`).
8. `redirectTargetArg` = `*updated.RedirectTargetValue()` when non-nil, else nil (`store.go`). Its integrity is deliberately **not** validated here (`store.go`).
9. Change rows, in this order (`store.go`):
   - `status` when `fromStatus != toStatus`;
   - `closed_at` when `!timesEqual(prior, new)`, values via `formatNullableTime`;
   - `resolution` when `!resolutionsEqual(...)`, via `formatNullableResolution`;
   - `redirect_target` when `!stringPointersEqual(...)`, via `formatNullableString`;
   - `assignee` when `priorAssignee != postAssignee`.
10. `updated.UpdatedAt = now` (`store.go`) and the struct is returned with `post: updated`.

Evidence: each of the six non-identity (from→to) pairs records exactly one event carrying the action's own name (`store_test.go`); a same-state `Start` with a new assignee records one `start` event with the calling actor and **no** status change row, and persists the new assignee (`store_test.go`); a same-state, same-assignee `Start` records zero events and does not bump `UpdatedAt` (`store_test.go`).

#### 6.5 `applyTransitionTx`

`store.go`:
1. `validateRedirectTarget(ctx, tx, w.post.ID, w.post.ResolutionValue(), w.post.RedirectTargetValue())` — on the **same tx** as the write (`store.go`).
2. The UPDATE (`store.go`):
```sql
UPDATE issues SET status = ?, assignee = ?, updated_at = ?, closed_at = ?, resolution = ?, redirect_target = ? WHERE id = ?
```
bound `w.toStatus, w.postAssignee, w.now.Format(time.RFC3339Nano), w.closedAtArg, w.resolutionArg, w.redirectTargetArg, w.issueID`. Failure → `fmt.Errorf("update issue status: %w", err)`. The plan was read under the hold this write lands in (§6.1), so the row is the one it planned against.
3. `s.recordEvent(ctx, tx, w.issueID, string(w.action), w.reason, w.actor, w.now, w.changes)`, which writes the event through `insertRecord(ctx, tx, model.Events(), …)` (`store.go`).

The UPDATE touches only the status-axis columns — a transition restates no retention column (`store.go`).

#### 6.6 `retentionWrite` and `planRetentionTransition`

`retentionWrite` fields (`store.go`): `issueID string; now time.Time; nextArchived, nextDeleted any; action model.ActionName; reason, actor string; changes []model.FieldChange; post model.Issue`. `isNoop()` is hardcoded `false` — the Retain table has no same-state success cell (`store.go`).

`planRetentionTransition(issue, actor, reason, action)` (`store.go`):
- `now := time.Now().UTC()`;
- reads `model.RetentionTimestamps(issue.Retention())` for the change-row diff;
- `model.Retain(issue.Retention(), action, now)` — its error is the rejection (e.g. `"issue is already archived"`, observed at `store_test.go`);
- `post := issue; post.SetRetention(next); post.UpdatedAt = now`;
- change rows: `archived_at` when the timestamps differ, `deleted_at` when they differ, both via `formatNullableTime` (`store.go`).

`retentionWrite.applyTx` (`store.go`):
```sql
UPDATE issues SET updated_at = ?, archived_at = ?, deleted_at = ? WHERE id = ?
```
bound `w.now.Format(time.RFC3339Nano), w.nextArchived, w.nextDeleted, w.issueID`; exec failure → `fmt.Errorf("update issue retention: %w", err)`. Then `recordEvent` with the action name, reason, actor, and change rows, which writes the event through `insertRecord(ctx, tx, model.Events(), …)` (`store.go`).

Evidence: delete-on-archived drops the archive stamp and a later restore lands on `Live`, not `Archived` (`store_test.go`); an archive event records exactly one `archived_at` change row and no fake status row (`store_test.go`).

#### 6.7 `validateRedirectTarget`

`store.go` — a free function of `(ctx, tx, closingID string, resolution *model.Resolution, target *string)`:
- `target == nil` and `resolution != nil && resolution.RedirectsToCanonical()` → `fmt.Errorf("closing as %s requires a canonical target issue to redirect to", *resolution)`;
- `target == nil` otherwise → `nil`;
- `*target == closingID` → `fmt.Errorf("cannot redirect %s to itself", closingID)`;
- `currentRetentionTx(ctx, tx, *target)` — a missing row surfaces as `storage.NotFoundError`;
- target retention is `model.Deleted` → `fmt.Errorf("cannot redirect %s to %s: the canonical issue is deleted", closingID, *target)`;
- `Archived` targets are accepted (matched as the specific `Deleted` variant only, `store.go`).

Evidence: duplicate close records the redirect target on the issue's own column with no graph edge (`store_test.go`); a terminal `Obsolete` close records the resolution and no redirect (`store_test.go`); a redirect to a nonexistent target rolls the whole close back — status stays `open`, resolution and closed_at nil (`store_test.go`); self-redirect rejected (`store_test.go`); redirect to an **archived** canonical succeeds (`store_test.go`); redirect to a **deleted** canonical is rejected with the target id and `"deleted"` in the message and nothing persisted (`store_test.go`); a redirecting outcome with an empty target is rejected (`store_test.go`).

#### 6.8 In-tx read helpers

`currentRetentionTx(ctx, tx, issueID) (model.Retention, error)` (`store.go`), read by `validateRedirectTarget` (§6.7): `SELECT archived_at, deleted_at FROM issues WHERE id = ?`; `ErrNoRows` → `storage.NotFoundError`; other → `fmt.Errorf("read issue retention: %w", err)`; both columns through `scanNullableTime` then `model.RetentionFromTimestamps`.

`requireIssueExistsTx(ctx, tx, issueID) error` (`store.go`): `SELECT 1 FROM issues WHERE id = ?`; `ErrNoRows` → `storage.NotFoundError`; other → `fmt.Errorf("check issue exists: %w", err)`. Accepts archived/deleted rows — no `deleted_at` filter (`store.go`).

Evidence: a hard-deleted endpoint makes both `AddRelation` and `SetParent` fail with `storage.NotFoundError` naming that id, writing no edge (`store_test.go`).

#### 6.9 `fieldWrite`, `planFieldUpdate`, `applyFieldsTx`

`fieldWrite` (`store.go`): `issue model.Issue; replaceLabels bool; actor, reason string; changes []model.FieldChange`.

`planFieldUpdate(baseline model.Issue, in storage.UpdateIssueInput, actor string) (fieldWrite, error)` (`store.go`) — pure, no clock, no IO:
- `Title != nil` → `strings.TrimSpace(*in.Title)`; a title or lane that moves to text the issue does not hold is admitted by `storage.ParseTitle` / `storage.ParseLane` (`internal/storage/fields.go`);
- `Description != nil` → trimmed (`store.go`);
- `Prompt != nil` → trimmed (`store.go`);
- `Plan != nil` → trimmed (`internal/storage/fields.go`);
- `IssueType != nil` → if `issue.IssueType.IsContainer() != in.IssueType.IsContainer()` → `model.ValidationError{Message: fmt.Sprintf("cannot change issue_type between container (%v) and leaf types: lifecycle capability would change", model.ContainerTypes())}` (`store.go`);
- `Priority != nil` → assigned as-is (`store.go`);
- `Assignee != nil` → trimmed (`store.go`);
- `Lane != nil` → trimmed (`store.go`);
- `Labels != nil` → `model.CanonicalizeLabels(*in.Labels)`, error propagated (`store.go`).

Change rows, emitted only for fields that actually moved, in this order (`store.go`; `storage.ApplyIssueFields`, `internal/storage/fields.go`): `title`, `description`, `prompt`, `plan`, `issue_type` (string cast), `priority` (`strconv.Itoa(int(...))` — the numeric wire encoding, not the display name), `assignee` (compared via `AssigneeValue()`), `lane`, `labels` (compared as `strings.Join(labels, ",")` on both sides).

Return: `fieldWrite{issue, replaceLabels: in.Labels != nil, actor, reason: in.Reason, changes}` (`store.go`).

`applyFieldsTx(ctx, tx, w fieldWrite)` (`store.go`):
1. `issue, event := s.stampEdit(w.issue, w.reason, w.actor, w.changes)` — the clock is read here, at the write boundary: `stampEdit` mints the event (`newEvent`, empty action) and sets `issue.UpdatedAt = event.CreatedAt` (`store.go`).
2. The UPDATE (`store.go`):
```sql
UPDATE issues SET
    title = ?, description = ?, agent_prompt = ?, work_plan = ?, priority = ?, issue_type = ?, assignee = ?, lane = ?, updated_at = ?
    WHERE id = ?
```
bound `issue.Title, issue.Description, nullableString(issue.Prompt), issue.Plan, issue.Priority, issue.IssueType, issue.AssigneeValue(), issue.Lane, issue.UpdatedAt.Format(time.RFC3339Nano), issue.ID`. Failure → `fmt.Errorf("update issue: %w", err)`. It is **unguarded** (no CAS) but touches no lifecycle column — `status`, `closed_at`, `resolution`, `redirect_target`, `archived_at`, `deleted_at` are all absent from the SET list (`store.go`).
3. `writeLabelsTx(ctx, tx, issue.ID, w.priorLabels, issue.Labels, w.actor, at)` — inserts the names the patch added and deletes the ones it removed; a set the patch left as it was moves no row (`store.go`).
4. `insertRecord(ctx, tx, model.Events(), event)` (`store.go`). A field-only update writes an event with a **NULL** `action` column (see §7).

Evidence: a field plan taken against a stale snapshot lands its title change while a concurrently-applied close and archive both survive untouched (`store_test.go`); container↔leaf type changes are refused in both directions while a same-kind change (`task`→`bug`) succeeds (`store_test.go`); a label added and removed through `Apply` leaves the set the edits name (`store_test.go`).

---

### 7. Event / attribution rows

`recordEvent(ctx, tx, issueID, action, reason, actor string, changes []model.FieldChange) error` — a mutation's history: `insertRecord(ctx, tx, model.Events(), s.newEvent(issueID, action, reason, actor, changes))` (`store.go`). `newEvent(issueID, action, reason, actor, changes) model.IssueEvent` mints every event the store writes (`store.go`); `stampEdit(issue, reason, actor, changes) (model.Issue, model.IssueEvent)` mints an edit's event with an empty action and sets `issue.UpdatedAt = event.CreatedAt`, for `applyFieldsTx` and for the events a resolved reconcile's settled export carries (`landProse`, `sync_reconcile.go`). `insertStored` (`records_sql.go`), through the events declaration (`model.Events()`, `internal/model/record_collections.go`), is the one writer of `issue_events` and `issue_event_changes`.

Constructed event (`store.go`):
- `ID = "evt-" + uuid.NewString()`;
- `Action`, `Reason` each `strings.TrimSpace`d; `Actor = storage.Actor(actor)`;
- `CreatedAt = time.Now().UTC()`;
- `Attribution = s.attribution` — read off the store, never passed in;
- `Changes = changes`.

`storage.Actor` trims the actor and spells an empty one `"unknown"` (`store.go`). The declaration's `action` column is a `NullableTextCol`: an empty action is written as NULL, otherwise the string (`internal/model/record_collections.go`; `internal/model/stored.go`).

The event insert (`insertCells`, `records_sql.go`), its columns the declaration's:
```sql
INSERT INTO issue_events(id, issue_id, action, reason, actor, created_at, stream_id, workspace_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
```
bound `event.ID, event.IssueID`, the action (NULL when empty), `event.Reason, event.Actor, event.CreatedAt.Format(time.RFC3339Nano)`, and the attribution's stream and workspace, each NULL when empty. Failure → `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`).

Per change row (the declaration's `Children`, `internal/model/record_collections.go`), before any table is touched:
- a blank trimmed field name → `errors.New("field name cannot be empty")`, wrapped with the event's noun and key (`issue event <id>: …`, `internal/model/records.go`);
- otherwise:
```sql
INSERT INTO issue_event_changes(event_id, field, from_value, to_value) VALUES (?, ?, ?, ?)
```
bound `event.ID, change.Field`, from and to — empty from/to become SQL NULL. Failure → the same `insertCells` error, naming `issue_event_changes` and the event id and field.

Which mutations emit which event:

| Mutation | action column | reason | actor | change rows |
|---|---|---|---|---|
| `CreateIssue` leaf | `"created"` | `"issue created"` | `in.Actor` (else `"unknown"`) | one `status ""→"open"` |
| `CreateIssue` container | `"created"` | `"issue created"` | `in.Actor` (else `"unknown"`) | none |
| status transition | `string(action.Name())` | `strings.TrimSpace(c.Reason)` | normalized actor (`"unknown"` if blank) | status / closed_at / resolution / redirect_target / assignee, only where moved |
| retention transition | `string(action.Name())` | same | same | archived_at / deleted_at, only where moved |
| field update | SQL **NULL** (empty action) | `in.Reason` | same | one per moved field |
| `AddComment` | — no event at all (`store.go`) | | | |
| `DeleteComment` | — no event at all (`store.go`) | | | |

Evidence: a create/close/reopen/archive sequence yields exactly 4 events with actions `""(created)`, `close`, `reopen`, `archive` and the reasons given (`store_test.go`); an empty close reason is stored as `""` (`store_test.go`); attribution stamping/absence is covered by the four tests in `event_attribution_test.go` (§2.10). Deriving claims from `ListIssues`+`GetRelationsByIDs`+`ListAllEvents` leaves both the Dolt HEAD and `dolt_status` unchanged — reads write nothing (`claims_readonly_test.go`), and attribution written by the real write path derives back into a `claims.Held` for the right checkout (`claims_readonly_test.go`).

---

### 8. Comments

#### 8.1 `AddComment(ctx, in storage.AddCommentInput) (model.Comment, model.Issue, error)`

`store.go`:
1. `in.Body.Text()` — a `model.CommentBody` built by `model.ParseCommentBody` (`internal/model/comment.go`) is trimmed and non-blank; the zero value, never parsed, → `ValidationError` "comment body is required" before any read.
2. `s.GetIssue(ctx, in.IssueID)` — validates existence and doubles as the returned issue, avoiding a second read (`store.go`, doc).
3. `now := s.clock.Now()`; `comment := model.Comment{ID: "cmt-" + uuid.NewString(), IssueID: in.IssueID, Body: body, CreatedAt: now, CreatedBy: storage.Actor(in.CreatedBy)}` — blank → `"unknown"` (`store.go`).
4. `withMutation(ctx, "add comment", ...)` runs `insertRecord(ctx, tx, model.Comments(), comment)`, which writes the comments declaration's columns (`records_sql.go`):
```sql
INSERT INTO comments(id, issue_id, body, created_at, created_by) VALUES (?, ?, ?, ?, ?)
```
with `created_at` as RFC3339Nano; failure → `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`).
5. Returns `(comment, issue, nil)` — the issue is the pre-comment read; a comment never changes the issue row.

#### 8.2 `DeleteComment(ctx, commentID string) (model.Comment, error)`

`store.go`:
1. `id := strings.TrimSpace(commentID)`; empty → `model.ValidationError` `"comment id is required"` (`store.go`).
2. Inside `withMutation(ctx, "delete comment", ...)`:
   - `selectStored(ctx, tx, comments.Shape(), "WHERE id = ?", id)` over `model.Comments()` (`store.go`); an error → `fmt.Errorf("read comment: %w", err)`;
   - no row → `storage.NotFoundError{Entity: "comment", ID: id}` (`store.go`);
   - the row decoded by the declaration (`comments.Decode`), then `deleteStored(ctx, tx, comments.Shape().Main, key)` with the row's key (`store.go`; `records_sql.go`).
   Existence and deletion share the tx — no TOCTOU gap (`store.go`).
3. Returns the fully-populated deleted comment.

---

### 8a. Purge (`internal/store/purge.go`)

#### 8a.1 `Purge(ctx, in storage.PurgeInput) (storage.PurgeResult, error)`

One `withMutation(ctx, "purge issue", ...)` — one transaction, one Dolt commit (`purge.go`). Inside it, in order:
1. `SELECT id, created_at FROM issues WHERE id = ?` with `in.IssueID` bound verbatim (no trim). `sql.ErrNoRows` → `storage.NotFoundError{Entity: "issue", ID: in.IssueID}`; other → `fmt.Errorf("read issue %s: %w", in.IssueID, err)`. `created_at` is parsed through `scanTime` into the issue's birth instant; a parse error is returned as is.
2. `detachedChildrenTx(ctx, tx, id)` (`purge.go`, §8a.4) — one `storage.DetachedChild{ID, Type, ParentsLeft}` per child with a `parent-child` edge onto the issue, whatever the child's retention — then `storage.RejectPurgeOfOccupiedContainer(id, children)` (`internal/storage/containment.go`): a child that is not a container and keeps no other parent edge would be left outside any epic, and any such child → `model.ValidationError` "cannot purge <id>: it would leave <ids> outside any epic; move them with lit parent set --child <id> --parent <epic-id>, or purge them first", where `<ids>` is the stranded children's ids sorted and joined with `", "`. A child epic, or a leaf that keeps another parent edge, does not refuse the purge; the child epic is left with no parent edge (top-level).
3. One SELECT of five subqueries — `(SELECT COUNT(*) FROM comments WHERE issue_id = ?)`, `(SELECT COUNT(*) FROM labels WHERE issue_id = ?)`, `(SELECT COUNT(*) FROM relations WHERE src_id = ? OR dst_id = ?)`, `(SELECT COUNT(*) FROM issue_events WHERE issue_id = ?)`, `(SELECT COUNT(*) FROM plan_reviews WHERE issue_id = ?)` — scanned into `result.Comments`, `Labels`, `Relations`, `Events`, `PlanReviews`; error → `fmt.Errorf("count rows of issue %s: %w", id, err)`.
4. `issueWrites.deleteRow(ctx, tx, id)` (`row_writes.go`), count discarded. `ON DELETE CASCADE` removes the comments, labels, relations, `issue_events`, `issue_event_changes`, and `plan_reviews` rows; no statement names them.
5. `result.Purge = model.Purge{IssueID: id, IssueCreatedAt: born, PurgedAt: s.clock.Now(), PurgedBy: in.Actor}` — the birth read in step 1, the actor verbatim, no `unknown` default — written by `insertRecord(ctx, tx, model.Purges(), result.Purge)`.

Any error returns a zero `storage.PurgeResult`. No `issue_events` row is recorded for the purge, and no other issue's row is written.

#### 8a.2 The purge insert

`insertRecord(ctx, tx, model.Purges(), p)` writes the purge declaration's columns through `insertStored` (`records_sql.go`):
```sql
INSERT INTO purges(issue_id, issue_created_at, purged_at, purged_by) VALUES (?, ?, ?, ?)
```
with `p.IssueID`, `p.IssueCreatedAt` (the birth) and `p.PurgedAt`, each spelled in UTC RFC3339Nano by the declaration's instant columns, and `p.PurgedBy`; error → `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`). `insertStored` is the only INSERT into `purges`, shared by `Purge`, a restore or rebuild (`writeWholeExportTx`), and the replay's delta (`records_sql.go`).

#### 8a.3 Purge reads

Purges are read through the purge declaration (`model.Purges()`, `internal/model/record_collections.go`): `selectStored` runs `SELECT issue_id, issue_created_at, purged_at, purged_by FROM purges ORDER BY issue_id, issue_created_at`; a query error → `fmt.Errorf("read %s: %w", table.Table, err)`; each row is decoded by the declaration, both timestamps through `time.Parse(time.RFC3339Nano, …)`, and the rows come back a non-nil slice ordered by issue id and then birth ascending (`purgeKeyOrder`) (`records_sql.go`). `putRecords` takes a `rowQueryer`, so `Export` reads them from `s.db` and `restoreRecords` from its own transaction (`import_export.go`); `recordsAt` reads them at a commit (`selectStoredAt`; `fork_point.go`, `sync_unrelated.go`).

#### 8a.4 `detachedChildrenTx(ctx, tx, parentID string) ([]storage.DetachedChild, error)`

One SELECT of `r.src_id, c.issue_type, COUNT(o.dst_id)` from `relations r` joined to the child's `issues` row and LEFT JOINed to the child's other `parent-child` edges (`o.dst_id <> r.dst_id`), for `r.dst_id = ? AND r.type = 'parent-child'`, grouped per child; the count is the child's `ParentsLeft`. No retention filter. Query error → `fmt.Errorf("read children of %s: %w", parentID, err)` (`purge.go`).

Tests: `TestRestoreNeverUnpurges` (`purge_test.go`) — a pre-purge backup restored after the purge lands without the purged issue or its comment, with the one purge record kept; `TestPurgingOneOfALeafsTwoParentsKeepsItInside` (`purge_test.go`) — a leaf under two epics does not block purging one of them, and its remaining epic is then refused; the conformance cases in `internal/storage/conformance/purge.go` run against this engine.

---

### 9. Meta

`getMeta(ctx, tx *sql.Tx, key string) (heldMeta, error)` (`store.go`): uses `tx` when non-nil, else `s.db`:
```sql
SELECT meta_value FROM meta WHERE meta_key = ?
```
`sql.ErrNoRows` → `(heldMeta{}, nil)`, whose `found` is false (absence is not an error, and not a row holding `""`); a row → `heldMeta{value, found: true}`; other → `fmt.Errorf("get meta %q: %w", key, err)`.

`setMeta(ctx, tx, key, value string) error` (`store.go`): picks `tx` or `s.db` as the execer, then:
```sql
INSERT INTO meta(meta_key, meta_value) VALUES (?, ?)
        ON DUPLICATE KEY UPDATE meta_value = VALUES(meta_value)
```
failure → `fmt.Errorf("set meta %q: %w", key, err)`. Note: called with `tx == nil` from `ensureMetaValue`, i.e. **outside** any transaction.

`ensureMetaValue(ctx, guard *snapshotGuard, key, value string) (bool, error)` (`store.go`): reads current; a row equal to `value` → `(false, nil)` with no write; else `guard.ensure(ctx)` (failure → `fmt.Errorf("ensure meta %s: %w", key, err)`), then `setMeta`, returning `(true, nil)`.

---

### 10. Branch normalization

`masterRenameSource(ctx, db *sql.DB) (string, error)` (`store.go`), lock-free:
- `SELECT active_branch()`; failure → `fmt.Errorf("query dolt active branch: %w", err)`;
- `SELECT name FROM dolt_branches ORDER BY name`; failure → `fmt.Errorf("query dolt branches: %w", err)`; scan failure → `"scan dolt branch: %w"`; iteration failure → `"iterate dolt branches: %w"`;
- counts branches and notes whether `"master"` exists;
- returns `""` (nothing to rename) when `activeBranch == "master"` **or** master already exists **or** `branchCount != 1`;
- otherwise returns the active branch name.

`ensureMasterDefaultBranch(ctx, db)` (`store.go`): consults `masterRenameSource`; on error or empty answer returns immediately; otherwise runs
```sql
CALL DOLT_BRANCH('-m', '<activeBranch with ' doubled>', 'master')
```
built by `fmt.Sprintf` with `strings.ReplaceAll(activeBranch, "'", "''")` (`store.go`); failure → `fmt.Errorf("rename dolt default branch to master: %w", err)`.

Called on every write open (`store.go`) and by the bootstrap (`store.go`).

---

### 11. Cross-file calls made from store.go (noted, not owned here)

| Symbol | Defined at | Called from store.go |
|---|---|---|
| `acquireWorkspaceShared` | `workspace_lock.go` | `store.go` |
| `ErrWorkspaceBusy` | `workspace_lock.go` | `store.go` |
| `requireNoPendingAdopt` | `adopt.go` | `store.go` |
| `withCommitLock` / `withMutation` / `commitWorkingSet` / `isManifestReadOnlyError` | `commit_lock.go` | `store.go` |
| `commitLockPathForDolt` | `commit_lock.go` | `store.go` |
| `s.migrate` | `migration_runner.go` | `store.go` |
| `snapshotGuard` | `migrate_snapshot.go` | `store.go` |
| `newIssueID` | `issue_ids.go` | `store.go` |
| `writeLabelsTx` | `labels.go` | `store.go` |
| `relationWrites` / `relatedFrom` / `siblingsOf` | `relations.go` | `store.go` |
| `storage.BucketRelations` | `internal/storage/issue_graph.go` | `store.go` |
| `smoothRanksIfNeededTx` | `ranking.go` | `store.go` |
| `insertRecord` / `recordsWhere` / `selectStored` / `deleteStored` / `groupStored` / `scanCells` | `records_sql.go` | `store.go` |

---

### 12. Test-fixture behavior that constrains store.go semantics

- The package builds **two** migrated-store templates, `storeTemplate` and `unrelatedStoreTemplate`, via the real `Open` (`fixture_test.go`); `internal/dirtemplate` copies them per test and freezes the originals read-only (files `0o444`, dirs `0o555`, `dirtemplate.go`) — directories are frozen too because Dolt swaps files via `rename(2)`.
- The two templates are asserted to share **no** commit hash, i.e. two independently created stores have unrelated Dolt histories (`fixture_residue_test.go`).
- Writes through one copy leave no residue in the template or in another copy, and a copy's goose schema version equals a from-scratch `Open`'s (`fixture_residue_test.go`).
- `TestDoltEngineConformance` runs `internal/storage/conformance.Run` against a store from `openIssueStore` (`conformance_test.go`), and `TestDoltEngineOffersEveryCapability` asserts `storage.Offered(engine)` equals `storage.Capabilities()` exactly, in order (`conformance_test.go`).
- `LockDoltJournalExclusive` on an uninitialized workspace refuses with a message containing `"not initialized"` and creates nothing on disk (`dolt_journal_hold_test.go`).


---

## SQL Schema and Schema Reconciliation — Raw Behavioral Inventory

Every claim below carries a `file:line` citation. All paths are relative to
`/Users/bmf/code/links-issue-tracker`.

The engine is Dolt speaking the MySQL wire protocol
(`internal/store/migration_runner.go`: `goose.NewProvider(goose.DialectMySQL, db, migrations.FS)`).

---

## 1. Where schema comes from

There are exactly four producers of DDL that reaches a live workspace:

| Producer | File | Cited at |
|---|---|---|
| goose baseline migration (v1) | `internal/store/migrations/00001_baseline.sql` | `internal/store/migrations/00001_baseline.sql` |
| goose numbered migrations v2–v13 | `00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00007_every_ticket_inside_a_container.sql`, `00008_blocked_by_edge.sql`, `00009_purges.sql`, `00010_history_can_be_re_rooted.sql`, `00011_plans_and_plan_reviews.sql`, `00012_config_applies.sql`, `00013_statuses_are_named.sql` | `internal/store/migrations/00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql`, `00006_add_follows_up.sql`, `00007_every_ticket_inside_a_container.sql`, `00008_blocked_by_edge.sql`, `00009_purges.sql`, `00010_history_can_be_re_rooted.sql`, `00011_plans_and_plan_reviews.sql`, `00012_config_applies.sql`, `00013_statuses_are_named.sql` |
| pre-goose reconcile (`reconcileToBaseline`) | `internal/store/schema_reconcile.go` | `internal/store/schema_reconcile.go` |
| quarantine bootstrap (`ensureQuarantineTable`) | `internal/store/migration_runner.go` | `internal/store/migration_runner.go` |

Plus goose's own bookkeeping table, created by the goose library's MySQL
dialect (`internal/store/migration_runner.go` names it; the DDL text is
goose v3.27.1's, `go.mod`).

No other `CREATE TABLE` / `CREATE INDEX` exists in production code — the
repo-wide grep for those statements outside `_test.go`, `.claude/worktrees/`,
and the vendored Dolt driver example returns only the files above
(verified by grep over `internal/` and `cmd/`).

Registry constants:
- Baseline version is `1` (`internal/store/migrations/bounds.go`).
- HEAD version is derived at runtime as the max numeric filename prefix in the
  embedded registry (`internal/store/migrations/bounds.go`); with the
  thirteen files present, HEAD = 13.

---

## 2. THE CONVERGED SCHEMA (v1 + v2..v13), table by table

The authoritative post-migration shape is the byte-compared golden file
`internal/store/schema_snapshot.sql`, which is the verbatim
`SHOW CREATE TABLE` of every table in a freshly-migrated workspace, sorted by
table name, with `goose_db_version` excluded
(`internal/store/schema_drift_test.go`).

Every application table is `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4
COLLATE=utf8mb4_0900_bin` (`internal/store/schema_snapshot.sql`).
No `CREATE TABLE` statement in the repo declares an engine, charset, or
collation explicitly — these are Dolt's defaults as rendered back by
`SHOW CREATE TABLE`.

No application table uses `AUTO_INCREMENT`
(`internal/store/schema_snapshot.sql` — no occurrence). The only
`AUTO_INCREMENT` column in the database is `goose_db_version.id` (§2.9), which
is why that table is excluded from the snapshot
(`internal/store/schema_snapshot.sql`).

### 2.1 `issues`

Effective shape (`internal/store/schema_snapshot.sql`):

```sql
CREATE TABLE `issues` (
  `id` varchar(191) NOT NULL,
  `title` text NOT NULL,
  `description` text NOT NULL,
  `agent_prompt` text,
  `status_name` varchar(32),
  `priority` int NOT NULL,
  `issue_type` varchar(32) NOT NULL,
  `topic` varchar(191) NOT NULL,
  `assignee` text NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `updated_at` varchar(64) NOT NULL,
  `closed_at` varchar(64),
  `archived_at` varchar(64),
  `deleted_at` varchar(64),
  `item_rank` text NOT NULL DEFAULT '',
  `lane` text NOT NULL DEFAULT '',
  `resolution` varchar(32),
  `redirect_target` varchar(191),
  `follows_up` varchar(191),
  `work_plan` text NOT NULL DEFAULT '',
  PRIMARY KEY (`id`),
  KEY `idx_issues_rank` (`item_rank`(191)),
  KEY `idx_issues_status_name_priority` (`status_name`,`priority`,`updated_at`),
  CONSTRAINT `issues_priority_check` CHECK (((`priority` >= 0) AND (`priority` <= 1))),
  CONSTRAINT `issues_type_check` CHECK ((`issue_type` IN ('task', 'feature', 'bug', 'chore', 'epic'))),
  CONSTRAINT `issues_resolution_check` CHECK ((`resolution` IS NULL OR (`resolution` IN ('duplicate', 'superseded', 'obsolete', 'wontfix')))),
  CONSTRAINT `issues_redirect_target_check` CHECK ((`redirect_target` IS NULL OR (`resolution` IN ('duplicate', 'superseded')))),
  CONSTRAINT `issues_status_name_check` CHECK (((NOT((`issue_type` IN ('epic')))) OR `status_name` IS NULL))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

Column-by-column provenance and declared form:

| Column | Declared type | NULL | Default | Declared at |
|---|---|---|---|---|
| `id` | `VARCHAR(191)` | NOT NULL (PRIMARY KEY) | none | `00001_baseline.sql` |
| `title` | `TEXT` | NOT NULL | none | `00001_baseline.sql` |
| `description` | `TEXT` | NOT NULL | none | `00001_baseline.sql` |
| `agent_prompt` | `TEXT` | NULL | none | `00001_baseline.sql` |
| `status_name` | `VARCHAR(32)` | NULL | none | `00001_baseline.sql` as `status`, renamed by `00013_statuses_are_named.sql` |
| `priority` | `INT` | NOT NULL | none | `00001_baseline.sql` |
| `issue_type` | `VARCHAR(32)` | NOT NULL | none | `00001_baseline.sql` |
| `topic` | `VARCHAR(191)` | NOT NULL | none | `00001_baseline.sql` |
| `assignee` | `TEXT` | NOT NULL | none | `00001_baseline.sql` |
| `created_at` | `VARCHAR(64)` | NOT NULL | none | `00001_baseline.sql` |
| `updated_at` | `VARCHAR(64)` | NOT NULL | none | `00001_baseline.sql` |
| `closed_at` | `VARCHAR(64)` | NULL | none | `00001_baseline.sql` |
| `archived_at` | `VARCHAR(64)` | NULL | none | `00001_baseline.sql` |
| `deleted_at` | `VARCHAR(64)` | NULL | none | `00001_baseline.sql` |
| `item_rank` | `TEXT` | NOT NULL | `''` | `00001_baseline.sql` |
| `lane` | `text` | NOT NULL | `''` | `00002_add_lane.sql` |
| `resolution` | `VARCHAR(32)` | NULL | none | `00003_add_resolution.sql` |
| `redirect_target` | `VARCHAR(191)` | NULL | none | `00004_add_redirect_target.sql` |
| `follows_up` | `VARCHAR(191)` | NULL | none | `00006_add_follows_up.sql` |
| `work_plan` | `text` | NOT NULL | `''` | `00011_plans_and_plan_reviews.sql` |

- PRIMARY KEY: `(id)` — declared inline as `PRIMARY KEY` on the column (`00001_baseline.sql`).
- No UNIQUE constraints.
- Secondary indexes:
  - `idx_issues_status_name_priority (status_name, priority, updated_at)` — `00013_statuses_are_named.sql`, which drops the baseline's `idx_issues_status_priority (status, priority, updated_at)` (the index `00001_baseline.sql` and reconcile at `internal/store/schema_reconcile.go` create) before the rename.
  - `idx_issues_rank (item_rank(191))` — prefix index of length 191 on a `TEXT` column — `00001_baseline.sql`, also `internal/store/schema_reconcile.go`.
- No FOREIGN KEYs on `issues`. `redirect_target` deliberately has **no** FK to `issues(id)` (`00004_add_redirect_target.sql`), and neither has `follows_up` (`00006_add_follows_up.sql`).
- CHECK constraints (five, all explicitly named so `SHOW CREATE TABLE` is deterministic):
  - `issues_status_name_check` — `(issue_type IN ('epic') AND status_name IS NULL) OR (issue_type NOT IN ('epic') AND status_name IS NOT NULL)`: an epic holds no status, and every other ticket holds one; which names a ticket may hold is the workspace's status set, a config the store does not parse (`00013_statuses_are_named.sql`). It replaces the baseline's `issues_status_check` (`00001_baseline.sql`; the identical clause generated in Go at `internal/store/schema_reconcile.go` and installed by `ensureStatusConstraint`), which 00013 drops after finding it by what it constrains rather than by name.
  - `issues_priority_check` — `00001_baseline.sql`; Go form at `internal/store/schema_reconcile.go`, installed at `internal/store/schema_reconcile.go`.
  - `issues_type_check` — `00001_baseline.sql`; Go form at `internal/store/schema_reconcile.go`.
  - `issues_resolution_check` — `00003_add_resolution.sql`.
  - `issues_redirect_target_check` — `00004_add_redirect_target.sql`.

Note the ordering: `SHOW CREATE TABLE` renders the indexes alphabetically,
`idx_issues_rank` first, and the checks in the order they were added, so
`issues_status_name_check` last (`internal/store/schema_snapshot.sql`).

### 2.2 `relations`

```sql
CREATE TABLE `relations` (
  `src_id` varchar(191) NOT NULL,
  `dst_id` varchar(191) NOT NULL,
  `type` varchar(32) NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `created_by` text NOT NULL,
  PRIMARY KEY (`src_id`,`dst_id`,`type`),
  KEY `dst_id` (`dst_id`),
  KEY `idx_relations_dst_type` (`dst_id`,`type`),
  KEY `idx_relations_src_type` (`src_id`,`type`),
  CONSTRAINT `relations_ibfk_1` FOREIGN KEY (`src_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE,
  CONSTRAINT `relations_ibfk_2` FOREIGN KEY (`dst_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE,
  CONSTRAINT `relations_type_check` CHECK ((`type` IN ('blocked-by', 'parent-child', 'related-to')))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source declaration:
`00001_baseline.sql`; reconcile's identical copy:
`internal/store/schema_reconcile.go`.

- PRIMARY KEY `(src_id, dst_id, type)` — `00001_baseline.sql`.
- No UNIQUE constraints.
- Indexes: `idx_relations_src_type (src_id, type)` (`00001_baseline.sql`; reconcile `schema_reconcile.go`), `idx_relations_dst_type (dst_id, type)` (`00001_baseline.sql`; reconcile `schema_reconcile.go`), plus the Dolt-auto-generated FK backing index `KEY dst_id (dst_id)` (`internal/store/schema_snapshot.sql`) — no such statement exists in any migration file; it materializes from the `dst_id` FK.
- FOREIGN KEYs, both `ON DELETE CASCADE`, no `ON UPDATE` clause declared: `src_id → issues(id)` and `dst_id → issues(id)` (`00001_baseline.sql`), auto-named `relations_ibfk_1` / `relations_ibfk_2` (`internal/store/schema_snapshot.sql`).
- CHECK `relations_type_check` on `type IN ('blocks','parent-child','related-to')` (`00001_baseline.sql`); `00008_blocked_by_edge.sql` drops it and re-adds `relations_type_check` on `type IN ('blocked-by','parent-child','related-to')`, the snapshot's form.

### 2.3 `comments`

```sql
CREATE TABLE `comments` (
  `id` varchar(191) NOT NULL,
  `issue_id` varchar(191) NOT NULL,
  `body` text NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `created_by` text NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_comments_issue_created` (`issue_id`,`created_at`),
  KEY `issue_id` (`issue_id`),
  CONSTRAINT `comments_ibfk_1` FOREIGN KEY (`issue_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00001_baseline.sql`;
reconcile copy: `internal/store/schema_reconcile.go`.

- PRIMARY KEY `(id)` — `00001_baseline.sql`.
- Index `idx_comments_issue_created (issue_id, created_at)` — `00001_baseline.sql`; reconcile `schema_reconcile.go`.
- Auto FK-backing index `KEY issue_id (issue_id)` (`internal/store/schema_snapshot.sql`), not declared anywhere.
- FK `issue_id → issues(id) ON DELETE CASCADE` (`00001_baseline.sql`), auto-named `comments_ibfk_1`.
- No CHECK, no UNIQUE.

### 2.4 `labels`

```sql
CREATE TABLE `labels` (
  `issue_id` varchar(191) NOT NULL,
  `label` varchar(191) NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `created_by` text NOT NULL,
  PRIMARY KEY (`issue_id`,`label`),
  KEY `idx_labels_issue` (`issue_id`,`label`),
  KEY `idx_labels_name` (`label`,`issue_id`),
  CONSTRAINT `labels_ibfk_1` FOREIGN KEY (`issue_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00001_baseline.sql`;
reconcile copy: `internal/store/schema_reconcile.go`.

- PRIMARY KEY `(issue_id, label)` — `00001_baseline.sql`.
- Indexes `idx_labels_issue (issue_id, label)` (`00001_baseline.sql`; reconcile) and `idx_labels_name (label, issue_id)` (`00001_baseline.sql`; reconcile).
- No separate auto FK index appears — the PK's leading `issue_id` covers it (`internal/store/schema_snapshot.sql`).
- FK `issue_id → issues(id) ON DELETE CASCADE` (`00001_baseline.sql`), auto-named `labels_ibfk_1`.

### 2.5 `issue_events`

```sql
CREATE TABLE `issue_events` (
  `id` varchar(191) NOT NULL,
  `issue_id` varchar(191) NOT NULL,
  `action` varchar(64),
  `reason` text NOT NULL,
  `actor` text NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `stream_id` varchar(64),
  `workspace_id` varchar(191),
  PRIMARY KEY (`id`),
  KEY `idx_issue_events_issue_created` (`issue_id`,`created_at`),
  KEY `issue_id` (`issue_id`),
  CONSTRAINT `issue_events_ibfk_1` FOREIGN KEY (`issue_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Baseline columns:
`00001_baseline.sql`; reconcile copy:
`internal/store/schema_reconcile.go`.
`stream_id VARCHAR(64) NULL` added at `00005_add_event_attribution.sql`;
`workspace_id VARCHAR(191) NULL` at `00005_add_event_attribution.sql`.

- PRIMARY KEY `(id)` — `00001_baseline.sql`.
- Index `idx_issue_events_issue_created (issue_id, created_at)` — `00001_baseline.sql`; reconcile `schema_reconcile.go`.
- Auto FK-backing index `KEY issue_id (issue_id)` (`internal/store/schema_snapshot.sql`).
- FK `issue_id → issues(id) ON DELETE CASCADE` (`00001_baseline.sql`), auto-named `issue_events_ibfk_1`.
- No CHECK, no UNIQUE.
- Historical column name: `assignee` was the pre-v1 name of `actor`; reconcile renames it (`internal/store/schema_reconcile.go`), and the shapemap records both spellings mapping to the same domain field (`internal/store/shapemap_known.go`).

### 2.6 `issue_event_changes`

```sql
CREATE TABLE `issue_event_changes` (
  `event_id` varchar(191) NOT NULL,
  `field` varchar(64) NOT NULL,
  `from_value` text,
  `to_value` text,
  PRIMARY KEY (`event_id`,`field`),
  CONSTRAINT `issue_event_changes_ibfk_1` FOREIGN KEY (`event_id`) REFERENCES `issue_events` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00001_baseline.sql`;
reconcile copy: `internal/store/schema_reconcile.go`.

- PRIMARY KEY `(event_id, field)` — `00001_baseline.sql`.
- No secondary index (the PK's leading `event_id` covers the FK — no `KEY event_id` row appears, `internal/store/schema_snapshot.sql`).
- FK `event_id → issue_events(id) ON DELETE CASCADE` (`00001_baseline.sql`), auto-named `issue_event_changes_ibfk_1`.

### 2.7 `meta`

```sql
CREATE TABLE `meta` (
  `meta_key` varchar(191) NOT NULL,
  `meta_value` text NOT NULL,
  PRIMARY KEY (`meta_key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00001_baseline.sql`;
reconcile copy: `internal/store/schema_reconcile.go` (the **first**
step in reconcile's list).

- PRIMARY KEY `(meta_key)`; no indexes, no FKs, no CHECKs.
- Written through `INSERT ... ON DUPLICATE KEY UPDATE meta_value = VALUES(meta_value)` (`internal/store/store.go`); read at `internal/store/store.go`, absent key yields `""` not an error (`internal/store/store.go`).
- Keys observed in production code:
  - `workspace_id` — written by reconcile via `ensureMetaValue` (`internal/store/schema_reconcile.go`).
  - `last_sync_path` and `last_sync_hash`, written by older lits, are no longer read or written.

### 2.8 `migration_quarantine`

```sql
CREATE TABLE `migration_quarantine` (
  `version` bigint NOT NULL,
  `name` text NOT NULL,
  `error_text` text NOT NULL,
  `created_at` varchar(64) NOT NULL,
  PRIMARY KEY (`version`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. The DDL executed is the Go
constant at `internal/store/migration_runner.go` — declared as
`version BIGINT NOT NULL`, `name TEXT NOT NULL`, `error_text TEXT NOT NULL`,
`created_at VARCHAR(64) NOT NULL`, `PRIMARY KEY (version)`.

- Created **outside** the goose batch, before the snapshot guard, so a goose rollback cannot erase it (`internal/store/migration_runner.go`).
- Canonical column set pinned in Go: `{"version","name","error_text","created_at"}` (`internal/store/migration_runner.go`).
- Not defined in any migration file — grep of `internal/store/migrations/*.sql` shows no `migration_quarantine`.

### 2.9 `goose_db_version`

Created by the goose library, not by this repo. MySQL dialect DDL
(`/Users/bmf/go/pkg/mod/github.com/pressly/goose/v3@v3.27.1/internal/dialects/mysql.go`,
selected by `internal/store/migration_runner.go`):

```sql
CREATE TABLE goose_db_version (
  id bigint(20) unsigned NOT NULL AUTO_INCREMENT,
  version_id bigint NOT NULL,
  is_applied boolean NOT NULL,
  tstamp timestamp NULL default now(),
  PRIMARY KEY(id)
)
```

- Table name constant: `internal/store/migration_runner.go`.
- Rows are inserted as `INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, ?)` (`.../mysql.go`).
- Excluded from the snapshot golden file because it is bookkeeping and its `AUTO_INCREMENT` counter is nondeterministic (`internal/store/schema_snapshot.sql`; enforced in code at `internal/store/schema_drift_test.go`).
- Classified as a bookkeeping table with no domain mapping (`internal/store/shapemap_known.go`).

### 2.10 `issue_history` — the legacy table that no longer exists

Never created by any current producer. Its presence is the disk-truth marker
of a pre-goose workspace (`internal/store/migration_runner.go`), and
reconcile drops it (`internal/store/schema_reconcile.go`). The column
set the translation requires is
`{id, issue_id, action, reason, from_status, to_status, created_at, created_by}`
(`internal/store/schema_reconcile.go`); the test fixture that
reproduces the historical shape declares
`id VARCHAR(191) PRIMARY KEY, issue_id VARCHAR(191) NOT NULL,
action VARCHAR(64) NULL, reason TEXT NULL, from_status VARCHAR(32) NULL,
to_status VARCHAR(32) NULL, created_at VARCHAR(64) NOT NULL,
created_by TEXT NOT NULL`
(`internal/store/schema_reconcile_test.go`).

### 2.11 `purges`

```sql
CREATE TABLE `purges` (
  `issue_id` varchar(191) NOT NULL,
  `issue_created_at` varchar(64) NOT NULL,
  `purged_at` varchar(64) NOT NULL,
  `purged_by` text NOT NULL,
  PRIMARY KEY (`issue_id`,`issue_created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00009_purges.sql` (v9).

- PRIMARY KEY `(issue_id, issue_created_at)`; no indexes, no CHECKs, and **no foreign key** on either key column: the issue a row names has been deleted (`00009_purges.sql`).
- One row per purged issue, named by its id and its `created_at`. The columns are the purge declaration's (`model.Purges()`, `internal/model/record_collections.go`). The only INSERT is `insertStored`, writing the four declared columns, `issue_created_at` (UTC RFC3339Nano) and `purged_at` formatted RFC3339Nano — reached from `Purge`, a restore, and the replay's delta (`internal/store/records_sql.go`; §8a.2). The only single-row DELETE is `deleteStored`, by both key columns, reached only from the replay's delta (`internal/store/records_sql.go`); `writeWholeExportTx` clears the table wholesale before re-inserting the export's union (`internal/store/import_export.go`).
- Read through the declaration by `selectStored` (`SELECT issue_id, issue_created_at, purged_at, purged_by FROM purges ORDER BY issue_id, issue_created_at`, both timestamps through `time.Parse(time.RFC3339Nano, …)`, ordered by issue id then birth), from `Export` and `restoreRecords` (`internal/store/import_export.go`), at a commit by `selectStoredAt` (`internal/store/records_sql.go`), and by the id-mint existence probe (`internal/store/issue_ids.go`).

### 2.12 `plan_reviews`

```sql
CREATE TABLE `plan_reviews` (
  `id` varchar(191) NOT NULL,
  `issue_id` varchar(191) NOT NULL,
  `plan_digest` varchar(64) NOT NULL,
  `verdict` varchar(16) NOT NULL,
  `laws` text NOT NULL,
  `created_at` varchar(64) NOT NULL,
  `created_by` text NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_plan_reviews_issue_created` (`issue_id`,`created_at`),
  CONSTRAINT `plan_reviews_issue` FOREIGN KEY (`issue_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE,
  CONSTRAINT `plan_reviews_verdict_check` CHECK ((`verdict` IN ('pass', 'fail')))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
```

`internal/store/schema_snapshot.sql`. Source: `00011_plans_and_plan_reviews.sql` (v11), which also adds `issues.work_plan`.

- PRIMARY KEY `(id)`; index `idx_plan_reviews_issue_created (issue_id, created_at)`; FK `plan_reviews_issue` → `issues(id)` `ON DELETE CASCADE`, so a purge's issue delete takes the issue's reviews; CHECK `plan_reviews_verdict_check` admits `pass` and `fail`.
- One row per law review of a ticket's plan. `plan_digest` is the hex SHA-256 of the plan text judged; `laws` is the cited tokens joined by `","` (`joinLaws`), the empty text for none, split back by `splitLaws`, which drops empty tokens (`internal/model/record_collections.go`).
- The columns are the plan review declaration's (`model.PlanReviews()`, `internal/model/record_collections.go`). The only INSERT is `insertStored`, writing the seven declared columns, `created_at` formatted RFC3339Nano, error `insert plan_reviews [<id>]: …` — reached from `AddPlanReview` (`insertRecord`, `internal/store/plan_review.go`), a restore, and the replay's delta. The only single-row DELETE is `deleteStored`, by `id`, through `execDelete`, reached only from the replay's delta (`internal/store/records_sql.go`). `writeWholeExportTx` clears the table wholesale before re-inserting the export's (`internal/store/import_export.go`).
- Read through the declaration by `selectStored`: `SELECT id, issue_id, plan_digest, verdict, laws, created_at, created_by FROM plan_reviews <where> ORDER BY id`, then sorted in Go by `model.PlanReviewOrdering`, the `created_at` instant (parsed through `time.Parse(time.RFC3339Nano, …)`) then id, because the varchar `created_at` sorts by its spelling; query error wrapped `read plan_reviews: …`; from `Export` (no `where`, `putRecords`) and `ListPlanReviews` (`WHERE issue_id = ?`, `recordsWhere`) (`internal/store/records_sql.go`; `internal/store/plan_review.go`).

---

## 3. Baseline-only shape (what v1 alone produces)

`baselineSchema()` parses the embedded `00001_baseline.sql` Up section into a
table→columns map (`internal/store/migration_runner.go`), reading
only the lines between the Up and Down annotations as goose reads them
(`internal/store/migrations/sections.go`) and only the first identifier
of each top-level comma-separated item that is not a constraint keyword
(`internal/store/migration_runner.go`). `CREATE INDEX` statements are
ignored entirely (`internal/store/migration_runner.go`).

The exact parsed result is pinned by test
(`internal/store/baseline_schema_test.go`):

```
meta:                meta_key, meta_value
issues:              id, title, description, agent_prompt, status, priority,
                     issue_type, topic, assignee, created_at, updated_at,
                     closed_at, archived_at, deleted_at, item_rank
relations:           src_id, dst_id, type, created_at, created_by
comments:            id, issue_id, body, created_at, created_by
labels:              issue_id, label, created_at, created_by
issue_events:        id, issue_id, action, reason, actor, created_at
issue_event_changes: event_id, field, from_value, to_value
```

Exactly seven tables, and no table-level constraint clause may leak in as a
pseudo-column (`internal/store/baseline_schema_test.go`).

---

## 4. The baseline file is byte-frozen

`00001_baseline.sql` is pinned by SHA-256:
`e86c1aa36ebe70ddbaa2b18f18ee310c33dfce1f07fb3c2811a1d76385ad1fbb`
(`internal/store/migrations/baseline_frozen_test.go`). `TestBaselineFileIsFrozen`
reads the embedded file and compares
(`internal/store/migrations/baseline_frozen_test.go`). The failure
message forbids updating the constant and forbids even comment/whitespace
edits (`internal/store/migrations/baseline_frozen_test.go`).

This hash is the only content fingerprint in the schema system. There is **no**
schema-version hash or fingerprint stored in the database. The recorded schema
version in the database is the integer `version_id` in `goose_db_version`
(§2.9).

---

## 5. `reconcileToBaseline` — the pre-goose → v1 forward migrator

Entry point: `internal/store/schema_reconcile.go`. Runs only in
`phaseAdopt`, after the snapshot guard fires, before the v1 stamp
(`internal/store/migration_runner.go`).

Signature returns `(changed bool, err error)`; `changed` is true iff any step
performed a write (`internal/store/schema_reconcile.go`).

Reconcile writes the v1 baseline's shape and values — `issues.status` in
`open`/`in_progress`/`closed`, the `issues_status_check` CHECK — and goose then
applies v2–v13 over it, so migration 00013 (`00013_statuses_are_named.sql`)
carries every ticket onto named statuses (§9).

### 5.1 Phase classification that decides whether reconcile runs at all

`classifyMigrationState` (`internal/store/migration_runner.go`):

1. Read registry max version.
2. If table `issue_history` exists → `phaseAdopt` unconditionally, regardless of `goose_db_version` (`internal/store/migration_runner.go`).
3. Else if `goose_db_version` exists → `phaseManaged` with the recorded version (`internal/store/migration_runner.go`).
4. Else run `verifyBaselineShape`; if `present == 0` → `phaseFresh`, otherwise `phaseAdopt` (`internal/store/migration_runner.go`).

So: **empty database** → `phaseFresh` → reconcile never runs; goose applies
`00001_baseline.sql` then v2..v5. **Populated pre-goose database** (any
canonical table present, no goose log) → `phaseAdopt` → reconcile runs.

### 5.2 The step ordering, exactly

Ordered list, all inside `reconcileToBaseline`:

**Stage A — declarative DDL list** (`internal/store/schema_reconcile.go`), run in slice order by the loop:

1. `CREATE TABLE meta`
2. `CREATE TABLE issues` via `createIssuesTableStmt()` (body)
3. `CREATE TABLE relations`
4. `CREATE TABLE comments`
5. `CREATE TABLE labels`
6. `CREATE INDEX idx_issues_status_priority ON issues(status, priority, updated_at)`
7. `CREATE INDEX idx_relations_src_type ON relations(src_id, type)`
8. `CREATE INDEX idx_relations_dst_type ON relations(dst_id, type)`
9. `CREATE INDEX idx_comments_issue_created ON comments(issue_id, created_at)`
10. `CREATE INDEX idx_labels_issue ON labels(issue_id, label)`
11. `CREATE INDEX idx_labels_name ON labels(label, issue_id)`
12. `CREATE TABLE issue_events`
13. `CREATE TABLE issue_event_changes`
14. `CREATE INDEX idx_issue_events_issue_created ON issue_events(issue_id, created_at)`

Note the FK-correct ordering: `issues` precedes `relations`/`comments`/`labels`/`issue_events`;
`issue_events` precedes `issue_event_changes`. `meta` (no FKs) is first.

`createIssuesTableStmt()` emits the v1 issues shape **without** `lane`,
`resolution`, or `redirect_target` (`internal/store/schema_reconcile.go`)
— those arrive later from goose migrations v2–v4 after adoption stamps v1.

**Stage B — mutations, in this exact order:**

15. Drop `goose_db_version` if present — `DROP TABLE goose_db_version`, label `"drop fabricated goose_db_version (legacy workspace carried lying bookkeeping)"` (`internal/store/schema_reconcile.go`).
16. Rename `issue_events.assignee` → `actor` if the `assignee` column exists — `ALTER TABLE issue_events RENAME COLUMN assignee TO actor` (`internal/store/schema_reconcile.go`). Must precede step 17.
17. `translateIssueHistoryToEvents` (`internal/store/schema_reconcile.go`, implementation) — §5.5.
18. Drop `issue_history` if present — `DROP TABLE IF EXISTS issue_history`, label `"drop legacy issue_history table"` (`internal/store/schema_reconcile.go`).
19. Add `issues.item_rank` if missing — `ALTER TABLE issues ADD COLUMN item_rank TEXT NOT NULL DEFAULT ''` (`internal/store/schema_reconcile.go`).
20. Create index `idx_issues_rank ON issues(item_rank(191))` if absent (`internal/store/schema_reconcile.go`).
21. Add `issues.topic` if missing — `ALTER TABLE issues ADD COLUMN topic VARCHAR(191) NOT NULL DEFAULT 'misc' AFTER issue_type` (`internal/store/schema_reconcile.go`).
22. Drop that default if `column_default IS NOT NULL` — `ALTER TABLE issues MODIFY topic VARCHAR(191) NOT NULL`, label `"drop topic default to match baseline shape"` (`internal/store/schema_reconcile.go`). Rationale: baseline declares `topic` with no default, so a reconcile-built column would otherwise differ.
23. Rename `issues.prompt` → `agent_prompt` if the `prompt` column exists — ``ALTER TABLE issues RENAME COLUMN `prompt` TO agent_prompt`` (`internal/store/schema_reconcile.go`); `prompt` is backtick-quoted because it is reserved in Dolt's MySQL parser.
24. Add `issues.agent_prompt` if missing — ``ALTER TABLE issues ADD COLUMN agent_prompt TEXT NULL AFTER `description` `` (`internal/store/schema_reconcile.go`).
25. Relax `issues.agent_prompt` to nullable if `is_nullable='NO'` — `ALTER TABLE issues MODIFY agent_prompt TEXT NULL` (`internal/store/schema_reconcile.go`).
26. `ensureUnifiedStatusSchema` (`internal/store/schema_reconcile.go`, implementation) — §5.6.
27. `ensureIssueTopics` (`internal/store/schema_reconcile.go`, implementation) — §5.7.
28. `ensureIssueRanks` (`internal/store/schema_reconcile.go`, implementation) — §5.8.
29. `resetPrioritiesToNormal` (`internal/store/schema_reconcile.go`, implementation) — §5.9.
30. `ensureMetaValue(ctx, guard, "workspace_id", s.workspaceID)` (`internal/store/schema_reconcile.go`; helper at `internal/store/store.go`).

Any step returning an error aborts immediately, returning the `changed` value
accumulated so far (`internal/store/schema_reconcile.go` and each
subsequent `if err != nil { return changed, err }` block).

### 5.3 How each step decides skip-vs-execute (the drift-detection primitives)

Three gate helpers, all built on `probeYields`:

- `probeYields(ctx, probe, label)` (`internal/store/schema_reconcile.go`): runs the probe as `QueryRow(...).Scan(&int)`. `err == nil` → true; `sql.ErrNoRows` → false; any other driver error → `fmt.Errorf("%s: probe: %w", label, err)`.

- `execGatedCreate(ctx, guard, probe, stmt, label)` (`internal/store/schema_reconcile.go`): if probe yields → skip, return `(false, nil)`. Otherwise `guard.ensure(ctx)`, then `ExecContext(stmt)`. On exec error the message is lowercased and if it contains `"already exists"`, `"duplicate column"`, or `"duplicate key name"` the error is **swallowed** and `(false, nil)` returned; any other error → `fmt.Errorf("%s: %w", label, err)`. A `guard.ensure` failure → `fmt.Errorf("%s: %w", label, snapErr)`.

- `execGatedMutation(ctx, guard, probe, stmt, label)` (`internal/store/schema_reconcile.go`): if probe does **not** yield → skip. Otherwise `guard.ensure`, then exec; **no swallow** — any exec error becomes `fmt.Errorf("%s: %w", label, err)`.

Probe SQL by step class:

- **Table existence** (`ddlStep` with empty `parent`) — `SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = '<target>' LIMIT 1` (`internal/store/schema_reconcile.go`).
- **Index existence** (`ddlStep` with non-empty `parent`) — `SELECT 1 FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = '<parent>' AND index_name = '<target>' LIMIT 1` (`internal/store/schema_reconcile.go`).
- **Column presence** (`execGatedColumnAdd`) — `SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = '<t>' AND column_name = '<c>' LIMIT 1`, label `"add column <t>.<c>"` (`internal/store/schema_reconcile.go`).
- **Column nullability** (`execGatedColumnRelax`) — same query plus `AND is_nullable = 'NO'`, label `"relax column <t>.<c> to nullable"`, routed through `execGatedMutation` (propagate, not swallow) (`internal/store/schema_reconcile.go`).
- **Column default presence** — `... AND column_name = 'topic' AND column_default IS NOT NULL LIMIT 1` (`internal/store/schema_reconcile.go`).
- **CHECK-constraint shape** — see §5.9/§5.10.
- **Row-level data predicates** — plain `SELECT 1 FROM issues WHERE <predicate> LIMIT 1` (`internal/store/schema_reconcile.go`).

Explicitly **not** compared anywhere in reconcile: column SQL type, column
length/precision, index column list, index uniqueness, foreign-key presence or
actions, charset/collation, engine. The only type-shaped things compared are
(a) nullability of two specific columns, (b) the presence of a default on
`issues.topic`, (c) the normalized text of `issues` CHECK clauses. A table that
exists with wrong columns is skipped by the CREATE step
(`internal/store/schema_reconcile_test.go`); the post-reconcile
baseline verification is the net that catches it (§5.11).

### 5.4 The `ddlStep` type

`type ddlStep struct { target, parent, stmt string }`
(`internal/store/schema_reconcile.go`); `parent` empty means CREATE
TABLE, non-empty names the table an index lives on
(`internal/store/schema_reconcile.go`). `runGatedCreate` derives the
probe from the step and labels it `"create <target>"`
(`internal/store/schema_reconcile.go`).

### 5.5 `translateIssueHistoryToEvents`

`internal/store/schema_reconcile.go`.

Preconditions, in order:

1. `tableExists("issue_history")`; false → `(false, nil)`. Probe error → `"translate issue_history: probe table: %w"`.
2. `tableColumns("issue_history")`; error → `"translate issue_history: probe columns: %w"`. If any of `id, issue_id, action, reason, from_status, to_status, created_at, created_by` is absent → `(false, nil)`, table left for the drop step.
3. Existence pre-check (no snapshot taken) — `SELECT 1 FROM issue_history h WHERE EXISTS (SELECT 1 FROM issues i WHERE i.id = h.issue_id) AND NOT EXISTS (SELECT 1 FROM issue_events e WHERE e.id = h.id) LIMIT 1`, label `"translate issue_history: pending probe"`. No rows → `(false, nil)`.

Then `guard.ensure` (error → `"translate issue_history: %w"`),
`BeginTx` (error → `"translate issue_history: begin tx: %w"`), with
a deferred `tx.Rollback()`.

Inside the tx it SELECTs the `legacyIssueHistoryColumns` — the columns
`issueHistoryMapping` references (`internal/store/shapemap_known.go`), sorted:
`action`, `created_at`, `created_by`, `from_status`, `id`, `issue_id`,
`reason`, `to_status` — under the same EXISTS/NOT-EXISTS filter, buffers all
rows into a slice, and if the buffer is empty returns `(false, nil)`.

Prepared statements, one per emitter of `issueHistoryMapping` in its declared
order, rendered by `legacyInsertStatement` with the emitter's fields sorted:
- `INSERT INTO issue_events (action, actor, created_at, id, issue_id, reason) VALUES (?, ?, ?, ?, ?, ?)`
- `INSERT INTO issue_event_changes (event_id, field, from_value, to_value) VALUES (?, ?, ?, ?)`, with `field` bound to the constant `"status"`

Per row: each field is computed through `legacySQLValue` — `action`, `reason`,
and `actor` (read from `created_by`) canonicalized, `id`, `issue_id` and
`created_at` copied verbatim, both statuses normalized by
`canonicalLegacyStatus`. The event row is always inserted; the
`issue_event_changes` row is inserted only when
`emits(WhenChanged{FieldA: "from", FieldB: "to"}, rec)` holds over the
normalized statuses (`internal/store/shapemap.go`).

Canonicalization functions:
- `canonicalEventAction` — NULL → `nil`; TrimSpace; empty → `nil`; else trimmed (`internal/store/schema_reconcile.go`).
- `canonicalEventReason` — NULL → `""`; else TrimSpace.
- `canonicalEventActor` — NULL → `"unknown"`; TrimSpace; empty → `"unknown"`; else trimmed.
- `canonicalLegacyStatus` — NULL stays NULL; `open`/`in_progress`/`closed` pass through; `in-progress`→`in_progress`; `todo`→`open`; `done`→`closed`; anything else → `open`.
- `cellsDiffer`, the status-transition predicate `emits` evaluates for `WhenChanged` (`internal/store/shapemap.go`) — both NULL → false; exactly one NULL → true; otherwise true when the two strings differ.
- `nullableSQLString` — invalid → `nil`, valid → the string.

Commit error → `"translate issue_history: commit tx: %w"`;
success returns `(true, nil)`.

### 5.6 `ensureUnifiedStatusSchema`

`internal/store/schema_reconcile.go`.

1. Relax `issues.status` to nullable if `is_nullable='NO'` — `ALTER TABLE issues MODIFY status VARCHAR(32) NULL`.
2. Seven probe/UPDATE pairs, in list order, each run via `execGatedMutation`:

| # | Probe | Statement | Label / context |
|---|---|---|---|
| 1 | `SELECT 1 FROM issues WHERE status = 'in-progress' LIMIT 1` | `UPDATE issues SET status = 'in_progress' WHERE status = 'in-progress'` | `normalize legacy in-progress status` |
| 2 | `... WHERE status = 'todo' LIMIT 1` | `UPDATE issues SET status = 'open' WHERE status = 'todo'` | `normalize legacy todo status` |
| 3 | `... WHERE status = 'done' LIMIT 1` | `UPDATE issues SET status = 'closed' WHERE status = 'done'` | `normalize legacy done status` |
| 4 | `... WHERE status NOT IN ('open','in_progress','closed') LIMIT 1` | `UPDATE issues SET status = 'open' WHERE status NOT IN ('open','in_progress','closed')` | `normalize invalid status` |
| 5 | `... WHERE closed_at IS NOT NULL AND status <> 'closed' LIMIT 1` | `UPDATE issues SET status = 'closed' WHERE closed_at IS NOT NULL AND status <> 'closed'` | `normalize closed_at status` |
| 6 | `... WHERE status <> 'closed' AND closed_at IS NOT NULL LIMIT 1` | `UPDATE issues SET closed_at = NULL WHERE status <> 'closed' AND closed_at IS NOT NULL` | `normalize non-closed closed_at` |
| 7 | `SELECT 1 FROM issues WHERE issue_type IN ('epic') AND status IS NOT NULL LIMIT 1` | `UPDATE issues SET status = NULL WHERE issue_type IN ('epic') AND status IS NOT NULL` | `null out container status` |

Pair 7's `issue_type IN ('epic')` text is generated from
`model.ContainerTypes()` (`internal/store/schema_reconcile.go`).

3. `ensureStatusConstraint` — §5.10.

### 5.7 `ensureIssueTopics`

`internal/store/schema_reconcile.go`. One gated mutation:
probe `SELECT 1 FROM issues WHERE TRIM(COALESCE(topic, '')) = '' LIMIT 1`,
statement `UPDATE issues SET topic = 'misc' WHERE TRIM(COALESCE(topic, '')) = ''`,
label `"backfill legacy issue topics"`.

### 5.8 `ensureIssueRanks`

`internal/store/schema_reconcile.go`.

- Query: `SELECT id FROM issues WHERE item_rank = '' ORDER BY status ASC, priority ASC, updated_at DESC, id ASC`. Errors: `"ensureIssueRanks: query unranked: %w"`, `"ensureIssueRanks: scan: %w"`, `"ensureIssueRanks: rows: %w"`.
- Zero unranked rows → `(false, nil)`.
- `guard.ensure` error → `"ensureIssueRanks: %w"`.
- `BeginTx` error → `"ensureIssueRanks: begin tx: %w"`; deferred rollback.
- Seed: `SELECT MAX(item_rank) FROM issues WHERE item_rank != ''`; error → `"ensureIssueRanks: read max existing rank: %w"`. `rank.SpacedRanksBetween(max, "", len(ids))`, an open keyspace when no key exists; error → `"ensureIssueRanks: space %d rank(s): %w"`.
- Prepared `UPDATE issues SET item_rank = ? WHERE id = ?`; prepare error → `"ensureIssueRanks: prepare: %w"`; per-row exec error → `"ensureIssueRanks: update %s: %w"`.
- Commit error → `"ensureIssueRanks: commit tx: %w"`; success `(true, nil)`.

### 5.9 `resetPrioritiesToNormal`

`internal/store/schema_reconcile.go`.

- `listIssuePriorityCheckConstraints` queries
  ```sql
  SELECT tc.constraint_name, cc.check_clause
  FROM information_schema.table_constraints tc
  JOIN information_schema.check_constraints cc
    ON tc.constraint_schema = cc.constraint_schema
   AND tc.constraint_name = cc.constraint_name
  WHERE tc.table_schema = DATABASE()
    AND tc.table_name = 'issues'
    AND tc.constraint_type = 'CHECK'
  ```
 and keeps rows whose normalized clause contains the substring `"priority"`. Errors: `"query issue check constraints: %w"`, `"scan issue check constraint: %w"`, `"iterate issue check constraints: %w"`.
- `hasCanonicalPriorityConstraint`: requires **exactly one** matching constraint, and its normalized clause must contain `"priority<=1"` (formatted from `model.PriorityUrgent`). If true → skip, `(false, nil)`.
- Otherwise: `guard.ensure` (error → `"reset priorities to normal: %w"`); `UPDATE issues SET priority = 0` (error → `"reset priorities to normal: %w"`); for every matched constraint `` ALTER TABLE issues DROP CHECK `<name>` `` with backticks in the name doubled (error → `"drop priority check %s: %w"`); then `ALTER TABLE issues ADD CONSTRAINT issues_priority_check CHECK (priority >= 0 AND priority <= 1)` (error → `"add priority check: %w"`). Returns `(true, nil)`.

### 5.10 `ensureStatusConstraint`

`internal/store/schema_reconcile.go`.

- `listIssueStatusCheckConstraints` runs the same
  `information_schema` join as §5.9 and keeps rows whose
  normalized clause contains `"statusin("`. Same three error
  strings as §5.9.
- `hasCanonicalStatusConstraint` requires **exactly one** constraint and all five of these on the normalized clause:
  1. contains `issue_typein('epic')`
  2. contains `statusin('open','in_progress','closed')`
  3. contains `statusisnotnull` **or** `not(statusisnull)`
  4. contains `andstatusisnull`
  5. `hasNegatedEpicGuard` is true
- `hasNegatedEpicGuard`: true if the clause contains `issue_typenotin('epic')`, or if any occurrence of `not(` — after skipping any run of further `(` characters — is immediately followed by `issue_typein('epic')`.
- `normalizeConstraintClause`: strips spaces, tabs, newlines, and backticks, then lowercases.
- If not canonical: `guard.ensure` (error → `"ensure status constraint: %w"`); drop each matched constraint via `` ALTER TABLE issues DROP CHECK `<name>` `` with doubled backticks (error → `"drop status check %s: %w"`); then `ALTER TABLE issues ADD CONSTRAINT issues_status_check CHECK ((issue_type IN ('epic') AND status IS NULL) OR (issue_type NOT IN ('epic') AND status IS NOT NULL AND status IN ('open','in_progress','closed')))` (error → `"add canonical status check: %w"`).

The tolerance for Dolt's rewriting (`NOT IN` → `NOT(... IN ...)`,
`IS NOT NULL` → `NOT(... IS NULL)`, added backticks) is documented at
`internal/store/schema_reconcile.go` and visible in the snapshot's
rendered clause (`internal/store/schema_snapshot.sql`).

### 5.11 Pre- and post-reconcile gates

**Pre-gate — `verifyIssuesReconcilable`** (`internal/store/schema_reconcile.go`),
called from `runMigration` before the snapshot guard, only in `phaseAdopt`
(`internal/store/migration_runner.go`):

- Reads `tableColumns("issues")`. Zero columns (table absent) → `nil` (reconcile will CREATE it).
- Required set: `{"status","priority","updated_at","issue_type","closed_at","description"}` (`internal/store/schema_reconcile.go`).
- Any missing → error text:
  ```
  workspace's issues table is missing reconcile prerequisites (<comma-joined missing>); the shape is structurally beyond what pre-goose reconcile can recover — this is not a known historical shape
  ```
  (`internal/store/schema_reconcile.go`), returned as the failure of step `reconcile_prerequisites_missing`; a failure to read the columns is step `check_reconcile_prerequisites` (`internal/store/migration_runner.go`).

**Post-gate — `verifyBaselineShape`** (`internal/store/migration_runner.go`):
for each baseline table (sorted), read `tableColumns`; absent table appends the
table name to `missing`; present table increments `present` and appends
`table.column` for each baseline column not found. Column names are lowercased
on read (`internal/store/migration_runner.go`). It compares **column
presence only** — never types, nullability, defaults, indexes, or keys.

Called after reconcile at `internal/store/migration_runner.go`; any
remaining gap aborts before the stamp with:
```
post-reconcile workspace shape still differs from baseline (remaining gaps: <comma-joined>); reconcile cannot bring this workspace to v1 — the shape is structurally beyond what pre-goose reconcile can recover
```
(`internal/store/migration_runner.go`), the failure of step
`reconciled_shape_differs`. A probe failure is step
`verify_reconciled_shape`, and a failure of the reconcile itself is step
`reconcile` (`internal/store/migration_runner.go`).

`operability` (`internal/store/schema_operability.go`) uses
the same shape check when the goose log records a version above the registry
max; `schemaAheadRefusal` returns `UnsupportedSchemaVersionError` carrying
the `storage.Operability` whose `MissingShape` names what is gone.

### 5.12 Tables deliberately excluded from reconcile

- `migration_quarantine` — created outside reconcile and outside the goose batch (`internal/store/migration_runner.go`, DDL).
- `goose_db_version` — reconcile *drops* it rather than creating it (`internal/store/schema_reconcile.go`); adoption recreates and stamps it (`internal/store/schema_reconcile.go`).
- `issue_history` — dropped, never created (`internal/store/schema_reconcile.go`).
- The post-baseline columns `lane`, `resolution`, `redirect_target` and `issue_events.stream_id`/`workspace_id` are absent from reconcile's `CREATE TABLE issues` / `CREATE TABLE issue_events` (`internal/store/schema_reconcile.go`) — goose adds them after adoption.
- The drift-canary dump excludes only `goose_db_version` (`internal/store/schema_drift_test.go`).
- The shapemap's "bookkeeping, no domain field" set is `goose_db_version`, `migration_quarantine`, `meta` (`internal/store/shapemap_known.go`).

---

## 6. Every error message the schema/reconcile path can emit

From `internal/store/schema_reconcile.go` (line cited):

| Text (format) | Line |
|---|---|
| `workspace's issues table is missing reconcile prerequisites (%s); the shape is structurally beyond what pre-goose reconcile can recover — this is not a known historical shape` | 474-479 |
| `translate issue_history: probe table: %w` | 544 |
| `translate issue_history: probe columns: %w` | 551 |
| `translate issue_history: %w` (guard) | 582 |
| `translate issue_history: begin tx: %w` | 586 |
| `translate issue_history: query translatable rows: %w` | 625 |
| `translate issue_history: scan row: %w` | 637 |
| `translate issue_history: iterate rows: %w` | 643 |
| `translate issue_history: prepare event insert: %w` | 651 |
| `translate issue_history: prepare change insert: %w` | 656 |
| `translate issue_history: insert event %s: %w` | 664 |
| `translate issue_history: insert status change for %s: %w` | 675 |
| `translate issue_history: commit tx: %w` | 680 |
| `%s: %w` where `%s` is the step label (guard failure, execGatedCreate) | 839 |
| `%s: %w` where `%s` is the step label (exec failure, execGatedCreate) | 846 |
| `%s: %w` (guard failure, execGatedMutation) | 873 |
| `%s: %w` (exec failure, execGatedMutation) | 876 |
| `%s: probe: %w` | 893 |
| `ensureIssueRanks: query unranked: %w` | 1005 |
| `ensureIssueRanks: scan: %w` | 1012 |
| `ensureIssueRanks: rows: %w` | 1017 |
| `ensureIssueRanks: %w` (guard) | 1023 |
| `ensureIssueRanks: begin tx: %w` | 1035 |
| `ensureIssueRanks: read max existing rank: %w` | 1048 |
| `ensureIssueRanks: prepare: %w` | 1063 |
| `ensureIssueRanks: update %s: %w` | 1068 |
| `ensureIssueRanks: commit tx: %w` | 1073 |
| `reset priorities to normal: %w` (guard) | 1097 |
| `reset priorities to normal: %w` (UPDATE) | 1100 |
| `drop priority check %s: %w` | 1104 |
| `add priority check: %w` | 1108 |
| `query issue check constraints: %w` | 1123, 1185 |
| `scan issue check constraint: %w` | 1130, 1191 |
| `iterate issue check constraints: %w` | 1137, 1200 |
| `ensure status constraint: %w` (guard) | 1162 |
| `drop status check %s: %w` | 1166 |
| `add canonical status check: %w` | 1170 |

The step labels that flow into the `%s: %w` forms above:
`create <target>`, `add column <table>.<column>`,
`relax column <table>.<column> to nullable`,
`drop fabricated goose_db_version (legacy workspace carried lying bookkeeping)`,
`rename issue_events.assignee to actor`,
`drop legacy issue_history table`,
`drop topic default to match baseline shape`,
`rename prompt column to agent_prompt`,
plus the seven `ensureUnifiedStatusSchema` contexts
and `backfill legacy issue topics`.

Adjacent, from `internal/store/migration_runner.go`:

| Text | Line |
|---|---|
| `post-reconcile workspace shape still differs from baseline (remaining gaps: %s); reconcile cannot bring this workspace to v1 — the shape is structurally beyond what pre-goose reconcile can recover` | 442-448 |
| `probe columns of %q: %w` / `read columns of %q: %w` | 1972, 1977 |
| `probe table %q: %w` | 1373 |
| `read baseline migration %q: %w` | 1399 |
| `baseline migration %q defines no tables` | 1403 |
| `ensure migration_quarantine table: %w` | 684, 688 |
| `ensure migration_quarantine table: count rows in stale-shape table: %w` | 726 |
| `migration_quarantine has a non-canonical shape (columns: %s) and %d row(s) of history; refusing to recreate automatically — this needs manual triage, not self-heal` | 734-738 |
| `migration v%d %q is recorded as applied, but its registered content is missing from this workspace's live schema: %s\n\nthis usually means the version number was reused for different historical content after this workspace last migrated — the recorded applied version does not reflect what actually ran here` | 207-212 |

And from `internal/store/downgrade.go`:
`downgrade: workspace is not goose-managed (no goose_db_version table); run Open first to adopt or initialize`.

---

## 7. Derived-from-Go schema literals

Three CHECK clause fragments are generated in Go from the sealed model
vocabularies rather than hand-written:

- `priorityCheckClause = fmt.Sprintf("priority >= %d AND priority <= %d", model.PriorityNormal, model.PriorityUrgent)` (`internal/store/schema_reconcile.go`), with `PriorityNormal = 0`, `PriorityUrgent = 1` (`internal/model/priority.go`).
- `issueTypeCheckClause = "issue_type IN (" + quoted(model.IssueTypes()) + ")"` (`internal/store/schema_reconcile.go`), where `IssueTypes()` returns `task, feature, bug, chore, epic` in that order (`internal/model/issue_type.go`).
- `containerTypeMembership = "issue_type IN (" + quoted(model.ContainerTypes()) + ")"` (`internal/store/schema_reconcile.go`), where `ContainerTypes()` is the `IsContainer()` subset — only `epic` (`internal/model/issue_type.go`).
- `canonicalStatusCheckClause` composes the container list twice (`internal/store/schema_reconcile.go`).
- `quotedIssueTypeList` renders `'a','b','c'` with no spaces (`internal/store/schema_reconcile.go`).

---

## 8. What the tests pin about the schema — exact assertions

### `internal/store/schema_drift_test.go`

- **`TestSchemaSnapshotMatchesConvergedSchema`**: opens a fresh workspace, dumps `SHOW CREATE TABLE` for every table in `information_schema.tables WHERE table_schema = DATABASE()` except `goose_db_version`, sorted, each terminated with `;`, joined by `\n\n`, prefixed with the header constant and `\n\n`, suffixed `\n`, and byte-compares against `schema_snapshot.sql`. The header text itself is part of the compared document, so stripping the warning is drift. `-update-schema-snapshot` rewrites the file at mode `0o644`. No normalization is applied to the DDL — a Dolt formatting change is treated as real drift.
- **`TestConvergedSchemaDumpIsDeterministic`**: two independently-migrated fresh workspaces must serialize byte-identically.
- **`TestConvergedSchemaDumpIncludesUnexpectedTables`**: creates `leftover_legacy (id VARCHAR(191) PRIMARY KEY)` and asserts the dump string contains `leftover_legacy` — i.e. the canary enumerates from the live DB, not a fixed list.

### `internal/store/migrations/baseline_frozen_test.go`

- **`TestBaselineFileIsFrozen`**: SHA-256 of `00001_baseline.sql` must equal `e86c1aa36ebe70ddbaa2b18f18ee310c33dfce1f07fb3c2811a1d76385ad1fbb`.

### `internal/store/baseline_schema_test.go`

- **`TestBaselineSchemaParsesEmbeddedMigration`**: the parsed baseline is exactly seven tables with exactly the column lists reproduced in §3; table count must match and each table's sorted column list must match exactly.
- **`TestOpenForwardMigratesPreConvergedColumnShape`**: after `ALTER TABLE issues DROP COLUMN topic` + revert-to-baseline + drop goose log, reopening must succeed, `verifyBaselineShape` must report zero missing, `recordedMigrationVersion` must equal HEAD, and the seeded issue must still be findable with its title intact.

### `internal/store/schema_reconcile_test.go`

Shared harness: `hijackToPreGoose` runs the post-baseline migrations' Down
sections via `provider.DownTo(ctx, baselineVersion)` then `DROP TABLE
goose_db_version` and commits. `assertReachedBaseline` asserts
`Open` succeeds, `verifyBaselineShape` returns zero missing, and
`recordedMigrationVersion() == headVersion(t)`.

- **`TestReconcileAddsMissingIssueEventsTables`**: with `issue_event_changes`, `issue_events` dropped and `issues.agent_prompt` dropped, Open converges and the seeded row survives with its title.
- **`TestReconcileRenamesPromptToAgentPrompt`**: after renaming `agent_prompt` back to `` `prompt` ``, the reconcile renames it forward and the stored prompt body `"the historical prompt body"` survives.
- **`TestReconcileNormalizesLegacyStatusValues`**: rows inserted with `todo`/`in-progress`/`done` come out as `open`/`in_progress`/`closed` and all three rows survive.
- **`TestReconcileNullsEpicStatus`**: an epic row with `status='open'` has `status IS NULL` in the column after reconcile (queried directly), and its title survives.
- **`TestReconcileBackfillsTopicDefault`**: a row inserted with `topic=''` reads back `topic == "misc"`.
- **`TestReconcileResetsLegacyPriorities`**: with the legacy `CHECK (priority >= 0 AND priority <= 4)` installed and a `priority=3` row, after reconcile the row's priority is `0`.
- **`TestReconcileDropsLegacyIssueHistory`**: a partial-shape `issue_history (id VARCHAR(191) PRIMARY KEY, issue_id VARCHAR(191) NOT NULL)` is dropped; `tableExists("issue_history")` is false afterwards; the seeded issue survives.
- **`TestStatusTransitionPredicate`**: `emits(WhenChanged{FieldA: "from", FieldB: "to"}, ...)` over five cases — null→null false; open→open false; null→open true; open→null true; open→closed true.
- **`TestCanonicalEventCanonicalization`**: action NULL→nil, `"   "`→nil, `"  start  "`→`"start"`; reason NULL→`""`, `"  began work  "`→`"began work"`; actor NULL→`"unknown"`, `"   "`→`"unknown"`, `"  alice  "`→`"alice"`.
- **`TestCanonicalLegacyStatus`**: null→null; `open`/`in_progress`/`closed` pass through; `in-progress`→`in_progress`; `todo`→`open`; `done`→`closed`; `weird`→`open`.
- **`TestReconcileTranslatesLegacyIssueHistoryToEvents`**: eight canonical-shape `issue_history` rows produce exactly eight `issue_events` rows with the mapped `action`/`reason`/`actor`/`issue_id`; `created_by`→`actor`; empty-string and NULL actions both land as SQL NULL; whitespace is trimmed. Exactly three `issue_event_changes` rows are produced — `hist-start {status, open, in_progress}`, `hist-close {status, in_progress, closed}`, `hist-legacy-transition {status, open, closed}` (raw `todo`→`done` normalized) — and the five non-transition rows produce none.
- **`TestReconcileTranslateSkipsOrphanedHistoryRows`**: a history row whose `issue_id` does not exist produces zero events; the valid row produces exactly one.
- **`TestReconcileTranslateRunsAfterActorRename`**: with `issue_events` reshaped to the pre-rename `assignee TEXT NOT NULL` layout, translation still lands and `actor == "alice"`.
- **`TestReconcileTranslateIsIdempotentWithExistingEvents`**: a pre-existing `issue_events` row with a colliding id keeps its own `action`/`reason`/`actor` values, is not duplicated, and gains no change row; a genuinely-new row does get its event and its `{status, open, in_progress}` change row.
- **`TestReconcileRecoversFromFabricatedGooseRows`**: with `issue_history` present and `goose_db_version` carrying three fabricated rows at a single tstamp (versions `0`, `1`, and HEAD+1), Open drops `issue_history`, leaves zero rows with `version_id > HEAD`, and preserves the seeded issue.
- **`TestReconcileIsIdempotent`**: a workspace already at v1 converges with the seeded issue untouched.
- **`TestReconcileCreatedTablesMatchBaselineConstraintNames`**: after dropping every canonical table except `meta` and forcing adoption, `information_schema.table_constraints` must contain CHECK constraints named exactly `issues_status_check`, `issues_priority_check`, `issues_type_check`, `relations_type_check`.
- **`TestReconcileTopicHasNoDefault`**: after reconcile re-adds `issues.topic`, `information_schema.columns.column_default` for it must be NULL.
- **`TestReconcileRankBackfillCoexistsWithExistingRanks`**: with one already-ranked row and one `item_rank=''` row, both end non-empty and distinct.
- **`TestPostReconcileBaselineVerificationCatchesNonIssuesGaps`**: dropping `relations.created_by` makes Open fail with an error containing the literal `"relations.created_by"`, and `goose_db_version` must **not** exist afterwards.
- **`TestReconcileErrorMessageIsActionable`**: against `CREATE TABLE issues (id VARCHAR(191) PRIMARY KEY)`, Open's error must be a `SchemaConvergenceError` at step `reconcile_prerequisites_missing` and must contain `"status"` and `"not a known historical shape"`, and must **not** contain `"restore it from a snapshot or recreate"`.
- **`TestDerivedTypeCheckClausesMatchHistoricalLiterals`** pins the generated clause text byte-for-byte:
  - `issueTypeCheckClause == "issue_type IN ('task','feature','bug','chore','epic')"`
  - `containerTypeMembership == "issue_type IN ('epic')"`
  - `canonicalStatusCheckClause == "(issue_type IN ('epic') AND status IS NULL) OR (issue_type NOT IN ('epic') AND status IS NOT NULL AND status IN ('open','in_progress','closed'))"`
  - `priorityCheckClause == "priority >= 0 AND priority <= 1"`

---

## 9. Down-migration schema effects (for completeness)

- v2 Down: `ALTER TABLE issues DROP COLUMN lane` (`00002_add_lane.sql`).
- v3 Down: `ALTER TABLE issues DROP CONSTRAINT issues_resolution_check` then `DROP COLUMN resolution` (`00003_add_resolution.sql`).
- v4 Down: `INSERT IGNORE INTO relations(src_id, dst_id, type, created_at, created_by)` re-materializing one `related-to` edge per non-NULL `redirect_target` with `LEAST/GREATEST` ordering, `created_at = COALESCE(closed_at, updated_at)`, `created_by = 'unknown'` (`00004_add_redirect_target.sql`); then `DROP CONSTRAINT issues_redirect_target_check` and `DROP COLUMN redirect_target`.
- v5 Down: `ALTER TABLE issue_events DROP COLUMN stream_id` then `DROP COLUMN workspace_id` (`00005_add_event_attribution.sql`).
- v9 Down: `DROP TABLE purges` (`00009_purges.sql`); it first stashes every `purges` row into `schema_stash`, and the next Up's replay (`migrations.Restores`) inserts each back.
- v10 Down: `SELECT 1;` (`00010_history_can_be_re_rooted.sql`); the LOSS CONTRACT comment: the `producer_binary_version` row the Up deleted is not restored.
- v11 Down: `DROP TABLE plan_reviews` then `ALTER TABLE issues DROP COLUMN work_plan` (`00011_plans_and_plan_reviews.sql`); it first stashes every `work_plan` and every `plan_reviews` row into `schema_stash`, and the next Up's replay (`migrations.Restores`) writes each plan back and inserts each review whose issue still exists.
- v13 Down (`00013_statuses_are_named.sql`): first stashes (`namedStatuses`, `internal/store/migrations/stash.go`) every non-epic ticket's `status_name` other than `open` and `closed` (a NULL included), and every `status` change row naming `in_progress` or a phase that is not on a `move` event, so the next Up's replay (`migrations.Restores`) writes them back over what that Up rederives. Then drops `issues_status_name_check` and `idx_issues_status_name_priority`; turns `move` events back into `phase` events (their `status` change into a `phase` change); folds every phase in a `status` change onto `in_progress`; folds each ticket's status onto `open`/`in_progress`/`closed` — no status → `open`, a close time → `closed`, a default-set phase → `in_progress`, any other name by its newest `start`/`done`/`close`/`reopen` event (`start` → `in_progress`, `done` or `close` → `closed`, otherwise `open`); renames `status_name` back to `status`; drops every `issues` CHECK and re-adds the baseline's five in their order, `issues_status_check` first; recreates `idx_issues_status_priority`.
- v1 Down: `DROP TABLE IF EXISTS` for `issue_event_changes`, `issue_events`, `labels`, `comments`, `relations`, `issues`, `meta` — in that FK-safe order (`00001_baseline.sql`).

v13 Up (`00013_statuses_are_named.sql`) changes the `issues` schema and rewrites
status data and history, in order: drops the status CHECK, found by a
`check_clause LIKE '%status%'` over `information_schema` (none, or more than
one, fails the PREPARE and the migration); drops `idx_issues_status_priority`;
renames `issues.status` to `status_name` (a rename, so the column keeps its
place). It then places every non-epic ticket in `in_progress` at the phase of
the newest event in its history that set one — a `status` change to
`in_progress` set `plan`, a `phase` event's `phase` change set the phase it
names (one outside `plan`, `impl`, `review`, `merge` reads as `plan`) — with
none, `plan`. Newest is `model.EventOrdering`: each event's key is its instant
in UTC with the fraction padded to nine digits, then its id, so offset and
trimmed RFC3339Nano spellings sort as instants; the newest setter is picked
through grouped CTEs joined back by that key, one single-table `UPDATE` per
phase, then `plan` for the rest. History: a `status` change from `in_progress`
takes the phase in force strictly before its event (else `plan`) as
`from_value`; a `status` change to `in_progress` gets `to_value = 'plan'`; a
`phase` event's `phase` change becomes a `status` change and its action
`move`. Finally it adds `issues_status_name_check` (an epic holds no status)
and `idx_issues_status_name_priority`. It sets no `meta.min_writer_schema`: a
released lit checks every baseline column is present before it touches a
store, and `issues.status` is gone, so it refuses the store.
`(*model.Export).upgradeNamedStatuses` (`internal/model/status_upgrade.go`)
states the same carry for an export decoded in Go.

v4 Up also performs data mutations that change `relations` content: a backfill
`UPDATE issues SET redirect_target = (...)` for rows with
`resolution IN ('duplicate','superseded')` and exactly one incident
`related-to` edge (`00004_add_redirect_target.sql`), followed by
`DELETE r FROM relations r JOIN issues i ON i.redirect_target IS NOT NULL ...
WHERE r.type = 'related-to'`.


---

## The shapemap mechanism

Package `store`. Files: `internal/store/shapemap.go`, `internal/store/shapemap_json.go`, `internal/store/shapemap_known.go`. Tests: `shapemap_test.go`, `shapemap_json_test.go`, `shapemap_fanout_test.go`.

### 1. What a "shape" is: every type and field

#### 1.1 Input data type (defined outside the slice, consumed by it)

`RawDump` — `internal/store/rawdump.go`:
- `WorkspaceID string` json:`workspace_id` (rawdump.go)
- `DoltHead string` json:`dolt_head` (rawdump.go)
- `Tables []RawTable` json:`tables` (rawdump.go)

`RawTable` — `internal/store/rawdump.go`:
- `Name string` json:`name` (rawdump.go)
- `Columns []string` json:`columns` — catalog order (rawdump.go)
- `Rows [][]any` json:`rows` — positional cells; always non-nil, `[]` for an empty table (rawdump.go, initialized at rawdump.go)

Cell Go types as produced by `dumpTable`: driver `[]byte` is normalized to `string` (`internal/store/rawdump.go`); SQL NULL scans as `nil` (rawdump.go comment, scan at rawdump.go).

#### 1.2 Mapping types (shapemap.go)

`ShapeMapping` — shapemap.go:
- `Tables []TableMapping` (shapemap.go)

`TableMapping` — shapemap.go:
- `Table string` (shapemap.go)
- `Emitters []Emitter` (shapemap.go)
- `Drops map[string]Dropped` — keyed by column name (shapemap.go)

`Emitter` — shapemap.go:
- `Collection collection` (shapemap.go)
- `Fields map[string]FieldSource` — keyed by domain field name (shapemap.go)
- `When EmitCondition` (shapemap.go)

`FieldSource interface{ isFieldSource() }` — sealed, package-private method (shapemap.go). Exactly two implementations:
- `FromColumn{ Column string; Transform Transform }` (shapemap.go); `func (FromColumn) isFieldSource() {}` (shapemap.go)
- `Constant{ Value any }` (shapemap.go); `func (Constant) isFieldSource() {}` (shapemap.go)

`EmitCondition interface{ isEmitCondition() }` — sealed (shapemap.go). Exactly two implementations:
- `Always struct{}` (shapemap.go); `func (Always) isEmitCondition() {}` (shapemap.go)
- `WhenChanged{ FieldA string; FieldB string }` (shapemap.go); `func (WhenChanged) isEmitCondition() {}` (shapemap.go)

`Dropped` — shapemap.go:
- `Provenance DropProvenance` (shapemap.go)
- `Reason string` (shapemap.go)

`DropProvenance string` (shapemap.go) with exactly two constants:

| Constant | Literal |
|---|---|
| `DropIntended` | `"intended"` (shapemap.go) |
| `DropUnexplained` | `"unexplained"` (shapemap.go) |

`Transform string` (shapemap.go) with exactly six constants:

| Constant | Literal | shapemap.go line |
|---|---|---|
| `TransformIdentity` | `"identity"` | 152 |
| `TransformLegacyStatus` | `"legacy_status_value"` | 153 |
| `TransformTimestamp` | `"timestamp"` | 154 |
| `TransformEventAction` | `"event_action"` | 159 |
| `TransformEventReason` | `"event_reason"` | 160 |
| `TransformEventActor` | `"event_actor"` | 161 |

`TargetKey string` — the string `"<collection>.<field>"` (shapemap.go).

`collection string` (shapemap.go) with five constants, the collections the lifeboat names by hand: issues, relations and labels, which are not record collections, and the event tables the legacy `issue_history` fan-out writes. Every other collection is a declared record collection's, named by its shape's `Collection` (`recordTables`, over `lifeboatRecords = model.Declared()`):

| Constant | Literal | line |
|---|---|---|
| `collIssues` | `"issues"` | 174 |
| `collRelations` | `"relations"` | 175 |
| `collLabels` | `"labels"` | 176 |
| `collEvents` | `"events"` | 177 |
| `collEventChanges` | `"event_changes"` | 178 |

`targetField` (unexported) — shapemap.go:
- `coll collection`, `field string`, `canonical Transform`, `admits map[Transform]bool`, `optional bool`

Package constants `required = false`, `optional = true` (shapemap.go).

`ColumnRef` — shapemap_known.go: `Table string`, `Column string`; `func (c ColumnRef) String() string { return c.Table + "." + c.Column }` (shapemap_known.go).

### 2. The target registry (the closed set of legal mapping targets)

Built once at package init by `buildTargetRegistry()` into `var targetRegistry map[TargetKey]targetField` (shapemap.go). Key is `string(collection)+"."+field` (shapemap.go).

Helper `add(c, canonical, opt, fields...)` sets `admits = {canonical: true}` only (shapemap.go). Helper `addMulti(c, canonical, extra, opt, field)` sets `admits = {canonical} ∪ extra` (shapemap.go).

Complete registry (57 entries; the `add(...)` variadic lines register several fields each):

| TargetKey | collection | field | canonical | admits | optional |
|---|---|---|---|---|---|
| `issues.id` | issues | id | identity | {identity} | required |
| `issues.title` | issues | title | identity | {identity} | required |
| `issues.description` | issues | description | identity | {identity} | required |
| `issues.priority` | issues | priority | identity | {identity} | required |
| `issues.issue_type` | issues | issue_type | identity | {identity} | required |
| `issues.prompt` | issues | prompt | identity | {identity} | optional |
| `issues.plan` | issues | plan | identity | {identity} | optional |
| `issues.assignee` | issues | assignee | identity | {identity} | optional |
| `issues.topic` | issues | topic | identity | {identity} | optional |
| `issues.rank` | issues | rank | identity | {identity} | optional |
| `issues.lane` | issues | lane | identity | {identity} | optional |
| `issues.resolution` | issues | resolution | identity | {identity} | optional |
| `issues.redirect_target` | issues | redirect_target | identity | {identity} | optional |
| `issues.follows_up` | issues | follows_up | identity | {identity} | optional |
| `issues.created_at` | issues | created_at | timestamp | {timestamp} | required |
| `issues.updated_at` | issues | updated_at | timestamp | {timestamp} | required |
| `issues.closed_at` | issues | closed_at | timestamp | {timestamp} | required |
| `issues.archived_at` | issues | archived_at | timestamp | {timestamp} | optional |
| `issues.deleted_at` | issues | deleted_at | timestamp | {timestamp} | optional |
| `issues.status` | issues | status | legacy_status_value | {legacy_status_value} | required |
| `relations.src_id` | relations | src_id | identity | {identity} | required |
| `relations.dst_id` | relations | dst_id | identity | {identity} | required |
| `relations.type` | relations | type | identity | {identity} | required |
| `relations.created_by` | relations | created_by | identity | {identity} | required |
| `relations.created_at` | relations | created_at | timestamp | {timestamp} | required |
| `comments.id` | comments | id | identity | {identity} | required |
| `comments.issue_id` | comments | issue_id | identity | {identity} | required |
| `comments.body` | comments | body | identity | {identity} | required |
| `comments.created_by` | comments | created_by | identity | {identity} | required |
| `comments.created_at` | comments | created_at | timestamp | {timestamp} | required |
| `labels.issue_id` | labels | issue_id | identity | {identity} | required |
| `labels.name` | labels | name | identity | {identity} | required |
| `labels.created_by` | labels | created_by | identity | {identity} | required |
| `labels.created_at` | labels | created_at | timestamp | {timestamp} | required |
| `events.id` | events | id | identity | {identity} | required |
| `events.issue_id` | events | issue_id | identity | {identity} | required |
| `events.action` | events | action | identity | {identity, event_action} | optional |
| `events.reason` | events | reason | identity | {identity, event_reason} | required |
| `events.actor` | events | actor | identity | {identity, event_actor} | required |
| `events.created_at` | events | created_at | timestamp | {timestamp} | required |
| `events.stream` | events | stream | identity | {identity} | optional |
| `events.workspace` | events | workspace | identity | {identity} | optional |
| `event_changes.event_id` | event_changes | event_id | identity | {identity} | required |
| `event_changes.field` | event_changes | field | identity | {identity} | required |
| `event_changes.from` | event_changes | from | identity | {identity, legacy_status_value} | optional |
| `event_changes.to` | event_changes | to | identity | {identity, legacy_status_value} | optional |
| `purges.issue_id` | purges | issue_id | identity | {identity} | required |
| `purges.purged_by` | purges | purged_by | identity | {identity} | required |
| `purges.issue_created_at` | purges | issue_created_at | timestamp | {timestamp} | required |
| `purges.purged_at` | purges | purged_at | timestamp | {timestamp} | required |
| `plan_reviews.id` | plan_reviews | id | identity | {identity} | required |
| `plan_reviews.issue_id` | plan_reviews | issue_id | identity | {identity} | required |
| `plan_reviews.plan_digest` | plan_reviews | plan_digest | identity | {identity} | required |
| `plan_reviews.verdict` | plan_reviews | verdict | identity | {identity} | required |
| `plan_reviews.laws` | plan_reviews | laws | identity | {identity} | required |
| `plan_reviews.created_by` | plan_reviews | created_by | identity | {identity} | required |
| `plan_reviews.created_at` | plan_reviews | created_at | timestamp | {timestamp} | required |


`knownCollections map[collection]bool` is derived from `targetRegistry` values' `coll` (shapemap.go), i.e. exactly the eight collections the registry above names.

Per-collection required-field sets (what `emitterProblems` enforces at shapemap.go):
- issues: id, title, description, priority, issue_type, created_at, updated_at, closed_at, status
- relations: src_id, dst_id, type, created_by, created_at
- comments: id, issue_id, body, created_by, created_at
- labels: issue_id, name, created_by, created_at
- events: id, issue_id, reason, actor, created_at
- event_changes: event_id, field
- purges: issue_id, purged_by, issue_created_at, purged_at
- plan_reviews: id, issue_id, plan_digest, verdict, laws, created_by, created_at

### 3. The KNOWN shapes registry (shapemap_known.go)

#### 3.1 `knownSourceColumns` — source column name → TargetKey, verbatim

`var knownSourceColumns = map[string]map[string]TargetKey` (shapemap_known.go). The transform is NOT stored here; it is the target's `canonical` transform read from `targetRegistry` (shapemap_known.go).

Table `"issues"` (shapemap_known.go):

| source column | TargetKey | line | note in source |
|---|---|---|---|
| `id` | `issues.id` | 162 | |
| `title` | `issues.title` | 163 | |
| `description` | `issues.description` | 164 | |
| `agent_prompt` | `issues.prompt` | 165 | `// v1 name` |
| `prompt` | `issues.prompt` | 166 | `// pre-goose, pre-rename` |
| `status` | `issues.status` | 167 | |
| `priority` | `issues.priority` | 168 | |
| `issue_type` | `issues.issue_type` | 169 | |
| `topic` | `issues.topic` | 170 | |
| `assignee` | `issues.assignee` | 171 | |
| `created_at` | `issues.created_at` | 172 | |
| `updated_at` | `issues.updated_at` | 173 | |
| `closed_at` | `issues.closed_at` | 174 | |
| `resolution` | `issues.resolution` | 175 | |
| `redirect_target` | `issues.redirect_target` | 176 | |
| `archived_at` | `issues.archived_at` | 177 | |
| `deleted_at` | `issues.deleted_at` | 178 | |
| `item_rank` | `issues.rank` | 179 | `// v1 name` |
| `lane` | `issues.lane` | 180 | |
| `work_plan` | `issues.plan` | shapemap_known.go | |

Table `"relations"`: `src_id`→`relations.src_id`, `dst_id`→`relations.dst_id`, `type`→`relations.type`, `created_at`→`relations.created_at`, `created_by`→`relations.created_by`.

Table `"comments"`: `id`→`comments.id`, `issue_id`→`comments.issue_id`, `body`→`comments.body`, `created_at`→`comments.created_at`, `created_by`→`comments.created_by`.

Table `"labels"`: `issue_id`→`labels.issue_id`, `label`→`labels.name`, `created_at`→`labels.created_at`, `created_by`→`labels.created_by`. (Note the source name `label` → domain field `name`.)

Table `"issue_events"`:

| source column | TargetKey | line |
|---|---|---|
| `id` | `events.id` | 203 |
| `issue_id` | `events.issue_id` | 204 |
| `action` | `events.action` | 205 |
| `reason` | `events.reason` | 206 |
| `actor` | `events.actor` (`// v1 name`) | 207 |
| `assignee` | `events.actor` (`// pre-goose, pre-rename`) | 208 |
| `created_at` | `events.created_at` | 209 |
| `stream_id` | `events.stream` | 210 |
| `workspace_id` | `events.workspace` | 211 |

Table `"issue_event_changes"`: `event_id`→`event_changes.event_id`, `field`→`event_changes.field`, `from_value`→`event_changes.from`, `to_value`→`event_changes.to`.

Table `"purges"`: `issue_id`→`purges.issue_id`, `issue_created_at`→`purges.issue_created_at`, `purged_at`→`purges.purged_at`, `purged_by`→`purges.purged_by` (shapemap_known.go).

Table `"plan_reviews"`: `id`→`plan_reviews.id`, `issue_id`→`plan_reviews.issue_id`, `plan_digest`→`plan_reviews.plan_digest`, `verdict`→`plan_reviews.verdict`, `laws`→`plan_reviews.laws`, `created_at`→`plan_reviews.created_at`, `created_by`→`plan_reviews.created_by` (shapemap_known.go).

`issue_history` is deliberately absent from this map (shapemap_known.go); it is handled by `issueHistoryFanOut`.

Because `simpleEmitter` reads `tf.canonical`, the effective transform per recognized column is: `timestamp` for `created_at`/`updated_at`/`closed_at`/`archived_at`/`deleted_at` (all tables) and `purges.issue_created_at`/`purges.purged_at`, `legacy_status_value` for `issues.status`, `identity` for everything else — including `issue_events.action/reason/actor`, whose canonical is `identity` (shapemap.go).

#### 3.2 `bookkeepingTables` — table name → drop reason, verbatim

`var bookkeepingTables = map[string]string` (shapemap_known.go):

| table | reason string |
|---|---|
| `goose_db_version` | `"goose migration registry — schema bookkeeping, no domain field"` |
| `migration_quarantine` | `"migration quarantine ledger — schema bookkeeping, no domain field"` |
| `meta` | `"schema metadata table — no domain field"` |

#### 3.3 `legacyIssueHistoryColumns` (the fan-out gate, defined in schema_reconcile.go)

`[]string{"id", "issue_id", "action", "reason", "from_status", "to_status", "created_at", "created_by"}`.

#### 3.4 `migrationDroppedCols` — scanned from the embedded migration corpus

`var migrationDroppedCols = scanMigrationDrops()` (shapemap_known.go). `scanMigrationDrops` reads every migration of `migrations.Embedded()`, panicking on its error (shapemap_known.go), takes `gooseUpSection(string(data))` of each file (shapemap_known.go), runs `parseDroppedColumns` on it, and maps each `ColumnRef` to the migration **file name** (shapemap_known.go).

Regexes (shapemap_known.go):
- `alterTableRE = (?is)ALTER\s+TABLE\s+`?(\w+)`?([^;]*)` — group 1 = table, group 2 = statement body up to `;` or EOF.
- `dropColumnRE = (?is)DROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?`?(\w+)`?` — group 1 = column; matched repeatedly within one ALTER body, so multi-drop statements are fully captured (shapemap_known.go).

`gooseUpSection` (ddl_text.go): returns `migrations.UpSQL`, the lines after the Up annotation and before the Down annotation, recognized as goose's sqlparser recognizes them; a file with no Up annotation yields the empty text.

Current corpus content of this map: **empty**. Every `DROP COLUMN` in `internal/store/migrations/` occurs in a `-- +goose Down` section — `00002_add_lane.sql`, `00003_add_resolution.sql`, `00004_add_redirect_target.sql`, `00005_add_event_attribution.sql` — and `README.md` is not a `.sql` migration but is still read (the loop does not filter by extension, shapemap_known.go); its `ALTER TABLE issues DROP COLUMN priority_band;` lies outside any Up annotation, so `gooseUpSection` yields the empty text for it and it contributes nothing.

On `fs.ReadDir` or `ReadFile` failure, the package `panic`s: `"scan migration drops: read embedded registry: " + err.Error()` (shapemap_known.go) and `"scan migration drops: read " + entry.Name() + ": " + err.Error()` (shapemap_known.go).

### 4. Deterministic mapping: how a dump becomes a ShapeMapping

`DeterministicMap(dump RawDump) (ShapeMapping, bool)` — shapemap_known.go:
1. For each `dump.Tables` in order, call `mapTable(table)`; on `ok=false` return `(ShapeMapping{}, false)` immediately (shapemap_known.go).
2. Append each `TableMapping` in dump table order (shapemap_known.go).
3. Then `if Validate(dump, out) != nil { return ShapeMapping{}, false }` (shapemap_known.go). No error text escapes; the only signal is the bool.

`mapTable(table RawTable) (TableMapping, bool)` — shapemap_known.go, in this order:
1. If `table.Name` is a key of `bookkeepingTables` → `dropAllColumns(table), true`.
2. If `table.Name == "issue_history"` → `issueHistoryFanOut(table)`.
3. Else look up `knownSourceColumns[table.Name]`; absent → `(TableMapping{}, false)`.
4. Else `simpleEmitter(table, rules)`.

`simpleEmitter(table, rules)` — shapemap_known.go:
- Iterates `table.Columns` in order; any column not in `rules` returns `(TableMapping{}, false)` — the whole table (and via DeterministicMap, the whole dump) declines (72-74).
- `tf := targetRegistry[target]`; `coll = tf.coll` (reassigned per column — last column wins, but all rules for one table point at one collection); `fields[tf.field] = FromColumn{Column: col, Transform: tf.canonical}`.
- Returns one `TableMapping{Table: table.Name, Emitters: []Emitter{{Collection: coll, When: Always{}, Fields: fields}}}` with `Drops` nil (81-84).
- Two source columns aliasing the same target field (e.g. `prompt` and `agent_prompt`) collapse into one map entry; the loser column ends up referenced by nobody and Validate then fails on totality — the decline path pinned by `TestRejectsAmbiguousAlias` (shapemap_test.go).

`dropAllColumns(table)` — shapemap_known.go: for every column, `classifyDrop(table.Name, col)` and store `Dropped{Provenance, Reason}`; returns `TableMapping{Table, Drops}` with no emitters.

`classifyDrop(table, column) (DropProvenance, string)` — shapemap_known.go, in order:
1. `bookkeepingTables[table]` hit → `(DropIntended, <that table's reason string>)`.
2. `migrationDroppedCols[ColumnRef{table, column}]` hit → `(DropIntended, "removed by migration "+file)`.
3. Otherwise → `(DropUnexplained, "")`.

`issueHistoryFanOut(table)` — shapemap_known.go. See §7.

### 5. Validate: the algorithm and every error message

`Validate(dump RawDump, m ShapeMapping) error` — shapemap.go. Order of checks (first failure returns; only within the "problems" phase are faults aggregated):

**Step 0 — indexing.**
- `indexDumpTables(dump)` (shapemap.go): builds `map[string]RawTable`; a repeated table name returns
  `dump lists table %q more than once` (shapemap.go).
- `indexMapping(m)` (shapemap.go): builds `map[string]TableMapping`; a repeated `tm.Table` returns
  `mapping dispositions table %q more than once` (shapemap.go).

**Step 1 — totality** (shapemap.go). For every dump table, `referenced := referencedColumns(tm)` (the set of `FromColumn.Column` over all emitters of that table's mapping, shapemap.go). For each `col` of `table.Columns`, if it is neither referenced nor a key of `tm.Drops`, append `"<table>.<col>"` to `unaccounted`. A dump table with no mapping at all yields all its columns here. If non-empty: sort ascending, then return

```
mapping is not total: %d source column(s) unaccounted for: %s
```
with `%d` = count and `%s` = the sorted names joined by `", "` (shapemap.go).

**Step 2 — aggregated problems** (shapemap.go). Collected, sorted ascending, joined with `"; "`, returned as

```
mapping is malformed: %s
```
(shapemap.go).

Problem sources:

a) A mapping table absent from the dump (shapemap.go):
```
table %q: mapping references a table the dump does not have
```

b) Per dump table that has a mapping, `tableProblems(table, tm)` (shapemap.go):
- For each drop column not in the table's columns:
  `table %q: drop names column %q the dump does not have` (shapemap.go)
- For each drop column also referenced by an emitter:
  `table %q column %q is both mapped and dropped` (shapemap.go)
- For each drop whose `Provenance` is neither `DropIntended` nor `DropUnexplained`:
  `table %q column %q: unknown drop provenance %q` (shapemap.go)

c) Per emitter, `emitterProblems(tableName, cols, em)` (shapemap.go):
- Unknown collection (`!knownCollections[em.Collection]`) — reports and **returns early**, skipping all other emitter checks (shapemap.go):
  `table %q: emitter into unknown collection %q`
- For each `field → src` in `em.Fields`, key `= string(collection)+"."+field`; if not in `targetRegistry` (shapemap.go), and `continue`:
  `table %q: emitter into %q targets unknown field %q`
- `FromColumn` case (shapemap.go): if `s.Column` not among the dump table's columns:
  `table %q: %q.%q maps from column %q the dump does not have`
  ; if `!tf.admits[s.Transform]`:
  `table %q: %q.%q does not admit transform %q`
  (both can fire for the same field)
- `Constant` case (shapemap.go): if `tf.canonical != TransformIdentity`:
  `table %q: %q.%q is not a passthrough field; a constant cannot land here`
  ; if `s.Value` is not a `string`:
  `table %q: %q.%q constant must be a string, got %T`
- Default case (a third FieldSource implementation, unreachable from outside the package) (shapemap.go):
  `table %q: %q.%q has unknown field source %T`
- Required coverage (shapemap.go): for every registry entry whose `coll == em.Collection` and `!optional`, if `em.Fields[tf.field]` is absent:
  `table %q: emitter into %q does not cover required field %q` — the `%q` is the full **TargetKey** (e.g. `"comments.body"`), not the bare field name.
- `WhenChanged` condition (shapemap.go): for each of `FieldA`, `FieldB` not present in `em.Fields`:
  `table %q: emitter condition references field %q the emitter does not produce`
  (`Always` and any other condition value are unchecked.)

**Step 3 — row arity** (shapemap.go), iterating `dump.Tables` in order and rows by index; first mismatch returns:
```
table %q row %d has %d cells, want %d (one per column)
```
This runs after the totality and problem phases, so a shape fault masks an arity fault.

`tablesByName(m)` (shapemap.go) is the post-Validate, error-free index (last-wins on duplicates).

### 6. Apply: the fold, and per-SQL-type coercion

`Apply(dump RawDump, m ShapeMapping) (model.Export, error)` — shapemap.go:
1. Calls `Validate(dump, m)` itself; on error returns `model.Export{}, err` (shapemap.go).
2. `mapTables := tablesByName(m)`; `records := map[collection][]map[string]any{}` (shapemap.go).
3. Iterates `dump.Tables` in order → `colIndex := rowColumnIndex(table)` (name → positional index, shapemap.go) → each row in order → **each emitter of that table in mapping order**: `buildRecord`, then `if emits(em.When, rec)` append to `records[em.Collection]` (shapemap.go). Record order is therefore table order, then row order, then emitter order.
4. Any `buildRecord` error is wrapped: `table %q: %w` (shapemap.go).
5. `assembleExport(dump.WorkspaceID, records)` (shapemap.go). Note: `DoltHead` is not carried into the Export.

`buildRecord(em, tableName, colIndex, row)` — shapemap.go: for each field,
- `FromColumn` → `applyTransform(s.Transform, row[colIndex[s.Column]])`; error wrapped `column %q: %w` (shapemap.go). Combined with Apply's wrapper the surfaced text is e.g. `table "issues": column "created_at": invalid timestamp "not-a-timestamp"`.
- `Constant` → `rec[field] = s.Value` verbatim (shapemap.go).
- A third `FieldSource` type silently produces no entry (no default arm, shapemap.go).
- `tableName` parameter is unused in the body.

`emits(when, rec)` — shapemap.go:
- `WhenChanged` → `cellsDiffer(rec[FieldA], rec[FieldB])`.
- **Every other value, including `Always` and `nil`** → `true` (the `default` arm, shapemap.go).

`cellsDiffer(a, b any) bool` — shapemap.go:
- If exactly one of them is `nil` → `true`.
- If both `nil` → `false`.
- Else compare `cellString(a) != cellString(b)`.

#### 6.1 Transform semantics — `applyTransform(t Transform, cell any) (any, error)` (shapemap.go)

| Transform | NULL (`nil`) input | `string` input | other Go type input |
|---|---|---|---|
| `identity` | returns `nil` | returns the value unchanged | returns the value unchanged (shapemap.go) |
| `timestamp` | returns `nil, nil` (shapemap.go) | `parseTimestamp` → `time.Time`, or error `invalid timestamp %q` (shapemap.go) | error: `%s requires a string cell, got %T` with `%s` = `"timestamp"` (shapemap.go) |
| `legacy_status_value` | `cellNullString` → invalid → `canonicalLegacyStatus` keeps invalid → `nullableSQLString` → `nil` | canonicalized string (table below) | error `legacy_status_value: expected a string or NULL cell, got %T` (shapemap.go) |
| `event_action` | `canonicalEventAction(invalid)` → `nil` | `strings.TrimSpace`; empty after trim → `nil`; else trimmed string | error `event_action: expected a string or NULL cell, got %T` |
| `event_reason` | → `""` | `strings.TrimSpace(v)` | error `event_reason: expected a string or NULL cell, got %T` |
| `event_actor` | → `"unknown"` | `strings.TrimSpace`; empty after trim → `"unknown"`; else trimmed | error `event_actor: expected a string or NULL cell, got %T` |
| any other value | — | — | error `unknown transform %q` (shapemap.go) |

`cellNullString` (shapemap.go): `nil` → `sql.NullString{}`; `string` → `{Valid:true, String:v}`; anything else → error `expected a string or NULL cell, got %T`.

`parseTimestamp(s)` (shapemap.go): tries `time.RFC3339Nano` then `time.RFC3339`; on both failing returns `time.Time{}, fmt.Errorf("invalid timestamp %q", s)`.

`canonicalLegacyStatus` (schema_reconcile.go), exact-match switch:

| input | output |
|---|---|
| NULL | NULL |
| `"open"` | `"open"` |
| `"in_progress"` | `"in_progress"` |
| `"closed"` | `"closed"` |
| `"in-progress"` | `"in_progress"` |
| `"todo"` | `"open"` |
| `"done"` | `"closed"` |
| anything else (including `""`) | `"open"` |

`canonicalEventAction` (schema_reconcile.go) returns `any` — `nil` or trimmed string. `canonicalEventReason` returns `string`. `canonicalEventActor` returns `string`, fallback `"unknown"`. `nullableSQLString`: invalid → `nil`, valid → the string.

#### 6.2 Cell readers

`cellString(cell any) string` (shapemap.go): `nil` → `""`; `string` → itself; anything else → `fmt.Sprint(v)`. A missing map key yields `nil` → `""`.

`cellInt(cell any) int` (shapemap.go): `nil`→0; `int`/`int32`/`int64`/`uint64`/`float64` → converted via `int(v)` (float truncates); `string` → `strconv.Atoi(strings.TrimSpace(v))` with the error discarded (so unparseable → 0); any other type → 0.

`cellInstant(table, field string, rec map[string]any) (time.Time, error)` (shapemap.go): a NOT NULL timestamp field; `rec[field]` holding a `time.Time` → itself; anything else (missing, `nil`, a string) → `%s.%s holds no timestamp`.

`cellTimePtr(cell any) *time.Time` (shapemap.go): `time.Time` → pointer to it; anything else → `nil`.

#### 6.3 `assembleExport` — the exact model.Export produced

shapemap.go. Starts from:
```go
model.Export{Version: model.ExportVersion, WorkspaceID: workspaceID,
  Relations: []model.Relation{}, Labels: []model.Label{}}
```
(shapemap.go) — `Version` is `model.ExportVersion` (7); the record collections are set by their declarations' `Put` below, so all slices are non-nil.

- **Issues** (596-602): `buildIssue(rec, vocabulary)` per record into a row list (non-nil, possibly empty) that `SetIssues` turns into `Issues` at the end; error propagated as `model.Export{}, err`.
- **Relations** (603-611): `model.Relation{SrcID: cellString(rec["src_id"]), DstID: cellString(rec["dst_id"]), Type: model.RelationTypeFromStored(cellString(rec["type"])), CreatedAt: cellInstant("relations", "created_at", rec), CreatedBy: cellString(rec["created_by"])}` — the `type` value is read through `RelationTypeFromStored` (a pre-v8 `blocks` becomes `blocked-by`) and otherwise not validated.
- **Labels** (621-628): `model.Label{IssueID, Name: cellString(rec["name"]), CreatedAt: cellInstant("labels", "created_at", rec), CreatedBy}`.
- **Record collections** — comments, events with their event changes, purges, plan reviews, in declaration order (`lifeboatRecords.All()`, shapemap.go): each table's records become stored rows through `recordCells(table, records)`, an instant column holding `model.InstantCell(cellInstant(table, field, rec))`, a missing or NULL one refused, and every other column `model.TextCell(cellString(rec[field]))`, so a missing or NULL text field is the empty text (shapemap.go). `groupStored` grafts each nested record onto the main record its parent field names — **the last main record with a duplicate key receives them** (`records_sql.go`). If any nested record names no main record, `assembleExport` returns
  ```
  %s row references unknown %s %q
  ```
  with the nested table, its parent column and the parent value (shapemap.go). Otherwise the declaration's `Put` decodes the rows and sets the collection, sorted in the declaration's order (`internal/model/record_collections.go`):
  - **Comments**: `model.Comment{ID, IssueID, Body, CreatedAt, CreatedBy}` from `id`, `issue_id`, `body`, `created_at`, `created_by`.
  - **Events**: `model.IssueEvent{ID, IssueID, Action, Reason, Actor, CreatedAt}` from `id`, `issue_id`, `action`, `reason`, `actor`, `created_at`, with `Attribution: model.NewAttribution(stream, workspace)` and `Changes` the event's nested records (empty, non-nil when none).
  - **Event changes**: `model.FieldChange{Field, From, To}` from `field`, `from`, `to`. Note NULL `from`/`to` become `""` here even though the transform preserved NULL.
  - **Purges**: `model.Purge{IssueID, IssueCreatedAt, PurgedAt, PurgedBy}` from `issue_id`, `issue_created_at`, `purged_at`, `purged_by`. Pinned by `TestDeterministicMapCleanAhead` (`shapemap_test.go`): a purge record survives dump → map → apply → rebuilt store, with no count-conservation finding.
  - **Plan reviews**: `model.PlanReview{ID, IssueID, PlanDigest, Verdict, Laws, CreatedAt, CreatedBy}`, `Laws` through `splitLaws(laws)`; the verdict is raw-converted, not re-parsed.

`buildIssue(rec, vocabulary) (model.IssueRow, error)` — shapemap.go:
- `model.Issue{ID: cellString(rec["id"]), Title, Description, Prompt: cellString(rec["prompt"]), Plan: cellString(rec["plan"]), Lane: cellString(rec["lane"]), Priority: model.Priority(cellInt(rec["priority"])), IssueType: model.IssueType(cellString(rec["issue_type"])), Topic, Assignee, Rank: cellString(rec["rank"]), FollowsUp: cellString(rec["follows_up"]), CreatedAt: cellInstant("issues", "created_at", rec), UpdatedAt: cellInstant("issues", "updated_at", rec)}` (shapemap.go).
- `issue.SetRetention(model.RetentionFromTimestamps(cellTimePtr(rec["archived_at"]), cellTimePtr(rec["deleted_at"])))` (shapemap.go).
- A container returns `model.EpicRow(model.HydrateAllOf(issue, nil))` (shapemap.go).
- A leaf: `model.ParseStatusName(cellString(rec[vocabulary]))`, the cell of the dump's one status column (`statusVocabularyOf`, below); an empty or malformed cell → `issue %s: <vocabulary>: <parse error>`. Then `view := model.StatusView{Value: name, ClosedAt: cellTimePtr(rec["closed_at"])}`, and:
  - if `cellString(rec["resolution"]) != ""`, `view.Resolution = &model.Resolution(raw)`
  - if `cellString(rec["redirect_target"]) != ""`, `view.RedirectTarget = &raw`
- The leaf returns `model.LeafRow(issue, view)`, whose category the assembled export decides (shapemap.go).
- `statusVocabularyOf(dump)` parses which status column the dump's `issues` table holds: `status` (a store before statuses were named, as is every dump holding `issue_history`) or `status_name`. With no `issues` table the dump is placed by its history alone: `status` with `issue_history`, `status_name` without. Refused: both columns (`the dump's issues hold both status and status_name; a store holds one`), neither (`the dump's issues hold neither status nor status_name`), or `status_name` beside `issue_history` (`the dump's issues hold status_name beside issue_history, a table only a store from before statuses were named holds`). Pinned by `TestStatusVocabularyOfReadsTheDumpsAge`.
- `assembleExport`, after every collection is set: `export.SetIssues(rows, vocabulary == legacyStatuses)` — for a `status` dump it first carries the dump onto named statuses as an export of that age is (`upgradeNamedStatuses`, `internal/model/status_upgrade.go`); then it hydrates every leaf under the status set the dump's own config applies put in force, its error propagated (shapemap.go, `internal/model/model.go`). The shape mapping reads both `status` (`TransformLegacyStatus`) and `status_name` (`TransformIdentity`), each optional (`shapemap.go`).

### 7. Fan-out: `issue_history` → events + conditional event_changes

`issueHistoryFanOut(table RawTable) (TableMapping, bool)` — shapemap_known.go.

**Gate** (114-121): build the column set; for each of `legacyIssueHistoryColumns` (`id, issue_id, action, reason, from_status, to_status, created_at, created_by`), if missing → `(TableMapping{}, false)`. Presence-only: extra columns pass this gate but then fall out as unaccounted at Validate (comment at shapemap_known.go), so a strict superset makes `DeterministicMap` return `ok=false`.

**Expansion rule** — one `TableMapping{Table: "issue_history"}` with `Drops` nil and exactly two emitters (shapemap_known.go):

Emitter 1 — `Collection: collEvents`, `When: Always{}` (one record per row):

| domain field | source column | transform |
|---|---|---|
| `id` | `id` | `identity` |
| `issue_id` | `issue_id` | `identity` |
| `action` | `action` | `event_action` |
| `reason` | `reason` | `event_reason` |
| `actor` | **`created_by`** | `event_actor` |
| `created_at` | `created_at` | `timestamp` |

Emitter 2 — `Collection: collEventChanges`, `When: WhenChanged{FieldA: "from", FieldB: "to"}`:

| domain field | source | transform |
|---|---|---|
| `event_id` | column `id` | `identity` |
| `field` | `Constant{Value: "status"}` | — |
| `from` | column `from_status` | `legacy_status_value` |
| `to` | column `to_status` | `legacy_status_value` |

So each `issue_history` row yields exactly one event record, plus one change record iff the **post-canonicalization** `from`/`to` differ under `cellsDiffer` (NULL counted as distinct from any string; NULL vs NULL equal). Since both are canonicalized first, `"todo"`→`"done"` is a transition (`open`≠`closed`) while `"in-progress"`→`"in_progress"` is **not** (both canonicalize to `in_progress`). The `id` column is consumed by both emitters (events.id and event_changes.event_id), which is legal — totality only requires each column be referenced at least once.

The emitters do not cover `events.stream`/`events.workspace` (optional) so `Attribution` is built from two empty strings; `events.action` is optional but supplied.

#### What `shapemap_fanout_test.go` pins

`TestFanOutConservesIssueHistoryAgainstReconcile` (shapemap_fanout_test.go):
- Seeds a Dolt workspace, inserts 8 legacy `issue_history` rows with these `(id, action, reason, from_status, to_status, created_at, created_by)`:
  - `hist-start`, `"start"`, `"began work"`, `"open"`→`"in_progress"`, `2026-01-01T10:00:00Z`, `alice`
  - `hist-comment-null`, action `nil`, `"added context"`, `nil`→`nil`, `10:05:00Z`, `alice`
  - `hist-comment-empty`, action `""`, `"added more context"`, `nil`→`nil`, `10:06:00Z`, `alice`
  - `hist-close`, `"close"`, `"shipped"`, `"in_progress"`→`"closed"`, `11:00:00Z`, `bob`
  - `hist-same-status`, `"touch"`, `"no movement"`, `"closed"`→`"closed"`, `11:30:00Z`, `bob`
  - `hist-whitespace`, `"  start  "`, `"  padded reason  "`, `nil`→`nil`, `12:00:00Z`, `"  carol  "`
  - `hist-legacy-transition`, `"close"`, `"legacy close"`, `"todo"`→`"done"`, `12:30:00Z`, `carol` (inserted after dropping `issues_status_check`)
  - `hist-legacy-nontransition`, `"touch"`, `"spelling differs only"`, `"in-progress"`→`"in_progress"`, `12:45:00Z`, `carol`
- Dumps below the migration gate (`DumpRaw`), extracts only the `issue_history` table into a single-table `RawDump`, and asserts `DeterministicMap` accepts it.
- Applies, then compares against the oracle: the in-place forward migration's `translateIssueHistoryToEvents` output read via `store.Export`.
- Asserts the oracle produced exactly **8** events whose ids start with `hist-`, and `reflect.DeepEqual` of the two normalized maps.
- `normEvent` normalization compares `IssueID, Action, Reason, Actor, CreatedAt` (as `ev.CreatedAt.UTC().Format(time.RFC3339Nano)`) and `Changes` sorted by `(Field, From, To)`; event `ID` is the map key. Attribution is deliberately excluded.

### 8. JSON wire form (shapemap_json.go)

#### 8.1 Wire discriminator constants

`fieldSourceKind string` (shapemap_json.go): `sourceColumn = "column"`, `sourceConst = "const"`.
`whenKind string` (shapemap_json.go): `whenAlways = "always"`, `whenChanged = "changed"`.

#### 8.2 Wire structs — exact key names, types, omitempty

`fieldWire` (shapemap_json.go):
- `field` string (no omitempty)
- `source` string (`fieldSourceKind`; no omitempty)
- `column` string, `omitempty`
- `transform` string (`Transform`), `omitempty`
- `value` string, `omitempty`

`whenWire`: `kind` string (no omitempty), `fieldA` string `omitempty`, `fieldB` string `omitempty`.

`emitterWire`: `collection` string (no omitempty), `when` object (no omitempty), `fields` array of `fieldWire` (no omitempty → encodes as `null` when the emitter has no fields).

`dropWire`: `column` string, `provenance` string (`DropProvenance`, no omitempty), `reason` string `omitempty`.

`tableWire`: `table` string (no omitempty), `emitters` array `omitempty`, `drops` array `omitempty`.

`mappingWire`: `tables` array (no omitempty).

Concrete document shape:
```json
{"tables":[{"table":"issues",
  "emitters":[{"collection":"issues","when":{"kind":"always"},
    "fields":[{"field":"closed_at","source":"column","column":"closed_at","transform":"timestamp"},
              {"field":"field","source":"const","value":"status"}]}],
  "drops":[{"column":"obsolete","provenance":"unexplained","reason":"no target in baseline"}]}]}
```

#### 8.3 `MarshalJSON` — value receiver on `ShapeMapping` (shapemap_json.go)

- `wire.Tables` is `make([]tableWire, 0, len(m.Tables))`, so an empty mapping encodes as `{"tables":[]}`, never `null`.
- Per table: emitters encoded in slice order then sorted; drops enumerated from the map then sorted by `Column` ascending (shapemap_json.go).
- Tables sorted by `Table` ascending (shapemap_json.go).
- Emitters sorted by `emitterSortKey` (shapemap_json.go), which is `collection \0 when.kind \0 when.fieldA \0 when.fieldB` then, per already-name-sorted field, `\x01 field \0 source \0 column \0 transform \0 value` (shapemap_json.go).
- Fields within an emitter sorted by `Field` ascending (shapemap_json.go).
- `FromColumn` → `source:"column"`, `column`, `transform` (shapemap_json.go). `Constant` → `source:"const"`, `value`. A `Constant` whose `Value` is not a `string`:
  ```
  shapemapping: table %q field %q constant must be a string, got %T
  ```
  (shapemap_json.go). A third `FieldSource` type:
  ```
  shapemapping: table %q field %q has unencodable source %T
  ```
  (shapemap_json.go).
- `Always` → `{"kind":"always"}`; `WhenChanged` → `{"kind":"changed","fieldA":…,"fieldB":…}` (fieldA/fieldB omitted when empty). Any other `EmitCondition` — including a **nil** `When`:
  ```
  shapemapping: table %q emitter has unencodable condition %T
  ```
  (shapemap_json.go).

#### 8.4 `UnmarshalJSON` — pointer receiver (shapemap_json.go)

Rules, in order:
1. Decoder with `DisallowUnknownFields()` (shapemap_json.go); any unrecognized JSON key anywhere in the document is a decode error from `encoding/json` (message contains `unknown field`).
2. Trailing-data guard (shapemap_json.go): a second `dec.Decode` must yield `io.EOF`. If it returns `nil` (another value present):
   ```
   shapemapping: unexpected trailing data after the mapping document
   ```
   If it returns any other error (unparseable junk):
   ```
   shapemapping: malformed trailing data after the mapping document: %w
   ```
3. Duplicate table (shapemap_json.go):
   ```
   shapemapping: duplicate disposition for table %q
   ```
4. `tableFromWire`: `Drops` map is only allocated when `len(tw.Drops) > 0` (so a table with no drops decodes with `Drops == nil`); a repeated drop column:
   ```
   shapemapping: table %q drops column %q more than once
   ```
   Drop `provenance` and `reason` are copied verbatim with no validation here.
5. `emitterFromWire`: `Collection` is `collection(ew.Collection)` verbatim, unvalidated. Condition kind switch: `"always"` → `Always{}`, `"changed"` → `WhenChanged{FieldA, FieldB}`, anything else (including empty):
   ```
   shapemapping: table %q emitter has unknown condition kind %q (want %q or %q)
   ```
   with the last two `%q` rendering `always` and `changed` (shapemap_json.go).
6. Duplicate field within an emitter (shapemap_json.go):
   ```
   shapemapping: table %q emitter into %q assigns field %q more than once
   ```
7. Source kind switch (270-278): `"column"` → `FromColumn{Column: fw.Column, Transform: fw.Transform}` (transform string copied verbatim, unvalidated); `"const"` → `Constant{Value: fw.Value}` (always a Go `string`); anything else:
   ```
   shapemapping: table %q field %q has unknown source %q (want %q or %q)
   ```
   with the last two rendering `column` and `const`.
8. `m.Tables = tables` where `tables` is `make([]TableMapping, 0, len(wire.Tables))` — a `{"tables":[]}` document yields a non-nil empty slice.

Explicitly NOT checked at decode (documented at shapemap_json.go and observable in the code): totality, target resolution, transform admissibility, collection validity, required coverage, `WhenChanged` field existence, drop provenance validity. All of those are Validate's.

#### 8.5 What `shapemap_json_test.go` pins

- `TestShapeMappingJSONRoundTrip`: `Marshal → Unmarshal → Marshal` is byte-identical for a 6-table mapping plus a drop `{"obsolete": {Provenance: DropUnexplained, Reason: "no target in baseline"}}`.
- `TestShapeMappingJSONStableOrder`: two independent `Marshal` calls on the same mapping produce identical bytes.
- `TestShapeMappingJSONStableOrderMultiEmitter`: two emitters into `event_changes` sharing field names `event_id`/`field` but differing in source (`col("id")` vs `col("other")`, `Constant{"status"}` vs `Constant{"priority"}`) and condition (`Always{}` vs `WhenChanged{FieldA:"field", FieldB:"event_id"}`) encode identically regardless of in-memory order.
- `TestShapeMappingJSONRejectsUnknownSource`: input `{"tables":[{"table":"issues","emitters":[{"collection":"issues","when":{"kind":"always"},"fields":[{"field":"id","source":"transmute","column":"id"}]}]}]}` errors containing `unknown source`.
- `TestShapeMappingJSONRejectsUnknownConditionKind`: `"when":{"kind":"sometimes"}` errors containing `unknown condition kind`.
- `TestShapeMappingJSONRejectsDuplicateField`: two `{"field":"id"...}` entries error containing `more than once`.
- `TestShapeMappingJSONRejectsDuplicateTable`: `{"tables":[{"table":"issues","emitters":[]},{"table":"issues","emitters":[]}]}` errors containing `duplicate`.
- `TestShapeMappingJSONRejectsUnknownField`: `{"tables":[{"table":"issues","drops":[{"column":"x","prov":"unexplained"}]}]}` errors containing `unknown field`.
- `TestShapeMappingJSONRejectsTrailingData`: `{"tables":[]}{"tables":[]}` is rejected by `json.Unmarshal` and, when handed directly to `UnmarshalJSON`, errors containing `trailing data`; `{"tables":[]}@@@nonsense` errors containing both `trailing data` **and** `invalid character`.
- `TestDecodedMappingRecoversNovelAheadShape`: `DeterministicMap` must **decline** `novelAheadDump()` (an `issues` table whose `title` column is named `summary`, shapemap_json_test.go); the operator mapping (`aheadColumnMapping()`, mapping `title ← summary`) marshaled and re-decoded, then passed to `Recover(ctx, canonicalUnder(t), dump, staticMapper(mapping), 1)`, yields a `Reconciled` outcome whose candidate store is Doctor-clean, exports exactly 2 issues, and preserves titles `"Open task"` and `"Done task"`.

Note `aheadColumnMapping()` uses `identity` on `issue_events.action/reason/actor` and on `event_changes.from/to`, and `legacy_status_value` on `issues.status` — all within the registry's `admits` sets.

### 9. What `shapemap_test.go` pins

- `TestValidateRejectsIncompleteMapping`: dump `issues(id,title)` with an emitter mapping only `id` → error text contains both `title` and `unaccounted`.
- `TestValidateRejectsStaleAndMalformedKeys`, dump `issues(id)`, four sub-cases and the substring each error must contain:
  | case | mapping fault | required substring |
  |---|---|---|
  | source column the dump lacks | `title ← column "ghost"` | `does not have` |
  | unknown target field | field name `nope` | `unknown field` |
  | unknown collection | `Collection: "ghosts"` | `unknown collection` |
  | unknown drop provenance | `Drops{"id": {Provenance:"guessed", Reason:"x"}}` | `unknown drop provenance` |
- `TestRejectsAmbiguousAlias`: an `issues` table carrying **both** `prompt` and `agent_prompt` — `DeterministicMap` must return `ok=false`; and a hand-built mapping covering only `agent_prompt` must fail `Validate` with `unaccounted`.
- `TestDeterministicMapDeclinesThinNonIssuesTable`: complete `issues` + `comments(issue_id)` only → `DeterministicMap` declines; the equivalent hand-built mapping fails `Validate` with `does not cover required field`.
- `fullIssuesMapping` helper (173-179) routes through `simpleEmitter(table, knownSourceColumns["issues"])` and panics `"fullIssuesMapping: issues table not recognized"` if it declines.
- `TestDeterministicMapDeclinesThinRequiredTargets`: declines `issues` missing `id`/`title` (columns `description,status,priority,issue_type,closed_at,created_at,updated_at`) and `issue_events` missing `reason`/`actor` (columns `id,issue_id,action,created_at`).
- `TestValidateRejectsRowArityMismatch`: 9 columns, an 8-cell row → error contains `cells, want`.
- `TestClassifyDropDistinguishesProvenance`: `classifyDrop("goose_db_version","version_id")` → `DropIntended` with a non-empty reason; `classifyDrop("issues","a_column_no_migration_ever_made")` → `DropUnexplained`.
- `TestParseDroppedColumnsReadsMigrationHistory`: from ``"ALTER TABLE issues DROP COLUMN legacy_field;\nALTER TABLE `relations` DROP COLUMN IF EXISTS `old_col`;\nALTER TABLE issues DROP COLUMN a, DROP COLUMN b;"`` the results must include `{issues,legacy_field}`, `{relations,old_col}`, `{issues,a}`, `{issues,b}`.
- `TestGooseUpSectionExcludesDownDrops`: an Up-`ADD`/Down-`DROP` migration yields zero refs; an Up-`DROP legacy`/Down-`ADD` migration yields exactly `[{issues, legacy}]`.
- `TestDeterministicMapCleanAhead`: a real v1 workspace (epic + child task + solo task, one comment, one label, one `Start` transition) is dumped with `DumpRaw`, mapped, validated, applied, and `ReplaceFromExport`ed into a fresh store; `Doctor` must report `IntegrityCheck == "ok"` with zero errors (`mustClean`, 289-294), every original issue id must survive, and the epic's status must round-trip as `""` (NULL), i.e. `epic.StatusValue() == ""`. The solo task carries lane `solo`, plan `"solo plan"`, and one `fail` review of plan version 1 citing `one-source-of-truth`; after map+apply and again after the rebuild, the solo issue keeps its lane and plan, and the export holds exactly that review, which `Judges("solo plan")`.
- `TestDeterministicMapPreGoose`: a hand-built pre-goose dump — `issues` with `prompt` (not `agent_prompt`), no `topic`/`item_rank`/`lane`/`resolution`/`redirect_target`/`archived_at`/`deleted_at`; `labels` with column `label`; `issue_events` with `assignee` (not `actor`); statuses `"todo"`/`"done"`; no `goose_db_version` table — is accepted by `DeterministicMap`, validates, and applies to: 2 issues; exactly 1 event with exactly 1 nested change; `export.Events[0].Actor == "claude"` (proving `issue_events.assignee → events.actor`). After `ReplaceFromExport`: Doctor-clean; `i1.Prompt == "the historical prompt"`; `i1.StatusValue() == "open"` (from `"todo"`); `i1.Topic == "misc"` (defaulted by the write path, not by the mapper); `i2.StatusValue() == "closed"` (from `"done"`).
- `TestApplyTransformPreservesNull`: `applyTransform(tf, nil)` returns `(nil, nil)` for `identity`, `legacy_status_value`, and `timestamp`; `applyTransform(TransformLegacyStatus, "todo")` returns `"open"`.
- `TestApplyRejectsCorruptTimestamp`: an `issues` row with `created_at = "not-a-timestamp"` makes `Apply` fail with an error containing all of `issues`, `created_at`, and `not-a-timestamp`.

### 10. Complete error-message inventory

Produced in `shapemap.go`:
1. `dump lists table %q more than once`
2. `mapping dispositions table %q more than once`
3. `mapping is not total: %d source column(s) unaccounted for: %s`
4. `mapping is malformed: %s` — wrapping any of:
   - `table %q: mapping references a table the dump does not have`
   - `table %q: drop names column %q the dump does not have`
   - `table %q column %q is both mapped and dropped`
   - `table %q column %q: unknown drop provenance %q`
   - `table %q: emitter into unknown collection %q`
   - `table %q: emitter into %q targets unknown field %q`
   - `table %q: %q.%q maps from column %q the dump does not have`
   - `table %q: %q.%q does not admit transform %q`
   - `table %q: %q.%q is not a passthrough field; a constant cannot land here`
   - `table %q: %q.%q constant must be a string, got %T`
   - `table %q: %q.%q has unknown field source %T`
   - `table %q: emitter into %q does not cover required field %q`
   - `table %q: emitter condition references field %q the emitter does not produce`
5. `table %q row %d has %d cells, want %d (one per column)`
6. `table %q: %w` (Apply's per-table wrapper, 516)
7. `column %q: %w` (buildRecord's per-column wrapper, 545)
8. `%s requires a string cell, got %T`
9. `%s: %w` for the four canonicalizing transforms (738, 745, 751, 757)
10. `unknown transform %q`
11. `expected a string or NULL cell, got %T`
12. `invalid timestamp %q`
13. `%s row references unknown %s %q`

Produced in `shapemap_json.go`:
14. `shapemapping: table %q emitter has unencodable condition %T`
15. `shapemapping: table %q field %q constant must be a string, got %T`
16. `shapemapping: table %q field %q has unencodable source %T`
17. `shapemapping: unexpected trailing data after the mapping document`
18. `shapemapping: malformed trailing data after the mapping document: %w`
19. `shapemapping: duplicate disposition for table %q`
20. `shapemapping: table %q drops column %q more than once`
21. `shapemapping: table %q emitter has unknown condition kind %q (want %q or %q)`
22. `shapemapping: table %q emitter into %q assigns field %q more than once`
23. `shapemapping: table %q field %q has unknown source %q (want %q or %q)`

Panics in `shapemap_known.go`:
24. `scan migration drops: read embedded registry: <err>`
25. `scan migration drops: read <file>: <err>`

`DeterministicMap` itself produces no error text — it returns `(ShapeMapping{}, false)` (shapemap_known.go).

### 11. Behavioral edges observable in the code

- `event_changes.from`/`.to` are `optional` targets (shapemap.go), so an `event_changes` emitter may omit them; `cellString(nil)` then yields `""` in the `model.FieldChange` (shapemap.go).
- `emits` returns `true` for a `nil` `When` (shapemap.go), and `Validate` never requires `When` to be non-nil; only `MarshalJSON` rejects it (shapemap_json.go).
- `Constant` is accepted by `Validate` on any field whose `canonical` is `identity` (shapemap.go) — including optional ones — but `MarshalJSON`/decode restrict the value to `string`.
- A `Constant` value passes through `buildRecord` untransformed (shapemap.go), then through `cellString`/`cellInt`/`cellInstant` at assembly; a constant on a `timestamp`-canonical field is rejected by `Validate` (shapemap.go).
- `simpleEmitter` reassigns `coll` on every column (shapemap_known.go); an empty-column table would produce an emitter with `Collection: ""`, which `Validate` rejects as an unknown collection.
- `Apply` re-runs `Validate` internally (shapemap.go), so callers that already validated pay the cost twice; `DeterministicMap` also validates (shapemap_known.go).


---

## Issue IDs, Labels, Relations, Ranking — raw behavioral inventory

Scope: `internal/store/issue_ids.go`, `internal/store/labels.go`, `internal/store/relations.go`, `internal/store/ranking.go`, plus the collaborators those files bind to (`internal/issueid`, `internal/rank`, `internal/model/label.go`, `internal/model/relation_type.go`, `internal/store/row_writes.go`, schema in `internal/store/migrations/00001_baseline.sql`) and the named tests. Every claim cites file:line.

---

## 1. Schema facts these subsystems write to

- `issues.item_rank TEXT NOT NULL DEFAULT ''` — `internal/store/migrations/00001_baseline.sql`.
- `issues.id VARCHAR(191) PRIMARY KEY` — `internal/store/migrations/00001_baseline.sql`.
- `relations` table: `src_id VARCHAR(191) NOT NULL`, `dst_id VARCHAR(191) NOT NULL`, `type VARCHAR(32) NOT NULL`, `created_at VARCHAR(64) NOT NULL`, `created_by TEXT NOT NULL`, `PRIMARY KEY (src_id, dst_id, type)`, `FOREIGN KEY (src_id) REFERENCES issues(id) ON DELETE CASCADE`, `FOREIGN KEY (dst_id) REFERENCES issues(id) ON DELETE CASCADE`, `CONSTRAINT relations_type_check CHECK (type IN ('blocks','parent-child','related-to'))` — `internal/store/migrations/00001_baseline.sql`; `00008_blocked_by_edge.sql` re-adds it as `type IN ('blocked-by','parent-child','related-to')`.
- `labels` table: `issue_id VARCHAR(191) NOT NULL`, `label VARCHAR(191) NOT NULL`, `created_at VARCHAR(64) NOT NULL`, `created_by TEXT NOT NULL`, `PRIMARY KEY (issue_id, label)`, `FOREIGN KEY (issue_id) REFERENCES issues(id) ON DELETE CASCADE` — `internal/store/migrations/00001_baseline.sql`.
- Indexes: `CREATE INDEX idx_issues_rank ON issues(item_rank(191));`, `CREATE INDEX idx_relations_src_type ON relations(src_id, type);`, `CREATE INDEX idx_relations_dst_type ON relations(dst_id, type);`, `CREATE INDEX idx_labels_issue ON labels(issue_id, label);`, `CREATE INDEX idx_labels_name ON labels(label, issue_id);`.
- Down section drops `labels` and `relations`.
- All timestamps written by these subsystems use `time.RFC3339Nano` and are read back through `scanTime` = `time.Parse(time.RFC3339Nano, value)` — `internal/store/store.go`.

---

## 2. ISSUE IDs

### 2.1 Constants (literal values)

The `internal/issueid` constants are specified in `inventory-model.md` §3.1, with the rest of that package: namespaces and `GenerateHashID` (§3.2), `CollisionProbability` and `ComputeAdaptiveLength` (§3.3), slug normalization (§3.4), and `Mint`. This section covers how the store drives them.

### 2.2 ID grammar

Every ID is a namespace followed by a base-36 hash. `idSpace` (`internal/store/issue_ids.go`, §2.5) picks the namespace: `issueid.TopLevelNamespace(prefix, topic)` for an issue with no parent, giving `<prefix>-<topic>-<hash>`, and `issueid.ChildNamespace(parentID)` for a child, giving `<parentID>.<hash>`. Grandchildren nest (`<parentID>.<hash>.<hash>`) because a child's own ID is the namespace of its children.

"Top-level" is defined in SQL as an id with no dot: `SELECT COUNT(*) FROM issues WHERE id NOT LIKE ?` with argument `"%.%"` — `internal/store/issue_ids.go`.

### 2.3 Slug normalization (prefix and topic)

The normalizers are specified in `inventory-model.md` §3.4. Callers at creation: topic normalized before the transaction (`internal/store/store.go`), prefix normalized inside the transaction with error wrapped as `fmt.Errorf("normalize issue prefix: %w", err)` (`internal/store/store.go`).

### 2.4 Hash minting

Specified in `inventory-model.md` §3.2 (`GenerateHashID`, `hashBytesForLength`, `encodeBase36`).

### 2.5 Adaptive length

The length a namespace starts minting at is `ComputeAdaptiveLength(population)` (`inventory-model.md` §3.3); the store supplies the population.

`idSpace` — `internal/store/issue_ids.go`: returns the namespace a new issue mints into and that namespace's population. `strings.TrimSpace(parentID) == ""` → `issueid.TopLevelNamespace(prefix, topic)` with `countTopLevelIssues`; otherwise `issueid.ChildNamespace(parentID)` with `countChildren`. A count error is returned as-is; no default length stands in for it.

`countTopLevelIssues` — `internal/store/issue_ids.go`: `SELECT COUNT(*) FROM issues WHERE id NOT LIKE ?` with `"%.%"`. Counts across all prefixes and includes soft-deleted/archived rows (no `deleted_at` filter). Error → `fmt.Errorf("count top-level issues: %w", err)`.

`countChildren` — `internal/store/issue_ids.go`: `SELECT COUNT(*) FROM relations WHERE dst_id = ? AND type = 'parent-child'` — the parent's direct children, read from the relations table; error → `fmt.Errorf("count children of %s: %w", parentID, err)`.

### 2.6 Minting algorithm and collision handling

`newIssueID` — `internal/store/issue_ids.go`: builds an `issueid.Content` from topic, title, description, creator and creation instant; resolves the namespace and population through `idSpace`; returns `issueid.Mint(namespace, content, population, taken)`, where `taken` runs `SELECT (SELECT COUNT(*) FROM issues WHERE id = ?) + (SELECT COUNT(*) FROM purges WHERE issue_id = ?)` and reports the candidate occupied when the sum is above zero. Top-level and child IDs take this one path.

The store's `taken` probe counts ALL issues including soft-deleted ones, so a soft-deleted issue's ID stays occupied while its row exists, and every purge record, so a purged ID is never issued again. An ID whose row was removed without a purge record (a replay's delta dropping it) is free again, reachable only by a hash coincidence. `issueid.Mint`'s length and nonce sweep and its error strings are in `inventory-model.md` §3.2.

### 2.7 Parsing / validation of an existing ID

There is no ID parser or validator in this slice: lookups bind the id verbatim (e.g. `requireIssueExistsTx` runs `SELECT 1 FROM issues WHERE id = ?` — `internal/store/store.go`), and `ListIssues`' `IDs` filter only trims and drops empties, through `storage.TrimmedNonEmpty`, before `i.id IN (...)` — `internal/store/store.go`. No case normalization is applied to a supplied ID anywhere in these files.

---

## 3. LABELS

### 3.1 Canonical form

`model.NormalizeLabel` — `internal/model/label.go`:
- `strings.ToLower(strings.TrimSpace(label))`.
- Empty after trim → `model.ValidationError{Message: "label is required"}`.
- Contains a comma → `model.ValidationError{Message: "label cannot contain commas"}`.
- No other characters are rejected; no length cap in code (the column is `VARCHAR(191)`, `migrations/00001_baseline.sql`).

`model.CanonicalizeLabels(labels)` — `internal/model/label.go`: normalizes each (propagating the first error), de-duplicates on the normalized value keeping first occurrence, then `slices.Sort(out)`. Result is ascending-sorted, unique, lowercase.

### 3.2 The label verbs: `storage.AddLabel` / `storage.RemoveLabel`

The label set is an issue field, written only through `Apply`. `lit label add|rm` and `lit bulk label add|rm` call `Store.Apply(ctx, id, plan)` with a `storage.ChangePlan` — `internal/storage/issues.go`:
- `storage.AddLabel{Name, Actor}.PlanChange(current)` states `Fields.Labels = current.Labels + Name`. `ApplyIssueFields` canonicalizes the set, so an invalid name is a `model.ValidationError`, and adding a label the issue already holds restates the set: no row, no event, no commit.
- `storage.RemoveLabel{Name, Actor}.PlanChange(current)` normalizes `Name` and states the set without it. A name the issue does not hold → `storage.NotFoundError{Entity: "label", ID: fmt.Sprintf("%s/%s", current.ID, name)}`, rendering as `label "<issueID>/<label>" not found` (`internal/storage/errors.go`).

`apply` decides the plan on the issue it reads under the commit lock (`internal/store/store.go`), so the set is never computed from a read another writer has since moved. The write is `apply update`, and it records a `labels` field change (`From`/`To` are the comma-joined sets) by the plan's actor, so `lit history` lists it and `lit undo` reverts it. The caller reads the resulting set from `Applied.Issue.Labels`.

### 3.3 writeLabelsTx

`writeLabelsTx(ctx, tx, issueID, before, after, author, at)` — `internal/store/labels.go` — moves an issue's label rows from one set to another:
- each name only `before` holds: `labelWrites.deleteRow` with `labelKey{issueID, name}.values()`, which deletes the row by `issue_id` and `label` — `internal/store/row_writes.go`;
- each name only `after` holds: `labelWrites.insertRow` with `CreatedAt: at` and `CreatedBy: storage.Actor(author)` (trimmed; empty → `"unknown"`);
- a name both hold keeps its row, `created_at`/`created_by` included.

Callers: `applyFieldsTx` on every field write, from the patch's baseline set (`fieldWrite.priorLabels`) to the planned one, so a write that leaves the set as it was moves no row; and `CreateIssue`, from the empty set to `model.CanonicalizeLabels(in.Labels)` — `internal/store/store.go`.

Errors: a failed delete renders `delete labels [<issue> <name>]: <err>` (`deleteRow`) — `internal/store/row_writes.go`. `writeLabelsTx` ignores the affected count: the plan decided from the set it read under the commit lock that the row is present, and `RemoveLabel`'s NotFound comes from that set, never from the count.

### 3.5 Label read paths

- `loadLabelsByIssueIDs` — `internal/store/store.go`: one query, the ids joined as an `idSet` — `SELECT l.issue_id, l.label FROM <idSet> named JOIN labels l ON l.issue_id = named.id ORDER BY l.label ASC`, read through `scanLabels`; error → `fmt.Errorf("load labels: %w", err)`.
- `listAllLabels` — `internal/store/store.go`: `SELECT issue_id, label, created_at, created_by FROM labels ORDER BY issue_id ASC, label ASC`; error → `fmt.Errorf("list all labels: %w", err)`.
- List filtering by label — `internal/store/store.go`: `filter.LabelsAll` is run through `model.CanonicalizeLabels`, and, when it names any, `selectedIssueIDs` intersects the ids `labelHolders(labels)` (`internal/store/inherited.go`) returns. Its candidates are the issues carrying the first label (`SELECT issue_id FROM labels WHERE label = ?`) and every issue below one of them, one `childIDsOfParents` query per level; it keeps each candidate for which `storage.HasEveryLabel(model.HeldLabels(<its own labels>, <inheritedLabels>), labels)` holds — the rule `IssueCriteria.Selects` reads through `AllLabels` (AND semantics).
- Insert (`labelWrites.insertRow`, shared by `writeLabelsTx`, import/restore and the delta replay): `labelWrites`, built by `rowWritesOf("labels", []string{"issue_id", "label", "created_at", "created_by"}, []string{"issue_id", "label"}, labelRowValues)` (`internal/store/import_export.go`): an INSERT naming those four columns, each bound `?`, with error `"insert labels [<issue> <name>]: <err>"` — `internal/store/row_writes.go`.
- In-place write (`labelWrites.updateRow`, the delta replay's changed label): an UPDATE setting `created_at` and `created_by` where `issue_id` and `label` match, which must change exactly one row — `internal/store/row_writes.go`.
- Orphan check: `SELECT COUNT(*) FROM labels l LEFT JOIN issues i ON i.id = l.issue_id WHERE i.id IS NULL` — `internal/store/import_export.go`.
- Delta replay uses `applyRowDelta` over `labelWrites`, keyed on `labelKey{issueID, name}` — `internal/store/export_delta.go`.

### 3.6 Uniqueness / cascade

- Uniqueness is the `(issue_id, label)` primary key (`migrations/00001_baseline.sql`). `writeLabelsTx` inserts only names the prior set lacks, from a canonical (deduped) set, so its plain INSERT never meets a duplicate (`internal/store/labels.go`).
- Deleting an issue row removes its labels via `ON DELETE CASCADE` (`migrations/00001_baseline.sql`). Ordinary issue deletion is a soft `deleted_at` stamp; `Purge` is the one command that deletes an issue row and so triggers this cascade (`internal/store/purge.go`).
- There is no label rename operation anywhere in the Go source (no rename symbol under `internal/` touching labels).

### 3.7 Test-pinned label behavior

`TestStoreLabelsAreWritableFirstClassData` — `internal/store/store_test.go`: creating with `Labels: []string{"Renderer", "gpu"}` yields `["gpu","renderer"]` (lowercased and sorted); `Apply` with `storage.AddLabel{Name: "contracts"}` returns 3 labels; `Apply` with `Labels: &[]string{"critical","renderer"}` replaces the set to exactly those two; `Apply` with `storage.RemoveLabel{Name: "critical"}` returns `["renderer"]`; the surviving label appears in `GetIssueDetail` and in export as `export.Labels[0].Name == "renderer"`.

---

## 4. RELATIONS

### 4.1 The sealed kind set

`internal/model/relation_type.go`:
- `type RelationType string`
- `RelBlockedBy RelationType = "blocked-by"`
- `RelParentChild RelationType = "parent-child"`
- `RelRelatedTo RelationType = "related-to"`

`ParseRelationType(s)` — `internal/model/relation_type.go`: `strings.TrimSpace(s)` then matches the three constants; anything else → `model.ValidationError{Message: "relation type must be blocked-by, parent-child, or related-to"}`. This is the only string→type gate; the store does no re-validation (`internal/store/relations.go` comment).

### 4.2 Direction and canonicalization rules

- Every type reads as the sentence `<src> <type> <dst>` (`internal/model/relation_type.go`): stored orientation for blocked-by is **src = dependent, dst = dependency** ("<waiting ticket> blocked-by <blocker>"), the order every command and the export name the edge in.
- `RelationTypeFromStored(s)` — `internal/model/relation_type.go`: `"blocks"` → `RelBlockedBy`; every other spelling passes through unchanged and unvalidated. Readers of pre-v8 bytes use it: `assembleExport` (shapemap.go) and `Export.UnmarshalJSON` for version < 3 (`internal/model/model.go`).
- `SingleValuedFromSrc()` — `internal/model/relation_type.go`: true only for `parent-child`. blocked-by and related-to are many-valued from src.
- `CanonicalEndpoints(src, dst)` — `internal/model/relation_type.go`: for `related-to`, if `dst < src` returns `(dst, src)` (lexicographic sort of the endpoint pair, giving an undirected edge exactly one representation); directed types unchanged.

Bucketing convention, `storage.BucketRelations(focalID, relations, issuesByID)` — `internal/storage/issue_graph.go`, shared by both engines and the issue graph:
- Each end of an edge is read on its own, so an edge from an issue to itself lands in both of its slices.
- `RelBlockedBy` with `rel.SrcID == focalID` → the dst issue lands in `BlockedBy`; with `rel.DstID == focalID` → the src issue lands in `Blocks`.
- `RelParentChild` with `rel.SrcID == focalID` → `Parent = storage.ReadParent(Parent, <dst issue>)`, so of two parent edges the lower parent id is kept; with `rel.DstID == focalID` → append the src issue to `Children`.
- Counterparts absent from `issuesByID` are skipped.
- `Children`, `BlockedBy`, `Blocks` are initialized to empty (non-nil) slices; `Parent` stays nil.
- `Children` is sorted by `storage.SortSiblings`; `BlockedBy` and `Blocks` are left for the caller to sort in tree order (`sortInTreeOrder`, `internal/store/ranking.go`).
- `related-to` is not bucketed here at all.

`relatedFrom(focalID, relations, issuesByID)` — `internal/store/relations.go`: keeps only `RelRelatedTo` rows; the counterpart is `rel.SrcID`, or `rel.DstID` when `rel.SrcID == focalID`; an absent counterpart is skipped; returns an empty non-nil slice in relation order, which the caller sorts with `sortInTreeOrder`.

`siblingsOf(focalID, parentChildren)` — `internal/store/relations.go`: returns the input minus the focal ID, order preserved; an only child yields an empty slice.

### 4.3 AddRelation

`Store.AddRelation(ctx, storage.AddRelationInput{SrcID, DstID, Type, CreatedBy})` — `internal/store/relations.go`:
1. Pre-tx: `in.Type == model.RelRelatedTo && in.SrcID == in.DstID` → `model.ValidationError{Message: "related-to cannot target itself"}`. Note this self-check is only for related-to at this point.
2. `srcID, dstID := in.Type.CanonicalEndpoints(in.SrcID, in.DstID)` — related-to endpoints get sorted.
3. `now := time.Now().UTC()`; the returned `model.Relation` is built with the canonical endpoints, the type, `now`, and `storage.Actor(in.CreatedBy)` (empty → `"unknown"`).
4. Inside `s.withMutation(ctx, "add relation", ...)`:
   - `requireIssueExistsTx(ctx, tx, in.SrcID)` then `issueTypeTx(ctx, tx, in.DstID)` — note these use the **input** ids, not the canonicalized ones. `requireIssueExistsTx` runs `SELECT 1 FROM issues WHERE id = ?` and maps `sql.ErrNoRows` to `storage.NotFoundError{Entity: "issue", ID: issueID}`, other errors to `fmt.Errorf("check issue exists: %w", err)` — `internal/store/store.go`. It deliberately does not filter on `deleted_at`, so archived/soft-deleted rows count as existing (`internal/store/store.go` comment).
   - `issueTypeTx` (`relations.go`) is the dst's existence proof and its type in one read (`SELECT issue_type FROM issues WHERE id = ?`, `ErrNoRows` → `storage.NotFoundError{Entity: "issue"}`, other errors → `fmt.Errorf("read issue type: %w", err)`); then `rejectHeldRelationTx` (see Duplicate handling below); then `storage.RejectNonContainerParentEdge(rel.Type, rel.DstID, dstType)` (`internal/storage/containment.go`, shared with the memory engine): for `parent-child` only, `storage.RejectParentThatIsNotAContainer` → `model.ValidationError` for a parent that is not an epic; other types pass.
   - If type is `blocked-by`: `epicTreeAbove(ctx, tx, rel.SrcID, rel.DstID)` (every parent edge to an epic that a climb from either endpoint can take, each with its child's type, one read per issue it places, a parent loop ending the climb at the first issue already placed; load error → `fmt.Errorf("blocks hierarchy check: %w", err)`) and `storage.RejectBlocksWithinEpic(tree, rel.SrcID, rel.DstID)` — either endpoint inside the other's epic at any depth, climbing only through epic parents, or two distinct non-container issues directly under one epic → `model.ValidationError{Message: storage.SameEpicBlocksRejectionMessage}` (`internal/storage/edges.go`; the memory engine calls the same function, pinned by conformance cases `blocks_never_runs_along_the_hierarchy` and `blocks_never_orders_two_leaves_of_one_epic`); then `rejectBlocksCycle(ctx, tx, rel.SrcID, rel.DstID)`, so an edge both inside one epic and closing a cycle gets the same-epic message.
   - If `rel.Type.SingleValuedFromSrc()` (parent-child only): `setSingleValuedEdgeTx`; otherwise `relationWrites.insertRow`.
5. Returns the constructed `model.Relation` (with canonical endpoints and the pre-tx timestamp) on success.

Duplicate handling: `rejectHeldRelationTx` (`internal/store/relations.go`) reads `SELECT dst_id FROM relations WHERE src_id = ? AND type = ? AND (? OR dst_id = ?)` on the tx, the third argument `rel.Type.SingleValuedFromSrc()`, so the rows are the edges the write would replace: every edge of the type from src for `parent-child`, the identical edge otherwise. When they are exactly `[rel.DstID]` it returns `storage.RelationExistsError{SrcID, DstID, Type}` before the containment, same-epic and cycle rules and before any write, the memory engine's answer too (`relationHeld`); a child holding a second parent is not held, so `SetParent` to either parent replaces both, the repair `lit doctor` names. Read error → `fmt.Errorf("read relations %s (%s): %w"...)`. There is no upsert.

Endpoint-vanished behavior is pinned by `TestRelationEndpointVanishedRejected` — `internal/store/store_test.go`.

### 4.4 The write statements

`relationWrites` — `internal/store/relations.go`, built by `rowWritesOf("relations", []string{"src_id", "dst_id", "type", "created_at", "created_by"}, []string{"src_id", "dst_id", "type"}, relationRowValues)` (`internal/store/row_writes.go`). Its insert:
```sql
INSERT INTO relations(src_id, dst_id, type, created_at, created_by) VALUES (?, ?, ?, ?, ?)
```
bound with `relationRowValues(rel)`: `rel.SrcID, rel.DstID, rel.Type, rel.CreatedAt.Format(time.RFC3339Nano), rel.CreatedBy`; error `"insert relations [<src> <dst> <type>]: <err>"`. This is the only relations INSERT in the package (also used by `CreateIssue`'s parent edge, `internal/store/store.go`, and by delta replay, `internal/store/export_delta.go`).

Its in-place write, the delta replay's changed relation:
```sql
UPDATE relations SET created_at = ?, created_by = ? WHERE src_id = ? AND dst_id = ? AND type = ?
```
which must change exactly one row (`updateRow`, `internal/store/row_writes.go`).

Its delete, by `relationKey.values()`:
```sql
DELETE FROM relations WHERE src_id = ? AND dst_id = ? AND type = ?
```
with errors `delete relations [a b blocked-by]: <err>` and `delete relations [a b blocked-by]: rows affected: <err>` (`internal/store/row_writes.go`).

`setSingleValuedEdgeTx` — `internal/store/relations.go`:
```sql
DELETE FROM relations WHERE src_id = ? AND type = ?
```
bound `rel.SrcID, string(rel.Type)`; error → `fmt.Errorf("clear single-valued relation: %w", err)`; then `relationWrites.insertRow`. Result: at most one edge of that type out of the src.

`relationKey` is exactly the schema primary key `(src_id, dst_id, type)` — `internal/store/row_writes.go`.

### 4.5 Cycle detection on write

`rejectBlocksCycle(ctx, tx, dependent, dependency)` — `internal/store/relations.go`:
- Self-edge: `dependent == dependency` → `model.ValidationError{Message: fmt.Sprintf("blocked-by: %s cannot be blocked by itself", dependent)}`.
- `blocksPrecedesQuery` with `dependent`, `dependency` counts `dependency` among everything `dependent` holds back, in one recursive read over `liveBlocksEdges`, `loadBlocksEdges`'s rule (see §5.9), both endpoints live, so the check costs the issues it reaches and not the store, and a loop restored data holds ends it (`TestACycleCheckReadsWhatItReachesInOneRead`). The engine refuses past 10,001 rounds, one a link of the longest chain, however wide the graph; read error → `fmt.Errorf("blocked-by cycle check: %w", err)`.
  ```sql
  WITH RECURSIVE reach(id) AS (
    SELECT ? UNION SELECT r.src_id FROM reach, relations r
    JOIN issues src ON src.id = r.src_id
    JOIN issues dst ON dst.id = r.dst_id
    WHERE r.type = 'blocked-by'
    AND src.deleted_at IS NULL AND dst.deleted_at IS NULL AND r.dst_id = reach.id
  ) SELECT COUNT(*) FROM reach WHERE id = ?
  ```
- A reached `dependency` → `model.ValidationError` with text:
  `"blocked-by: cannot add %s blocked by %s — %s is already blocked by %s (directly or transitively), so this edge would close a dependency cycle, which has no valid rank order"` with args `(dependent, dependency, dependency, dependent)`.

Tests: `TestAddRelationRejectsBlocksCycle` (A→B then B→A rejected) — `internal/store/store_test.go`; `TestAddRelationRejectsTransitiveBlocksCycle` (A→B, B→C, C→A rejected) —; `TestAddRelationRejectsSelfBlock` —.

### 4.6 RemoveRelation

`Store.RemoveRelation(ctx, srcID, dstID, relType)` — `internal/store/relations.go`:
- `srcID, dstID = relType.CanonicalEndpoints(srcID, dstID)` first (so related-to removal is order-insensitive).
- Inside `s.withMutation(ctx, "remove relation", ...)`: `relationWrites.deleteRow` with that key.
- `affected == 0` → `storage.NotFoundError{Entity: "relation", ID: fmt.Sprintf("src=%s dst=%s type=%s", srcID, dstID, relType)}`, rendering as `relation "src=… dst=… type=…" not found`.
- Then `storage.RejectDetachingParentEdge(relType, srcID, read)` (`relations.go`, `internal/storage/containment.go`): for `parent-child` only, `read` runs `issueTypeTx` on the child and counts the parent-child edges it still holds (`SELECT COUNT(*) FROM relations WHERE src_id = ? AND type = 'parent-child'`), and `storage.RejectDetachingALeaf` → `model.ValidationError` for a leaf left with none, which rolls the delete back; a leaf that keeps another parent edge passes, and other types pass without the read. Judged after the delete so a missing edge is still reported missing.
- No existence check on the endpoints; no `GetIssue` precheck.

`TestRemovePerChildBlockAfterRankReorder` — `internal/store/store_test.go` — removes per-child and epic-level blocked-by edges after a `RankAbove`, asserting store orientation `src=dependent, dst=dependency` holds after reordering.

### 4.7 ClearParent

`Store.ClearParent(ctx, childID)` — `internal/store/relations.go`:
- Inside `s.withMutation(ctx, "clear parent", ...)`, first `issueTypeTx(ctx, tx, childID)`: it proves the child exists (`storage.NotFoundError` otherwise) and reads its type as a column — no hydration, so this answers on a hierarchy holding a loop — and `storage.RejectDetachingALeaf(childID, childType, 0)` → `model.ValidationError` for a leaf, since every parent edge goes; only an epic is detached. Then:
  ```sql
  DELETE FROM relations WHERE src_id = ? AND type = 'parent-child'
  ```
  (type literal inlined, not a placeholder) —. Error → `fmt.Errorf("delete parent relation: %w", err)`.
- `res.RowsAffected()` error → `fmt.Errorf("rows affected: %w", err)`.
- `affected == 0` → `storage.RelationAbsentError{SrcID: childID, Type: model.RelParentChild}` (`Satisfied()` true). The body is `clearParentTx` — the type read, `storage.RejectDetachingALeaf`, then `detachParentsTx`, the DELETE and its rows-affected — which the bulk reparent step runs too.
- `TestClearParentSurfacesGenuineRowsAffectedError` proves a failing `RowsAffected()` is not masked as `RelationAbsentError` and wraps the cause — `internal/store/relations_rows_affected_test.go`.

### 4.8 SetParent

`Store.SetParent(ctx, storage.SetParentInput{ChildID, ParentID, CreatedBy})` — `internal/store/relations.go`:
- Blank check: either id empty after `strings.TrimSpace` → `model.ValidationError{Message: "child and parent ids are required"}`.
- `in.ChildID == in.ParentID` → `model.ValidationError{Message: "child and parent cannot be the same issue"}`.
- Builds `model.Relation{SrcID: ChildID, DstID: ParentID, Type: RelParentChild, CreatedAt: time.Now().UTC(), CreatedBy: trimmed}`; empty CreatedBy → `"unknown"`.
- In `s.withMutation(ctx, "set parent"...)`: `addRelationTx`, the same write `lit dep add` uses — endpoint existence, the refusal of a parent that is not an epic (`storage.RejectNonContainerParentEdge`, `model.ValidationError`), the parent-cycle refusal (`model.ValidationError`), and the single-parent clear-then-insert.
- Returns the relation value.

`TestAddRelationEnforcesSingleParentCardinality` — `internal/store/store_test.go`: adding a second `parent-child` edge for a child through `AddRelation` succeeds and leaves exactly one parent edge (the newer one), same as `SetParent`.

### 4.9 ListRelationsForIssue and listRelations

`Store.ListRelationsForIssue(ctx, issueID, types...)` — `internal/store/relations.go`:
- `GetIssue` precheck.
- `s.listRelations(ctx, issueID)`; with no `types` the full incident set is returned.
- Otherwise filters in Go against a set of wanted types; order is preserved from `listRelations`.

`Store.listRelations` — `internal/store/store.go`: `queryRelations` (`relations.go`) over `relationsBySrc` and `relationsByDst`, merged by `mergeRelations`; in `storage.RelationOrdering`; returns an empty non-nil slice.

### 4.10 Batch relations

`storage.StructuralRelationTypes()` returns a fresh `[]model.RelationType{model.RelBlockedBy, model.RelParentChild}` — `internal/storage/issue_graph.go`. `related-to` is excluded from every batch path and from `ReadIssueGraph`.

`relationEndpointColumns = map[string]struct{}{"src_id": {}, "dst_id": {}}` — `internal/store/relations.go`; a column not in that set → `fmt.Errorf("list relations by endpoint: unknown column %q", column)` (`internal/store/relations.go`).

`relationsByEndpoint(ctx, column, ids)` — `internal/store/relations.go`: builds
```sql
SELECT src_id, dst_id, type, created_at, created_by FROM JSON_TABLE(?, '$[*]' COLUMNS (id VARCHAR(191) PATH '$')) AS ends JOIN relations r ON r.<column> = ends.id WHERE r.type IN (?,?)
```
via `fmt.Sprintf` for the FROM clause onward, read through `queryRelations` (`relations.go`), which writes the unprefixed SELECT list (unambiguous: the id set has only an `id` column, relations none) and sorts each half by `storage.RelationOrdering`; the type list from `placeholders` (`internal/store/idset.go`); args are the JSON id array then the two type strings.

`listRelationsForIDs(ctx, ids)` — `internal/store/relations.go`: empty ids → `(nil, nil)`; otherwise one query per endpoint column and `mergeRelations(bySrc, byDst)`. The documented reason for two conjunctive queries rather than one `src_id IN (…) OR dst_id IN (…)` is engine index-analysis blowup.

`mergeRelations(bySrc, byDst)` — `internal/store/relations.go`: dedupes on `relationKey{srcID,dstID,kind}` keeping first occurrence, then `slices.SortFunc` by `storage.RelationOrdering` — again, since two ordered halves do not make an ordered union. `TestMergeRelationsDedupesAndOrders` pins both legs, including a created_at tie broken by key — `internal/store/relations_batch_test.go`.

`Store.GetRelationsByIDs(ctx, ids)` — `internal/store/relations.go`:
- `dedupeStrings(ids)` preserving first-seen order (helper); empty → empty map, nil error.
- Loads structural relations for the subjects.
- Builds a `subjectSet` and a `needed` set seeded with the subjects; every relation endpoint is added to `needed`.
- Buckets rows per subject; a row whose src and dst are both the same subject is added once (`rel.DstID != rel.SrcID` guard).
- Hydrates `s.getIssuesByIDs(ctx, mapKeys(needed))` (`mapKeys`, unspecified order).
- For each subject present in `issuesByID`, produces `storage.BucketRelations(id, bySubject[id], issuesByID)` with `.Issue` set; subjects that no longer exist are simply omitted from the result map.
- `sortInTreeOrder(ctx, s.db, ...)` over every subject's `BlockedBy` and `Blocks`, one climb however many subjects, and none when no group holds two or more.
- `TestGetRelationsByIDsMatchesIssueDetail` asserts parity with `GetIssueDetail` for Children/BlockedBy/Blocks/Parent, absence of a nonexistent subject, epic children in rank order, and the BlockedBy/Blocks orientation — `internal/store/relations_batch_test.go`.

### 4.11 Listing by parent

Children are read through `Store.ListIssues` with `filter.ParentIDs` set (§5.7); there is no separate children query.
- `requireIssues(ctx, filter.ParentIDs)` runs before the parents are resolved — `internal/store/store.go`, defined. Empty ids → no query at all. Otherwise one query, the ids joined as an `idSet` against `issues`; query error → `fmt.Errorf("check issues exist: %w", err)`. Its answer is a found-set, the only thing the verdict reads. Walking the caller's own ids in the order given, the first one absent from that set → `storage.NotFoundError{Entity: "issue", ID: id}`, so a repeated id is still named once. The query reads existence only, so a soft-deleted or archived parent passes.
- Parent clause: there is none. `selectedIssueIDs` (`internal/store/store.go`) resolves the parents through `childIDsOfParents`, which runs one `SELECT /*+ JOIN_ORDER(parents, r) LOOKUP_JOIN(parents, r) */ r.src_id FROM <idSet> parents JOIN relations r ON r.dst_id = parents.id WHERE r.type = ?`, and folds the result into the id filter — intersecting it with `filter.IDs` when both are set. Only direct children match, and several parent ids union together. The child rows go through the listing's other clauses, so `archived_at IS NULL` and `deleted_at IS NULL` apply unless `IncludeArchived`/`IncludeDeleted` is set, and ordering is the `storage.IssueOrdering` comparator over `sortKeys`, applied in Go after hydration (rank ascending, then id, when no `SortBy`).
- `TestStoreListByParentDefaultsToRankOrder` — two children wired by `SetParent` list in rank order — `internal/store/store_test.go`.
- `TestListByParentReturnsEpicChildrenWithDerivedLifecycle` — a sub-epic listed under its root carries container progress derived from its closed leaf (closed 1, total 1) — `internal/store/store_test.go`.

---

## 5. RANKING

### 5.1 Rank representation

`internal/rank/rank.go` header — lexicographic fractional indexing; ranks are strings compared bytewise, stored in `issues.item_rank`.

- `alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"` — `internal/rank/rank.go` (base-62, digits then uppercase then lowercase, so ASCII order equals alphabet order).
- `base = len(alphabet)` = 62 — `internal/rank/rank.go`.
- `charIndex [256]int` maps byte→ordinal, `-1` for non-members, initialized in `init()` — `internal/rank/rank.go`.
- `MaxLength = 190` — `internal/rank/rank.go`.
- `SmoothingThreshold = 8` — `internal/rank/rank.go`.
- `SmoothingWindow = 32` — `internal/rank/rank.go`.
- `MaxRespace = 256` — `internal/rank/rank.go`.
- `spacingGap = 16` — `internal/rank/rank.go`.
- `stepLength = 4` — `internal/rank/rank.go`.
- The empty string is the "unranked" sentinel: `Valid("")` is false — `internal/rank/rank.go`. Every rank query in the store excludes `item_rank != ''`.

`Valid(s)` — `internal/rank/rank.go`: false for empty; false if any byte is not in the alphabet; documented as a check for *persisted* values only, explicitly not the input contract of Between and SpacedRanksBetween, which accept an empty bound as a sentinel.

### 5.2 Between and step

`Between(a, b, n)` — `internal/rank/rank.go`:
- `a == b` with `a` non-empty → `errors.New("rank: a and b are equal")`; `Between("", "", n)` is not refused.
- both non-empty and `a >= b` → `errors.New("rank: a must be less than b")`.
- `b` empty and `a` not → `n` calls of `step` from `a` with `dir = 1`, each from the key before it; `a` empty and `b` not → the same from `b` with `dir = -1`, reversed so the keys ascend. Past an open end keys step rather than bisect, so appends and prepends never deepen a corner.
- Otherwise `spacedRanks(n, a, b, 1)`, the spacing search at a gap of 1. Both empty is the whole keyspace, whose midpoint is `"V"`, the first key a workspace holds.

`ErrNoRoom = errors.New("rank: no room between the bounds")` is what a caller reads as "respace these ranks first".

`step(s, dir)` — `internal/rank/rank.go`: the key one unit from `s`, at the shortest power-of-two length from `stepLength` at which such a key exists and is not all zeros. An all-zero `s` stepped down → `fmt.Errorf("%w: nothing sorts below %q but the empty string", ErrNoRoom, s)`; nothing inside `MaxLength` → `fmt.Errorf("%w: no step from %q fits in %d chars", ErrNoRoom, s, MaxLength)`.

`Ceiling(key)`, `Crowded(key, movable...)`, `Respace(trigger, read)` and `PrefixTied(sorted)` are in `inventory-model.md` §4.5.

### 5.3 Spaced ranks (used by smoothing)

`SpacedRanks(n)` — `internal/rank/rank.go`: `spacedRanks(n, "", "", spacingGap)`; panics `fmt.Sprintf("rank: spaced ranks with empty bounds failed: %v", err)` if that ever errors.

`SpacedRanksBetween(lower, upper, n)` — `internal/rank/rank.go`: both bounds non-empty with `lower >= upper` → `errors.New("rank: lower must be less than upper")`; else `spacedRanks` at `spacingGap`. That guard admits bounds nothing can sort between (`"10"` and `"100"`); `spacedRanks` enforces the rest.

`spacedRanks(n, lower, upper, minGap)` — `internal/rank/rank.go`:
- `n < 0` → `errors.New("rank: n must be non-negative")`; `n == 0` → `(nil, nil)`.
- `upper` non-empty and `Significant(lower) == Significant(upper)` → `fmt.Errorf("%w: %q and %q pad to the same value, so no rank sorts between them", ErrNoRoom, lower, upper)`.
- Starting at `length = sharedPrefix(lower, upper) + 1`, increments length through `MaxLength` until the integer span between the bounds divided by `n+1` is at least `minGap`.
- Emits `n` values at `lo + gap*(i+1)` encoded fixed-width via `encodeBase62`. All returned ranks share one length, the shortest that fits.
- No length has room → `fmt.Errorf("%w: %d ranks between %q and %q would pass %d chars", ErrNoRoom, n, lower, upper, MaxLength)`.
- `lowerBoundInt(s, length)` —: empty → 0; else `stringToInt(s, length)`, plus 1 when `len(s) >= length`.
- `upperBoundInt(s, length)` —: empty → `pow62(length)`; else `stringToInt(s,length) - 1`.
- `stringToInt` —: base-62 accumulation, right-padded with index 0, reading no further than `length`; invalid byte → `errors.New("rank: invalid character in bounds")`.
- `encodeBase62(value, length)` —: negative → `errors.New("rank: cannot encode negative value")`; remainder out of `[0,62)` → `errors.New("rank: base62 remainder out of range")`; leftover quotient → `errors.New("rank: value does not fit fixed-width encoding")`.

### 5.4 Rank at creation

`nextRankForPlacement(ctx, tx, p, f)` — `internal/store/store.go`: `edgeFor(p)` → `topEdge` for `storage.RankTop`, `bottomEdge` for `storage.RankBottom`, `fmt.Errorf("unknown rank placement: %d", p)` otherwise; then `rankBetweenTx` between the bounds `edge.filingBoundsTx(ctx, tx, f)` reads — the end's filing rank paired with the nearest rank the whole workspace holds on its far side, or, when that filing rank is empty, the pair `firstInFrameBoundsTx` reads just past the rank of the issue the frame names, or past the workspace's last rank when the frame names no ranked issue — `("", "")` only when nothing in the workspace is ranked (`internal/store/ranking.go`).

`storage.RankPlacement` is an `int` with `RankBottom = iota` (0, the zero value and default) and `RankTop` (1) — `internal/storage/issues.go`.

Called inside `CreateIssue`'s mutation right after ID minting — `internal/store/store.go`. The keyspace stays one flat space of rank strings across all issues; what is scoped to a frame is the existing key a new key lands beside — the filing frame's leading key at the top edge, the whole workspace's last key at the bottom. The key bounding that one on its far side is read from the whole workspace at both ends.

### 5.5 The frame concept

Rank meaning is frame-local: an issue's rank is only compared against frame-mates (siblings under the same container, or fellow top-level items) — `internal/store/ranking.go`.

`ancestorChain(ctx, id)` — `internal/store/ranking.go`:
```sql
SELECT r.dst_id FROM relations r JOIN issues p ON p.id = r.dst_id
WHERE r.src_id = ? AND r.type = 'parent-child' AND p.deleted_at IS NULL
ORDER BY r.dst_id LIMIT 1
```
- A child restored data gives two parents follows the lowest parent id, as `frameColumn` and `storage.RankAncestry` do.
- Chain is self-first, root-last, starting `[id]`.
- `sql.ErrNoRows` terminates the walk; other error → `fmt.Errorf("ancestor chain of %s: %w", id, err)`.
- Revisiting a seen node → `fmt.Errorf("ancestor chain of %s: %w", id, storage.ParentCycleError{Cycle: chain[slices.Index(chain, parent):]})`, the loop from the revisited member up to the last hop. Test `TestARankRefusesAStoredLoopThroughALeafByName` (`hierarchy_cycle_test.go`): hydration descends only into epics, so a loop through a leaf reads, and `RankAbove` is refused with the loop `[leaf, epic]`.
- Only non-deleted parents are followed, so a soft-deleted parent truncates the chain.

`storage.FrameContainmentError` — `internal/storage/rank.go`, shared with the memory engine: fields `ContainerID`, `ContainedID`; `Error()` = `fmt.Sprintf("%s is inside %s; no comparable frame contains both, so neither can be ranked relative to the other — rank each against its own siblings instead", e.ContainedID, e.ContainerID)`; it is a `model.Refusal`.

`storage.FrameRepresentatives(chains)` — `internal/storage/rank.go`, shared with the memory engine and `storage.RankAncestry.Representatives`: each chain is self first, root last; a chain head found at index > 0 in another chain → `storage.FrameContainmentError{ContainerID: chain[0], ContainedID: chains[j][0]}`; otherwise each chain's element one level below the lowest common ancestor, or its root when there is none, with that ancestor as the frame (`storage.TopLevel` when none). Frame-mates therefore resolve to themselves. Pinned cases — `TestFrameRepresentatives`, `internal/storage/rank_test.go`.

`resolveComparableFrame(issueChain, targetChain)` — `internal/store/ranking.go`: wraps `storage.FrameRepresentatives` for the pair and returns its error unwrapped, so a containment reaches the caller as `storage.FrameContainmentError` in either direction. Returns `(reps[0], reps[1])` as `(movedID, anchorID)`.

Pinned pair cases — `internal/store/ranking_frame_test.go`: top-level pair unchanged; same-epic siblings unchanged; standalone vs child → `(x, e)`; child vs standalone → `(e, x)`; two epics' children → `(e1, e2)`; grandchild vs child of shared epic → `(s, c)`; either containment direction errors.

`resolveRankPair(ctx, issueID, targetID)` — `internal/store/ranking.go`:
- `issueID == targetID` → `model.ValidationError` `"cannot rank an issue relative to itself"`.
- `GetIssue(targetID)` then `GetIssue(issueID)` — in that order.
- Both ancestor chains, then `resolveComparableFrame`.
- `GetIssue(anchorID)` for the hydrated anchor whose `Rank` seeds midpoint math.
- Returns `(anchor, storage.RankMove{MovedID: movedID, AnchorID: anchorID})`.

`storage.RankMove{MovedID, AnchorID}` — `internal/storage/rank.go`; `storage.RankSetResolution{NamedID, RankedID}` with json tags `named_id`/`ranked_id` — `internal/storage/rank.go`.

### 5.6 The five rank verbs

**RankToTop(issueID)** / **RankToBottom(issueID)** — `internal/store/ranking.go`: both are `rankToEdge(ctx, issueID, storage.RankTop|RankBottom)`:
- `mustRankable` precheck, then `edgeFor(placement)` (`topEdge` / `bottomEdge`).
- In `mutationValue(ctx, s, "rank to "+edge.name, …)`, so the frame and its edge are read under the same commit lock as the write:
  - `frameOfTx` resolves the issue's own frame; the end is that frame's, not the workspace's.
  - `frameEdgeHolderTx(ctx, tx, f, edge)` names the issue holding the frame's edge. If that is this issue, returns `storage.RankEnd{Frame: f, Moved: false}` with no write.
  - Otherwise its new rank is `edge.ranksBeyondTx(ctx, tx, f, 1, issueID)`, which measures room beside the edge holder's rank; error → `fmt.Errorf("rank to %s: %w", edge.name, err)`. Then `writeRankTx(ctx, tx, issueID, newRank, now)`, with `now` from the store's clock in RFC3339Nano, and `smoothRanksIfNeededTx(ctx, tx, newRank)`.

**RankAbove(issueID, targetID)** — `internal/store/ranking.go`:
- `resolveRankPair` first (all its errors propagate).
- In `withMutation(ctx, "rank above", …)`, the new rank comes from `rankBetweenTx`, whose `bounds` closure reads the anchor's rank through `anchorRankTx` and then returns `topEdge.roomBesideTx(ctx, tx, anchorRank, move.MovedID)`. The closure's error → `fmt.Errorf("rank-above: %w", err)`.
- `roomBesideTx` splices the edge's `outside` fragment into one shared statement, `outsideQuery`:
  ```sql
  SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank != '' AND item_rank < ? ORDER BY item_rank DESC LIMIT 2
  ```
  bound `(anchorRank)` and read through `rankRows`; `item_rank < ? ORDER BY item_rank DESC` is `topEdge.outside`. Error → `fmt.Errorf("query the key outside the %s: %w", e.name, err)`, with `e.name` `"top"`, which the `rank-above: %w` wrap prefixes. The read is **not** scoped to the pair's frame — it searches the whole workspace. The frame's say in the move is choosing the anchor, which `rankPairTx` already did. The nearest of the two rows that is not `move.MovedID` is the key outside: the moving issue holds at most one of the two, which leaves the key it is about to vacate out of its own bounds with the same read every time, and `item_rank != ''` keeps unranked rows out.
- `topEdge.beside` orders the pair `(outsideRank, anchorRank)`, so the key found is the lower bound and the anchor the upper. No such row reads as `""`, which happens only when nothing in the whole workspace but the moving issue sorts before the anchor; the lower bound is then open and the new rank is `rank.Between("", anchorRank, 1)`.
- The anchor's rank is read through `anchorRankTx` (`internal/store/ranking.go`): `SELECT item_rank FROM issues WHERE id = ? AND deleted_at IS NULL AND item_rank != ''`, so only a live, ranked anchor returns a row. No row → `fmt.Errorf("cannot rank against %s: it was deleted while the move was being applied, or it has no rank", anchorID)`, which `bounds` and `rankBetweenTx` return unwrapped, so the `rank-above: %w` wrap prefixes it. An unranked or deleted anchor therefore fails the move.
- `writeRankTx(ctx, tx, move.MovedID, newRank, now)` with `now` from `s.clock`; after `requireLiveTx` it writes the key and the timestamp through `writeRanksTx` with one touched `rankWrite`, the same batched statement rank set runs, so the `deleted_at IS NULL` predicate on the key write lives in one place.
- `smoothRanksIfNeededTx(ctx, tx, newRank)`. Returns the `RankMove` regardless of which id the caller named.

**RankBelow(issueID, targetID)** — `internal/store/ranking.go`: mirror image — the `bounds` closure returns `bottomEdge.roomBesideTx(ctx, tx, anchorRank, move.MovedID)`, whose `outside` fragment is `item_rank > ? ORDER BY item_rank ASC` and whose `e.name` is `"bottom"`; `bottomEdge.beside` orders the pair `(anchorRank, outsideRank)`, so the anchor is the lower bound and the key found the upper. The closure's error → `fmt.Errorf("rank-below: %w", err)`; the write is the same `writeRankTx` and the smoothing the same `smoothRanksIfNeededTx`. This read is likewise unscoped to the frame, so it reads `""` only when nothing in the whole workspace sorts after the anchor, and the new rank is then `rank.Between(anchorRank, "", 1)`. The anchor's rank is read through the same `anchorRankTx`, so an unranked or deleted anchor fails the move with `"rank-below: cannot rank against %s: it was deleted while the move was being applied, or it has no rank"`.

`ranksBetweenTx(ctx, tx, n, bounds)` — `internal/store/ranking.go`: reads the pair through `bounds()` and takes `rank.Between(lower, upper, n)`; `rankBetweenTx(ctx, tx, bounds)` is its one-key case. On `rank.ErrNoRoom` it runs `smoothRanksTx(ctx, tx, cmp.Or(upper, lower))`, which respaces the window around `upper`, or `lower` where the upper end is open, with no length check; error → `fmt.Errorf("make room between %q and %q: %w", lower, upper, err)`. It then reads the pair through `bounds()` again and takes the second `rank.Between` result; a second `ErrNoRoom` is not retried. A refusal from either is returned as `fmt.Errorf("place %d keys between %q and %q: %w", n, lower, upper, err)`. The `bounds` functions of `RankAbove` and `RankBelow` read the anchor's rank (`anchorRankTx`) and the neighbor (`roomBesideTx`) on every call, so the second read sees the respaced ranks.

`rankEdge.ranksBeyondTx(ctx, tx, f, n, vacating)` — `internal/store/ranking.go`: n keys past a frame's edge, in key order. Its body is one `ranksBetweenTx` call, whose `bounds` reads the edge's rank through `frameEdgeRankTx` on every call and returns its error as is. A non-empty rank goes to `e.roomBesideTx(ctx, tx, edgeRank, vacating)`, which runs `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank != '' AND <e.outside> LIMIT 2` bound `(edgeRank)`, takes the nearest row whose id is not `vacating` — `item_rank < ? ORDER BY item_rank DESC` for `topEdge`, `item_rank > ? ORDER BY item_rank ASC` for `bottomEdge` — and orders the pair through the edge's `beside`: `topEdge` gives `(outsideRank, edgeRank)` and `bottomEdge` gives `(edgeRank, outsideRank)`, the two values `edgeFor` returns. `vacating` is the id of the issue being moved, so the key it is about to vacate is left out of its own bounds; a write that moves nothing passes `""`, which no issue id is. A failed read is wrapped `fmt.Errorf("query the key outside the %s: %w", e.name, err)`. Nothing on the far side reads as `""`, the open bound. A pair at either end that pads to the same value gets room made the same way a relative move's pair does, and because the edge is not read ahead of `ranksBetweenTx` the second read sees the respaced ranks. An **empty** edge rank takes the other arm: `bounds` returns `firstInFrameBoundsTx(ctx, tx, f)`, which lands the key just past the rank of the issue `f` names through `bottomEdge.roomBesideTx(ctx, tx, containerRank, "")`. A frame naming no ranked issue — `storage.TopLevel`, which names no containing issue, or a container carrying no rank — takes the shared arm at the end instead: the workspace's last rank, and `("", "")` only when that read is empty, where `rank.Between("", "", 1)` is `"V"` (`internal/rank/rank.go`). That workspace read excludes nothing, so it is empty only when nothing at all is ranked. The empty rank never reaches `roomBesideTx`, which refuses an empty anchor with `fmt.Errorf("no room beside the %s of this frame: the key it was read from is empty", e.name)`. Its callers are `rankToEdge`, for one key vacating `issueID`, and `RankSet`, for the set's joining issues from `topEdge`, vacating nothing.

Frame behavior pinned by tests — `internal/store/ranking_frame_test.go`:
- Standalone above an epic child anchors to the epic; epic and all children keep their exact rank strings; standalone ends above the epic.
- Child above a standalone moves the **epic**; children and anchor unchanged.
- Across two epics, `RankBelow(child1, child2)` moves epic1 relative to epic2.
- Same-epic siblings rank directly.
- `RankAbove(child, own epic)` and `RankBelow(epic, own child)` both refuse with `storage.FrameContainmentError{ContainerID: epic, ContainedID: child}`.

**RankSet(ids)** — `internal/store/ranking.go`:
- Validation `storage.ValidateRankSetIDs` — `internal/storage/rank.go`, shared with the memory engine: each refusal is a `model.ValidationError`: no ids → `"rank set: need at least 1 ID to establish order"`; an empty-string id → `"rank set: empty ID in input"`; a repeated id → `"rank set: duplicate ID %q in input"`.
- `resolveRankSet` — `internal/store/ranking.go`: per id, `GetIssue` then `ancestorChain`; `storage.FrameRepresentatives` errors are wrapped `fmt.Errorf("rank set: %w", err)`; `storage.RankSetResolutions(ids, reps)` (`internal/storage/rank.go`, shared with the memory engine) pairs each id with its representative, and two named ids collapsing to the same representative → `model.ValidationError`
  `fmt.Sprintf("rank set: %s and %s both resolve to %s — their relative order is internal to %s and cannot be set against outside issues; run rank set among siblings instead", prior, id, reps[i], reps[i])`.
  Returns `[]storage.RankSetResolution{{NamedID, RankedID}}` parallel to the input order.
- In `withMutation(ctx, "rank set", …)`, `frameHeadTx(ctx, tx, f, n)` reads the frame's first `len(ranked)+1` rows, `frameRowsQuery(f)` with `ORDER BY issues.item_rank ASC LIMIT ?`, sorted by key then id; error → `fmt.Errorf("read the first %d keys of frame %q: %w", n, f, err)`, wrapped `fmt.Errorf("rank set: %w", err)`. A top-level head stops at the rows it asked for, so it costs the keys it walks past and not the frame.
- When the first rows of the head are the representatives in the order named, the order has arrived and the mutation returns having written nothing.
- `refuseReversedTie(places, ranked)` reads the first `len(ranked)` rows of the head. Where two adjacent names both stand there on one key and the later name's id sorts before the earlier one's, the set is refused with a `model.ValidationError`: ``fmt.Sprintf("rank set: %s and %s share the key %q, which a listing breaks by id, so %s cannot be written above %s; separate them first with `lit rank %s --above %s`", …)``.
- `rankSetLeadingRun(head, ranked)` is the rows ahead of the head's first unnamed row, up to the first key two rows share: a listing breaks a tie by id, so a shared key cannot pass to another issue. The run stops there, so it stays the frame's first rows. Every other representative joins, an unranked one included.
- `topEdge.ranksBeyondTx(ctx, tx, f, n, "")` places one key per joining issue past the frame's top, once for the whole set, and the run's keys are read again through `frameHeadTx`, because making room rewrites keys. The slots are those keys and then the run's, ascending, and the representatives take them in the order named.
- A representative moved if its index in the head differs from its index in the order named, or it was not in the head. A representative is written if it moved or its key changes. `writeRanksTx` writes them in one statement per `idChunks` chunk of at most `idChunkSize` ids (a write cannot join an `idSet`: Dolt checks an UPDATE ... JOIN's constraints against the joined row) — `UPDATE issues SET item_rank = CASE id WHEN ? THEN ? … END, updated_at = COALESCE(CASE id WHEN ? THEN ? … END, updated_at) WHERE deleted_at IS NULL AND id IN (…)`, error → `fmt.Errorf("rewrite the keys of %v: %w", chunk, err)`, wrapped `fmt.Errorf("rank set: %w", err)`. A write is `touched` only for a representative that moved; it takes one shared `now`, and every other write is bound NULL, so it keeps its `updated_at`. An issue the set does not name is never written. `smoothRanksIfNeededTx` then runs over each minted key.
- Atomic: all assignments in one mutation.
- On error the zero `RankSetResult` is returned (`mutationValue`), so no resolutions come back with a failed write.

Tests: absolute top ordering — `internal/store/store_test.go`; duplicates rejected with an error containing `"duplicate"` —; no ids rejected with `"at least 1"` —; mixed-frame resolves child→epic with children unmoved — `internal/store/ranking_frame_test.go`; two epics' children resolve to their epics —; same-epic siblings resolve to themselves and only they move —; duplicate representatives rejected with `"both resolve to"` and **no** rank changed —; naming an epic with its own child rejected with `"inside"` in both orders —.

### 5.7 Smoothing (rebalancing)

`smoothRanksIfNeededTx(ctx, tx, triggerRank)` — `internal/store/ranking.go`:
1. `len(triggerRank) < rank.Ceiling(triggerRank)` → no-op, with no read.
2. No row holds `triggerRank` (`atRankQuery`) → no-op: an earlier respace in a repair replaced that key (`TestARepairDoesNotRespaceKeysAlreadyReplaced`). Error → `"smooth: holders: %w"`.
3. The two keys on each side, through the window queries below at `LIMIT 2`; errors → `"smooth: neighbours below: %w"`, `"smooth: neighbours above: %w"`. A side holding two rows has a neighbour a respace could move, its nearer row. A side holding fewer has its neighbour at the workspace's edge, which never moves.
4. `rank.Crowded(triggerRank, movable...)` false → no-op; otherwise `smoothRanksTx(ctx, tx, triggerRank)`, which has no length check of its own. `rankBetweenTx` calls `smoothRanksTx` directly.

The window queries stream from `idx_issues_rank`, an `id` tiebreak being what would make Dolt sort:
```sql
-- belowRankQuery
SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank != '' AND item_rank < ? ORDER BY item_rank DESC LIMIT ?
-- aboveRankQuery
SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank > ? ORDER BY item_rank ASC LIMIT ?
-- atRankQuery
SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank = ?
```

`rankWindowTx(ctx, tx, triggerRank, k)` — `internal/store/ranking.go`: the rows within `k` keys of `triggerRank` on each side, as a `rank.Window`, the rows it moves, and every ranked row once neither side has a key left to widen to. Each side's farthest key stays outside as the bound, clamped to the first or last key, and rows tied with a bound stay outside with it. A side is open only when the trigger is itself the edge. Errors → `"smooth: below: %w"`, `"smooth: above: %w"`, `"smooth: at: %w"`. Rows sort by `compareRankedIssues`.

`smoothRanksTx(ctx, tx, triggerRank)` — `internal/store/ranking.go`:
1. `rank.Respace(triggerRank, read)`, with `read` calling `rankWindowTx`; error → `fmt.Errorf("smooth: %w", err)`. A `whole` result takes every ranked row in place of the window's.
2. Each row whose new key differs from the old is written through `writeRanksTx` as an untouched `rankWrite`, so `updated_at` is **not** changed; error → `fmt.Errorf("smooth: %w", err)`. No window read admits an unranked row, so a respace never ranks an issue.
3. The respace is owed to the `RankObserver` as a `Respace{Rows, Rewritten, LongestKey, Ceiling}`.

`rankRows(ctx, q, query, args…)` — `internal/store/ranking.go`, over a `rowQueryer` (`*sql.DB` or `*sql.Tx`): runs a rank query and returns every row it matches, in the order the query asks for. A respace's reads bound themselves by `LIMIT` and cost the window, and a rank set's reads the frame it reorders.

`nearestRank(ctx, q, query, args…)` — `internal/store/ranking.go`, over a `rowQueryer`: returns the single rank a `LIMIT 1` query selects, mapping `sql.ErrNoRows` to `""`, the open end of the keyspace.

Smoothing is invoked from `RankToTop`, `RankToBottom`, `RankSet` (over each key it mints), `RankAbove`, `RankBelow`, `ranksBetweenTx` (with no length threshold, when a placement's pair of bounds has no room), and `FixRankInversions` (once per rewritten rank after every repair write has landed). It ignores parent/epic frames entirely: the window is whatever is adjacent in the global rank keyspace.

### 5.8 Rank inversions

`rowQueryer` interface with just `QueryContext` so the same loaders run on `*sql.DB` and `*sql.Tx` — `internal/store/ranking.go`.

`liveIssueIDs(ctx)` — `internal/store/ranking.go`: `storage.StatusesInForce(ctx, s)`, then `inFlowStateRows(ctx)`, then `childStatesUnder(ctx, rows, set)`, then `model.StateOf(row.IssueType, row.Status, children[row.ID], set)` per row; each error → `fmt.Errorf("list live issues: %w", err)`. An id is kept when `model.InPlay(row.Retention, state.Category())`: neither archived nor deleted, and not `finished`. Epics get their state by composition over their children's states rather than a column peek; only state columns are read.

`inFlowStateRows(ctx)` — `internal/store/ranking.go`: `SELECT <stateColumnsBare> FROM issues WHERE archived_at IS NULL AND deleted_at IS NULL` — the only rows `model.InPlay` can keep, so a damaged row out of the flow does not fail the read — each row through `scanState`; query and scan errors returned unwrapped.

`loadRankOrder(ctx, q)` — `internal/store/ranking.go`: `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL`, then `slices.SortFunc(order, compareRankedIssues)`; errors `fmt.Errorf("query rank order: %w", err)`, `fmt.Errorf("scan rank order: %w", err)`, `fmt.Errorf("rank order rows: %w", err)`. Every non-deleted issue, closed and archived ones included — the set the rank verbs place among — in key order.

`compareRankedIssues(a, b)` — `internal/store/rank_repair.go`: key order, `strings.Compare` on rank then on id. The id tiebreak makes the sequence deterministic where two rows share a rank; within one frame it is the order `storage.RankAncestry.Compare` lists them in. `separateRankCollisions` sorts with it too.

`rankedIssue{id, rank}` — `internal/store/rank_repair.go`: one row of that sequence.

`projectEdges(edges, position)` — `internal/store/rank_repair.go`: drops any edge with an endpoint outside `position`, so every surviving edge indexes in range. The live set is classified before the order is read, so an issue deleted in between is in one and not the other.

`positions(order)` — `internal/store/rank_repair.go`: maps each id in `order` to its index; `stableTopoOrder`, `invertedEdges` and `blocksCycle` all index through it.

`invertedEdges(order, dependencies, edges)` — `internal/store/rank_repair.go`: over `projectEdges(edges, positions(order))` keeps every edge for which `dependencies.Inverted(model.Issue{ID, Rank} of the dependent, … of the dependency)` (`storage.DependencyOrder`) holds, ranks read from `order`. Pure; no DB access. Doctor counts `len(...)` of this over `storage.LiveDependencies`; `FixRankInversions` produces an order for which it is empty (`TestRepairRankOrderPropertiesAcrossFrames`), so the reported count and the repaired state are one predicate rather than two kept in agreement.

`blocksCycle(order, edges)` — `internal/store/rank_repair.go`: `findBlocksCycle(projectEdges(edges, positions(order)))` over the issues' own edges, never lifted ones, so a path names only issues that wait on each other, an edge between an epic and its own task included; two epics whose tasks wait on each other's both ways are interleaved, not a cycle. Doctor and `FixRankInversions` both ask it over `storage.LiveDependencies`, so Doctor reports a cycle exactly when the repair refuses on one, and names the same path. Pure; no DB access.

### 5.9 Blocks graph helpers

`storage.DependencyEdge{Dependent, Dependency}` — `internal/storage/dependency_order.go` (src = dependent, ranked below; dst = dependency, ranked above); the store's edge type throughout.

`loadBlocksEdges(ctx, q)` — `internal/store/ranking.go`:
```sql
SELECT r.src_id, r.dst_id FROM relations r
JOIN issues src ON src.id = r.src_id
JOIN issues dst ON dst.id = r.dst_id
WHERE r.type = 'blocked-by'
AND src.deleted_at IS NULL AND dst.deleted_at IS NULL
ORDER BY r.src_id, r.dst_id
```
No rank filter; the ORDER BY exists to make DFS adjacency order — and therefore the reported cycle path — deterministic. Errors: `"query blocked-by edges: %w"`, `"scan blocked-by edge: %w"`, `"blocked-by edges rows: %w"`.

`blocksPrecedenceAdj(edges)` — `internal/store/ranking.go`: adjacency `dependency -> []dependent`.

`findBlocksCycle(edges)` — `internal/store/ranking.go`: three-color DFS (`white = 0`, `gray = 1`, `black = 2`) over adjacency keys sorted with `sort.Strings`; on hitting a gray node it slices the current stack from that node and appends it again, returning a repeated-endpoint path `a -> b -> … -> a`; returns nil for an acyclic graph.

### 5.10 The rank repair

Pure and DB-free, in `internal/store/rank_repair.go`; `FixRankInversions` supplies its inputs and applies its outputs.

`rankRewrite{id, newRank}` — `internal/store/rank_repair.go`: one issue whose rank must change, and the value to write.

`blocksCycleError{path}` — `internal/store/rank_repair.go`: `Error()` renders `blocked-by dependency cycle <a -> b -> … -> a> — a cycle has no valid rank order; break it by removing one edge with 'lit dep rm'`.

`repairRankOrder(order, held, constraints)` — `internal/store/rank_repair.go`: `stableTopoOrder(order, constraints)`, then `rankRewrites(holdKeys(anchorRun(target), held))`. `order` is every issue whose place in key order something reads, in key order, and `constraints` are `storage.DependencyOrder.Constraints()` over the live edges, so each joins two frame-mates and none closes a cycle; `held` is every other non-deleted issue (`splitRankOrder`), whose key the repair steps around and writes only where it is shared or a gap beside it has no room. The keys ascend along the merged sequence, so each frame reads its share of it back, and each mover is spaced between the keys beside it.

`stableTopoOrder(order, edges)` — `internal/store/rank_repair.go`: Kahn's algorithm over `projectEdges`, with the ready set held ascending by position in `order` (`slices.Insert` at `sort.SearchInts`), so each step emits the issue that stood earliest in the backlog among those whose dependencies are all placed. An issue falls behind one that stood after it only while it waits on a dependency, so an order that already satisfies every edge comes back unchanged. Ordering by position rather than by id is what keeps the tiebreak off id spelling. When Kahn stalls (`len(sorted) < len(order)`) it returns `&blocksCycleError{path: findBlocksCycle(constraints)}` rather than the partial sequence.

`rankRewrites(sequence []placement)` — `internal/store/rank_repair.go`: walks `sequence` as runs of movers delimited by the placements marked `anchored`, closing the final run at the sentinel index past the end. Each run is spaced into the open interval its neighbouring anchors bound, via `rank.SpacedRanksBetween(lower, upper, len(movers))`; an absent bound is `""`, which that primitive reads as "past that end", so a run at either extreme — and a sequence with no anchors at all — needs no special case. A run with no room inside `rank.MaxLength` widens: `withoutBound(sequence, start, at)` makes the anchor bounding it a mover marked `respaced`, the upper one, or the lower at the open end, and the rewrite starts over, so a landing or repair is not stopped by a gap. With no anchors left the run is the whole sequence between open ends, which always has room, and the walk stays pure, so two clones landing one export write the same rows (`TestRankRewritesWidenPastAGapWithNoRoom`). Any other error → `fmt.Errorf("space %d rank(s) between %q and %q: %w", len(movers), lower, upper, err)`.

`anchorRun(target []rankedIssue) []placement` — `internal/store/rank_repair.go`: marks `anchored` a longest subsequence of `target` strictly increasing by `rank.Anchor` of the stored rank, by patience sort (`keys` computed once, `tails` + `prev`, `sort.Search` over `tails`). The repair does not write issues in the run, so they keep their place and their `updated_at`, and the rewrite count is the count of issues the new order actually moved; smoothing may still re-space their rank strings (see `FixRankInversions`). Movers are spaced into the gap two anchors bound, and two ranks with the same `rank.Anchor` (`"V"` and `"V0"`, or two keys tied on the index prefix) leave none or read in the wrong order, so an anchor's `rank.Anchor` must sort strictly above the one before it, and tied keys come out with one holder and the rest spaced past it (`TestARepairSeparatesKeysTiedOnTheIndexPrefix`). It must also satisfy `rank.Valid`, which the empty `rank.Anchor` of an unranked, malformed or all-zero issue does not; those issues are therefore always movers, which hands them a real rank on the way past.

`holdKeys(sequence, held)` — `internal/store/rank_repair.go`: merges each `held` issue with a non-empty rank, in key order, into `sequence` before the first anchor whose `rank.Anchor` is above its own, as an anchor when its significant rank is `rank.Valid` and above the latest anchor's and as a mover otherwise; so a held issue keeps its key unless an anchor or an earlier held issue holds it or the key is malformed or all zeros, and one holder of a shared key keeps it. A held issue with an empty rank is left out and never written.

`splitRankOrder(order, live, constraints) (ordered, held)` — `internal/store/rank_repair.go`: `ordered` is every issue in `live` or named by a constraint, `held` the rest, both in `order`'s order.

`rankCollision{key, ids}` — `internal/store/rank_collisions.go`: one rank key more than one issue holds, and its holders sorted by id.

`rankCollisions(issues []rankedIssue) []rankCollision` — `internal/store/rank_collisions.go`: groups the issues by rank, skipping an empty rank (unranked, not a key), keeps each key with two or more holders, sorts each key's ids, and returns the collisions sorted by key (an empty, non-nil slice when none). The one definition of a duplicate rank: `Doctor` counts it over `loadRankOrder` (every non-deleted issue), `separateRankCollisions` removes it and `rankFindings` refuses on it over `placedIssues` — the same population.

`placedIssues(export) []rankedIssue` — `internal/store/rank_collisions.go`: the export's issues with a non-empty rank whose retention is not `model.Deleted`, in export order — the population the rank verbs' neighbour lookups read (`deleted_at IS NULL`), so a deleted issue's key, which a verb may mint again, is never a duplicate.

`describeRankCollisions(collisions) string` — `internal/store/rank_collisions.go`: each collision as `%q shared by <ids joined by ", ">`, the collisions joined by `"; "`.

`separateRankCollisions(export) (model.Export, []storage.Rekeyed, error)` — `internal/store/rank_collisions.go`: pure. Takes `placedIssues(export)`; with no `rankCollisions`, returns `export` unchanged and nil. Otherwise sorts them by rank then id and calls `rankRewrites(anchorRun(placed))` with that order as the target, so `anchorRun`'s longest strictly ascending run stays — one holder of each shared key among it — and every other issue is spaced into the gaps it leaves; an error → `fmt.Errorf("separate shared rank keys (%s): %w", describeRankCollisions(collisions), err)`. Returns a copy of the export with each mover's new rank, and one `storage.Rekeyed{IssueID, From, Rank}` per mover, in listed order. Every listing keeps its order; a key with no room beside it, or a malformed one, is a mover rather than a refusal; two clones landing the same export write the same keys. Test-pinned in `internal/store/rank_collisions_test.go`: a generated-export property test (no placed key shared afterwards, listed order kept, empty ranks and deleted issues untouched, exactly the changed keys named with the key each held, no change without a shared key, and — where every key is well formed and no two differ only by trailing zeros — one holder of each shared key keeping it and nobody else moving), and `TestSeparateRankCollisionsLandsAKeyWithNoRoomBesideIt`.

`landExport(export) (model.Export, storage.Landing, error)` — `internal/store/rank_collisions.go`: `storage.BreakParentCycles(export)`, then `storage.HomeStranded` on its result, then `separateRankCollisions` on that (an error returned as is), returning `storage.Landing{Unlooped, Rehomed, Rekeyed}`. Called by `ReplaceFromExport` and `spineWriter.land`, never by `rebuildFromExport`.

`Store.DependencyOrder(ctx) (storage.DependencyOrder, error)` — `internal/store/ranking.go`: `liveIssueIDs(ctx)`, `loadRankAncestry(ctx, s.db)` and `loadBlocksEdges(ctx, s.db)`, each error wrapped `"dependency order: %w"`; returns `storage.NewDependencyOrder(ancestry, storage.LiveDependencies(edges, liveIDs))`, the reading Doctor builds from the same three loads. The queue's annotation reads it once per gather.

`Store.FixRankInversions(ctx) (int, error)` — `internal/store/ranking.go`:
1. `liveIssueIDs(ctx)` **before** the transaction; error → `fmt.Errorf("fix rank inversions: snapshot live set: %w", err)`. The repair mutates only `item_rank`, so closure status is invariant across the write.
2. In `withMutation(ctx, "fix rank inversions", …)`:
   - `loadRankOrder(ctx, tx)`; error → `fmt.Errorf("fix rank inversions: %w", err)`.
   - `loadRankAncestry(ctx, tx)`; error → `fmt.Errorf("fix rank inversions: %w", err)`.
   - `loadBlocksEdges(ctx, tx)`; error → `fmt.Errorf("fix rank inversions: load blocked-by edges: %w", err)`.
   - `live := storage.LiveDependencies(edges, liveIDs)`; `blocksCycle(order, live)` non-empty → `fmt.Errorf("fix rank inversions: %w", &blocksCycleError{path})`, before any write.
   - `constraints := storage.NewDependencyOrder(ancestry, live).Constraints()`; `ordered, held := splitRankOrder(order, liveIDs, constraints)`; `repairRankOrder(ordered, held, constraints)`; error → `fmt.Errorf("fix rank inversions: %w", err)`. Edges inside a group constrain nothing.
   - Every rewrite goes through `writeRanksTx` as a `rankWrite`, touched unless it is `respaced`, which kept its place and only gave a gap room, stamped `s.clock.Now().Format(time.RFC3339Nano)`; error → `fmt.Errorf("fix rank inversions: %w", err)`.
   - `smoothRanksIfNeededTx` per rewritten rank, in a second loop after every write has landed rather than interleaved with them: a pass that re-spaced a window mid-repair would move the anchor ranks the remaining placements were computed against. Error → `fmt.Errorf("fix rank inversions: smooth ranks: %w", err)`.
   - `rerankedCount` is the rewrites that are not `respaced`, assigned rather than accumulated, because `withStampedMutation` may re-run the function after a transient failure rolls its writes back.
3. On mutation error returns `(0, err)`; otherwise `(rerankedCount, nil)`. The count is issues the repair moved, one per issue. Smoothing may rewrite further ranks, anchors included, without changing order or `updated_at`, and those are not counted.

Test-pinned behavior in `internal/store/store_test.go`:
- One dependency blocking two dependents: Doctor reports 2 inversions before, `FixRankInversions` reports 1, 0 after —.
- A pass that creates a new inversion still resolves: 1 before, `>= 1` fixed, 0 after —.
- An epic dependency ranked below its dependent counts as 1 inversion and is fixed —.
- In `internal/store/rank_frames_test.go`: a task waiting on a task in the epic listed after its own is 1 inversion whatever the two tasks' own keys say, and the repair moves an epic and no task; the reverse is none and writes nothing; an edge between an epic and an epic inside it is none; two epics whose tasks wait on each other's are a cycle Doctor names through the epics and the repair refuses on; a mover lands beside a closed issue holding the key a repair over live issues alone would write, and every key stays held once.
- A closed epic dependency yields 0 inversions —.
- Deleted issues yield 0 inversions and 0 fixes —.
- A cycle injected past `AddRelation` makes `FixRankInversions` fail with a message naming the cycle —.

Test-pinned behavior in `internal/store/rank_repair_test.go`, against the pure repair with no database: a band that waits on nothing keeps its ranked order while the dependent it blocks sinks below it; one edge moves only its dependent; an already-ordered sequence produces no writes; duplicate edges change nothing; a cycle returns `blocksCycleError`; unranked issues are always movers and come back with a real rank; ranks that differ only by trailing zeros, and an all-zero rank, never both bound a gap a mover must fill. Two tests cover the same shapes through the store end to end, and a 300-trial property run over random acyclic layerings asserts the repair permutes the backlog without resizing it, leaves no inverted edge, lets an issue fall behind one that stood after it only if a dependency of it is placed no earlier than that one, and writes nothing on a second pass. That property run never reaches smoothing, so a last store test plants every rank longer than `rank.SmoothingThreshold` via `ExecRawForTest` and adds three inverted edges; one `FixRankInversions` call moves three issues, each to a rank past the threshold, and must leave the expected order with no inversions; a second call must return 0 and leave every rank byte-identical.

`seq(ids...)` builds those fixtures' ranks with a field width derived from the length of the run, because ranks compare lexicographically: a fixed two-digit width stops ascending at the tenth id, where `"100"` sorts between `"10"` and `"20"`, which violates the sorted-by-rank precondition `rankRewrites` reads its anchors under.

---

## 6. Cross-cutting notes on these four subsystems

- Every mutation in relations.go and ranking.go runs through `s.withMutation(ctx, <label>, fn)` with labels: `"add relation"`, `"remove relation"`, `"set parent"`, `"clear parent"` (`internal/store/relations.go`), `"rank to top"`, `"rank set"`, `"rank to bottom"`, `"rank above"`, `"rank below"`, `"fix rank inversions"` (`internal/store/ranking.go`).
- Author attribution defaults to the literal `"unknown"` in `writeLabelsTx` (`internal/store/labels.go`), `AddRelation` (`internal/store/relations.go`) and `SetParent` (`internal/store/relations.go`). `CreateIssue` uses `createdBy := "links"` for both the parent edge and the initial labels (`internal/store/store.go`).
- Every rank query filters `deleted_at IS NULL`, but they split on `item_rank != ''`: the `RankToTop`, `RankSet` and `RankToBottom` end queries and the creation placement queries include it (`internal/store/ranking.go`; `internal/store/store.go`); the `RankAbove`/`RankBelow` neighbor queries, the smoothing window, run and bound queries, and `loadRankOrder` do not (`internal/store/ranking.go`).


---

## Import / Export / Export-Delta — raw behavioral inventory

Slice: `internal/store/import_export.go`, `import_bulk.go`, `import_tree.go`, `export_delta.go` and their tests. Supporting types cited from `internal/model`, `internal/storage`, `internal/cli`, `internal/syncfile`, `internal/backup` where the shape of the artifact is defined there.

---

## 1. EXPORT

### 1.1 `Store.Export` — what is collected, in what order

`func (s *Store) Export(ctx context.Context) (model.Export, error)` — `internal/store/import_export.go`.

It reads issues, relations and labels by hand, then every record collection the store declares, and assembles one value (`import_export.go`):

1. `s.ListIssues(ctx, storage.ListIssuesFilter{Limit: 0, IncludeArchived: true, IncludeDeleted: true})` (`import_export.go`). Limit 0 disables the cap (`capLimit` returns the slice unchanged when `limit <= 0`, `internal/store/store.go`). `IncludeArchived`/`IncludeDeleted` true means neither `i.archived_at IS NULL` nor `i.deleted_at IS NULL` is added to the WHERE clause (`store.go`), so **archived and soft-deleted issues are exported**. No other filter is set, so the SQL has no WHERE clause at all. Ordering: the SQL carries no ORDER BY; `ListIssues` sorts the hydrated issues with `slices.SortStableFunc` and the comparator `storage.IssueOrdering(filter.SortBy, ancestry)` returns, which with no `SortBy` specs compares the `rank` key and then the id (`store.go`; `internal/storage/ordering.go`), so **issues are ordered by rank ascending, ties broken by id ascending**.
2. `queryRelations(ctx, s.db, "relations")` (`import_export.go`) — every relation, sorted in Go by `storage.RelationOrdering`: the `created_at` instant, then `src_id`, `dst_id`, `type`.
3. `s.listAllLabels(ctx)` (`import_export.go`) — `SELECT issue_id, label, created_at, created_by FROM labels ORDER BY issue_id ASC, label ASC` (`store.go`).
4. `putRecords(ctx, s.db, s.records.All(), export)` (`import_export.go`) — each declared collection in declaration order, every table read by `selectStored` (its declared columns, `ORDER BY` its key) and the rows set by the declaration's `Put`, decoded and sorted in its order, never nil (`internal/store/records_sql.go`; `internal/model/record_collections.go`):
   - comments — `SELECT id, issue_id, body, created_at, created_by FROM comments ORDER BY id`, sorted in Go by `model.CommentOrdering`: the `created_at` instant, then `id`.
   - events — `SELECT id, issue_id, action, reason, actor, created_at, stream_id, workspace_id FROM issue_events ORDER BY id` and `SELECT event_id, field, from_value, to_value FROM issue_event_changes ORDER BY event_id, field`. The change rows are grouped under their events (`groupStored`) into `IssueEvent.Changes`, so **an event's changes are ordered by field name ascending**; the events are then sorted by `model.EventOrdering` — the `created_at` instant, then id.
   - purges — `SELECT issue_id, issue_created_at, purged_at, purged_by FROM purges ORDER BY issue_id, issue_created_at`, both timestamps parsed through `time.Parse(time.RFC3339Nano, …)`, sorted by `purgeKeyOrder`, so **purge records are ordered by issue id, then birth ascending**.
   - plan reviews — `SELECT id, issue_id, plan_digest, verdict, laws, created_at, created_by FROM plan_reviews ORDER BY id`, `laws` through `splitLaws`, then sorted by `model.PlanReviewOrdering` — the `created_at` instant, then id.

Any read error is returned with a zero `model.Export{}` (`import_export.go`).

The returned value (`import_export.go`) is `putRecords` over:

```go
model.Export{Version: model.ExportVersion, WorkspaceID: s.workspaceID, ExportedAt: s.clock.Now(), Issues: issues, Relations: rels, Labels: labels}
```

`Version` is `model.ExportVersion` (7). `ExportedAt` is wall-clock UTC at export time.

Export does **not** re-check hydration; the comment at `import_export.go` states `hydrateIssues` guarantees every issue is hydrated, and `Issue.MarshalJSON` is the boundary that rejects partial values.

### 1.2 The `model.Export` JSON envelope

`internal/model/model.go`:

```go
type Export struct {
	Version     int          `json:"version"`
	WorkspaceID string       `json:"workspace_id"`
	ExportedAt  time.Time    `json:"exported_at"`
	Issues      []Issue      `json:"issues"`
	Relations   []Relation   `json:"relations"`
	Comments    []Comment    `json:"comments"`
	Labels      []Label      `json:"labels"`
	Events      []IssueEvent `json:"events"`
	Purges      []Purge      `json:"purges"`
	PlanReviews []PlanReview `json:"plan_reviews"`
	ConfigApplies []ConfigApply `json:"config_applies"`
}
```

No `omitempty` anywhere on the envelope — all eleven keys are always emitted, in this order. Slices from `Store.Export` are never nil (each list helper initializes `out := []model.X{}`, e.g. `store.go`, `1885`, `1908`; `hydrateIssues` returns `[]model.Issue{}` for zero rows, `store.go`), so empty tables serialize as `[]`, not `null`.

### 1.3 The serialized issue object

`Issue` has a custom `MarshalJSON` (`model.go`) that emits the **wire struct `issueJSON`** (`model.go`), not the in-memory `Issue` (`model.go`). The wire struct, in emission order:

```go
type issueJSON struct {
	ID          string                `json:"id"`
	Title       string                `json:"title"`
	Description string                `json:"description"`
	Prompt      string                `json:"prompt,omitempty"`
	Plan        string                `json:"plan,omitempty"`
	Status      *StatusName           `json:"status,omitempty"`
	Category    *Category             `json:"category,omitempty"`
	Priority    Priority              `json:"priority"`
	IssueType   IssueType             `json:"issue_type"`
	Topic       string                `json:"topic"`
	Assignee    string                `json:"assignee,omitempty"`
	Rank        string                `json:"rank"`
	Lane        string                `json:"lane"`
	Labels      []string              `json:"labels"`
	FollowsUp   string                `json:"follows_up,omitempty"`
	CreatedAt   time.Time             `json:"created_at"`
	UpdatedAt   time.Time             `json:"updated_at"`
	ClosedAt    *time.Time            `json:"closed_at,omitempty"`
	Resolution  *lifecycle.Resolution `json:"resolution,omitempty"`
	RedirectTarget *string            `json:"redirect_target,omitempty"`
	ArchivedAt     *time.Time         `json:"archived_at,omitempty"`
	DeletedAt      *time.Time         `json:"deleted_at,omitempty"`
}
```

Marshal rules (`model.go`):

- If `i.pendingHydration` → error `"issue %s requires store hydration"` (`model.go`).
- If `i.lifecycle == nil` → error `"issue %s has no hydrated lifecycle"` (`model.go`).
- `status`, `closed_at`, `resolution`, `redirect_target` are populated **only when the lifecycle exposes a Status capability** (`model.go`). Containers (`epic`) expose none, so an epic's JSON object has **no `status`, no `closed_at`, no `resolution`, no `redirect_target` keys at all**; a leaf with no status omits `status` too.
- `category` is always emitted: the lifecycle's `Category()` — a leaf's status's category, an epic's derived one (`model.go`).
- `archived_at`/`deleted_at` come from `lifecycle.RetentionTimestamps(i.Retention())` (`model.go`); both omitted when nil (a Live issue).
- `Labels` has no `omitempty`, so `"labels": null` appears when the slice is nil, `[]` when empty-non-nil.
- `Priority` is `type Priority int` (`internal/model/priority.go`) with constants `PriorityNormal = 0`, `PriorityUrgent = 1` (`priority.go`) — serializes as a bare **integer**.
- `IssueType` is `type IssueType string` (`internal/model/issue_type.go`) with values `"task"`, `"feature"`, `"bug"`, `"chore"`, `"epic"` (`issue_type.go`) — serializes as a **string**.
- `StatusName` = `lifecycle.StatusName`, a string naming a status of the workspace's set (`internal/model/lifecycle/status_set.go`); `Category` = `lifecycle.Category`, one of `"not_started"`, `"active"`, `"finished"`.
- `Resolution` = `lifecycle.Resolution`, a string (`model.go`; `internal/model/lifecycle/resolution.go`), values `"duplicate"`, `"superseded"`, `"obsolete"`, `"wontfix"`.
- `time.Time` fields serialize as Go's RFC3339 with nanoseconds (encoding/json default).

`model.IssueWireFields()` (`model.go`) derives the wire key list by reflecting over `issueJSON`, skipping `json:"-"` and falling back to the Go field name for an empty tag.

Fully worked leaf issue:

```json
{
  "id": "links-auth-3f2a",
  "title": "Add login",
  "description": "Body text",
  "prompt": "agent instructions",
  "status": "closed",
  "category": "finished",
  "priority": 1,
  "issue_type": "task",
  "topic": "auth",
  "assignee": "brandon",
  "rank": "0|hzzzzz:",
  "lane": "alpha",
  "labels": ["reviewed", "urgent"],
  "created_at": "2026-08-27T10:00:00.123456789Z",
  "updated_at": "2026-08-27T11:00:00Z",
  "closed_at": "2026-08-27T12:00:00Z",
  "resolution": "duplicate",
  "redirect_target": "links-auth-9c11",
  "archived_at": "2026-08-27T13:00:00Z",
  "deleted_at": null
}
```

(In practice `archived_at` and `deleted_at` are mutually exclusive — `retentionColumns`/`RetentionTimestamps` cannot express both, `internal/store/store.go` — and `deleted_at` is omitted entirely rather than `null` when absent.)

Minimal epic (no status axis, Live, no prompt/assignee):

```json
{
  "id": "links-auth-11aa",
  "title": "Auth epic",
  "description": "",
  "category": "not_started",
  "priority": 0,
  "issue_type": "epic",
  "topic": "auth",
  "rank": "0|hzzzzz:",
  "lane": "",
  "labels": [],
  "created_at": "2026-08-27T10:00:00Z",
  "updated_at": "2026-08-27T10:00:00Z"
}
```

### 1.4 The other six record shapes

`model.Relation` (`model.go`) — no omitempty on any field:

```go
SrcID     string       `json:"src_id"`
DstID     string       `json:"dst_id"`
Type      RelationType `json:"type"`
CreatedAt time.Time    `json:"created_at"`
CreatedBy string       `json:"created_by"`
```

```json
{"src_id":"links-a-1","dst_id":"links-b-2","type":"blocked-by","created_at":"2026-08-27T10:00:00Z","created_by":"links"}
```

`model.Comment` (`model.go`):

```json
{"id":"cmt-...","issue_id":"links-a-1","body":"text","created_at":"2026-08-27T10:00:00Z","created_by":"tester"}
```

`model.Label` (`model.go`) — note the JSON key is `name` while the DB column is `label`:

```json
{"issue_id":"links-a-1","name":"urgent","created_at":"2026-08-27T10:00:00Z","created_by":"tester"}
```

`model.IssueEvent` (`model.go`):

```go
ID          string        `json:"id"`
IssueID     string        `json:"issue_id"`
Action      string        `json:"action,omitempty"`
Reason      string        `json:"reason"`
Actor       string        `json:"actor"`
CreatedAt   time.Time     `json:"created_at"`
Attribution Attribution   `json:"attribution,omitzero"`
Changes     []FieldChange `json:"changes"`
```

`FieldChange` (`model.go`): `{"field":..,"from":..,"to":..}`, no omitempty.

`Attribution` (`model.go`) has unexported fields and a custom marshal via `attributionWire` (`model.go`): `{"stream":"…","workspace":"…"}` with both `omitempty`. `omitzero` on the event field means an absent pair emits **no `attribution` key at all** (`model.go` — `IsZero` is what encoding/json consults).

```json
{
  "id": "evt-6f4c…",
  "issue_id": "links-a-1",
  "action": "start",
  "reason": "picked up",
  "actor": "agent",
  "created_at": "2026-08-27T10:00:00Z",
  "attribution": {"stream":"s-abc","workspace":"ws-1"},
  "changes": [{"field":"status","from":"open","to":"plan"}]
}
```

`model.Purge` (`purge.go`) — no omitempty: `{"issue_id":..,"issue_created_at":..,"purged_at":..,"purged_by":..}`.

`model.PlanReview` (`plan_review.go`) — no omitempty; `plan_digest` is the hex SHA-256 of the judged plan text, `laws` the cited tokens sorted, each once:

```json
{"id":"rvw-…","issue_id":"links-a-1","plan_digest":"<64 hex chars>","verdict":"fail","laws":["one-source-of-truth"],"created_at":"2026-08-27T10:00:00Z","created_by":"grace"}
```

### 1.5 Export decode (`Export.UnmarshalJSON`) — older versions

`model.go`. Decodes into a private struct embedding `current` — `Export` without its methods, so every field is read by its tag — that additionally accepts `"history"` (`model.go`), then copies the `current` fields across with `Version` set to `model.ExportVersion` (`model.go`).

If `raw.Version < 2 && len(raw.History) > 0` (`model.go`), every `v1ExportHistory` row (`model.go`: `issue_id`, `action`, `from_status`, `to_status`, `reason`, `created_by`, `created_at`) is converted into an `IssueEvent` (`model.go`) with:
- `ID` = `v1EventID(...)` = `"evt-v1-" + hex(sha256(issueID|action|fromStatus|toStatus|createdBy|createdAt.RFC3339Nano)[:8])` — 16 hex chars after the prefix (`model.go`).
- `Actor` = the v1 `created_by`.
- `Changes` = exactly one `{"field":"status","from":<from_status>,"to":<to_status>}` (`model.go`).

These are **appended** to any already-present `events`.

If `raw.Version < 3` (`model.go`), every relation's `Type` is replaced by `RelationTypeFromStored(string(Type))`, so a v1/v2 `"blocks"` edge decodes as `"blocked-by"` with its endpoints unchanged.

Each issue is read as a row (`issueJSON.row`), and the rows go to `SetIssues(rows, raw.Version < 7)` (`model.go`). If `raw.Version < 7`, `upgradeNamedStatuses` (`internal/model/status_upgrade.go`) carries the file onto named statuses: each `in_progress` ticket takes the phase its history puts it in, and history is rewritten to hold one status and no phase (a `phase` event becomes a `move`). Then `SetIssues` hydrates every leaf under the status set the export's own `config_applies` put in force (`model.go`).

Issue decode (`issueJSON.row`, `model.go`; `Issue.UnmarshalJSON` alone always refuses, since an issue decodes only inside an export): fields copied straight through; `retention` from `lifecycle.RetentionFromTimestamps(archived_at, deleted_at)` (`model.go`); then a two-way dispatch (`model.go`):
- container type → an epic row with `pendingHydration = true`, `lifecycle = nil` (so it cannot be re-marshaled until the store hydrates it),
- non-container → a leaf row with the `status` parsed by `ParseStatusName` and `closed_at`/`resolution`/`redirect_target`; no `status` field → `issue <id>: a leaf without a status field`, an empty or malformed one → `issue <id>: <parse error>`.

Attribution decode collapses a half pair to the zero value via `NewAttribution` (`model.go`): stream-without-workspace or workspace-without-stream becomes "unattributed", silently.

### 1.6 On-disk layout of exported artifacts

Three write surfaces consume `Store.Export`:

**(a) `lit export` to stdout** — `internal/cli/cli.go`. No flags other than the shared set; `writeJSON(stdout, export)` (`cli.go`), which is `json.NewEncoder(w)` with `SetIndent("", "  ")` then `Encode` (`cli.go`). So: **two-space indent, one trailing newline** (Encoder.Encode appends `\n`), single JSON object, HTML escaping on (encoder default). Comment at `cli.go`: "Export is JSON-only — there is no text representation of a full database export."

**(b) Backup snapshots** — `internal/backup/backup.go`. `Take(ctx, storageDir, keep, read)`, the one writer, holds `<storageDir>/.links-backups.lock` while it reads, writes and prunes:
- directory `filepath.Join(storageDir, "backups")`, created with mode `0o755`.
- filename `syncfile.ContentHash(export) + ".json"`: a snapshot is named by its content, `exported_at` left out, so a take of content the set already holds replaces the snapshot of that name, which becomes the newest, and the set holds each content once; `Taken.Refreshed` says whether the name already existed.
- written via `syncfile.WriteAtomic`.
- returns `Taken{Snapshot, Refreshed}`, `Snapshot{Path, Name, Created (mtime UTC), Size}` with tags `json:"path"`, `"name"`, `"created"`, `"size"`.
- `List` reads that dir, skips directories and any entry not ending in `.json`; a missing dir returns `[]Snapshot{}` and no error.
- `Take` refuses `keep <= 0` before it reads (test `internal/backup/backup_test.go`); `backupCreateLeaf` defaults `--keep` to `backup.Budget` (20), and the restore prunes to it (`internal/cli/backup.go`).

**(c) Sync file** — `internal/syncfile/syncfile.go`. `WriteAtomic(path, export)`:
- `marshalExport` = `json.MarshalIndent(export, "", "  ")` **plus a trailing `'\n'`** (`syncfile.go`).
- `os.MkdirAll(dir, 0o755)`, then `atomicfile.WriteFile(cleanPath, payload, 0o600, atomicfile.Durable)`; a failure is `write sync file: %w` (`syncfile.go`).
- returns `hashPayload(payload)` — the content hash of the bytes written.

There is **no manifest or index file**: `backup.List` derives the listing by reading the directory (`backup.go`).

`lit backup list` prints `"%s %s %d %s\n"` = name, created (mtime, RFC3339), size, path (`cli/backup.go`). `lit backup create` prints `"%s %s\n"` = name, path (`cli/backup.go`).

---

## 2. EXPORT DELTA (`export_delta.go`)

### 2.1 What "delta" means here

It is **not** a commit range, checkpoint, or timestamp comparison. It is a pure value diff between **two `model.Export` values held in memory**: `diffExports(records model.Registry, prev, next model.Export) (exportDelta, error)` (`export_delta.go`); its one error is a record a declaration refuses to encode — an event change naming no field — found before any table is touched (`export_delta.go`). `prev` is "what the live tables currently hold"; `next` is "what they must hold". No SQL query is issued to compute it (`export_delta.go`: "pure: the SQL lives in applyExportDelta").

Who supplies `prev`:
- `writeWholeExportTx` supplies `model.Export{}` — the empty export — after having deleted every row, making a restore or a rebuild the degenerate "everything is an add" case (`import_export.go`).
- `spineWriter` owns `landed`, seeded by an actual `Store.Export(ctx)` read of the spine branch in `newSpineWriter` (`internal/store/sync_reconcile.go`), and advanced to the landed export only after a successful landing (`sync_reconcile.go`). The comment at `export_delta.go` states the previous export is never taken from a caller's belief.

### 2.2 The delta record types

```go
type tableDelta[K comparable, R any] struct {
	remove []K
	change []rowChange[R]
	add    []R
}

type rowChange[R any] struct {
	was, now R
}
```
`export_delta.go`. `empty()` is `len(remove)==0 && len(change)==0 && len(add)==0` (`export_delta.go`).

```go
type exportDelta struct {
	issues    tableDelta[model.ID, model.Issue]
	relations tableDelta[relationKey, model.Relation]
	labels    tableDelta[labelKey, model.Label]
	records   []recordDelta
}

type recordDelta struct {
	shape model.TableShape
	rows  tableDelta[model.RowKey, model.Row]
}
```
`export_delta.go`; `records` holds one `recordDelta` per collection the registry declares, in declaration order, and `empty()` at `export_delta.go` is true only when the issues, relations and labels deltas and every record delta are empty. These are unexported Go values — **the delta is never serialized to disk or JSON anywhere**.

Key types (`internal/store/row_writes.go`): `relationKey{srcID, dstID model.ID; kind model.RelationType}` = the relations PRIMARY KEY; `labelKey{issueID model.ID; name string}` = labels PRIMARY KEY; each binds through `values()`. Issues key on their `model.ID`; a record collection's rows (`model.Row`, from the declaration's `Rows`) key on their stored key, `model.RowKey` — the main table's key columns' cells, so a purge record keys on its issue id and its birth spelled in UTC RFC3339Nano by the declaration's instant column (`export_delta.go`; `internal/model/stored.go`).

### 2.3 Add / modify / delete representation

`diffTable` (`export_delta.go`):

```go
for _, row := range live {            // iterate the SLICE, so order is the caller's, not map order
    if _, ok := wantedByKey[key(row)]; !ok {
        delta.remove = append(delta.remove, key(row))
    }
}
for _, row := range wanted {
    have, ok := liveByKey[key(row)]
    switch {
    case !ok:
        delta.add = append(delta.add, row)
    case !same(have, row):
        delta.change = append(delta.change, rowChange[R]{was: have, now: row})
    }
}
```

So: **delete** = a live key the wanted rows lack, in `remove`; **add** = a wanted row whose key live lacks, in `add`; **modify** = a wanted row whose value differs from the live row under the same key, in `change` as `rowChange{was, now}`. A changed row is written in place, naming only this binary's columns, so a column a newer schema added keeps its value and no `ON DELETE CASCADE` fires on the row's children (`export_delta.go`).

Comparison is each table's `same`:
- issues, relations, labels → their writer's `same` (`issueWrites.same`, `relationWrites.same`, `labelWrites.same`, `row_writes.go`): `reflect.DeepEqual` over the value tuple the writer binds (`issueRowValues`, `relationRowValues`, `labelRowValues`), *not* the model value, so a row is "changed" exactly when its in-place write changes the stored row.
- comments, events, purges, plan reviews → `sameStored`, `model.Stored.Equal` over the cells the record's tables hold, nested rows included (`export_delta.go`).

Determinism: iteration is over the input slices, not maps (`export_delta.go`), so identical inputs produce an identical statement sequence.

### 2.4 The cascade rule

`diffExports` computes the issues diff **first**, then `survivors := cascadeSurvivors(prev.Issues, issues.remove)` (`export_delta.go`). `cascadeSurvivors` (`export_delta.go`) builds `doomed` from the removal keys and returns the complement over `prev.Issues` — survival is read off the issues diff, never recomputed. The removal keys are only the issues `next` lacks, so a changed issue survives and keeps its children (`export_delta.go`).

Each child table's `live` side is then `prev`'s rows **filtered to survivors** (`export_delta.go`):
- relations survive iff `survivors[r.SrcID] && survivors[r.DstID]` (`filterRows`, `export_delta.go`) — either endpoint dying kills the edge.
- labels: `survivors[l.IssueID]` (`filterRows`, `export_delta.go`).
- comments, events, plan reviews: `records.Cut(prev, survivors)` keeps each owned record whose issue survives (`export_delta.go`; `internal/model/records.go`).

Purge records are diffed against `prev.Purges` **unfiltered**: the purge declaration is store-wide, so the cut leaves it — a purge record references no issue row and nothing cascades into it (`export_delta.go`).

Nested `issue_event_changes` get no layer: an event's stored form carries its change rows, so an event whose `Changes` differ is a changed value under `sameStored`, written in place by `updateStored` (`records_sql.go`): `storedDelta` (`records_sql.go`) diffs its main row and then each nested table's rows by key with `diffTable`, and each is applied through `applyRowDelta` over `cellWrites(table)` — a dropped row deleted, a row whose cells differ written in place, a new row inserted. The main row is diffed like a nested table, so an event whose only change is in its change rows writes no `issue_events` row (`records_sql.go`).

### 2.5 Application order and SQL

`applyExportDelta(ctx, tx, delta)` (`export_delta.go`) runs the table deltas in this fixed order — **issues, relations, labels**, then each record collection in declaration order, **comments, events, purges, plan reviews** — and within each table **all removes, then all in-place writes, then all adds** (`applyTableDelta`, `export_delta.go`). The removal row count is discarded (`export_delta.go`).

Statements bound per table:

| table | delete | in-place write | insert |
|---|---|---|---|
| issues | `issueWrites.deleteRow` by `id` | `issueWrites.updateRow` | `issueWrites.insertRow` |
| relations | `relationWrites.deleteRow` by `src_id, dst_id, type` | `relationWrites.updateRow` | `relationWrites.insertRow` |
| labels | `labelWrites.deleteRow` by `issue_id, label` | `labelWrites.updateRow` | `labelWrites.insertRow` |
| comments | by `id` (`deleteStored`, `records_sql.go`) | the declared non-key columns by key (`updateStored`, `records_sql.go`) | the declared columns (`insertStored`, `records_sql.go`) |
| events | `issue_events` by `id`, its change rows by the cascade (`deleteStored`, `records_sql.go`) | `issue_events` and its `issue_event_changes` rows, each diffed by key (`updateStored`, `records_sql.go`) | `issue_events`' declared columns + N `issue_event_changes` rows (`insertStored`, `records_sql.go`) |
| purges | by `issue_id` and `issue_created_at` (`deleteStored`, `records_sql.go`) | the declared non-key columns by key (`updateStored`, `records_sql.go`) | the declared columns (`insertStored`, `records_sql.go`) |
| plan_reviews | by `id` (`deleteStored`, `records_sql.go`) | the declared non-key columns by key (`updateStored`, `records_sql.go`) | the declared columns (`insertStored`, `records_sql.go`) |

Every statement is a `rowWrites` one (§ ROW_WRITES, `row_writes.go`): the issues, relations and labels writers are package values, and a record table's are `cellWrites(shape)`. A column the writer does not name keeps its value. An in-place write and a delete each fail unless they changed exactly one row (`removeRow`, `updateRow`), and every error names the verb, the table and the key values (§ ROW_WRITES).

### 2.6 Where a delta is committed

`replayDeltaOnScratch(ctx, delta, stamp, meta)` (`sync_reconcile.go`): under `withCommitLock`, one `attemptMutation` whose body is `applyExportDelta`, then `setMetaRows` of `meta`. Deliberately a **single attempt** with no self-rotating transient retry (`sync_reconcile.go`); errors bubble to the outer scratch-rebuilding retry. Error text: `"begin %s tx: %w"` with `stamp.Message` interpolated (`commit_lock.go`).

`spineWriter.land` does `s.checkout(<spine branch>)` first, unconditionally (`sync_reconcile.go`, error `"switch to reconcile spine branch %q: %w"`), then `landed, landing, err := landExport(next)` (an error returned as is), then `diffExports(w.store.records, w.landed, landed)` (an error returned as is), then `replayDeltaOnScratch(ctx, delta, stamp)`, then advances `w.landed = landed` only on success and returns `landing` (`sync_reconcile.go`).

`commitStamp` (`internal/store/commit_lock.go`): `Message string`, `Date time.Time` (non-zero → `--date`, second-granular), `Author string` (non-empty → `--author "Name <email>"`), `AllowEmpty bool`.

### 2.7 What the delta tests pin

`internal/store/export_delta_test.go`:

- `TestExportDeltaMatchesFullRewriteAcrossEveryChangeShape` drives two stores through the same state sequence — one via `rebuildFromExport(..., commitStamp{Message:"rewrite"})`, one via `applyDeltaForTest` — and after every step asserts `reflect.DeepEqual` on `Issues`, `Relations`, `Comments`, `Labels`, `Events`, `Purges` (`assertSameRows`), and also checks the delta store's `Purges` directly against the state's own, since both paths share `applyExportDelta`. The envelope (`workspace_id`, `exported_at`) is explicitly excluded.
- The state sequence (`buildDeltaScenarioStates`), named: `"epic with two children"`, `"one field edited on one issue"`, `"comment added"`, `"label added"`, `"relation spanning two issues added"`, `"relation endpoint rewritten"`, `"issue added"`, `"issue removed outright"`, `"issue purged"`. `"issue removed outright"` is synthesized by `withoutIssue` dropping the issue plus every relation touching it and every comment/label/event referencing it — the shape a merge projection yields for a row removed without a purge record. `"issue purged"` is the previous export with `model.Declared().ApplyPurges` over its purge records and one more — a purge as a merge hands it on.
- `TestExportDeltaRewritesARelationChangedOutsideItsKey`: changing only `CreatedBy` from `"first"` to `"second"` on a relation with a stable `(a,b,blocked-by)` key yields exactly one `relations.change`, `was.CreatedBy == "first"` and `now.CreatedBy == "second"`, no `relations.remove` and no `relations.add`, and **zero** issues work.
- `TestExportDeltaWritesAChangedIssueInPlaceAndLeavesItsChildren`: retitling issue `touched` yields exactly one `issues.change` (`now.Title == "after"`), no `issues.remove` and no `issues.add`, and relations/comments/labels/events deltas all empty — including a `touched -> untouched` spanning relation.
- `TestExportDeltaLeavesAnUnchangedBacklogAlone`: the delta from an export to itself over the declared collections (`diffExports(model.Declared(), export, export)`) must be `empty()`.
- `TestExportDeltaLeavesTheIssueRowAloneWhenOnlyALabelMoves`: adding label `urgent` to the hydrated `Labels` slice plus a labels row → `issues` delta empty, `labels.add == [{IssueID:"a",Name:"urgent"}]`, `labels.remove` empty, and comments/events deltas empty.
- `TestExportDeltaLeavesAnEpicsRowAloneWhenAChildCloses`: closing a child moves the epic's hydrated value but not its row → exactly one `issues.change`, the child's, no `issues.remove` and no `issues.add`.
- `TestExportDeltaDropsARemovedIssueWithoutResurrectingItsChildren`: removing issue `gone` → `issues.remove == ["gone"]`, `issues.add` empty, comments and events deltas both empty.
- `TestADeltaLeavesWhatANewerSchemaAddedStanding`: on a store given a column on `issues`, a column on `issue_event_changes` and a `future_child` table `ON DELETE CASCADE` from issues, none of which this binary names, a delta that changes an issue, a label and one event's change rows and removes an issue leaves the tables this binary names row-for-row as a full rewrite of `next`; every kept issue keeps its column's value, every change row the event kept keeps its value while the added one takes the column default, and `future_child` loses only the removed issue's row.
- Fixture helpers pin that a bare `model.Issue` literal cannot be diffed: `hydratedIssue` uses `model.HydrateStatus` and `hydratedEpic` uses `model.HydrateAllOf`, because `issueRowValues`' accessors panic on an unhydrated issue.

---

## 3. IMPORT — `ReplaceFromExport` / `rebuildFromExport` (`import_export.go`)

### 3.1 Entry point and transaction

`func (s *Store) ReplaceFromExport(ctx context.Context, export model.Export) (storage.Replacement, error)` (`import_export.go`) is the restore. It runs under `withStampedMutation` with `commitStamp{Message: "replace from export"}` — the Dolt commit message for a restore is the literal string **`replace from export`** — i.e. under the commit lock, inside one `sql.Tx` that `commitWorkingSetOnce` commits, with the transient-GC retry wrapping the whole attempt (`commit_lock.go`). So it **is transactional** at the SQL level and **does commit** a Dolt commit. Inside the transaction it reads every held ticket's id, title and created_at (`heldTicketsTx`, id order) before the clear, and returns a `storage.Replacement` of `removedBy(held, landed)` — each held ticket with no landed row under its id or one born at another instant — the `storage.Landing` `landExport` computed, and the collections the export predates whose held rows it kept (`Kept`), assigned on every attempt so a retried mutation returns the committing attempt's; on error it returns the zero `storage.Replacement`.

`func (s *Store) rebuildFromExport(ctx context.Context, export model.Export, stamp commitStamp) error` (`import_export.go`) is the same transaction under the caller's stamp without `landExport`: `RebuildCandidate` writes the recovery candidate through it with `commitStamp{Message: "replace from export"}`, so the verify gate's row counts and id set compare against the dump, and tests plant states through it.

### 3.2 What it does

The restore's transaction body (`import_export.go`):

```go
held, err := heldTicketsTx(ctx, tx)
if err != nil {
    return err
}
restored, kept, err := s.restoreRecords(ctx, tx, export)
if err != nil {
    return err
}
landed, landing, err := landExport(restored)
if err != nil {
    return err
}
replacement = storage.Replacement{Removed: removedBy(held, landed), Landing: landing, Kept: kept}
return writeWholeExportTx(ctx, tx, s.records, landed)
```

The rebuild's is `restoreRecords` then `writeWholeExportTx(ctx, tx, s.records, restored)`. `restoreRecords` (`import_export.go`) is `held, err := putRecords(ctx, tx, s.records.StoreWide(), model.Export{})` (error returned as is), then `s.records.Restore(export, held)`: each owned collection's rows are the export's, each store-wide collection follows its restore rule, and the purges landed cut the result (`Registry.ApplyPurges`, `internal/model/records.go`); a key held with different content that the collection's tie does not settle → `model.RecordConflictError`. `writeWholeExportTx` (`import_export.go`):

```go
var tables []string
for _, c := range records.All() {
    shape := c.Shape()
    for _, table := range append(slices.Clone(shape.Nested), shape.Main) {
        if !slices.Contains(auditLogTables, table.Table) {
            tables = append(tables, table.Table)
        }
    }
}
for _, table := range append(tables, "labels", "relations", "issues") {
    if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
        return fmt.Errorf("clear %s: %w", table, err)
    }
}
delta, err := diffExports(records, model.Export{}, export)
if err != nil {
    return err
}
return applyExportDelta(ctx, tx, delta)
```

A restore never un-purges: the store's own purge records are read before the clear and unioned with the export's (the purge declaration's `UnionWithHeld` rule, the earlier record kept for a key the two hold differently), and the export is cut by the union (`ApplyPurges`), so a backup taken before a purge lands without the purged issue and every record survives the rewrite (`import_export.go`; `internal/model/record_collections.go`). Pinned by `TestRestoreNeverUnpurges` (`internal/store/purge_test.go`).

A restore lands a hierarchy with no parent loop: `storage.BreakParentCycles` (`01-data-model.md`) cuts one edge of each loop the cut export holds, the edge held by the member with the greatest id. Pinned by `TestRestoreCutsALoopTheExportHolds` (`internal/store/hierarchy_cycle_test.go`): an export with a two-epic loop lands, `Landing.Unlooped` names the greater id's edge onto the lesser, and `ListIssues` reads after.

A restore lands every ticket inside an epic: `storage.HomeStranded` (`01-data-model.md`) moves each ticket the cut export holds outside one — a backup from before migration v7 holds top-level leaves, and one taken before a purge can hold a child of the purged epic, whose edge the cut removed. Pinned by `TestRestoreHomesWhatTheBackupLeavesOutsideAnEpic` (`internal/store/rehome_test.go`).

A restore lands every rank key held by one issue: `separateRankCollisions` gives the issues of the cut export that share a key new keys, in listed order, after the homing (`04-store-operations.md`). Pinned by `TestRestoreSeparatesASharedRankKey` (`internal/store/rank_collisions_test.go`).

Deletion order is every declared record table but the audit log's, each collection's nested tables before its main table, in declaration order, then `labels, relations, issues` — under the declared registry `comments, purges, plan_reviews, labels, relations, issues`. `issue_events` and `issue_event_changes` (`auditLogTables`) are deliberately **not** named — they cascade from `issues`, so a history row whose issue is gone is the orphan history Doctor reports and a rebuild must reproduce (`import_export.go`). Error text: `"clear labels: …"`, `"clear comments: …"`, etc.

Because `prev` is the empty export, every row in the input is an add and nothing is a remove.

### 3.3 Accepted input shape

The input is a `model.Export` value. On the CLI path it arrives from `syncfile.Decode(data)` → `json.Unmarshal` into `model.Export` (`internal/syncfile/syncfile.go`), i.e. the shape in §1.2 with the v1 `history` fallback of §1.5. `json.Unmarshal` here does **not** disallow unknown fields — unrecognized top-level keys are silently ignored (`syncfile.go`).

Field-by-field parsing/normalization happens in `issueRowValues` (`import_export.go`), the tuple `issueWrites` binds; `rowWritesOf` (`row_writes.go`) assembles its insert from `issueWrites`' column list, keyed on `id` (`import_export.go`), as:

```sql
INSERT INTO issues(id, title, description, agent_prompt, work_plan, status_name, priority, issue_type, topic, assignee, item_rank, lane, follows_up, created_at, updated_at, closed_at, resolution, redirect_target, archived_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
```
Its in-place write sets every column but `id` where `id` matches, from the same tuple (`updateRow`, `row_writes.go`).

Value-by-value (`import_export.go`):

| column | value | rule |
|---|---|---|
| `id` | `issue.ID` | verbatim |
| `title` | `issue.Title` | verbatim |
| `description` | `issue.Description` | verbatim |
| `agent_prompt` | `nullableString(issue.Prompt)` | `""` → SQL NULL (`store.go`) |
| `work_plan` | `issue.Plan` | verbatim; `""` stays `""` |
| `status` | `statusForStorage(issue)` | leaf → `sql.NullString{string(status.Value), Valid:true}`; container (no Status capability) → **NULL** (`store.go`) |
| `priority` | `model.CanonicalPriority(int(issue.Priority))` | any int ≠ 1 coerces to 0; 1 stays 1 (`priority.go`). **Never rejects** — legacy out-of-range priorities are coerced so the CHECK constraint cannot fail a restore (`import_export.go`) |
| `issue_type` | `issue.IssueType` | verbatim, no parse gate on this path |
| `topic` | `storedTopic(issue.Topic)` | `issueid.NormalizeSlug`: lowercased, non-`[a-z0-9]` runs collapsed to single `-`, trimmed of `-` (`internal/issueid/slug.go`); an empty result becomes the literal **`misc`** (`import_export.go`) |
| `assignee` | `issue.AssigneeValue()` | |
| `item_rank` | `issue.Rank` | verbatim |
| `lane` | `issue.Lane` | verbatim |
| `follows_up` | `nullableString(issue.FollowsUp)` | `""` → SQL NULL (`store.go`) |
| `created_at` | `issue.CreatedAt.Format(time.RFC3339Nano)` | |
| `updated_at` | `issue.UpdatedAt.Format(time.RFC3339Nano)` | |
| `closed_at`, `resolution`, `redirect_target` | `closeColumns(issue)` | RFC3339Nano of `issue.ClosedAtValue()`, the resolution's string, the redirect target; each nil → NULL (`store.go`) |
| `archived_at`, `deleted_at` | `retentionColumns(issue)` | projected from the sealed Retention; archived-and-deleted is unrepresentable (`store.go`) |

Error text: `"insert issues [<id>]: <err>"` and `"write issues [<id>]: <err>"` (`row_writes.go`).

Comments (`insertStored` over the comments declaration's columns, `records_sql.go`): `id, issue_id, body, created_at (RFC3339Nano), created_by` verbatim; error `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`).

Labels (`labelWrites.insertRow`, `import_export.go`): `labelRowValues`, `issue_id, label(=Name), created_at (RFC3339Nano), created_by`; error `"insert labels [<issue> <name>]: <err>"` (`row_writes.go`).

Events (`insertStored` over the events declaration's columns, `records_sql.go`; `internal/model/record_collections.go`):
- `action` binds NULL when `event.Action == ""`, else the string (a `NullableTextCol`).
- `created_at` RFC3339Nano.
- `stream_id` and `workspace_id` are the attribution's stream and workspace, each NULL when empty — **attribution is replayed verbatim from the dump; the restoring checkout never substitutes its own** (`internal/model/record_collections.go`). No re-validation of the pair here: `Attribution.UnmarshalJSON` already collapsed half pairs.
- error `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`).
- Per `event.Changes` entry, a blank trimmed field name fails `field name cannot be empty`, wrapped with the event's noun and key, when `diffExports` encodes the event, before any table is touched; otherwise one `issue_event_changes` row of the event id, the field, and `from`/`to`, each NULL when `""`; error the same `insert <table> [<key>]: <err>` (the table, then the event id and field).

Plan reviews (`insertStored` over the plan review declaration's columns, `records_sql.go`): the id, issue id, plan digest and verdict verbatim, `laws` joined by `","` (`joinLaws`, `internal/model/record_collections.go`), `created_at` RFC3339Nano, `created_by` verbatim; error `insert <table> [<key>]: <err>` (`insertRow`, `row_writes.go`).

### 3.4 ID remapping / conflict policy

**None.** IDs are written verbatim; there is no remapping, no dedup, no conflict resolution. Duplicate ids in the input reach the INSERT and fail on the primary key — `export_delta.go` states this explicitly ("the add loop walks the slice and every duplicate still reaches the INSERT and still fails loudly"). Any failure aborts the transaction (deferred `tx.Rollback`, `commit_lock.go`), so the restore is all-or-nothing.

### 3.5 The surrounding CLI restore flow

`restoreFromExportFile` (`internal/cli/backup.go`), in order: acquire the `storage.Import.Of(ap.Store)` capability up front; `syncfile.Decode` of the export's bytes (read in the parse for `--path`, by `resolveRestoreSource` for `--latest`); `ap.Store.Export(ctx)` for the local state; `guardRestore(ws, localExport, force)` gives the verdict the outcome carries — `forced` (the digest is not read), `unrecorded` (no `<StorageDir>/restore.digest`), `unchanged` (`syncfile.ContentHash(localExport)` equals the recorded digest), or `changed`, which returns `RestoreOverwriteError{}` (`errors.go`; reason `restore_would_overwrite`, exit 5) (`backup.go`); `takeBackup` (`backup.Take` of `localExport` to `backup.Budget`, a pre-restore snapshot whose path the outcome carries); `replacement := importer.ReplaceFromExport` (its `Removed` read inside the replace's transaction, `removedBy` in `internal/store/import_export.go`) whose result the outcome carries as a non-nil `*storage.Replacement`; re-`Export`; `syncfile.ContentHash(restoredExport)` written to `<StorageDir>/restore.digest` through `writeMarkerAtomic`; return the outcome (the verdict, the replacement, and the pre-restore snapshot path). `restoreFromExportFile` wraps that sequence (`restoreFromExport`) and, on the way out whatever the outcome, records one sync trace record: `recordSyncCommandTrace(ws, "lit backup restore", "restored", err, metadata)` with metadata `path`, `restore_guard` when the verdict was reached, and, only when the replace committed, `removed`, `removed_ids`, `kept`, `unlooped`, `unlooped_cuts`, `rehomed`, `rehomed_moves`, `rekeyed`, `rekeyed_moves` (`replacementMetadata`, `internal/cli/restore_removed.go`, which calls `landingMetadata`). The leaf prints `restored <path>` when every step finished, then, when the replacement is non-nil, `writeReplacement` (`writeRemoved`, then `writeKept`, then `writeLanding(stdout, "the backup", landing)`) whether or not the restore finished.


Usage strings: `restoreUsage = "usage: lit backup restore (--latest | --path <export.json>) [--force]"` (`backup.go`); passing both → that string + `" — --latest and --path are mutually exclusive"` (`backup.go`); `--latest` with no snapshots → `errors.New("no backups available")` (`backup.go`).

### 3.6 Doctor / FixIntegrity (same file)

`Doctor` (`import_export.go`) initializes `DependencyCycle`, `Errors`, `Warnings` to empty slices and `IntegrityCheck = "ok"`, then:
- `s.footprint()` (`inventory-store-sync.md` §3.8) into `Footprint`, first, because it reads the filesystem alone, so a report a parent cycle cuts short still carries it; a measurement error is the warning `"store footprint not measured: %v"` and leaves the zero (unmeasured) `Footprint`; the checks below still run. Over the ceiling → warning from `overCeilingWarning`: `"store over its size ceiling: %s against %s; the largest part is the %s at %s"`.
- `CALL DOLT_VERIFY_CONSTRAINTS('--all', '--output-only', <tables>)` — `<tables>` is `listTables` minus `auditLogTables` (`issue_events`, `issue_event_changes`), whose orphans are the warning below — scanned into `violated` (the procedure answers 1 or 0, never a count); error wrap `"verify constraints: %w"`. `violated > 0` → `IntegrityCheck = "constraint_violations"` and error line `constraint violations: the store holds rows that break a declared constraint`.
- Three FK-orphan counts summed into `ForeignKeyIssues` (error wrap `"count foreign key issues: %w"`):
  - `SELECT COUNT(*) FROM relations r LEFT JOIN issues s ON s.id = r.src_id LEFT JOIN issues d ON d.id = r.dst_id WHERE s.id IS NULL OR d.id IS NULL`
  - `SELECT COUNT(*) FROM comments c LEFT JOIN issues i ON i.id = c.issue_id WHERE i.id IS NULL`
  - `SELECT COUNT(*) FROM labels l LEFT JOIN issues i ON i.id = l.issue_id WHERE i.id IS NULL`
  - `> 0` → error line `"foreign key violations: %d"`.
- `SELECT COUNT(*) FROM relations WHERE type='related-to' AND src_id >= dst_id` → `InvalidRelatedRows`; wrap `"count invalid related rows: %w"`; warning `"invalid related-to ordering rows: %d"`.
- `SELECT (SELECT COUNT(*) FROM issue_events e LEFT JOIN issues i ON i.id = e.issue_id WHERE i.id IS NULL) + (SELECT COUNT(*) FROM issue_event_changes c LEFT JOIN issue_events e ON e.id = c.event_id WHERE e.id IS NULL)` → `OrphanHistoryRows`; wrap `"count orphan event rows: %w"`; warning `"orphan issue event rows: %d"`.
- `containmentFindings(ctx, s.db)` (`import_export.go`), error wrap `"containment check: %w"`: one query lists every non-epic with no parent-child edge and every parent-child edge onto a non-epic; warning `"tickets outside an epic: %s (every ticket except an epic lives inside one; move each into the epic it belongs to with 'lit parent set --child <id> --parent <epic-id>')"` naming each as `id (type)`, and warning `"tickets under a parent that is not an epic: %s (only an epic contains tickets; …)"` naming each as `id under parent (parent type)`. Column reads, so it runs before the parent-cycle check.
- Parent-cycle check, before every hydrating read: `loadParentEdges(ctx, s.db)` (every stored `parent-child` edge whose two issues exist, child → parents; error wrap `"parent cycle check: %w"`), then `storage.ParentCycle`. A loop → `ParentCycle = cycle`, `Unchecked = [CheckRankInversions, CheckDuplicateRanks, CheckDependencyCycle]`, error line `storage.ParentCycleError{Cycle: cycle}.Error()` (`parent cycle: <a -> b> (a hierarchy has no root once it loops, so no epic in it has a state to derive — <ParentCycleRepair>)`), and `Doctor` returns there. Pinned by `TestDoctorNamesAStoredParentCycle` (`hierarchy_cycle_test.go`).
- `loadRankAncestry(ctx, s.db)`, error wrap `"rank ancestry: %w"`; each `ancestry.Conflicts()` entry appends its `Finding()` as an error line, and the checks below still run.
- `s.liveIssueIDs(ctx)`, `loadRankOrder(ctx, s.db)` and `loadBlocksEdges(ctx, s.db)`, loaded once for the three rank checks; each error wraps `"rank checks: %w"`. `live := storage.LiveDependencies(edges, liveIDs)`.
- `dependencies := storage.NewDependencyOrder(ancestry, live)`; `RankInversions = len(invertedEdges(order, dependencies, live))`; warning `"rank inversions: %d (dependencies ranked below dependents)"`.
- `Interleaved = dependencies.Interleaved()`; per group, warning `"interleaved: %s — work in each waits on work in another, so no rank order lists every dependency among them first; 'lit doctor --fix=rank' does not reorder them for those edges"` with the members joined by `", "`.
- `duplicates := rankCollisions(order)`; `DuplicateRanks = len(duplicates)`; warning `"duplicate rank keys: %d (%s; each key's holders list by id instead of by rank — 'lit doctor --fix=rank' gives each its own key without changing the order)"` with `describeRankCollisions(duplicates)`.
- `rank.PrefixTied` over `order`'s keys above 0 → warning `"rank keys tied on the index prefix: %d (reads return these pairs in the wrong order — 'lit doctor --fix=rank' separates them without changing the order)"`. `rank` mints no key past `rank.MaxLength`, so a tie is a key a store inherited.
- `blocksCycle(order, live)` non-empty → `DependencyCycle`; warning `"blocked-by dependency cycle: %s (no rank order exists; remove one edge with 'lit dep rm' to break it)"` with members joined by `" -> "`.

`FixIntegrity` (`import_export.go`) always runs the repair under `withMutation(ctx, "fix integrity", …)` — Dolt commit message literal **`fix integrity`** — executing exactly four statements:
```sql
DELETE FROM issue_events WHERE issue_id NOT IN (SELECT id FROM issues)   -- "repair orphan events: %w"
DELETE FROM issue_event_changes WHERE event_id NOT IN (SELECT id FROM issue_events)   -- "repair orphan event changes: %w"
DELETE FROM relations WHERE type='related-to' AND src_id = dst_id        -- "repair self related rows: %w"
UPDATE relations SET src_id = dst_id, dst_id = src_id WHERE type='related-to' AND src_id > dst_id  -- "repair related ordering: %w"
```
then returns `s.Doctor(ctx)`. A mutation failure returns `storage.HealthReport{}` plus the error.

`internal/store/import_export_test.go` holds the one test over this repair. `TestFixIntegrityStampsItsCommitLabel` (`t.Parallel()`) creates a single issue and then seeds a self-referential `related-to` row through `st.db` directly (`INSERT INTO relations(src_id, dst_id, type, created_at, created_by) VALUES (?, ?, 'related-to', ?, 'seed')`, both endpoints that issue's id) because `AddRelation` refuses a self-targeting `related-to` (`internal/store/relations.go`, `"related-to cannot target itself"`), so only a path bypassing that guard leaves the row this repair deletes. The seed is committed on its own (`st.commitWorkingSetOnce(ctx, st.db, commitStamp{Message: "seed self related-to"})`) before `st.FixIntegrity(ctx)` runs. Three things are pinned after it: `SELECT COUNT(*) FROM relations WHERE type='related-to' AND src_id = dst_id` is 0; `commit_hash` from `dolt_log('HEAD')` differs from the pre-repair read (both via helper `headCommitHash`); and that commit's message from `dolt_log('HEAD')` equals `fix integrity`, the literal at `import_export.go`. The HEAD-moved assertion is what makes the message assertion mean anything: `withMutation` builds `commitStamp{Message: message}` and nothing else (`internal/store/commit_lock.go`), so with `AllowEmpty` unset a repair that produces no diff lands no commit and HEAD still carries the message of whatever preceded it — committing the seed first is what makes the repair a real diff, since otherwise the seed's insert and the repair's delete cancel inside one working set and the message assertion reads a commit the repair never wrote.

---

## 4. IMPORT TREE (`import_tree.go`)

### 4.1 The input document

`storage.ImportTreeSpec` (`internal/storage/specs.go` is the parser; the type is `internal/storage/bulk.go`):

```go
LocalID     string   `json:"local_id"`
Title       string   `json:"title"`
Description string   `json:"description,omitempty"`
Prompt      string   `json:"prompt,omitempty"`
Plan        string   `json:"plan,omitempty"`
IssueType   string   `json:"type"`
Topic       string   `json:"topic"`
Priority    int      `json:"priority"`
Assignee    string   `json:"assignee,omitempty"`
Labels      []string `json:"labels,omitempty"`
Parent      string   `json:"parent,omitempty"`
BlockedBy   []string `json:"blocked_by,omitempty"`
```

The file is **one JSON array of these objects** (`ParseImportTreeSpecs`, `storage/specs.go`):
- `json.NewDecoder` with `DisallowUnknownFields()` — any key not listed above is an error, wrapped as `"import: parse spec: %w"` around a `ValidationError` carrying the decoder's message. A top-level value that is not an array is instead reported by its JSON kind, with a pointer to `lit backup restore` for an export (`treeSpecRefusal`).
- After decoding, `dec.More()` → `ValidationError{Message: "import: unexpected trailing data after spec array"}`.
- Every parse refusal is a `model.ValidationError`, so it exits 3 with the `validation_refused` remediation.

Hand-writable example (pinned verbatim by `import_tree_test.go`):

```json
[
	{"local_id":"e1","title":"Epic","type":"epic","topic":"tree","priority":0},
	{"local_id":"t1","title":"First","type":"task","topic":"tree","priority":0,"parent":"e1"},
	{"local_id":"t2","title":"Second","type":"task","topic":"tree","priority":0,"parent":"e1","blocked_by":["t1"]}
]
```

Defaults for absent fields: every field is a non-pointer, so an absent key is the Go zero value. `priority` absent → `0` → `PriorityNormal` (and `ParsePriority(0)` succeeds). `description`/`prompt`/`plan`/`assignee`/`parent` absent → `""`. `labels`/`blocked_by` absent → nil slice. **`title`, `type`, `topic` and `local_id` have no defaults** — absent `local_id`/`title`/`type`/`topic` are rejected by validation.

### 4.2 "Tree" = local_id graph over parent + blocked_by

`ImportTree(ctx, prefix, actor, specs)` (`import_tree.go`):

1. `storage.ParseImportTreeFile(specs)` (`internal/storage/import_validate.go`, shared with the memory engine) — full pre-flight, no store writes; returns each spec parsed, as a `storage.FileCreate`, in the topological write order (§4.4). The engine parses nothing itself.
2. Every write below runs inside `s.withBatch` (`batch.go`, §4.5), so a tree refused at any write writes nothing. Create loop in topo order (`import_tree.go`):
   - the parent is `idMap[create.Parent]` — resolved **only** from this batch's map, so an external/real parent id resolves to `""` (see §4.5).
   - `s.CreateIssue(ctx, create.Input(parentID, prefix, actor))`: the `CreateIssueInput{Title, Description, Prompt, Plan, IssueType, Topic, Priority, Assignee, Labels}` the gate parsed, with `ParentID`, `Prefix` and `Actor` filled in. **`Lane` is never set** on this path (contrast bulk). `Placement` is left at its zero value = `RankBottom` (`internal/storage/issues.go`), so creates append in file order.
   - On error: `"import: create %q: %w"`.
   - `idMap[create.LocalID] = issue.ID`; append to `createdIDs` and `result.Created`.
3. Second pass over the creates **in write order** wiring `blocked_by` (`import_tree.go`): for each dep, `AddRelation(storage.AddRelationInput{SrcID: createdIDs[i], DstID: idMap[dep], Type: model.RelBlockedBy, CreatedBy: actor})` — **src is the dependent, dst is the dependency**. On error: `"import: blocked_by %q -> %q: %w"`.
4. Returns `storage.ImportTreeResult{Created: …}` (`import_tree.go`); a tree that did not land returns the zero result beside its error (§4.5).

### 4.3 Validation and every rejection text

`storage.parseImportTreeSpecs` (`internal/storage/import_validate.go`), run by `storage.ParseImportTreeFile`. Every error in both tables is a `model.ValidationError`, so `lit import` exits 3 with the `validation_refused` remediation. First pass, per spec index `i`:

| condition | error |
|---|---|
| `len(specs) == 0` | `import: no issues in input` |
| `strings.TrimSpace(LocalID) == ""` | `import: spec %d missing local_id` |
| `LocalID != TrimSpace(LocalID)` | `import: spec %d local_id %q has surrounding whitespace` |
| `storage.ParseTitle(Title)` fails | `import: spec %q: %w` (local id) |
| `issueid.NormalizeTopicForCreate(Topic)` fails | `import: spec %q: %w` (local id) |
| `model.CanonicalizeLabels(Labels)` fails | `import: spec %q: %w` (local id) |
| `ParseIssueType` fails | `import: spec %q: %w` around `invalidValue` (`has invalid %s %#v: %w`) |
| `ParsePriority` fails | `import: spec %q: %w` around `invalidValue` |
| local_id already seen | `import: duplicate local_id %q` |

Second pass, over all specs (`import_validate.go`) — i.e. **forward references are legal**, because references are checked against the complete `types` map (local_id → parsed `model.IssueType`) built in the first pass:

| condition | error |
|---|---|
| `Parent != TrimSpace(Parent)` | `import: spec %q parent %q has surrounding whitespace` |
| `Parent` not in `types` | `import: spec %q references missing parent %q` |
| `Parent` names a spec whose type is not a container (`storage.RejectParentThatIsNotAContainer`) | `import: spec %q: cannot file a ticket under %s: it is a %s, and only an epic contains tickets` (wraps a `model.ValidationError`) |
| type is not a container and `Parent == ""` (`storage.RejectLeafWithoutParent`) | `import: spec %q: cannot create a %s outside an epic: every ticket except an epic lives inside one, so give it the epic it belongs to as its parent, or make it an epic` (wraps a `model.ValidationError`) |
| a `dep != TrimSpace(dep)` | `import: spec %q blocked_by entry %q has surrounding whitespace` |
| `dep` not in `types` | `import: spec %q references missing blocked_by %q` |
| `dep == spec.LocalID` | `import: spec %q cannot depend on itself` |

Consequence: on the tree path **every parent/blocked_by reference must be internal to the file** — naming a pre-existing real issue id is rejected as "missing parent". (Test `TestImportTreeRejectsMissingReference`, `import_tree_test.go`, uses `parent:"ghost"` and asserts the error contains `"missing parent"`.)

### 4.4 Topological order and cycles

`storage.ParseImportTreeFile` calls `storage.writeOrder(format, specs, refsOf)` (`internal/storage/import_validate.go`) with `format` `"import"` and each spec's references as `Parent` followed by `BlockedBy`; `storage.ParseBulkFile` calls it the same way with `"bulk"`:
- builds `indexByLocal`, **skipping entries whose local id is `""`** — an empty local id is never a referable name.
- three-state DFS with constants `unvisited`, `visiting`, `done` (`iota`).
- `visit(i)`: `done` → return; `visiting` → `model.ValidationError{Message: fmt.Sprintf("%s: cycle detected involving %q", format, localIDs[i])}`; otherwise mark visiting, recurse into each reference present in the map (the parent first, then each `blocked_by` entry), mark done, append `i` to `order`.
- the outer loop visits indices `0..n-1` in file order, so the emitted order is post-order DFS seeded by file order — an unconstrained batch keeps file order.
- **References that match no local id are simply not edges**; they neither create an ordering constraint nor an error at this layer.

Test `TestImportTreeRejectsCycle` (`import_tree_test.go`) uses `a blocked_by b`, `b blocked_by a` and asserts the error contains `"cycle"`.

### 4.5 Atomicity

`withBatch(ctx, s, fn)` (`batch.go`), generic over the result `R`, shared by ImportTree and BulkApply, is the one owner of a batch's atomicity: the branch the session is on (`from`) moves once, by the whole batch, or not at all.
1. It runs under **one** commit-lock hold (`withCommitLock`); the lock is context-reentrant, so every `CreateIssue`/`Apply`/`RankSet`/edge mutation inside short-circuits its own acquisition, and no other writer — nor the mirror's clone, copied under the same lock — lands between the batch's commits or sees them half-made.
2. Inside one `retryTransientGCContention`: `commitStrandedWrites(ctx, strandedWritesCommitMessage)` (`sync.go`) first versions any stranded write, recording a `storage.StrandedWritesCommit`, so a stranded write stays `from`'s and is never carried onto the batch's branch; then `activeBranch` reads `from` and `readDoltHead` the head the batch starts from. The CLI reports these on every command's event as `stranded_writes.commits` (`storage.StrandedWrites`). Failure → `"batch: %w"`.
3. A `from` under `batchScratchPrefix` (`"lit-batch/"`) is refused: `"batch: refusing to start a batch on %q, another batch's branch"`.
4. `deleteBranchesUnder(ctx, "lit-batch/", "")` (`scratch_branch.go`) sweeps every branch a batch killed mid-run left, each recorded as an `orphan` `storage.ScratchDelete`; a failure prints `"lit: a batch could not sweep the branches killed batches left: %v"` to stderr and the batch goes on.
5. `runOnScratch(ctx, from, ["lit-batch/<pid>-<unixnano>"], head, body)` (`scratch_branch.go`): `fn` runs on that scratch branch, made at the head, and every write it makes is its own Dolt commit there. On `fn`'s error the body returns `*storage.RefusedBatchError{Head, Cause}`: its text is the refusal's and `Unwrap` reaches it, so callers classify it as the refusal; its `EventRecord` puts `import.head` (the commit the file started from, which `from` still holds) on the event. `from` never moved, so there is nothing to put back.
6. When `fn` returns nil, the batch lands, inside one `retryTransientGCContention`: `commitHashOfRef(scratch)` reads the scratch head, `s.checkout(from)` (error `"switch to %q: %w"`), then `resetHardToRef` to the scratch head — a fast-forward, since the lock held throughout means nothing else moved `from`, and one root update, so a read engine (`OpenForRead`, no lock) sees the head before the batch or the head after it, never part of it. The commits above the head are exactly what the batch wrote. A failed landing → `"batch: land %s on %s: %w"`.
7. `runOnScratch`'s deferred `leaveScratch` returns the session to `from` and deletes the scratch branch (`finished`), whatever the body returned (`inventory-store-sync.md` §5.11).
8. It returns the head beside what of `fn`'s result stands: all of it when the landing landed, whatever cleanup returned after it; the zero result on a refusal or a failed landing. A process killed mid-batch never lands, so it writes nothing, and the next batch's sweep deletes its branch.

### 4.6 CLI surface

`lit import --path <file>` (`internal/cli/cli.go`). ``importUsage = "usage: lit import --path <tree-spec.json | bulk-file.yaml> (run `lit import --help` for both formats)"`` (`cli.go`) — raised for an empty `--path` or any positional argument. The file is read in the parse, before the workspace opens; an unreadable one is a usage error, `"read --path: %v"` (`inputfile.go`). Dispatch is on `strings.ToLower(filepath.Ext(path))`: `.yaml`/`.yml` → bulk; **anything else** (including `.json` and no extension) → tree JSON (`cli.go`).

Both branches pass the resolved actor (session, else `--by`) to the store (`cli.go`).

Output (`runImportTreeJSON`, `cli.go`): `"imported %d issues\n"` with `len(result.IDMap)`, then one line per map entry `"  %s -> %s\n"` — **iterated over a Go map, so the mapping lines are in nondeterministic order**.

---

## 5. BULK IMPORT (`import_bulk.go`)

### 5.1 Input format

`storage.BulkIssueSpec` (`internal/storage/bulk.go`) — **YAML**, one document per issue, documents separated by `---`:

```go
LocalID     string    `yaml:"local_id,omitempty"`
ID          string    `yaml:"id,omitempty"`
Title       *string   `yaml:"title,omitempty"`
Description *string   `yaml:"description,omitempty"`
Prompt      *string   `yaml:"prompt,omitempty"`
Plan        *string   `yaml:"plan,omitempty"`
IssueType   *string   `yaml:"type,omitempty"`
Topic       *string   `yaml:"topic,omitempty"`
Priority    *int      `yaml:"priority,omitempty"`
Assignee    *string   `yaml:"assignee,omitempty"`
Labels      *[]string `yaml:"labels,omitempty"`
Lane        *string   `yaml:"lane,omitempty"`
Parent      string    `yaml:"parent,omitempty"`
BlockedBy   []string  `yaml:"blocked_by,omitempty"`
Reason      string    `yaml:"reason,omitempty"`
```

Pointer fields carry the patch distinction: nil = "leave unchanged / unspecified", set = "write this value" (`bulk.go`).

`ParseBulkSpecs` (`internal/storage/specs.go`): `yaml.NewDecoder` with `dec.KnownFields(true)` — unknown keys are an error. It loops `dec.Decode(&spec)` until `io.EOF`, appending each document; any other error → `"bulk: parse spec: %w"` around a `ValidationError` carrying the decoder's message, so it exits 3 with the `validation_refused` remediation. **A file with zero documents parses to a nil slice**, which `storage.ParseBulkFile` then rejects.

Example (from `cli.go`):

```yaml
local_id: epic-x
title: Build X
type: epic
topic: x
---
title: Design
type: task
topic: x
parent: epic-x
---
id: existing-issue-7
title: Renamed
labels: [reviewed]
```

### 5.2 Two document shapes — `id` is the selector

`ID` present → **update patch** of an existing issue. `ID` absent → **create**, behaving like the tree flat form.

The full accept/reject enumeration is enforced by `storage.parseBulkSpecs` (`internal/storage/import_validate.go`, shared with the memory engine), run by `storage.ParseBulkFile`, which returns the file parsed. Every refusal is a `model.ValidationError`.

Per-document checks that run for **both** shapes (`import_validate.go`):

| condition | error |
|---|---|
| `len(specs) == 0` | `bulk: no issues in input` |
| `ID != TrimSpace(ID)` | `bulk: doc %d id %q has surrounding whitespace` |
| `LocalID != TrimSpace(LocalID)` | `bulk: doc %d local_id %q has surrounding whitespace` |
| `Parent != TrimSpace(Parent)` | `bulk: doc %d parent %q has surrounding whitespace` |
| a `dep == ""` | `bulk: doc %d blocked_by has an empty entry` |
| a `dep != TrimSpace(dep)` | `bulk: doc %d blocked_by entry %q has surrounding whitespace` |
| a `dep` naming the document itself — its `ID` on an update, its `LocalID` on a create | `bulk: doc %d (%q) cannot depend on itself` |
| a `dep` named twice | `bulk: doc %d: %w` around `blocked_by names %q twice` |
| `Labels` set and `model.CanonicalizeLabels` fails | `bulk: doc %d: %w` |

Update-document checks (`parseBulkUpdateDoc`, `import_validate.go`, which returns the update's patch), in order:

| condition | error |
|---|---|
| `LocalID != ""` | `bulk: doc %d (id %q) sets local_id; local_id only applies to new tickets` |
| `Topic != nil` | `bulk: doc %d (id %q) sets topic; topic is immutable and update cannot change it` |
| `IssueType` set and unparseable | `bulk: doc %d (id %q): has invalid type "<value>": issue type must be …` |
| `Priority` set and unparseable | `bulk: doc %d (id %q): has invalid priority <value>: priority must be …` |
| `storage.bulkUpdatePatch(spec).IsEmpty()`, no `parent`, no `blocked_by` and no `rank` | `bulk: doc %d (id %q) has no fields to update, no parent, no blocked_by and no rank` |
| the patch is empty, `parent`, `blocked_by` or `rank: top` is set, and `reason` trims to non-empty | `bulk: doc %d (id %q) sets reason but changes no field; reason annotates a field change, and parent, blocked_by and rank write none` |
| `rank` set to anything but `top` | `bulk: doc %d: rank %q is not a placement; the one placement is top, …` |
| id already seen | `bulk: duplicate id %q` (`import_validate.go`) |

The patch is empty iff none of `Title, Description, Prompt, Plan, IssueType, Priority, Assignee, Labels, Lane` is set (`UpdateIssueInput.IsEmpty`, `internal/storage/fields.go`). **`Reason` alone does not count** — hence "id set and reason set with no other field set" is rejected.

Create-document checks (`parseBulkCreateDoc`, `import_validate.go`, which returns the parsed create), in order:

| condition | error |
|---|---|
| `storage.ParseTitle(Title)` or `storage.ParseLane(Lane)` fails | `bulk: doc %d: %w` |
| `Topic == nil` | `bulk: doc %d missing topic` |
| `issueid.NormalizeTopicForCreate(*Topic)` fails | `bulk: doc %d: %w` |
| `IssueType == nil` | `bulk: doc %d missing type` |
| `ParseIssueType` fails | `bulk: doc %d: %w` around `invalidValue` (`has invalid %s %#v: %w`) |
| `Priority` set and `ParsePriority` fails | `bulk: doc %d: %w` around `invalidValue` |
| `Reason != ""` | `bulk: doc %d sets reason without id (reason only applies to updates)` |
| local_id already seen (non-empty) | `bulk: duplicate local_id %q` (`import_validate.go`) |

A second pass over the create documents, in file order (`import_validate.go`), judges containment on what the file alone can answer:

| condition | error |
|---|---|
| type is not a container and `Parent == ""` (`storage.RejectLeafWithoutParent`) | `bulk: doc %d: cannot create a %s outside an epic: every ticket except an epic lives inside one, so give it the epic it belongs to as its parent, or make it an epic` (wraps a `model.ValidationError`) |
| `Parent` names a create document in the file (by `local_id`) whose type is not a container (`storage.RejectParentThatIsNotAContainer`) | `bulk: doc %d: cannot file a ticket under %s: it is a %s, and only an epic contains tickets` (wraps a `model.ValidationError`) |

Note the create branch does **not** require `LocalID` (unlike ImportTree), and does not reject an unresolvable `Parent`/`blocked_by` — those pass through as presumed real ids; a real-id parent that is not an epic is refused by `CreateIssue` (`storage.RejectParentThatIsNotAContainer`), after any earlier documents have been created, and the batch is reset as any mid-batch refusal is (§4.5).

### 5.3 Execution

`BulkApply(ctx, prefix, actor string, specs)` (`import_bulk.go`):

1. `issueTypesByIDs(ctx, s.db, storage.BulkExistingRefs(specs))` (`store.go`) reads the `issue_type` column of every parent the file names and every update document that states a parent into `existingTypes`, keyed by id, found ids only. It hydrates nothing, so it answers on a hierarchy holding a parent loop, which a `parent: ""` document repairs (error → `bulk: read the issues the file places: %w`); `file, err := storage.ParseBulkFile(specs, existingTypes)` — whole file validated before anything is written, and returned parsed: `file.Creates` in the topological write order (§4.4), `file.Reparents`, `file.BlockedBy` and `file.Updates` in file order. An update document is a node of the gate's reference graph, named by its id, so a parent or blocked_by cycle the file states through update documents, across any number of them, is refused here; a cycle reads `bulk: cycle detected involving "x"`, `x` the document's local_id or id (`internal/storage/import_validate.go`). The engine parses nothing itself.
2. Every write below runs inside `s.withBatch` (§4.5), with `createdIDs` (ordered, parallel to `file.Creates`) and the `localRealID` map; a batch that did not land returns the zero result beside its error (`import_bulk.go`).
3. Create loop over `file.Creates` (`import_bulk.go`): `CreateIssue(ctx, create.Input(storage.ResolveRef(create.Parent, localRealID), prefix))`. The gate built that input: `Title` and `Topic` trimmed, `Description`/`Prompt`/`Plan`/`Assignee`/`Lane`/`Labels` the document's value or the zero value, `IssueType` and `Priority` parsed (priority `model.PriorityNormal` when unset), `Placement` left at its zero value `RankBottom` so file order is preserved, matching ImportTree. Failure → `"bulk: create doc %d: %w"`.
   - Append `createdIDs`. If `create.LocalID != ""` → `localRealID[LocalID] = issue.ID`; `result.Created` gets `storage.NewIDMapping(create.LocalID, issue.ID)`, **self-keyed when there is no local id** (`import_bulk.go`).
4. **The edges** (`import_bulk.go`): one `s.withMutation(ctx, "bulk edges", …)` running `file.WriteEdges(createdIDs, edgeWriterTx{…})` (`internal/storage/bulk.go`) into the `storage.EdgeStep` `edges`, recorded by `result.RecordEdges(edges)`. `WriteEdges` takes every edge set the file states, in this order: each update document's parent (a set of zero or one), each create's `blocked_by`, each update document's `blocked_by`. For each set it reads `Edges` — `requireIssueExistsTx` first, so a set on an id naming no issue is a not-found error, then the set's `relations` rows of that type — resolves its targets with `storage.ResolveRef` against the ids its creates were minted under, and removes, raw (`deleteRelationRowTx`), every edge the set drops; a set with nothing to drop or add is held. Only then does it `Add` (`addRelationTx`) every edge any set introduces, in set order, so the cycle, same-epic and containment rules judge the graph the file ends with, with the hierarchy written before any `blocked-by` edge. The transaction lands whole or not at all; an error → `"bulk: %s of %s -> %q: %w"` (`parent` or `blocked_by`; the document as its quoted id or `doc %d`; the target as the file states it).
5. **The ordering**, when `file.RankedIDs(createdIDs)` is non-empty (`import_bulk.go`): one `s.RankSet(ctx, ranked)` into `result.Ranked`. Failure → `"bulk: rank: %w"`.
6. **Updates last**, over `file.Updates` (`import_bulk.go`): `s.Apply(ctx, update.ID, storage.Change{Actor: actor, Fields: update.Patch})`. Failure → `"bulk: update %q: %w"`. On success append `issue.ID` to `result.Updated`.
7. Inside a batch `notify` queues each change on the context (`hearingKey`), as a closure the `owed` queue holds beside what a `RankObserver` is owed; `withBatch` delivers the queue once the lock is released only when the batch landed, and drops it otherwise, so a refused file is heard by nobody.

`storage.ResolveRef(ref, minted)` (`internal/storage/bulk.go`): a map hit returns the real id; **a miss returns `ref` unchanged**, to be validated downstream by `CreateIssue`/`AddRelation` as a real pre-existing issue id.

`storage.bulkUpdatePatch(doc)` (`internal/storage/fields.go`), run by the gate, builds the `storage.UpdateIssueInput` with `Reason: strings.TrimSpace(doc.Reason)`, each row of `issueFields` setting its own pointer: `Title`, `Description`, `Prompt`, `Plan`, `Assignee`, `Lane`, `Labels` pass through as the document's pointers, and `IssueType` and `Priority` go through `ParseIssueType`/`ParsePriority` with errors `"has invalid %s %#v: %w"`. **`Topic` is never carried** — it is unrepresentable in `UpdateIssueInput` (`internal/storage/issues.go`).

### 5.4 Differences from the non-bulk (tree) path

| axis | ImportTree | BulkApply |
|---|---|---|
| file format | JSON array, `DisallowUnknownFields` + no-trailing-data | multi-document YAML, `KnownFields(true)` |
| updates | not supported (create-only) | `id` selects an existing issue and patches it |
| `local_id` | **required** on every spec | optional; create-only (illegal alongside `id`) |
| references | must resolve inside the file | resolve inside the file, else pass through as real ids |
| `lane` | not settable | settable on create and update |
| `reason` | absent from the schema | update-only, rejected on a create |
| priority default | `0` (the int zero value, parsed strictly) | `PriorityNormal` when the pointer is nil; parsed only when set |
| topic | required, parsed by the validator with `CreateIssue`'s `issueid.NormalizeTopicForCreate` | required (`missing topic`) and parsed the same way on create; forbidden on update |
| actor | always `"links"` (CLI rejects `--by`) | `--by` actor threaded into update Changes only |
| ordering | none | every `rank: top` document, in file order, written as one `RankSet` after every create and update |
| result | `ImportTreeResult{Created []IDMapping}` | `BulkApplyResult{Created []IDMapping, Updated []string, Ranked RankSetResult}` and the edge step's account: parents and blocked_by sets changed and held, edges added and removed |

### 5.5 Batching, progress, partial failure

**Creates and updates are not batched.** Every create and update is applied through the ordinary per-issue `CreateIssue`/`Apply` calls one at a time (`import_bulk.go`) — each its own `withMutation` transaction and its own Dolt commit. Two steps are written together: a YAML file's edges, every parent and blocked_by it states, in the one `"bulk edges"` transaction after the creates, and its ordering, its `rank: top` documents, by one `RankSet` call after the edges and before any update. `ImportTree` wires each create's `blocked_by` edge with its own `AddRelation`. There are no literal batch-size constants anywhere in these files.

**No progress reporting** exists at the store layer; the CLI prints only after the whole call returns (`cli.go`).

**Partial failure** does not exist: the whole call is one `withBatch` (§4.5), so a refusal at any create, edge, ordering or update never lands: the per-document commits made before it are on the batch's scratch branch, which is deleted, and the branch the file started from never moved.

### 5.6 CLI surface for bulk

`runImportBulk` (`cli.go`): parse, then `ap.Store.BulkApply(ctx, ap.Workspace.IssuePrefix.Value(), actor, specs)`.

Output, in order (`cli.go`):
```
created %d issues\n         (len(result.Created))
  %s -> %s\n                (per Created entry — map iteration, nondeterministic order)
updated %d issues\n         (len(result.Updated))
  %s\n                      (per Updated id, in apply order)
```

When the file states a parent on an update, `reparented %d issues` and `%d issues already had the parent the file states`, each followed by its ids; when it states blocked_by on an update, `set blocked_by on %d issues` and `%d issues already had the blocked_by the file states`, the same way; when it ranks, the order written, as `lit rank set` reports it (`cli.go`).

### 5.7 What the bulk tests pin

`internal/store/import_bulk_test.go`:

- `TestBulkApplyCreatesEpicWithChildAndDep`: three specs (`e1` epic, `t1` task parent e1, `t2` task parent e1 blocked_by t1) → `len(result.Created) == 3`; `t2`'s detail has `Parent.ID == Created["e1"]` and `BlockedBy` contains `Created["t1"]`.
- `TestBulkApplyCreatesLandInFileOrder`: two specs with no placement → `first.Rank < second.Rank`.
- `TestBulkApplyCreateWithoutLocalIDIsReportedByRealID`: one create with no `local_id` → the single `Created` entry is self-keyed (`ref == real`).
- `TestBulkApplyUpdatesExistingIssueByID`: `{ID, Title:"After"}` → `Updated == [id]` and the stored title is `"After"`.
- `TestBulkApplyMixedCreateAndUpdate`: one create + one update → `len(Created)==1 && len(Updated)==1`.
- `TestBulkApplyRejectsUnknownID`: `id: "ghost-1"` → error contains `"not found"` (raised by `Apply`, not by validation).
- `TestBulkApplyRejectsUpdateWithNoFields`: error contains `"no fields to update"`.
- `TestBulkApplyRejectsUpdateWithTopic`: error contains `"immutable"`.
- `TestBulkApplyRejectsInvalidTypeOrPriorityOnUpdate`: `type:"ghost"` → contains `"invalid type"`; `priority: 7` → contains `"invalid priority"`.
- `TestBulkApplyRejectsMissingCreateFields`: title only → contains `"missing topic"`.
- `TestBulkApplyRejectsDuplicateID`: contains `"duplicate id"`.
- `TestBulkApplyRejectsIDAndLocalIDTogether`: contains `"local_id"`.
- `TestBulkApplyCreateChildOfExistingIssue`: `parent: <real epic id>` (matching no local_id) resolves as an external reference and the created child's `Parent.ID` is that epic.
- `TestBulkApplyRejectsEmptyInput`: `nil` specs → contains `"no issues in input"`.

### 5.8 Tree-import test assertions

`internal/store/import_tree_test.go`: `TestImportTreeCreatesEpicWithChildAndDep` pins `len(IDMap)==3`, t2's parent = e1's real id, t2 depends on t1. `TestImportTreeRejectsCycle` → `"cycle"`. `TestImportTreeRejectsMissingReference` → `"missing parent"`. `TestImportTreeRejectsInvalidType` → `"invalid type"`. `TestParseImportTreeSpecsValidFlatFormImports` round-trips the literal JSON array quoted in §4.1 through `storage.ParseImportTreeSpecs` and then `ImportTree`, asserting the same wiring.

---

## 6. Constants and literal values appearing in this slice

| constant / literal | value | site |
|---|---|---|
| export `Version` | `model.ExportVersion` = `7` | `import_export.go`, `internal/model/model.go` |
| restore Dolt commit message | `"replace from export"` | `import_export.go` |
| `FixIntegrity` Dolt commit message | `"fix integrity"` | `import_export.go` |
| Doctor healthy `IntegrityCheck` | `"ok"` | `import_export.go` |
| Doctor failing `IntegrityCheck` | `"constraint_violations"` | `import_export.go` |
| clear order in `writeWholeExportTx` | `comments, purges, plan_reviews, labels, relations, issues` | `import_export.go` |
| `issueWrites` topic default | `storedTopic`: an empty slug → `misc` | `import_export.go` |
| relation type written by both importers | `model.RelBlockedBy` (`"blocked-by"`) | `import_bulk.go`, `import_tree.go` |
| relation `CreatedBy` written by both importers | `"links"` | `import_bulk.go`, `import_tree.go` |
| `CreateIssue` createdBy | `"links"` | `internal/store/store.go` |
| `stateUnvisited / stateVisiting / stateDone` | `0 / 1 / 2` | `import_tree.go` |
| create `Placement` default | `RankBottom` (iota 0) | `internal/storage/issues.go` |
| bulk create priority default | `model.PriorityNormal` (0) | `import_bulk.go` |
| backup dir | `<StorageDir>/backups` | `internal/backup/backup.go` |
| restore digest | `<StorageDir>/restore.digest` | `internal/cli/backup.go` |
| backup filename format | `syncfile.ContentHash` (64 hex) + `.json` | `internal/backup/backup.go` |
| backup dir mode | `0o755` | `internal/backup/backup.go` |
| syncfile temp pattern | `.links-sync-*.json` | `internal/syncfile/syncfile.go` |
| JSON indent (export/stdout, syncfile) | `"", "  "` (two spaces) | `cli.go`, `syncfile.go` |
| default `--keep` for backup create / restore prune | `backup.Budget` (20) | `internal/backup/backup.go` |

## 7. Cross-cutting error-message index for this slice

`import_export.go`: `verify constraints: %w`, `count foreign key issues: %w`, `count invalid related rows: %w`, `count orphan event rows: %w`, `rank ancestry: %w`, `rank checks: %w`, `parent cycle check: %w`, `constraint violations: the store holds rows that break a declared constraint`, `foreign key violations: %d`, `invalid related-to ordering rows: %d`, `orphan issue event rows: %d`, `rank inversions: %d (dependencies ranked below dependents)`, `interleaved: %s — work in each waits on work in another, so no rank order lists every dependency among them first; 'lit doctor --fix=rank' does not reorder them for those edges`, `blocked-by dependency cycle: %s (no rank order exists; remove one edge with 'lit dep rm' to break it)`, `repair orphan events: %w`, `repair self related rows: %w`, `repair related ordering: %w`, `clear %s: %w`. `records_sql.go`: `read %s: %w`. `row_writes.go`: `%s %s %v: %w`, `%s %s %v: rows affected: %w`, `%s %s %v: changed %d rows, want 1`, `write %s %v: the table has no column outside its key to write in place`. `internal/model/record_collections.go`: `field name cannot be empty`.

`import_validate.go` (tree gate): `import: no issues in input`, `import: spec %d missing local_id`, `import: spec %d local_id %q has surrounding whitespace`, `import: duplicate local_id %q`, `import: spec %q parent %q has surrounding whitespace`, `import: spec %q references missing parent %q`, `import: spec %q blocked_by entry %q has surrounding whitespace`, `import: spec %q references missing blocked_by %q`, `import: spec %q cannot depend on itself`, `import: spec %q: %w`, and from `writeOrder` `%s: cycle detected involving %q` (`import` or `bulk`).

`import_tree.go`: `import: create %q: %w`, `import: blocked_by %q -> %q: %w`.

`import_bulk.go`: `bulk: no issues in input`, `bulk: doc %d id %q has surrounding whitespace`, `bulk: doc %d local_id %q has surrounding whitespace`, `bulk: doc %d parent %q has surrounding whitespace`, `bulk: doc %d blocked_by has an empty entry`, `bulk: doc %d blocked_by entry %q has surrounding whitespace`, `bulk: doc %d (%q) cannot depend on itself`, `blocked_by names %q twice`, `bulk: duplicate id %q`, `bulk: duplicate local_id %q`, `bulk: doc %d missing topic`, `bulk: doc %d missing type`, `bulk: doc %d sets reason without id (reason only applies to updates)`, `bulk: doc %d (id %q) sets local_id; local_id only applies to new tickets`, `bulk: doc %d (id %q) sets topic; topic is immutable and update cannot change it`, `bulk: doc %d (id %q): %w`, `bulk: doc %d (id %q) has no fields to update, no parent, no blocked_by and no rank`, `bulk: doc %d (id %q) sets reason but changes no field; reason annotates a field change, and parent, blocked_by and rank write none`, `bulk: doc %d: %w` (among them `rank %q is not a placement; …`), `bulk: rank: %w`, `bulk: %s of %s -> %q: %w`, `bulk: %s of %s: %w`, `bulk: update %q: %w`, `bulk: create doc %d: %w`; and from `invalidValue` (`internal/storage/fields.go`) `has invalid %s %#v: %w`.

Parsers (`internal/storage/specs.go`): `bulk: parse spec: %w`, `import: parse spec: %w`, `import: unexpected trailing data after spec array`.

Shared parse gates: `issue type must be task, feature, bug, chore, or epic` (`internal/model/issue_type.go` + `oxfordOr`), `priority must be normal (0) or urgent (1)` (`internal/model/priority.go`, built from `priorityTokens()` through the same `oxfordOr`, and returned by both `ParsePriority` and `ParsePriorityName`).


---

## Behavioral inventory: `internal/store` — verify, recover, rawdump, row_writes, checkpoint

All paths are relative to `/Users/bmf/code/links-issue-tracker`. Every claim carries a `file:line` citation. Derived from Go source and `_test.go` files only.

---

## 1. VERIFY (`internal/store/verify.go`, 372 lines; `verify_test.go`, 244 lines)

### 1.1 Types and constants

`ConservationLaw` is a `string` type (`internal/store/verify.go`). Its four literal values:

| Go const | Literal value | Declared at |
|---|---|---|
| `LawHealth` | `"health"` | `internal/store/verify.go` |
| `LawCount` | `"count"` | `internal/store/verify.go` |
| `LawIDStability` | `"id_stability"` | `internal/store/verify.go` |
| `LawRank` | `"rank_permutation"` | `internal/store/verify.go` |

`VerifyFinding` — exactly two fields (`internal/store/verify.go`):
- `Law ConservationLaw` with JSON tag `"law"` (`verify.go`)
- `Detail string` with JSON tag `"detail"` (`verify.go`)

`VerifyReport` — exactly one field (`internal/store/verify.go`):
- `Findings []VerifyFinding` with JSON tag `"findings"` (`verify.go`)

There is no separate boolean/status field; `Reconciled()` is derived: `return len(r.Findings) == 0` (`internal/store/verify.go`).

`conservationCollections` is the fixed report order (`internal/store/verify.go`):
`collIssues, collRelations, collLabels`, then every declared record table's collection (`recordTables`, `internal/store/shapemap.go`): `comments, events, event_changes, purges, plan_reviews`.
The underlying collection literals (`internal/store/shapemap.go`): `collIssues = "issues"`, `collRelations = "relations"`, `collLabels = "labels"`; a record table's is its declared shape's `Collection` (`internal/model/record_collections.go`).

### 1.2 Report rendering — `VerifyReport.String()` (`verify.go`)

- Reconciled case returns exactly (`verify.go`):
  `verify: reconciled — Doctor-clean and all conservation laws hold`
- Otherwise, header line (`verify.go`):
  `verify: %d discrepancy(ies) — the rebuild does not conserve the source and cannot be trusted:\n` where `%d` = `len(r.Findings)`
- Then one line per finding (`verify.go`):
  `  %d. [%s] %s\n` = 1-based index, the law string, the detail. Two leading spaces.

### 1.3 `VerifyCandidate` — entry point and error paths (`verify.go`)

Signature: `VerifyCandidate(ctx context.Context, dump RawDump, mapping ShapeMapping, st *Store) (VerifyReport, error)` (`verify.go`).

Order of operations:
1. `st.Doctor(ctx)` (`verify.go`). On error returns a **zero** `VerifyReport{}` and `fmt.Errorf("verify health gate (doctor): %w", err)` (`verify.go`).
2. `st.Export(ctx)` (`verify.go`). On error returns zero report and `fmt.Errorf("verify conservation gate (export): %w", err)` (`verify.go`).
3. Findings accumulate, in this fixed order, with no early exit (`verify.go`):
   - `healthFindings(health)` (`verify.go`)
   - `countFindings(dump, mapping, export)` (`verify.go`)
   - `idStabilityFindings(dump, mapping, export)` (`verify.go`)
   - `rankFindings(export)` (`verify.go`)
4. Returns `VerifyReport{Findings: findings}, nil` (`verify.go`).

**No repair-on-verify.** `VerifyCandidate` performs no writes: it calls only `Doctor` (read-only queries — `internal/store/import_export.go`) and `Export` (read-only lists — `import_export.go`). The repair sibling `FixIntegrity` (`import_export.go`) exists but is never called from verify.go. There is no re-validation of the mapping — the comment at `verify.go` states the gate deliberately does not re-run `Validate`.

Findings are **all treated identically** — any finding at all makes `Reconciled()` false (`verify.go`). There is no advisory/warning tier inside the report: the only severity filtering happens when folding Doctor's output (§1.4).

### 1.4 Check family 1 — HEALTH (`healthFindings`, `verify.go`)

- Input is `storage.HealthReport` (`internal/storage/maintenance.go`), whose fields are:
  `IntegrityCheck string` (json `integrity_check`), `ForeignKeyIssues int` (`foreign_key_issues`), `InvalidRelatedRows int` (`invalid_related_rows`), `OrphanHistoryRows int` (`orphan_history_rows`), `RankInversions int` (`rank_inversions`), `DuplicateRanks int` (`duplicate_ranks`), `DependencyCycle []string` (`dependency_cycle`), `ParentCycle []string` (`parent_cycle`), `Unchecked []string` (`unchecked`), `Errors []string` (`errors`), `Warnings []string` (`warnings`).
- Only `h.Errors` become findings; each error string becomes `VerifyFinding{Law: LawHealth, Detail: e}` verbatim (`verify.go`).
- `h.Warnings` are **discarded** — explicitly, so a faithful rebuild of messy source is not rejected (`verify.go`). This is the one advisory-vs-fatal split in the whole gate.
- The slice is preallocated `make([]VerifyFinding, 0, len(h.Errors))` — non-nil even when empty (`verify.go`).

The concrete checks whose text can appear as a `health` finding, in `Doctor`'s execution order (`internal/store/import_export.go`):

1. **Constraint verification.** SQL: `CALL DOLT_VERIFY_CONSTRAINTS('--all', '--output-only', <tables>)` scanned into an int (`import_export.go`), over every table but the audit log (`issue_events`, `issue_event_changes`: check 4's warning is their one verdict): `--all` verifies every row, not the uncommitted changes a bare call is limited to, and `--output-only` records nothing in the working set. Query error → `Doctor` returns `fmt.Errorf("verify constraints: %w", err)` (`import_export.go`), which `VerifyCandidate` wraps as `verify health gate (doctor): ...`. If it answers 1: sets `IntegrityCheck = "constraint_violations"` and appends **error** `constraint violations: the store holds rows that break a declared constraint` (`import_export.go`). Default `IntegrityCheck` is `"ok"` (`import_export.go`).
2. **Foreign-key counts** — three queries summed into `ForeignKeyIssues` (`import_export.go`):
   - `SELECT COUNT(*) FROM relations r LEFT JOIN issues s ON s.id = r.src_id LEFT JOIN issues d ON d.id = r.dst_id WHERE s.id IS NULL OR d.id IS NULL` (`import_export.go`)
   - `SELECT COUNT(*) FROM comments c LEFT JOIN issues i ON i.id = c.issue_id WHERE i.id IS NULL` (`import_export.go`)
   - `SELECT COUNT(*) FROM labels l LEFT JOIN issues i ON i.id = l.issue_id WHERE i.id IS NULL` (`import_export.go`)
   Query error → `fmt.Errorf("count foreign key issues: %w", err)` (`import_export.go`). If sum > 0, appends **error** `foreign key violations: %d` (`import_export.go`).
3. **Invalid related-to ordering.** SQL: `SELECT COUNT(*) FROM relations WHERE type='related-to' AND src_id >= dst_id` (`import_export.go`). Error → `count invalid related rows: %w`. If > 0, appends **warning** `invalid related-to ordering rows: %d` (`import_export.go`) — a warning, therefore **ignored by verify**.
4. **Orphan event rows.** SQL: the count of `issue_events` rows joined to no issue plus `issue_event_changes` rows joined to no event (`import_export.go`). Error → `count orphan event rows: %w`. If > 0, **warning** `orphan issue event rows: %d` (`import_export.go`) — ignored by verify.
   **Containment.** `containmentFindings(ctx, s.db)` (`import_export.go`): a non-epic with no parent-child edge, or a parent-child edge onto a non-epic, is a **warning** naming each and the repair `lit parent set --child <id> --parent <epic-id>` — ignored by verify, so a faithful rebuild of a pre-v7 source is not refused.
5. **Parent conflicts.** `loadRankAncestry(ctx, s.db)` (`import_export.go`); each child more than one framing edge claims (`ancestry.Conflicts()`) appends **error** `%s has %d parents (%s); it lists under %s, the lowest id, until one remains — ...` (`internal/storage/rank.go`). The checks below still run.
6. **Rank inversions.** Computed in Go: `s.liveIssueIDs(ctx)`, `loadRankOrder(ctx, s.db)` and `loadBlocksEdges(ctx, s.db)` load once for this check and the next two (`import_export.go`); each error → `rank checks: %w`. `dependencies := storage.NewDependencyOrder(ancestry, storage.LiveDependencies(edges, liveIDs))`; `RankInversions = len(invertedEdges(order, dependencies, storage.LiveDependencies(edges, liveIDs)))` (`import_export.go`); if > 0, **warning** `rank inversions: %d (dependencies ranked below dependents)` (`import_export.go`). `Interleaved = dependencies.Interleaved()`, and each group appends **warning** `interleaved: <members joined by ", "> — work in each waits on work in another, so no rank order lists every dependency among them first; 'lit doctor --fix=rank' does not reorder them for those edges` (`import_export.go`) — both ignored by verify.
7. **Duplicate rank keys.** `rankCollisions(order)` over the same order, every non-deleted issue (`import_export.go`); `DuplicateRanks` is its length, and if > 0, **warning** `duplicate rank keys: %d (<"key" shared by a, b; …>; each key's holders list by id instead of by rank — 'lit doctor --fix=rank' gives each its own key without changing the order)` (`import_export.go`) — ignored by verify.
8. **Tied rank keys.** `rank.PrefixTied` over the same order's keys; above 0, **warning** `rank keys tied on the index prefix: %d (reads return these pairs in the wrong order — 'lit doctor --fix=rank' separates them without changing the order)`.
9. **Blocked-by dependency cycle.** `blocksCycle(order, storage.LiveDependencies(edges, liveIDs))` over the same load (`import_export.go`). If non-empty, sets `DependencyCycle` and appends **warning** `blocked-by dependency cycle: %s (no rank order exists; remove one edge with 'lit dep rm' to break it)` with members joined by `" -> "` (`import_export.go`) — ignored by verify.

Net effect: only checks 1 and 2 (constraint violations, foreign-key violations) can ever fail the verify health half.

### 1.5 Check family 2 — COUNT conservation (`countFindings`, `verify.go`)

Expected counts are computed from the **raw dump** row counts, never re-derived through the mapping:
- `mapTables := tablesByName(m)` (`verify.go`; helper at `shapemap.go`, last-wins index by table name).
- Every collection in `conservationCollections` starts `exact[c] = true` (`verify.go`).
- For each dumped table, for each emitter of that table's mapping (`verify.go`):
  - If `em.When` type-asserts to `Always` → `expected[em.Collection] += len(table.Rows)` (`verify.go`).
  - Otherwise (any conditional `When`) → `exact[em.Collection] = false`, permanently excluding that collection from the count law (`verify.go`).
- Actual counts read from `model.Export` (`verify.go`): `collIssues = len(export.Issues)`, `collRelations = len(export.Relations)`, `collLabels = len(export.Labels)`; each declared record collection's main table counts its stored rows (`c.Rows(export)`) and each nested table the nested rows summed over them, so `events` is `len(export.Events)` and `event_changes` the sum of `len(ev.Changes)` over `export.Events` (`verify.go`).
- Iteration for reporting is over `conservationCollections` (fixed order), skipping any collection with `exact[coll] == false` (`verify.go`).
- Failure condition: `expected[coll] != actual[coll]` (`verify.go`). A collection with no emitter at all has `expected = 0`, so a non-empty rebuild of an unmapped collection also fires.
- Message (`verify.go`): `collection %q: source dump carries %d row(s) mapped here, rebuild has %d` — collection name quoted via `%q`, then expected, then actual.

Tests pin:
- `TestCountFindingsDetectsRowLoss` — 2 source issue rows vs 1 exported issue yields exactly one finding with `Law == LawCount` whose detail contains `issues`, `2`, and `1` (`verify_test.go`).
- `TestCountFindingsExcludesConditionalFanOutChildren` — with a 2-row `issue_history` dump mapped by `DeterministicMap`, an export with 3 nested `Changes` produces **zero** findings (conditional child excluded), while dropping an event to 1 produces exactly one `LawCount` finding containing `events` (`verify_test.go`).

### 1.6 Check family 3 — ID STABILITY (`idStabilityFindings`, `verify.go`)

- Reference set built by `sourceValuesFor(dump, m, "issues.id")` (`verify.go`). Target key literal is `"issues.id"`.
- If no source column maps to `issues.id`, returns `nil` — no findings at all (`verify.go`).
- Source set = set of raw cell strings; rebuilt set = set of `issue.ID` over `export.Issues` (`verify.go`).
- `missing = setDifference(source, rebuilt)`, `extra = setDifference(rebuilt, source)` (`verify.go`); `setDifference` returns sorted keys of `a` absent from `b` (`verify.go`).
- Two possible findings, both `LawIDStability`, emitted in this order:
  - missing (`verify.go`): `%d issue id(s) present in the source dump but absent from the rebuild: %s` — count then ids joined with `", "`.
  - extra (`verify.go`): `%d issue id(s) present in the rebuild but absent from the source dump: %s`.

`sourceValuesFor` (`verify.go`) semantics:
- Iterates every dumped table; builds `colIndex := rowColumnIndex(table)` (`verify.go`; helper at `shapemap.go`).
- For each emitter and each `field → src` pair, only `FromColumn` sources count (`verify.go`), and the match test is a string equality: `TargetKey(string(em.Collection)+"."+field) == target` (`verify.go`).
- Sets `found = true` on the first match but keeps going — it aggregates the **union** across all tables/columns rather than returning early (`verify.go`; the union behavior is pinned by `TestSourceValuesForAggregatesAcrossTables`, `verify_test.go`, expecting `i1,i2,i3` across two tables both mapping into `issues.id`).
- Cell values are rendered by `cellString` (`verify.go`; `shapemap.go`): `nil → ""`, `string → itself`, anything else → `fmt.Sprint(v)`.

`setIntersection` (`verify.go`) is declared in verify.go but has no caller in this file; its only use is `internal/store/sync_unrelated.go`.

Test pin: `TestIDStabilityFindingsDetectsLostAndExtraIDs` requires exactly 2 findings (one missing `i2`, one extra `i9`), both `LawIDStability` (`verify_test.go`).

### 1.7 Check family 4 — RANK PERMUTATION (`rankFindings`, `verify.go`)

Operates purely on `export.Issues`; the dump/mapping are not consulted (`verify.go`).
- An issue with `Rank == ""` takes part in neither check — unranked is legal (`verify.go`, `rank_collisions.go`).
- Well-formedness: `rank.Valid(issue.Rank)` (`verify.go`). `rank.Valid` returns false for the empty string and for any string containing a byte outside the base-62 alphabet `0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz` (`internal/rank/rank.go`, `rank.go`). Malformed entries are recorded as `%s=%q` (id, rank) (`verify.go`).
- Distinctness: `rankCollisions` over `placedIssues(export)` (`rank_collisions.go`) — a deleted issue takes no part — groups the issues by rank; any rank with more than one id is a collision, and `describeRankCollisions` renders each as `%q shared by %s` with the ids sorted and joined by `", "`.
- Collisions come back sorted by key and `malformed` is sorted before rendering, for determinism (`verify.go`, `rank_collisions.go`).
- Findings emitted in this order, both `LawRank`:
  - collisions (`verify.go`): `ranks are not distinct (a valid order needs one rank per issue): %s` — collision clauses joined by `"; "`.
  - malformed (`verify.go`): `%d issue(s) carry a value that is not a well-formed rank: %s` — entries joined by `", "`.

Test pins: `TestVerifyCandidateRejectsMisMappedRank` builds a candidate from a priority↔rank swapped mapping, requires `VerifyCandidate` to return no error, `Reconciled() == false`, at least one `LawRank` finding, and the rendered report to contain both colliding ids `i1` and `i2` (`verify_test.go`). `TestVerifyCandidateReconciledOnFaithfulRebuild` requires a faithful rebuild of `rankedDump()` to be `Reconciled()` (`verify_test.go`). The fixture `rankedDump()` is a single `issues` table with columns `id,title,description,status,priority,issue_type,created_at,updated_at,closed_at,item_rank` and two rows with ranks `"V"` and `"h"` and both priorities `int64(0)` (`verify_test.go`).

### 1.8 Fatal vs advisory summary

- **Gate-cannot-run errors** (returned as Go `error`, report is the zero value): Doctor failure, Export failure (`verify.go`).
- **Rejecting findings** (all equal weight, none advisory): Doctor `Errors` only, count mismatch, id missing, id extra, rank collision, rank malformed.
- **Silently tolerated**: every Doctor `Warning` (`verify.go`), any collection fed by a conditional emitter (`verify.go`), empty ranks (`verify.go`), an absent `issues.id` mapping (`verify.go`).

---

## 2. RECOVER (`internal/store/recover.go`, 208 lines; `recover_test.go`, 290 lines)

### 2.1 The `Mapper` seam

`type Mapper func(dump RawDump, feedback string) (ShapeMapping, error)` (`recover.go`).

`DeterministicMapper(dump RawDump, _ string)` ignores feedback; delegates to `DeterministicMap(dump)`, and on `!ok` returns the exact error text (`recover.go`):
``workspace shape not recognized by any built-in mapper; the LLM mapping path is required (feed `lit lifeboat dump` to the mapper, then apply+verify)`` (`recover.go`).

### 2.2 The three outcome variants

`RecoveryOutcome` is a sealed interface with the unexported marker `isRecoveryOutcome()` (`recover.go`), implemented by exactly three types (`recover.go`):

- `Reconciled{Candidate *Candidate; Mapping ShapeMapping}` (`recover.go`)
- `RequiresDrop{Candidate *Candidate; Mapping ShapeMapping; Drops []UnexplainedDrop}` (`recover.go`)
- `Unconverged{Residual string; Attempts int}` (`recover.go`)

`UnexplainedDrop{Column ColumnRef}` — one field (`recover.go`).

Caller owns and must `Discard()` the candidate in the first two variants (`recover.go`).

### 2.3 Trigger conditions and preconditions of `Recover`

Signature: `Recover(ctx, canonicalDoltDir string, dump RawDump, mapper Mapper, maxAttempts int) (RecoveryOutcome, error)` (`recover.go`).

1. **Budget precondition**: `maxAttempts < 1` → returns `(nil, fmt.Errorf("recovery attempt budget must be at least 1, got %d", maxAttempts))` (`recover.go`). Pinned for 0 and -1, and that the outcome must be nil, by `TestRecoverRejectsNonPositiveBudget` (`recover_test.go`).
2. **Path validation**: `validateDoltRootDir(canonicalDoltDir)` (`recover.go`). That helper rejects whitespace-only/empty with `errors.New("dolt root dir is required")` and otherwise returns `filepath.Clean(path)` (`internal/store/store.go`). Pinned by `TestRecoveryEntryPointsRejectEmptyPath` (`recover_test.go`, input `"  "`) and `TestValidateDoltRootDirCleansPath` (`recover_test.go`).
3. **Staging location**: `parentDir := filepath.Dir(canonicalDoltDir)` (`recover.go`) — candidates are staged as siblings of the canonical Dolt directory, so a later promotion is a same-filesystem rename (`recover.go`).

`Recover` itself does **not** read or write the canonical directory: it only derives the parent path. It never touches the Dolt working set of the live workspace, never resets, never checks out, never stashes, and never commits. All of its on-disk effect is inside candidate scratch trees (§2.6).

### 2.4 The loop (`recover.go`)

- `feedback := ""` initially (`recover.go`); the first pass therefore always receives an empty feedback string — pinned at `recover_test.go`.
- `for attempt := 1; attempt <= maxAttempts; attempt++` calls `runAttempt(ctx, parentDir, dump, mapper, feedback)` (`recover.go`).
- A hard error from `runAttempt` aborts the whole loop and is returned with a nil outcome (`recover.go`).
- A non-nil outcome returns immediately (`recover.go`).
- Otherwise the returned string becomes the next pass's feedback (`recover.go`).
- Budget exhaustion: `return Unconverged{Residual: feedback, Attempts: maxAttempts}, nil` (`recover.go`). `Attempts` is the **budget**, not the number of passes that actually ran (they are equal by construction).
- `dump` is passed unchanged to every pass; it is never mutated (`recover.go`).

### 2.5 One pass — `runAttempt` (`recover.go`), exact step order

1. `mapping, err := mapper(dump, feedback)` (`recover.go`). On error → **not** a hard error; returns feedback `the mapper could not propose a mapping: %v` and a nil outcome (`recover.go`). Pinned by `TestRecoverUnconvergedOnPersistentMapperDecline`, which asserts `Attempts == 2` and the residual contains the mapper's message (`recover_test.go`).
2. `cand, err := RebuildCandidate(ctx, parentDir, dump, mapping)` (`recover.go`). Error handling branches on the sentinel:
   - `errors.Is(err, ErrInvalidMapping)` → feedback `the proposed mapping was rejected by the applier: %v` (`recover.go`), loop continues.
   - Any other error → hard error `rebuild candidate from a valid mapping failed: %w` (`recover.go`), loop aborts. `ErrInvalidMapping = errors.New("mapping is not applicable to the dump")` (`internal/store/candidate.go`); `RebuildCandidate` tags only `Apply`-stage rejections with it (`candidate.go`), pinned by `TestRebuildCandidateTagsMappingRejection` (`recover_test.go`).
3. `report, err := VerifyCandidate(ctx, dump, mapping, cand.store)` (`recover.go`). On error → hard error `errors.Join(fmt.Errorf("verify gate could not run: %w", err), cand.Discard())` — the candidate is discarded and any discard error is joined in (`recover.go`).
4. If `!report.Reconciled()` → `cand.Discard()`; a discard failure becomes the hard error `discard rejected candidate: %w` (`recover.go`). Otherwise returns `report.String()` as the next feedback with a nil outcome (`recover.go`). Every rejected candidate is therefore removed before the next pass starts (`recover.go`).
5. Reconciled → `classifyConverged(cand, mapping)` (`recover.go`); the candidate is **not** discarded and is handed to the caller.

### 2.6 On-disk state written/read by a pass (via `RebuildCandidate`, `internal/store/candidate.go`)

- `Apply(dump, mapping)` runs **first and purely** — a mapping rejection touches no filesystem resource at all (`candidate.go`).
- `os.MkdirTemp(parentDir, "lit-candidate-*")` creates the candidate root (`candidate.go`); the literal pattern is `lit-candidate-*`.
- On any failure after that point, a deferred cleanup closes the store (if opened) and runs `os.RemoveAll(root)`, joining errors into the return (`candidate.go`).
- `Open(ctx, filepath.Join(root, "workspace"), dump.WorkspaceID)` — the Dolt workspace is nested at `<root>/workspace` so the workspace lock and migration snapshots land inside the owned root (`candidate.go`). Error: `open candidate workspace: %w`.
- `st.rebuildFromExport(ctx, export, commitStamp{Message: "replace from export"})` loads the data (`candidate.go`), error `load export into candidate: %w`. That path commits inside the candidate's own Dolt database with commit message `"replace from export"` (`internal/store/import_export.go`) — the only commit any recovery pass makes, and it is made in the throwaway candidate, never in the canonical workspace.
- The candidate stamps `expectedHead: dump.DoltHead` and `workspaceID: dump.WorkspaceID` for a later promotion's lost-update check (`candidate.go`).
- `Candidate.Discard()` closes the store then `os.RemoveAll(c.root)`; `root` is cleared only on successful removal, so a later `Discard` retries. It is documented and implemented as **idempotent** (`candidate.go`).

### 2.7 `classifyConverged` and `unexplainedDrops`

- `classifyConverged` returns `RequiresDrop` if `len(unexplainedDrops(mapping)) > 0`, else `Reconciled` (`recover.go`).
- `unexplainedDrops` walks `m.Tables`, and for each `col → d` in `tm.Drops` includes it when `d.Provenance == DropUnexplained` (`recover.go`). Results are sorted by `out[i].Column.String()` (`recover.go`), giving deterministic order.

### 2.8 Idempotency / repeatability

- Every pass is the same pipeline; the only carried state is the `feedback` string (`recover.go`).
- The dump is read-only across all passes, so attempt N cannot be contaminated by N-1 (`recover.go`); each rejected candidate is a separate temp tree removed whole (`candidate.go`).
- `DeterministicMapper` is a pure function of the dump and ignores feedback, so re-running it cannot self-repair; the doc directs running it at `maxAttempts=1` (`recover.go`). The CLI does exactly that: `const recoverAttempts = 1` (`internal/cli/lifeboat.go`).

### 2.9 CLI consumption of the outcomes (`internal/cli/lifeboat.go`)

- `lit lifeboat recover [--mapping <file>]`; wrong arg count → `UsageError{Message: "usage: lit lifeboat recover [--mapping <file>]"}` (`lifeboat.go`).
- With no `--mapping`, the mapper is `store.DeterministicMapper`; with one, the file (read in the parse; an unreadable one is the usage error `read --%s: %v`, `inputfile.go`) is `json.Unmarshal`ed into a `store.ShapeMapping` and wrapped as a constant mapper (`lifeboat.go`). Error: `parse --mapping %s: %w` (`lifeboat.go`).
- Sequence: `store.HealWorkspace(ctx, ws.DatabasePath)` → `store.DumpRaw(...)` → `store.Recover(..., recoverAttempts)` (`lifeboat.go`).
- `Reconciled` → `promoteReconciled`: `store.PromoteCandidate`, then prints `recovered: rebuilt workspace promoted to %s (%s)\n` where the parenthetical is `previous contents preserved at %s` or, when `result.Backup == ""`, the literal `no previous contents to preserve` (`lifeboat.go`). The candidate is discarded in a defer, joining `discard candidate scratch after promotion: %w` on failure (`lifeboat.go`).
- `RequiresDrop` → candidate discarded, and error: `recovery needs a human decision: the mapping discards %d source column(s) with no recorded justification:\n%s\nnothing was changed; supply a mapping that maps or intentionally drops these before recovering` with the drops rendered one per line as `  - %s` (`lifeboat.go`, `formatDrops` at `lifeboat.go`).
- `Unconverged` → `recovery did not converge after %d attempt(s); nothing was changed:\n%s` (`lifeboat.go`).
- Unknown type → `unknown recovery outcome %T` (`lifeboat.go`).

### 2.10 What the recover tests pin

- `TestRecoverReconcilesKnownShape`: `preGooseDump()` + `DeterministicMapper` + budget 1 reaches `Reconciled`, the candidate's `Doctor` is clean, and `Export` has exactly 2 issues (`recover_test.go`).
- `TestRecoverSelfRepairsAcrossAttempts`: pass 1 returns an empty `ShapeMapping{}` (applier-rejected); pass 2 receives non-empty feedback and returns the good mapping; the result is `Reconciled` after exactly 2 mapper calls (`recover_test.go`).
- `TestRecoverRequiresDropOnUnexplainedDrop`: dropping the optional `issues.assignee` column with `Dropped{Provenance: DropUnexplained}` yields `RequiresDrop` with exactly one drop equal to `ColumnRef{Table:"issues", Column:"assignee"}` (`recover_test.go`, helper `withUnexplainedDrop` at `recover_test.go`).
- `TestRecoverUnconvergedSurfacesResidual`: priority↔rank swap with budget 3 gives `Unconverged` with `Attempts == 3` and a residual containing the string `rank_permutation` (`recover_test.go`).

---

## 3. RAWDUMP (`internal/store/rawdump.go`, 206 lines; `rawdump_test.go`, 177 lines)

### 3.1 The artifact shape

`RawDump` fields (`rawdump.go`):
- `WorkspaceID string` json `workspace_id` (`rawdump.go`)
- `DoltHead string` json `dolt_head` (`rawdump.go`)
- `Tables []RawTable` json `tables` (`rawdump.go`)

`RawTable` fields (`rawdump.go`):
- `Name string` json `name`, `Columns []string` json `columns`, `Rows [][]any` json `rows`.

`Rows` is always initialized to `[][]any{}` so an empty table serializes as `[]`, never `null` (`rawdump.go`; pinned at `rawdump_test.go` against the goose bookkeeping table).

### 3.2 Output format and destination

The dump is a **JSON** document, not SQL and not TSV. The only producer path to a file/stdout is `lit lifeboat dump`, which writes the `RawDump` value to stdout via `writeJSON` (`internal/cli/lifeboat.go`), which uses `json.NewEncoder(w)` with `enc.SetIndent("", "  ")` — two-space indentation, one trailing newline from `Encode` (`internal/cli/cli.go`). There is **no header line, no footer line, and no SQL quoting/escaping layer** — escaping is entirely `encoding/json`'s. `lifeboatDumpLeaf` declares no flags of its own and zero positionals, with the usage line `usage: lit lifeboat dump` (`internal/cli/lifeboat.go`); a surplus argument is refused before the workspace is acquired with a `UsageError` rendered from `%s; got unexpected argument(s) %q` over that usage line (`refuseSurplusPositionals`, `internal/cli/register.go`).

### 3.3 `DumpRaw` — exact step order and every error (`rawdump.go`)

Signature `DumpRaw(ctx, doltRootDir string, workspaceID string) (RawDump, error)` with a named error return (`rawdump.go`).

1. `openInitialized(ctx, doltRootDir, workspaceID, engineRead)` (`store.go`), the open `OpenForRead` and `Unquarantine` share; it runs, in this order:
   1. `validateOpenArgs(doltRootDir, workspaceID)` — rejects an empty/whitespace root dir with `dolt root dir is required` (`store.go`) and an empty/whitespace workspace id with `workspace id is required` (`store.go`).
   2. `acquireWorkspaceShared(ctx, doltRootDir)`, through `acquireLiveStoreHold` (`pushed_head.go`) — a **shared** workspace lock, excluding directory rotators such as `lit snapshots restore`. On contention the error text is `a lit operation is rebuilding this workspace's Dolt directory (e.g. snapshots restore, an init backlog adopt, or lifeboat recover); retry after it completes: %w` wrapping `ErrWorkspaceBusy` (`internal/store/workspace_lock.go`).
   3. `requireInitializedWorkspace(doltRootDir)`: `os.ErrNotExist` → the package sentinel `ErrWorkspaceNotInitialized` (`workspace_initialized.go`), `lit workspace is not initialized` …; any other stat error → `stat database dir: %w`.
   4. `requireNoPendingAdopt(doltRootDir)` — run **after** the lock is taken; either refusal is joined with the release. Its message (`internal/store/adopt.go`): ``%w: a `lit init` backlog adopt was interrupted before completing (%s; marker %s), so the on-disk store is that adopt's leftover partial state, not a usable backlog. Run `lit init` to retry: it sets the leftover aside and re-clones the remote backlog. If the remote no longer carries the backlog, delete %s to abandon the adopt and start fresh``, with the `%s` context either the literal `a backlog adopt` or `the adopt of %s/%s started %s` (`adopt.go`); a marker read failure yields `read adopt-pending marker: %w` (`adopt.go`).
   5. `openStoreConnection(ctx, doltRootDir, workspaceID, access)` with the `access` the caller passed (`engineRead` here) — **no `migrate()` call**, which is what lets it read a workspace `store.Open` refuses (`rawdump.go`, doc at `rawdump.go`). `engineRead` is the first `engineAccess` value (`store.go`). The store then owns the hold.
2. Deferred `s.Close()` (`rawdump.go`) — the engine closed (its error dropped when it is `context.Canceled`), then the workspace hold released — whose error is joined into the return.
3. `readDoltHead(ctx, s.db)` — mandatory, not best-effort (`rawdump.go`, rationale `rawdump.go`).
4. `listTables(ctx, s.db)` (`rawdump.go`).
5. `dumpTable` per table, in the order `listTables` returned; the first table error aborts the whole dump (`rawdump.go`).
6. Returns `RawDump{WorkspaceID: workspaceID, DoltHead: head, Tables: tables}` (`rawdump.go`).

The dump is **read-only** on the database — the only SQL issued is the three SELECT-family statements below; nothing is written, committed, reset, or checked out (`rawdump.go`).

### 3.4 The three SQL statements

- Head: `SELECT commit_hash FROM dolt_log() LIMIT 1` (`rawdump.go`), error `read dolt head: %w` (`rawdump.go`). This is the single HEAD reader shared with promote-time re-checks and migration checkpointing (`rawdump.go`).
- Table list: `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() ORDER BY table_name` (`rawdump.go`) — i.e. **every base table in the database in ascending catalog-name order**, including Dolt/goose bookkeeping tables; there is no hand-maintained include/exclude list (`rawdump.go`). Errors: `list tables: %w` (`rawdump.go`), `scan table name: %w` (`rawdump.go`), `iterate tables: %w` (`rawdump.go`).
- Per table: ``"SELECT * FROM `" + name + "`"`` — the table name is interpolated inside backticks, not parameterized (`rawdump.go`). Errors: `select %q: %w` (`rawdump.go`), `columns %q: %w` (`rawdump.go`), `scan row of %q: %w` (`rawdump.go`), `iterate rows of %q: %w` (`rawdump.go`).

### 3.5 Cell value rules (`dumpTable`, `rawdump.go`)

- Columns come from `rows.Columns()` on the live result set — never assumed (`rawdump.go`).
- Each row is scanned into `[]any` of `len(cols)`; positional order matches `Columns` (`rawdump.go`).
- The only type normalization: any `[]byte` cell is converted to `string` (`rawdump.go`).
- SQL `NULL` scans to `nil` and serializes as JSON `null`, distinct from `""` (`rawdump.go`; pinned by the `closed_at` assertion at `rawdump_test.go`).

### 3.6 What the rawdump tests pin

- `TestDumpRawReleasesDeadendedWorkspace`: after dropping the `issues.title` column and stamping goose ahead of the registry, `Open` fails with `*UnsupportedSchemaVersionError` while `DumpRaw` succeeds; `dump.WorkspaceID` equals the passed id; the `issues` table's rows match the seeded issue ids as `string` cells; the dropped `title` column is **absent** from `Columns` (not faked); and the goose bookkeeping table appears with non-nil `Rows` (`rawdump_test.go`).
- `TestDumpRawHealthyWorkspaceRoundTripsValues`: on a healthy workspace, `title` and `id` cells are Go `string`s with the exact seeded values, and the unset `closed_at` is `nil` (`rawdump_test.go`).

---

## 4. ROW_WRITES (`internal/store/row_writes.go`; `row_writes_test.go`)

### 4.1 The builder

`rowWrites[K, R]` is one table's whole-row statements, built by `rowWritesOf(table, key []column[K], columns ...column[R])` (`row_writes.go`). A `column[T]` is a column name bound to the value a `T` gives it (`bind(name, value)`): the row's columns pair each name with the value a row binds, and the key's columns pair each key column with the value a key `K` binds, so a name and its value are declared together.

- `insert`: `INSERT INTO <table>(<every column>) VALUES (?, …)`.
- `update`: `UPDATE <table> SET <each non-key column> = ? WHERE <each key column> = ? AND …`, bound with the row's non-key values, then its key values. A table whose every column is in its key has none: one key is one whole row there.
- `delete`: `DELETE FROM <table> WHERE <each key column> = ? AND …`, bound with the key's values.

A key column the row's columns do not declare panics when the statements are built (`"table %s keys on column %q it does not declare"`). `TestEveryDeclaredTableHasItsWholeRowStatements` builds every declared record table; `TestRowWritesRefuseAKeyColumnTheRowDoesNotDeclare` pins the panic; `TestATableWhollyKeyedHasNoInPlaceWrite` pins the refused in-place write (`row_writes_test.go`).

| Writer | Key `K` | Columns | Site |
|---|---|---|---|
| `issueWrites` | `model.ID`, column `id` | the 20 issues columns (§ import below) | `import_export.go` |
| `relationWrites` | `relationKey`, columns `src_id, dst_id, type` | `src_id, dst_id, type, created_at, created_by` | `relations.go` |
| `labelWrites` | `labelKey`, columns `issue_id, label` | `issue_id, label, created_at, created_by` | `import_export.go` |
| `cellWrites(shape)` | `model.RowKey`, each key column its part | a record table's declared columns, each its cell as text or NULL; built per call | `records_sql.go` |

### 4.2 Methods and error text

Every statement runs on an `execer` (a `*sql.Tx`, or the `*sql.DB` a caller holds outside one), and every error names the verb, the table and the key values: `"%s %s %v: %w"`, and a `RowsAffected()` failure `"%s %s %v: rows affected: %w"`, the verb `insert`, `write` or `delete`.

- `insertRow(ctx, x, row)`: runs `insert`.
- `updateRow(ctx, x, row)`: runs `update`, and fails unless it changed exactly one row: `"%s %s %v: changed %d rows, want 1"`. lit's sessions report changed rows, not matched ones, so the count is 1 only when the caller writes a row whose stored value differs, which holds because the delta judges "changed" by the same values (`same`, below). A table with no update refuses with `"write %s %v: the table has no column outside its key to write in place"`.
- `deleteRow(ctx, x, key K) (int64, error)`: runs `delete`, returns the removed count — the commands that delete a row tell "removed" from "there was nothing there" by it.
- `removeRow(ctx, x, key K)`: `deleteRow`, failing unless it removed exactly one row, for a caller that read the row as present: the reconcile delta and `cutParentLoops` (`sync_reconcile.go`).
- `same(a, b R) bool`: `reflect.DeepEqual` of the two rows' values — the comparison the reconcile delta uses for every table.
- `applyRowDelta(ctx, tx, w, delta)`: `applyTableDelta` through `w`'s `removeRow`, `updateRow` and `insertRow`. `TestADeltaFailsWhenARowItNamesIsAbsent` (`export_delta_test.go`) pins the failure of an in-place write and of a delete whose row the tables lack.

### 4.3 Key types

- `relationKey{srcID, dstID model.ID; kind model.RelationType}` — exactly the schema PK `(src_id, dst_id, type)`; it binds `srcID, dstID, string(kind)` (`relations.go`).
- `labelKey{issueID model.ID; name string}` — the labels PK `(issue_id, label)`; it binds `issueID, name` (`import_export.go`).
- An issue's key is its `model.ID`. A record collection's row is addressed by its stored key, `model.RowKey` (`internal/model/stored.go`), each key column bound to its part (`cellWrites`, `records_sql.go`) — for purges the PK `(issue_id, issue_created_at)`, the birth spelled UTC RFC3339Nano as the row stores it.

### 4.4 Tombstone vs hard delete

- `deleteRow` is a **hard** removal. Ordinary issue deletion is a `DeletedAt` stamp; `Purge` is the one command that hard-deletes an issue row, through `issueWrites.deleteRow` (`internal/store/purge.go`). `deleteStored` (`cellWrites(shape).deleteRow`) has the reconcile delta as caller for every record collection, and `DeleteComment` for comments alone (`export_delta.go`; `store.go`): an event leaves only with its issue's row, via the cascade, or by the delta, and no command un-purges, so a purge record leaves only when a replay's next export does not hold it; no command removes a review.
- Cascade is owned by the schema: deleting an issue takes its relations, comments, labels, events, event changes and plan reviews via `ON DELETE CASCADE` (`import_export.go`; `00011_plans_and_plan_reviews.sql`); deleting an event takes its `issue_event_changes` rows. No cascading DELETE statements are issued here.

### 4.5 Callers of the deletes and the counts they read

- `writeLabelsTx` — `labelWrites.deleteRow` for each name the set drops; whether the label exists was decided by `storage.RemoveLabel`'s plan, so the count is not read (`internal/store/labels.go`).
- `RemoveRelation` — endpoints canonicalized first via `relType.CanonicalEndpoints`; `affected == 0` → `storage.NotFoundError{Entity: "relation", ID: fmt.Sprintf("src=%s dst=%s type=%s", srcID, dstID, relType)}` (`internal/store/relations.go`).
- `edgeWriterTx.Remove` — `relationWrites.deleteRow`, count discarded (`internal/store/import_bulk.go`).
- `DeleteComment` — calls `deleteStored` over the comments declaration's main table and **discards** the count (`internal/store/store.go`).
- `Purge` — calls `issueWrites.deleteRow` after proving the row exists in the same transaction, and **discards** the count (`internal/store/purge.go`).
- The reconcile replay's delta — `applyExportDelta` runs the tables in this exact order, deleting, then writing in place, then inserting within each table: **issues, relations, labels**, then each record collection in declaration order, **comments, events, purges, plan reviews** (`internal/store/export_delta.go`). Issues go first so child rows inserted afterwards have their foreign key satisfied. `applyTableDelta` ignores the removed count (`export_delta.go`).

### 4.6 Deletes deliberately NOT routed here

Set-matching deletes are separate statements (`row_writes.go`): `setSingleValuedEdgeTx` (relations.go), `ClearParent` (relations.go), and the self-edge sweep in import_export.go. Also outside: `writeWholeExportTx`'s wholesale clear, which issues `DELETE FROM` for `comments, purges, plan_reviews, labels, relations, issues` in that order and deliberately does not name `issue_events`/`issue_event_changes` because they cascade from issues (`internal/store/import_export.go`), and `FixIntegrity`'s repairs (`import_export.go`).

---

## 5. CHECKPOINT (`internal/store/checkpoint.go`, 121 lines; `checkpoint_test.go`, 342 lines)

### 5.1 What a checkpoint IS

Concretely, **a Dolt branch created at the current HEAD** — not a tag, not a file, not a Dolt commit of its own (`checkpoint.go`). The value type is `storage.Checkpoint` (`internal/storage/maintenance.go`) with four fields:
- `Name string` — documented as `"<prefix>-<unix-nano>"` (`maintenance.go`)
- `Prefix string` — caller label, e.g. `"pre-migrate"` (`maintenance.go`)
- `CreatedAt time.Time` — parsed from the unix-nano suffix in Name (`maintenance.go`)
- `Anchor string` — opaque engine-side identity of the captured state; the Dolt engine fills it with a commit hash (`maintenance.go`, `checkpoint.go`).

The capability interface is `storage.Checkpointer` with exactly `CreateCheckpoint`, `ListCheckpoints`, `PruneCheckpoints`, `ResetToCheckpoint` (`internal/storage/capabilities.go`); the capability token is `Checkpoints = capability[Checkpointer]{name: "checkpoints"}` (`capabilities.go`).

### 5.2 Naming format string

`name := fmt.Sprintf("%s-%d", prefix, ts.UnixNano())` where `ts := time.Now().UTC()` (`checkpoint.go`). The suffix is nanoseconds since epoch as a decimal integer.

### 5.3 `CreateCheckpoint(ctx, prefix)` (`checkpoint.go`)

1. `readDoltHead(ctx, s.db)` — the shared HEAD reader (`checkpoint.go`, defined `rawdump.go`). Error → `checkpoint: %w` (`checkpoint.go`).
2. Timestamp captured (`checkpoint.go`), name formatted (`checkpoint.go`).
3. `s.db.ExecContext(ctx, "CALL DOLT_BRANCH(?)", name)` — parameterized (`checkpoint.go`). Error → `checkpoint: create branch %q: %w` (`checkpoint.go`).
4. Returns `storage.Checkpoint{Name: name, Prefix: prefix, CreatedAt: ts, Anchor: commitSHA}` (`checkpoint.go`).

No pre-existence check, no retry on duplicate name; two creations within the same nanosecond would collide at `DOLT_BRANCH`. Tests sleep 1ms between creations to guarantee unique suffixes (`checkpoint_test.go`).

### 5.4 `ResetToCheckpoint(ctx, name)` (`checkpoint.go`)

- SQL: `resetHardToRef(ctx, s.db, name)` (`sync.go`), a `DOLT_RESET --hard` with the branch name bound (`checkpoint.go`).
- Error → `checkpoint: %w` around `resetHardToRef`'s `reset to %q: %w` (`checkpoint.go`, `sync.go`).
- Semantics per doc: hard-resets the **current branch** to the commit the named checkpoint branch points to, discarding all working-set changes and any Dolt commits made after the checkpoint (`checkpoint.go`). No checkout, no stash, no branch switching. Deleting the checkpoint branch is not part of reset.
- Pinned by `TestCheckpointResetReverts`: a row committed before the checkpoint survives; a row committed after it is gone (`checkpoint_test.go`).

### 5.5 `ListCheckpoints(ctx, prefix)` (`checkpoint.go`)

- SQL: `SELECT name, hash FROM dolt_branches WHERE name LIKE ? ORDER BY name` with the bind value `prefix + "-%"` (`checkpoint.go`).
- Errors: `checkpoint: list branches: %w` (`checkpoint.go`), `checkpoint: scan branch: %w` (`checkpoint.go`), `checkpoint: iterate branches: %w` (`checkpoint.go`).
- Each row is passed to `parseCheckpointName(name, prefix)`; rows that do not parse are **silently skipped**, not errors (`checkpoint.go`).
- `cp.Anchor` is overwritten with the branch's current `hash` column from `dolt_branches` (`checkpoint.go`) — so a listed checkpoint's Anchor reflects where the branch points now, while a freshly created one's Anchor is the HEAD read at creation.
- Final ordering is a `sort.Slice` by `CreatedAt.Before` — **oldest first** (`checkpoint.go`), pinned by `TestCheckpointSortedOldestFirst` (`checkpoint_test.go`).
- Prefix isolation pinned by `TestCheckpointListExcludesOtherPrefixes` (`checkpoint_test.go`).

### 5.6 `PruneCheckpoints(ctx, prefix, retain)` — retention (`checkpoint.go`)

- `retain < 0` → `checkpoint: retain must be non-negative, got %d` (`checkpoint.go`).
- Lists via `ListCheckpoints` (error propagated unchanged) (`checkpoint.go`).
- `len(cps) <= retain` → no-op, returns nil (`checkpoint.go`).
- Otherwise deletes `cps[:len(cps)-retain]` — the **oldest** ones, since the list is oldest-first (`checkpoint.go`).
- Delete SQL: `CALL DOLT_BRANCH('-d', '-f', ?)` — forced branch delete (`checkpoint.go`). Error → `checkpoint: delete branch %q: %w` and the loop aborts immediately (`checkpoint.go`).
- `retain = 0` deletes all (`checkpoint.go`), pinned by `TestCheckpointPruneZeroDeletesAll` (`checkpoint_test.go`). `TestCheckpointPruneEnforcesRetention` creates 7 and retains 3, asserting the surviving names are exactly the newest 3 (`checkpoint_test.go`).

### 5.7 `parseCheckpointName(name, prefix)` (`checkpoint.go`)

- `needle := prefix + "-"`; rejects when `len(name) <= len(needle)` or the prefix does not match exactly (`checkpoint.go`).
- Suffix must parse via `fmt.Sscanf(suffix, "%d", &ns)` **and** round-trip: `fmt.Sprintf("%d", ns) == suffix` — this rejects leading zeros, `+`-signs, and trailing garbage (`checkpoint.go`).
- On success returns `Checkpoint{Name: name, Prefix: prefix, CreatedAt: time.Unix(0, ns).UTC()}` — **`Anchor` is left empty** here; only `ListCheckpoints` fills it (`checkpoint.go`).
- `TestParseCheckpointName` pins the accept/reject table (`checkpoint_test.go`): accepts `("pre-migrate-1716998765000000000","pre-migrate")` and `("other-123456789","other")`; rejects non-numeric suffix `pre-migrate-abc`, empty suffix `pre-migrate-`, wrong prefix `not-matching-123`, mismatched prefix arg `("pre-migrate-123","other")`, and no suffix `("pre-migrate","pre-migrate")`.

### 5.8 Who creates/consumes checkpoints, and the retention constants

Constants (`internal/store/migration_runner.go`):
- `migrationCheckpointPrefix = "pre-migrate"` (`migration_runner.go`)
- `migrationCheckpointRetention = 5` (`migration_runner.go`)
- `migrationDriftRepairCheckpointPrefix = "pre-drift-repair"` (`migration_runner.go`) — deliberately distinct so the two retained sets prune independently (`migration_runner.go`).

**Startup migration path** `applyPendingMigrations` (`migration_runner.go`): builds the goose provider first so a provider failure leaves no orphan branch (`migration_runner.go`, step `migration_provider`); then `CreateCheckpoint(ctx, "pre-migrate")` before any mutation, step `migration_checkpoint` (`migration_runner.go`). On `goose.ErrNoNextVersion` (success) it calls `PruneCheckpoints(context.WithoutCancel(ctx), "pre-migrate", 5)`, a failure labeled `"prune migration checkpoints"` returned as the open's prune error, never its failure (`migration_runner.go`). On a goose failure (step `migration`), and on a failed step commit (`commit migration v%d: %w`, step `commit_migration`), it calls `handleMigrationFailure` and also prunes, both on `context.WithoutCancel(ctx)` so a caller's cancellation cannot stop the recovery; a prune failure rides on the failure's `PruneErr`, labeled `"prune migration checkpoints"`, never in its cause (`migration_runner.go`). Only a goose failure while the caller's ctx is live earns a quarantine (`earnsQuarantine`); a cancelled caller or a failed step commit leaves the migration to run again on the next open (`migration_runner.go`). Each successful step commits with `migrationCommitMessage(result)` (`migration_runner.go`).

**Failure handling** `handleMigrationFailure` (`migration_runner.go`): reset first, quarantine second, the quarantine only when the caller passes one (`migration_runner.go`). A `ResetToCheckpoint(checkpoint.Name)` failure is step `migration_reset` after a goose failure and `commit_migration_reset` after a commit failure, its cause a `CheckpointResetFailedError` whose `ResetErr` is the reset's failure and whose `Cause` is the `MigrationStepError` (`migration_runner.go`). A quarantine insert failure is step `record_quarantine`, its cause the `CheckpointResetError` with the insert error as `QuarantineErr` and no `Quarantine` (`migration_runner.go`). The quarantine record, written from `migration.quarantine()`, is committed with the message `fmt.Sprintf("migrate: quarantine v%d %s", quarantined.Version, quarantined.Name)` (`migration_runner.go`), whose failure is step `commit_quarantine`, its cause the `CheckpointResetError` with `Quarantine` set and `commit quarantine v%d: %w` as `QuarantineErr`: the uncommitted row stays in the working set (`migration_runner.go`).

**Drift-repair path** `repairVersionContentDriftWithRollback` (`migration_runner.go`): `CreateCheckpoint(ctx, "pre-drift-repair")`, step `drift_checkpoint` (`migration_runner.go`); a repair failure is wrapped `repair version-content drift (detected at v%d %q): %w` and reset on `context.WithoutCancel(ctx)`: a reset failure is step `drift_repair_reset`, its cause a `CheckpointResetFailedError` carrying the repair failure and the reset's (`migration_runner.go`), while a successful reset is step `drift_repair`, its cause a `CheckpointResetError` carrying the repair failure (`migration_runner.go`). A successful repair commits with `migrationDriftRepairCommitMessage(repaired)`, and a commit failure (`commit version-content drift repair: %w`) is reset like a repair failure (`migration_runner.go`); then `PruneCheckpoints(context.WithoutCancel(ctx), "pre-drift-repair", 5)`, a failure labeled `"prune version-content drift repair checkpoints"` returned as the open's prune error, never its failure (`migration_runner.go`).

Checkpoint branches are never garbage-collected other than by `PruneCheckpoints`; there is no expiry by age, only by count under a prefix (`checkpoint.go`).


---

## Behavioral inventory — `internal/store/{adopt,candidate,promote,downgrade}.go`

All claims cite `file:line` in `/Users/bmf/code/links-issue-tracker`. Derived from Go source and `_test.go` files only.

---

## 0. Shared primitives these four flows depend on (cited for completeness)

| Fact | Value | Citation |
|---|---|---|
| Canonical database directory name | `const doltDatabaseName = "links"` | `internal/store/store.go` |
| Engine access enum | `engineRead engineAccess = iota`, `engineWrite` | `internal/store/store.go` |
| Path validation | `validateDoltRootDir` rejects `strings.TrimSpace(doltRootDir) == ""` with error text `"dolt root dir is required"`, otherwise returns `filepath.Clean(doltRootDir)` | `internal/store/store.go` |
| Workspace lock file path | `filepath.Join(filepath.Dir(filepath.Clean(databasePath)), ".links-workspace.lock")` — a **sibling** of the dolt dir | `internal/store/workspace_lock.go` |
| Exclusive lock | `LockWorkspaceExclusive` → `acquireWorkspaceLock(ctx, doltRootDir, true, 0)` — **a zero wait, one attempt, no retry**; on `ErrWorkspaceBusy` wraps with `"another lit process is using this workspace; close other lit commands and retry: %w"`; once held, `forgetReceivedRefs` removes `<StorageDir>/received-refs.last` (`received_refs.go`: `ReceivedRefsPath`, `ReadReceivedRefs` — nil, nil when absent — and the atomic `WriteReceivedRefs`), and a removal failure other than absence releases the hold and returns `forget received-refs record before rotating the Dolt directory: %w` | `internal/store/workspace_lock.go` |
| Shared lock | `acquireWorkspaceShared` → `acquireWorkspaceLock(ctx, stderr, doltRootDir, false, d.HolderWait())` (2.3s shipped of unchanged holders, polled every 100ms); busy message: `"a lit operation is rebuilding this workspace's Dolt directory (e.g. snapshots restore, an init backlog adopt, or lifeboat recover); retry after it completes: %w"` | `internal/store/workspace_lock.go` |
| Busy sentinel | `var ErrWorkspaceBusy = errors.New("workspace busy")` | `internal/store/workspace_lock.go` |
| `dirExists` | `info, err := os.Stat(path); return err == nil && info.IsDir()` | `internal/store/store.go` |
| Dolt pool shape | `sql.OpenDB(connector)` with `SetMaxOpenConns(1)`, `SetMaxIdleConns(1)`, `SetConnMaxLifetime(0)` | `internal/store/store.go` |
| Connector config | `embedded.Config{Directory: filepath.Clean(doltRootDir), CommitName: author, CommitEmail: fmt.Sprintf("%s@links.local", author), Database: database, DisableGitRemoteInfoBranch: true, GitCacheBaseFor: …}`; author = trimmed workspaceID, `""`→`"links"`, `@`→`_`; `engineWrite` and `engineWriteRoutine` also set `cfg.BackOff = hold.wait` | `internal/store/store.go` |
| Procedure call builder | `CALL <PROC>()` when no args, else `CALL <PROC>(?,?,…)`; `callIntProcedure` scans **one int64 status column** | `internal/store/sync.go` |
| Snapshots dir | `dbsnapshot.DirFor(databaseDir)` = `filepath.Join(filepath.Dir(filepath.Clean(databaseDir)), "snapshots")` | `internal/dbsnapshot/snapshot.go` |
| Stamped-snapshot shape | `<all-digits>-<label>-<all-digits>` | `internal/store/migrate_snapshot.go` |
| Baseline | `const baselineVersion = migrations.Baseline`; `const Baseline int64 = 1` | `internal/store/migration_runner.go`, `internal/store/migrations/bounds.go` |
| Goose table | `const gooseVersionTable = "goose_db_version"` | `internal/store/migration_runner.go` |

---

## 1. ADOPT (`internal/store/adopt.go`, `adopt_test.go`)

### 1.1 What is adopted

A **remote Dolt database is cloned wholesale into the local dolt root**. It is not a fetch and not an in-place adoption of an existing dolt directory: `AdoptRemoteByClone` "bootstraps the local store by CLONING the remote's history wholesale, writing it directly into doltRootDir as the database's first on-disk state" (`adopt.go`). The clone primitive is chosen because on a git-backed remote the fetch path re-inflates the archive blob per chunk read (`adopt.go`).

Any **pre-existing** database directory at the target (an empty bootstrap store, or an interrupted adopt's residue) is **set aside by rename, never deleted** (`adopt.go`).

### 1.2 Constants and paths

| Item | Literal | Citation |
|---|---|---|
| Marker filename | `const adoptPendingMarkerName = ".links-adopt-pending"` | `adopt.go` |
| Marker path | `func AdoptPendingMarkerPath(databasePath string) string { return filepath.Join(filepath.Clean(databasePath), adoptPendingMarkerName) }` — **inside** the dolt root, sibling of the `links` database dir (not at the dirname position the locks use) | `adopt.go`, rationale `adopt.go` |
| Marker write | `atomicfile.WriteFile(AdoptPendingMarkerPath(cleanRoot), payload, 0o600, atomicfile.Durable)`; temp file `.links-adopt-pending.tmp-*` | `adopt.go` |
| Database dir | `dbDir := filepath.Join(cleanRoot, doltDatabaseName)` → `<root>/links` | `adopt.go` |
| Displacement dir | `displaceDatabaseDir(cleanRoot, "adopt")` (`store.go`): `<cleanRoot>.adopt-displaced-<unixnano>` — a **sibling of the dolt root** (prefix is `cleanRoot`, not `dbDir`) | `adopt.go` |
| Singleton cache keys | `filepath.ToSlash(filepath.Join(dbDir, ".dolt", "noms"))` and `filepath.ToSlash(filepath.Join(dbDir, ".dolt", "stats", ".dolt", "noms"))` | `adopt.go` |

### 1.3 Marker payload

```go
type adoptPendingMarker struct {
    StartedAt string `json:"started_at"`
    Remote    string `json:"remote"`
    Branch    string `json:"branch"`
}
```
(`adopt.go`). `StartedAt` is `now.UTC().Format(time.RFC3339)` (`adopt.go`). Doc states **presence** is the semantic; unreadable/garbage content still condemns (`adopt.go`).

Sentinel: `var errAdoptPending = errors.New("adopt pending")` — unexported, wrapped by every marker-present refusal so `LocalHasTickets` can discriminate (`adopt.go`).

### 1.4 `writeAdoptPendingMarker(cleanRoot, remote, branch string, now time.Time) error` — `adopt.go`

Exact ordered steps:
1. `json.Marshal(adoptPendingMarker{...})`; on error → `"encode adopt-pending marker: %w"` (`adopt.go`).
2. `atomicfile.WriteFile(AdoptPendingMarkerPath(cleanRoot), payload, 0o600, atomicfile.Durable)`: write, fsync, close and rename, then a best-effort directory fsync whose error is deliberately ignored (Windows cannot fsync a directory handle); any failure removes the temp file. On error → `"write adopt-pending marker: %w"` (`adopt.go`, `internal/atomicfile`).

### 1.5 `clearAdoptPendingMarker(cleanRoot string) error` — `adopt.go`

`os.Remove(AdoptPendingMarkerPath(cleanRoot))`; `os.ErrNotExist` is treated as success; any other error → `"clear adopt-pending marker: %w"`.

### 1.6 `requireNoPendingAdopt(cleanRoot string) error` — `adopt.go`

1. `os.ReadFile(AdoptPendingMarkerPath(cleanRoot))`.
2. `errors.Is(err, os.ErrNotExist)` → `nil` (the **only** nil path).
3. Any other read error → `"read adopt-pending marker: %w"`.
4. Default description `interrupted := "a backlog adopt"`; if `json.Unmarshal` succeeds **and** `marker.Remote != ""` **and** `marker.Branch != ""`, it becomes `fmt.Sprintf("the adopt of %s/%s started %s", marker.Remote, marker.Branch, marker.StartedAt)` (`adopt.go`).
5. Returns, verbatim (`adopt.go`):

```
%w: a `lit init` backlog adopt was interrupted before completing (%s; marker %s), so the on-disk store is that adopt's leftover partial state, not a usable backlog. Run `lit init` to retry: it sets the leftover aside and re-clones the remote backlog. If the remote no longer carries the backlog, delete %s to abandon the adopt and start fresh
```
with args `errAdoptPending, interrupted, path, cleanRoot`.

`PendingAdopt(databasePath string) error` is the exported passthrough (`adopt.go`), documented as advisory/outside the workspace lock; the binding refusal is the post-lock check inside each open (`adopt.go`).

### 1.7 Where the refusal is enforced (post-lock, five entry points)

| Entry point | Call site |
|---|---|
| `Open` | `internal/store/store.go` (after `acquireWorkspaceShared`, before `ensureDoltDatabase`) |
| `OpenForRead` | `internal/store/store.go` |
| `EnsureDatabase` | `internal/store/store.go` |
| `OpenSync` | `internal/store/sync.go` |
| `DumpRaw` | `internal/store/rawdump.go` |

The placement rule is documented at `store.go`: a pre-lock check is stale because a live adopt holds the workspace lock exclusively, so "marker-with-acquirable-lock always means a DEAD adopt". `validateOpenArgs` deliberately does **not** contain the check (`store.go`).

External callers: `internal/cli/snapshots.go`, `internal/cli/init_sync.go`.

### 1.8 `LocalHasTickets(ctx, doltRootDir, workspaceID) (bool, storage.Migrated, error)` — `adopt.go`

The `storage.Migrated` is what the read open did to the stored shape; it is the zero value on every return before step 4 and on an open error.

Ordered:
1. `validateDoltRootDir(doltRootDir)`; error returns `(false, {}, err)` (`adopt.go`).
2. `requireNoPendingAdopt(cleanRoot)`: if the error `errors.Is(err, errAdoptPending)` → returns `(false, {}, nil)` — residue is "nothing to lose" **without opening it**; any other (I/O) error → `(false, {}, err)` (`adopt.go`).
3. `doltDatabaseExists(cleanRoot)` (`store.go`): no database → `(false, {}, nil)`; **does not create the store**; its error → `(false, {}, err)` (`adopt.go`).
4. `OpenForRead(ctx, cleanRoot, workspaceID)`, `defer s.Close()` (`adopt.go`).
5. `s.LocalIssueCount(ctx)` (defined `internal/store/sync.go`); returns `(count > 0, s.Migrated(), err)` (`adopt.go`).

External caller: `internal/cli/init_sync.go`.

### 1.9 `AdoptRemoteByClone(ctx, doltRootDir, workspaceID string, remote storage.RemoteName, remoteURL, branch string) (err error)` — `adopt.go`

**Full step sequence, in order:**

1. `cleanRoot, err = validateDoltRootDir(doltRootDir)` (`adopt.go`).
2. `if strings.TrimSpace(workspaceID) == ""` → `errors.New("workspace id is required")` (`adopt.go`).
3. `remoteURL` and `branch` are each `strings.TrimSpace`d (`adopt.go`). The remote is a `storage.RemoteName` because `DOLT_CLONE --remote` checks no name.
4. If either is empty → `fmt.Errorf("adopt by clone requires a remote url and branch (got url=%q branch=%q)", remoteURL, branch)` (`adopt.go`).
5. `os.MkdirAll(cleanRoot, 0o755)`; on error → `"create dolt root dir: %w"`. Reason given: the server root must exist before the sibling lock file can be taken and before the clone engine opens (`adopt.go`).
6. `release, err := LockWorkspaceExclusive(ctx, cleanRoot)` — returns the error unchanged on failure; `defer` joins any release error into the named return `err` (`adopt.go`).
7. `writeAdoptPendingMarker(cleanRoot, remote.String(), branch, time.Now())` — **before the first destructive act**; on error returns immediately, nothing destructive has run (`adopt.go`).
8. `dbDir := filepath.Join(cleanRoot, doltDatabaseName)` (`adopt.go`).
9. `displaceDatabaseDir(cleanRoot, "adopt")` (`store.go`): `evictSingleton(dbDir)` before the rename, so no cached handle serves the displaced or re-cloned store stale, then `os.Rename(dbDir, <cleanRoot>.adopt-displaced-<unixnano>)`. `os.ErrNotExist` = nothing to displace (proceed); any other error → `"set aside database before adopt: %w"`, **aborting with the marker still in place** (`adopt.go`).
10. `cloneRemoteDatabase(ctx, cleanRoot, workspaceID, remote, remoteURL, branch)` (§1.10).
11. **Clone-failure arm** (`adopt.go`): `evictSingleton(dbDir)`; then `os.RemoveAll(dbDir)` **unconditionally** (no stat gate — a transient stat error must not let the removal be skipped while the marker is cleared). Note this arm **deletes** rather than displaces, because the dbDir is this run's own partial clone.
    - `RemoveAll` fails → `errors.Join(cloneErr, fmt.Errorf("clean up partial clone: %w", rmErr))` — marker stays.
    - `clearAdoptPendingMarker` fails → `errors.Join(cloneErr, clearErr)`.
    - else → returns `cloneErr` alone.
12. **Post-clone validation**: `if !dirExists(dbDir)` → `fmt.Errorf("clone of remote %q produced no %q database", remote, doltDatabaseName)`; **the marker is deliberately left in place** (`adopt.go`).
13. `clearAdoptPendingMarker(cleanRoot)` is the last act; on failure returns (`adopt.go`):
```
the backlog cloned completely, but the adopt-completion marker could not be cleared, so the store stays refused until a retry of `lit init` completes (the retry sets this download aside and re-clones; no remote data is at risk): %w
```
14. `return nil`.

**Stated postcondition (two states, never three)** (`adopt.go`): nil return ⇒ database dir holds the complete cloned backlog and no marker remains; error return ⇒ no partial database remains at the canonical path either — *or*, when cleanup/marker-clear could not complete, the durable marker remains so the leftover is never opened as a store.

**Caller precondition** (`adopt.go`): the caller must NOT open the store before calling, because cloning straight into the canonical path keeps dolt's in-process singleton chunk-store cache honest. External caller: `internal/cli/init_sync.go`.

### 1.10 `cloneRemoteDatabase` — the exact Dolt invocation (`adopt.go`)

```go
db, err := openDoltPool(serverRoot, workspaceID, "", engineWrite)   // no current database
...
callIntProcedure(ctx, db, "DOLT_CLONE",
    "--remote", remote.String(), "--branch", branch, remoteURL, doltDatabaseName)
```
i.e. the SQL executed is `CALL DOLT_CLONE(?,?,?,?,?,?)` with args `["--remote", remoteName, "--branch", branch, remoteURL, "links"]` — wait, six placeholders for six args: `--remote`, `<remoteName>`, `--branch`, `<branch>`, `<remoteURL>`, `links` (`adopt.go`; builder at `sync.go`). `defer db.Close()` (`adopt.go`).

Errors:
- pool open → `"open dolt for clone: %w"` (`adopt.go`).
- procedure → `fmt.Errorf("clone remote %q (%s) branch %q: %w", remote, remoteURL, branch, err)` (`adopt.go`).

Documented behavior: the git-backed remote defaults to the `refs/dolt/data` ref — the ref lit's sync push writes — so no explicit ref is passed (`adopt.go`).

### 1.11 `evictSingleton(dbDir string)` — `adopt.go`

Two best-effort calls, both return values discarded:
```go
_ = dbfactory.DeleteFromSingletonCache(filepath.ToSlash(filepath.Join(dbDir, ".dolt", "noms")), false)
_ = dbfactory.DeleteFromSingletonCache(filepath.ToSlash(filepath.Join(dbDir, ".dolt", "stats", ".dolt", "noms")), false)
```
Documented: lit's own opens bypass the cache (the driver sets `dbfactory.DisableSingletonCacheParam` on every open, `connector.go`), so any entry found was left by a dolt-internal load path (e.g. during `DOLT_CLONE`); the entry is **dropped, not closed**, because closing the carcass a second time trips dolt's refcount assert on shared archive readers (`adopt.go`).

### 1.12 Idempotency / re-run behavior

- Re-running over a **successfully adopted** store: the store exists, so step 9 renames it to a new `.adopt-displaced-<ns>` sibling and re-clones. Pinned by `TestAdoptRemoteByCloneBootstrapsAndReAdopts` (`adopt_test.go`), which adopts twice into the same `consumer` root and asserts the seeded issue is readable after each (`adopt_test.go`).
- Re-running after a **returned** clone failure: no residue, so nothing to displace; pinned by `TestAdoptRemoteByCloneFailedCloneLeavesNoResidue` (`adopt_test.go`).
- Re-running over **abandoned residue**: pinned by `TestAdoptRemoteByCloneHealsAbandonedAdoptResidue` (`adopt_test.go`).

### 1.13 Exact test assertions (adopt)

`TestLocalHasTicketsDoesNotCreateStore` (`adopt_test.go`):
- `LocalHasTickets(ctx, root, "ws")` on an absent root returns `(false, nil)`.
- `dirExists(filepath.Join(root, doltDatabaseName))` must be false afterwards — "LocalHasTickets created the store; it must only observe, never create".
- After `EnsureDatabase(ctx, root, "ws")`, `LocalHasTickets` still returns `(false, nil)`.

`TestAdoptRemoteByCloneBootstrapsAndReAdopts` (`adopt_test.go`): remote URL is `"file://" + filepath.Join(base, "remote")`, branch `"master"`, remote name `"origin"`; `LocalHasTickets` after adopt = `true`. Helper `assertHasIssueAfterAdopt` does `OpenForRead(ctx, root, "ws")` + `st.GetIssue(ctx, id)`.

`TestAdoptRemoteByCloneFailedCloneLeavesNoResidue` (`adopt_test.go`):
- Adopt with branch `"branch-the-remote-does-not-have"` must error.
- `dirExists(filepath.Join(consumer, doltDatabaseName))` must be false.
- `os.Stat(AdoptPendingMarkerPath(consumer))` must be `IsNotExist`.
- The retry with `"master"` succeeds and again leaves no marker.

`TestAdoptRemoteByCloneHealsAbandonedAdoptResidue` (`adopt_test.go`):
- Fabricates residue: `os.MkdirAll(<consumer>/links, 0o755)` + `os.WriteFile(<consumer>/links/not-a-database, []byte("junk"), 0o644)`.
- Writes **garbage** marker content `[]byte("not json")` at `AdoptPendingMarkerPath(consumer)` mode `0o644` — pins that presence, not parseability, condemns.
- `LocalHasTickets` returns `(false, nil)` over that residue.
- Adopt over the residue succeeds, marker gone, issue readable.
- `filepath.Glob(consumer + ".adopt-displaced-*")` must return **exactly one** entry, and `<displaced>/not-a-database` must still exist — "displacement must preserve bytes".

`TestEnsureDatabaseContendsWithWorkspaceExclusiveHolder` (`adopt_test.go`): while `LockWorkspaceExclusive` is held, `EnsureDatabase(ctx, root, "ws")` returns an error satisfying `errors.Is(err, ErrWorkspaceBusy)`.

`TestMarkerRefusalIsReservedForDeadAdopts` (`adopt_test.go`): with the marker written and the exclusive hold **live**, `OpenForRead` must be `ErrWorkspaceBusy` and must **not** contain the substring `"interrupted"`; after `release()`, `OpenForRead` must error containing `"interrupted"`.

`TestPendingAdoptMarkerCondemnsEveryNormalOpen` (`adopt_test.go`): with the marker present, each of `Open`, `OpenForRead`, `EnsureDatabase`, `OpenSync`, `DumpRaw` must return a non-nil error whose text contains all three substrings `"interrupted"`, `"origin/master"`, `"lit init"`. After `os.Remove(AdoptPendingMarkerPath(root))`, `OpenForRead` succeeds — "the marker must be the sole condemner".

---

## 2. CANDIDATE (`internal/store/candidate.go`, `candidate_test.go`)

### 2.1 What a candidate IS

```go
type Candidate struct {
    store        *Store
    root         string
    expectedHead string
    workspaceID  string
}
```
(`candidate.go`). It is "one disposable, fully isolated rebuild of a workspace: a fresh Dolt directory at the current baseline, loaded with the domain data a validated (dump, mapping) produced" (`candidate.go`).

A candidate **owns one directory TREE**, not just the dolt dir: the dolt workspace is nested one level **inside** `root` because `Open` writes the workspace lock and migration snapshots as siblings of the dolt directory; rooting at the parent brings those siblings inside the owned tree so one `RemoveAll(root)` is total (`candidate.go`).

`expectedHead` and `workspaceID` are the dump's provenance, stamped from the one dump at build time (`candidate.go`).

There is **no exported accessor** for the store — deliberately, so no caller above `internal/store` holds a concrete engine (`candidate.go`).

### 2.2 Naming scheme (quoted)

```go
root, err := os.MkdirTemp(parentDir, "lit-candidate-*")
```
(`candidate.go`). The `*` is replaced by `os.MkdirTemp` with a random number, so directories are `lit-candidate-<random>`. `parentDir == ""` means the system temp dir (`candidate.go`).

The dolt workspace is at a fixed child name:
```go
st, err = Open(ctx, filepath.Join(root, "workspace"), dump.WorkspaceID)
```
(`candidate.go`), and `detachForPromotion` re-derives the same literal: `doltDir := filepath.Join(c.root, "workspace")` (`candidate.go`).

`parentDir` for the recovery loop is `filepath.Dir(canonicalDoltDir)` (`internal/store/recover.go`).

### 2.3 `ErrInvalidMapping`

`var ErrInvalidMapping = errors.New("mapping is not applicable to the dump")` (`candidate.go`). It tags mapping rejections distinctly from filesystem/store I/O failures so the recovery loop routes them as repair feedback (`candidate.go`); `Recover`'s attempt loop branches on `errors.Is(err, ErrInvalidMapping)` (`internal/store/recover.go`).

### 2.4 `RebuildCandidate(ctx, parentDir string, dump RawDump, mapping ShapeMapping) (*Candidate, error)` — `candidate.go`

Ordered:
1. `export, err := Apply(dump, mapping)` — **pure, runs first**, so an invalid mapping is rejected before any directory or handle exists (`candidate.go`, rationale). On error → `fmt.Errorf("%w: %w", ErrInvalidMapping, err)` (`candidate.go`). `Apply` is at `internal/store/shapemap.go`.
2. `os.MkdirTemp(parentDir, "lit-candidate-*")`; on error → `"create candidate workspace dir: %w"` (`candidate.go`).
3. Installs the unconditional cleanup defer keyed on a `success bool` (`candidate.go`): if not successful, `err = errors.Join(err, st.Close())` when `st != nil`, then `err = errors.Join(err, os.RemoveAll(root))`.
4. `Open(ctx, filepath.Join(root, "workspace"), dump.WorkspaceID)`; on error → `"open candidate workspace: %w"` (`candidate.go`).
5. `st.rebuildFromExport(ctx, export, commitStamp{Message: "replace from export"})` (defined `internal/store/import_export.go`; no homing, so the verify gate's row and id counts hold); on error → `"load export into candidate: %w"` (`candidate.go`).
6. `success = true`; returns `&Candidate{store: st, root: root, expectedHead: dump.DoltHead, workspaceID: dump.WorkspaceID}` (`candidate.go`).

Documented: `dump` is read-only and reusable unchanged across attempts; `Apply` never mutates it, so two attempts from one dump yield identical candidates (`candidate.go`).

### 2.5 `detachForPromotion() (string, error)` — `candidate.go`

1. `if c.root == ""` → `errors.New("candidate has no workspace to promote (already discarded or never built)")` — the stated reason is that `filepath.Join("", "workspace")` would yield a cwd-relative `"workspace"` a promotion would rename into the canonical location (`candidate.go`).
2. `doltDir := filepath.Join(c.root, "workspace")`.
3. If `c.store != nil`: `err = c.store.Close()`, then `c.store = nil` (so a later `Discard`'s close is a no-op by its own state).
4. Returns `(doltDir, err)` — **the doltDir is returned even when Close errored**.

`c.root` is **not** cleared: the candidate still owns the scratch siblings, which a later `Discard` removes; only the dolt directory leaves ownership (`candidate.go`).

### 2.6 `Discard() error` — `candidate.go`

Two independently-tracked resources, each released against **its own field**, not a shared flag (`candidate.go`):
1. If `c.store != nil`: `err = c.store.Close()`; `c.store = nil`.
2. If `c.root != ""`: `os.RemoveAll(c.root)`. On removal error → `errors.Join(err, rmErr)` and **`c.root` is left set**, so a later `Discard` retries. Only on success is `c.root = ""`.
3. Returns `err`.

Idempotent: a caller may `defer Discard` and still discard explicitly on the reject path (`candidate.go`).

### 2.7 Discovery / enumeration / GC

There is **no enumeration or garbage-collection of candidate directories in this file**. Cleanup is per-candidate only: the deferred `RemoveAll(root)` on the build-failure path (`candidate.go`) and `Discard`'s `RemoveAll` (`candidate.go`). No code scans `parentDir` for `lit-candidate-*`; the guarantee asserted instead is zero residue per attempt (`candidate.go`). The recovery loop discards each non-reconciling candidate before the next pass (`internal/store/recover.go`).

### 2.8 Exact test assertions (candidate)

Fixture `preGooseDump()` (`candidate_test.go`): `WorkspaceID: "legacy-ws"`, **no `DoltHead` field set** (this is what makes it the missing-provenance shape used in promote tests); tables `issues` (2 rows, `i1` todo/`i2` done), `relations` (0 rows), `comments` (1), `labels` (1), `issue_events` (1), `issue_event_changes` (1); timestamps `"2026-01-01T00:00:00Z"` / `"2026-01-02T00:00:00Z"`.

`TestRebuildCandidateValidMappingYieldsFreshWorkspace` (`candidate_test.go`): `RebuildCandidate(ctx, t.TempDir(), dump, mustMap(t, dump))` succeeds; `cand.store.Doctor(ctx)` must be clean (`mustClean`); `cand.store.Export(ctx)` must carry exactly 2 issues.

`TestRebuildCandidateRejectLeavesZeroResidue` (`candidate_test.go`):
- `RebuildCandidate(ctx, parent, dump, ShapeMapping{})` must error — an empty mapping is not total over the dump's columns.
- `dirEntryCount(t, parent)` must be **0** after the rejection.
- A subsequent valid attempt under the same parent yields 2 issues.
- After `cand.Discard()`, `dirEntryCount(t, parent)` must again be **0** — explicitly including "the workspace lock and migration snapshots Open writes as siblings of the dolt directory. This is the guarantee a flat dolt-dir layout silently broke".

`TestRebuildCandidateAttemptsAreIsolated` (`candidate_test.go`): two candidates from one dump under one parent; `first.Discard()` twice must both return nil (idempotence); `second.store.Export(ctx)` still yields 2 issues.

### 2.9 Removal retry under a refused removal (`candidate_test.go`)

`TestDiscardRetriesDirectoryRemoval` (`candidate_test.go`):
- Injection is `fsperm.Deny(t, cand.root, fsperm.RemoveAll)`: the candidate root refuses `os.RemoveAll`; it and its own entries stay, though what they hold may go. `fsperm` skips the test where the fault does not take (root, and Windows, where `os.RemoveAll` deletes a read-only directory). No rename or fsync behavior is exercised.
- Under the refused removal, the first `cand.Discard()` **must error**.
- After `restore()` puts the root's mode back, the second `cand.Discard()` must return nil.
- `dirEntryCount(t, parent)` must then be **0**.
- Rationale pinned: "A single shared release flag would have nulled everything on the first attempt and the retry would no-op, stranding the directory".
- `fsperm` also restores the mode at test end, so an early `Fatalf` cannot strand an unremovable root.

---

## 3. PROMOTE (`internal/store/promote.go`, `promote_test.go`)

### 3.1 What is promoted, from where to where

The candidate's rebuilt **Dolt directory** (`<candidate root>/workspace`) is installed **at the workspace's canonical Dolt path**, in place. The store "lives at a fixed path that consumers cannot be repointed at, so promotion is an in-place swap at that path — never a wipe, never a repoint. Every step is an atomic rename(2)" (`promote.go`).

```go
type PromotionResult struct {
    Canonical string
    Backup    string
}
```
(`promote.go`) — "Backup is persisted, not pruned: the pre-recovery copy is the most precious artifact in the flow" (`promote.go`).

External caller: `internal/cli/lifeboat.go`.

### 3.2 `PromoteCandidate(ctx, canonicalDoltDir string, cand *Candidate) (PromotionResult, error)` — `promote.go`

Exact ordering:

1. `canonicalDoltDir, err = validateDoltRootDir(canonicalDoltDir)` — done **before** deriving the lock path, backup names, and rename target, so a trailing separator cannot make backup naming and backup scanning target different directories (`promote.go`).
2. `src, err := cand.detachForPromotion()` — **closes the candidate store before any rename**, because an open handle blocks a directory rename on Windows and the promoted store is reopened fresh regardless (`promote.go`). Error → `"surrender candidate workspace for promotion: %w"`.
3. `release, err := LockWorkspaceExclusive(ctx, canonicalDoltDir)`; the deferred release joins its error into the named return (`promote.go`). The lock file is a **sibling** of the dolt directory so it is held continuously while the guarded directory is briefly absent (`promote.go`).
4. `healCanonical(canonicalDoltDir)` — heals a prior crash *before* swapping, so this swap starts from the invariant "canonical present" (`promote.go`).
5. `verifyHeadUnchanged(ctx, canonicalDoltDir, cand.workspaceID, cand.expectedHead)` — the lost-update gate, run **under the same exclusive lock**, **after heal**, and **before the first rename**, so an abort changes nothing on disk (`promote.go`).
6. Installs the rollback defer: on any `err != nil` after this point, `healCanonical(canonicalDoltDir)` runs and its error is joined. "Roll BACK, never forward" (`promote.go`).
7. `backup, err := uniqueBackupPath(canonicalDoltDir, time.Now().UTC().UnixNano())` (`promote.go`).
8. **Rename 1**: `preserved, err = moveAside(canonicalDoltDir, backup)` (`promote.go`).
9. **Rename 2**: `os.Rename(src, canonicalDoltDir)`; on error → `"install rebuilt workspace at canonical path: %w"` (`promote.go`).
10. Returns `PromotionResult{Canonical: canonicalDoltDir, Backup: preserved}` — `Backup` is `""` when nothing pre-existed, "never a phantom path" (`promote.go`).

**No fsync anywhere in promote.go.** Crash-safety rests entirely on rename atomicity: the only interrupted-at-rest state is "canonical absent, backup present" (`promote.go`).

### 3.3 Sentinels and the head gate

- `var ErrWorkspaceAdvanced = errors.New("workspace advanced since dump")` (`promote.go`).
- `var ErrMissingDumpProvenance = errors.New("dump has no recorded head commit")` (`promote.go`).

`verifyHeadUnchanged(ctx, canonicalDoltDir, workspaceID, expectedHead) error` — `promote.go`:
1. `if expectedHead == ""` → ``fmt.Errorf("%w: cannot verify the live workspace has not advanced; re-run `lit lifeboat dump` against the current workspace and recover from that artifact", ErrMissingDumpProvenance)`` (`promote.go`).
2. `openStoreConnection(ctx, canonicalDoltDir, workspaceID, engineRead)`; error → `"re-read live workspace head: %w"` (`promote.go`). **Takes no workspace lock** — the caller already holds the exclusive hold (`promote.go`).
3. Deferred `s.db.Close()`, joined into the named return unless `errors.Is(closeErr, context.Canceled)` (`promote.go`).
4. `live, err := readDoltHead(ctx, s.db)` (defined `internal/store/rawdump.go`); error returned unwrapped (`promote.go`).
5. `if live != expectedHead` → (`promote.go`):
```
%w: the candidate was rebuilt from %s but the live workspace is now at %s; a concurrent commit landed during recovery — nothing was changed, re-run recovery against the current state
```
with args `ErrWorkspaceAdvanced, expectedHead, live`.

### 3.4 `HealWorkspace(ctx, canonicalDoltDir string) error` — `promote.go`

1. `validateDoltRootDir` (else an empty path would put `.links-workspace.lock` in cwd and scan cwd for backups) (`promote.go`).
2. `LockWorkspaceExclusive`, deferred release joined into `err` (`promote.go`).
3. `return healCanonical(canonicalDoltDir)`.

No-op when the canonical directory is present, so it is safe to run unconditionally before any recovery (`promote.go`). External caller: `internal/cli/lifeboat.go`.

### 3.5 `moveAside(canonicalDoltDir, backup string) (string, error)` — `promote.go`

`os.Stat(canonicalDoltDir)`:
- nil error → `os.Rename(canonicalDoltDir, backup)`; on error → `("", "move existing workspace aside: %w")`; else returns `(backup, nil)`.
- `errors.Is(statErr, os.ErrNotExist)` → `("", nil)` — a legitimate no-op; the install proceeds with no backup.
- any other stat error → `("", "stat canonical workspace: %w")`.

### 3.6 `healCanonical(canonicalDoltDir string) error` — `promote.go`

1. `os.Stat(canonicalDoltDir)`: nil → return `nil` (present, nothing to do); `os.ErrNotExist` → fall through; other → `"stat canonical workspace: %w"`.
2. `backup, err := newestBackup(canonicalDoltDir)`; error propagated.
3. `if backup == ""` → return `nil` (canonical absent and no backup; "this process holds no copy to put back").
4. `os.Rename(backup, canonicalDoltDir)`; on error → `fmt.Errorf("restore canonical workspace from backup %q: %w", backup, err)`.

The restore **consumes** the backup (it is renamed, not copied) — pinned by test at `promote_test.go`.

### 3.7 Backup naming

```go
path := fmt.Sprintf("%s.backup-%0*d", canonicalDoltDir, promotionStampWidth, nanos)
```
(`promote.go`) — i.e. `<canonicalDoltDir>.backup-<19-digit zero-padded UnixNano>`.

`const promotionStampWidth = 19` (`promote.go`) — "19 digits holds every int64 UnixNano value (the type overflows in 2262, still 19 digits), so the stamps are equal-width and lexical order equals chronological order" (`promote.go`).

`uniqueBackupPath(canonicalDoltDir string, nanos int64) (string, error)` — `promote.go`: loops; `os.Stat(path)`; `os.ErrNotExist` → return path; any other non-nil error → `"probe backup path: %w"`; otherwise `nanos++` and retry. Uniqueness is by construction, not "assumed-unique-because-nanoseconds"; the exclusive lock held across probe and rename keeps a found-free path free (`promote.go`).

`isPromotionBackup(name, prefix string) bool` — `promote.go`: `strings.CutPrefix(name, prefix)` must succeed, the suffix must be **exactly** `promotionStampWidth` long, and every rune must be `'0'..'9'`.

`newestBackup(canonicalDoltDir string) (string, error)` — `promote.go`:
- `dir := filepath.Dir(canonicalDoltDir)`; `prefix := filepath.Base(canonicalDoltDir) + ".backup-"`.
- `os.ReadDir(dir)`; error → `"scan workspace backups: %w"`.
- Selects entries where `e.IsDir() && isPromotionBackup(e.Name(), prefix)` — a stray regular file or a hand-named directory like `"<prefix>manual"` is **not** a workspace and must not be selected (`promote.go`).
- Empty → `("", nil)`; else `sort.Strings(names)` and return `filepath.Join(dir, names[len(names)-1])`.
- Scan-not-glob is deliberate so a path containing glob metacharacters cannot silently skip a real backup (`promote.go`).

### 3.8 Locks held during the window

Exactly one: the exclusive workspace hold from `LockWorkspaceExclusive` (`promote.go`), held from before `healCanonical` through both renames until the deferred release (`promote.go`). It is the same hold `lit snapshots restore` takes (`promote.go`). No commit lock is taken in `promote.go`.

### 3.9 Exact test assertions (promote)

Helpers: `copyTree` (pure-Go recursive copy preserving `info.Mode().Perm()`, `promote_test.go`); `seedRealWorkspace` (creates issues then `DumpRaw`, so `dump.DoltHead` is the live head, `promote_test.go`); `freshExportIDs` (copies the tree to a never-before-opened path before opening, because the embedded Dolt driver caches engine state per path within a process and a reopened-then-swapped path can return **stale rows**, `promote_test.go`); `hasPromotionBackup` (calls `newestBackup`, `promote_test.go`); `markerDir`/`readMarker` (write/read a `marker` file inside a stand-in directory, `promote_test.go`).

`TestPromoteCandidateEndToEnd` (`promote_test.go`): seeds 2 issues; `Recover(ctx, canonical, dump, DeterministicMapper, 1)` yields `Reconciled`; `PromoteCandidate` succeeds; `freshExportIDs(result.Backup)` contains every original ID; `freshExportIDs(canonical)` has exactly 2 and contains every original ID; reopened canonical is `Doctor`-clean.

`TestPromoteCandidateAbortsOnConcurrentCommit` (`promote_test.go`): after a concurrent `CreateIssue` on the live workspace, `PromoteCandidate` must return an error with `errors.Is(err, ErrWorkspaceAdvanced)`; `hasPromotionBackup(canonical)` must be **false** — "an aborted promotion made a backup; nothing should have moved"; the concurrent issue ID is still live.

`TestHealCanonicalRestoresInterruptedSwap` (`promote_test.go`): backup literal is `canonical + ".backup-1700000000000000001"`; canonical deliberately absent; after `healCanonical`, `readMarker(canonical) == "original"` and `os.Stat(backup)` must be `IsNotExist` (backup consumed by the restore).

`TestHealCanonicalPicksNewestBackup` (`promote_test.go`): `.backup-1700000000000000001` = `"older"`, `.backup-1700000000000000002` = `"newer"`; heal restores `"newer"`.

`TestUniqueBackupPathStepsPastCollision` (`promote_test.go`): with `fmt.Sprintf("%s.backup-%019d", canonical, 1700000000000000001)` already existing, `uniqueBackupPath(canonical, stamp)` must not return that path and the stepped path must still satisfy `isPromotionBackup(filepath.Base(got), filepath.Base(canonical)+".backup-")`.

`TestHealCanonicalIgnoresForeignBackupNames` (`promote_test.go`): `.backup-1700000000000000001` = `"real"` and `.backup-manual` = `"foreign"` (which sorts lexicographically **after** the numeric stamps); heal must restore `"real"`.

`TestHealWorkspaceRestoresAfterCrash` (`promote_test.go`): `.backup-1700000000000000007` = `"pre-crash"`; `HealWorkspace` restores it; a second `HealWorkspace` on the now-healthy workspace is a no-op and leaves the marker unchanged.

`TestPromoteCandidateRefusesDumpWithoutProvenance` (`promote_test.go`): a candidate built from `preGooseDump()` (no `DoltHead`) must fail `errors.Is(err, ErrMissingDumpProvenance)` and must **not** satisfy `errors.Is(err, ErrWorkspaceAdvanced)`; no backup made; live workspace retains its issues.

`TestPromoteCandidateRejectsDiscardedCandidate` (`promote_test.go`): after `cand.Discard()`, `PromoteCandidate` must error, and the canonical workspace marker must still read `"original"` — no swap attempted.

`TestPromoteCandidateRollsBackOnInstallFailure` (`promote_test.go`): the install is made to fail deterministically by calling `cand.detachForPromotion()` then `os.RemoveAll(src)`, so the second rename hits a missing source; `PromoteCandidate` must error; afterwards `freshExportIDs(canonical)` must contain every original issue — the moved-aside original was restored.

---

## 4. DOWNGRADE (`internal/store/downgrade.go`, `downgrade_test.go`)

### 4.1 What "downgrade" means concretely

**Schema-version rollback via goose Down migrations**, one Dolt commit per reversed migration, preceded by a recovery snapshot. `Downgrade` "reverses migrations to bring the workspace to targetSchemaVersion, taking a recovery snapshot first and committing one Dolt commit per reversed migration" (`downgrade.go`). It is invoked only by the `lit downgrade` command; no Open-path code reaches it (`downgrade.go`). External caller: `internal/cli/downgrade.go` with `target.Manifest.Schema.Max`.

### 4.2 Constants

| Constant | Literal | Citation |
|---|---|---|
| `downgradeSnapshotLabel` | `"lit-downgrade"` | `downgrade.go` |
| (comparison) `migrationSnapshotLabel` | `"pre-migrate"` | `internal/store/migrate_snapshot.go` |

Test hook: `var migrationDownForTest func(ctx context.Context, provider *goose.Provider) (*goose.MigrationResult, error)` — when non-nil it replaces `provider.Down(ctx)` inside `applyDownMigrations` (`downgrade.go`).

### 4.3 Snapshot naming and classification

`formatDowngradeSnapshotLabel(t time.Time) string` = `fmt.Sprintf("%s-%d", downgradeSnapshotLabel, t.UTC().UnixNano())` → `lit-downgrade-<unix-ns>` (`downgrade.go`). The trailing timestamp is documented as cosmetic — `dbsnapshot.Take` encodes take-time in the directory name (`downgrade.go`).

`IsDowngradeSnapshotName(name string) bool` = `isStampedSnapshotName(name, downgradeSnapshotLabel)` (`downgrade.go`), matching `<unix-ns>-lit-downgrade-<unix-ns>` (`migrate_snapshot.go`). Disjoint from `IsMigrationSnapshotName`, so retention counts downgrade snapshots against their own kind (`footprint.go`).

### 4.4 Error types (every message text)

| Type | Fields | `Error()` format | Citation |
|---|---|---|---|
| `downgradeMigrationFailedError` (unexported) | `Version int64`, `Cause error` | `"down-migrate v%d: %v"` (Version, Cause); `Unwrap() → Cause` | `downgrade.go` |
| `DowngradeTargetAheadError` | `Current int64`, `Target int64` | `"cannot downgrade to v%d: workspace is already at v%d — that is a forward move; use ` + "`lit upgrade`" + ` instead"` (Target, Current) | `downgrade.go` |
| `DowngradeBelowBaselineError` | `Target int64` | `"cannot downgrade to v%d: baseline is v%d — going below it would destroy the workspace; restore a pre-upgrade snapshot via ` + "`lit snapshots restore <name>`" + ` instead"` (Target, `baselineVersion`) | `downgrade.go` |
| `DowngradeSpanUnsupportedError` | `Current int64`, `Target int64`, `Support version.SchemaSupport` | `"cannot downgrade to v%d: this workspace is at schema v%d and this lit's schema support (v%d–v%d) does not cover v%d–v%d, so it does not carry the down-migrations that reverse it — upgrade to a release whose schema support reaches v%d (` + "`lit upgrade`" + `), then run this downgrade again from it"` (Target, Current, Support.Min, Support.Max, Target, Current, Current) | `downgrade.go` |
| `DowngradeRollbackError` | `Snapshot dbsnapshot.Snapshot`, `Cause error` | `"downgrade: %v\n\nthe workspace state before this downgrade is preserved at:\n  %s\n\nto restore, run:\n  lit snapshots restore %s"` (Cause, Snapshot.Path, Snapshot.Name); `Unwrap() → Cause` | `downgrade.go` |
| `DowngradeIncompleteError` | `Current int64`, `Target int64` | `"downgrade incomplete: goose has no more reversible migrations but recorded version v%d still above target v%d"` (Current, Target) | `downgrade.go` |

Additional inline error strings:
- Phase guard: `"downgrade: workspace is not goose-managed (no goose_db_version table); run Open first to adopt or initialize"` (`downgrade.go`).
- Snapshot failure: `fmt.Errorf("downgrade: %w", err)` (`downgrade.go`).
- Prune failure: `"prune downgrade snapshots: %w"`, set on `done.PruneErr`, not returned (`downgrade.go`).
- Provider construction: `"construct downgrade provider: %w"` (`downgrade.go`).
- `"down-migrate v%d: goose returned nil result"` (`downgrade.go`).
- `"down-migrate v%d: goose result has nil Source"` (`downgrade.go`).
- `"commit downgrade revert of v%d: %w"` (`downgrade.go`).

### 4.5 Locking

`Downgrade` wraps the entire pipeline in `s.withCommitLock(ctx...)` (`downgrade.go`; lock impl `internal/store/commit_lock.go`). Documented: "classify, snapshot, and the Down loop are serialized against every other writer just like migrate()'s mutations are. Acquisition is reentrant: the per-step commitWorkingSet calls inside applyDownMigrations short-circuit because the lock is already held" (`downgrade.go`). No workspace lock is taken here.

### 4.6 `downgradeLocked(ctx, targetSchemaVersion int64) (*storage.Downgraded, error)` — `downgrade.go`

`Downgrade` returns what this reports: `*storage.Downgraded{From, Reversed, Snapshot, PruneErr}` (`internal/storage/capabilities.go`), whose `EventRecord()` is facts `downgrade.workspace_schema` (From), `downgrade.snapshot` and `downgrade.snapshot_left_out` (Snapshot's name and what its copy left out, `""` and null when nil) and `downgrade.snapshot_prune_error` (`telemetry.ErrorText(PruneErr)`: `PruneErr.Error()`, null when nil), and count `downgrade.reversed`. Steps 1–2 return nil; every later return, error or not, carries the report as far as the pipeline got: `From` from step 3, `Snapshot` (`recoverySnapshot(taken)`) from step 8, `Reversed` from step 9, `PruneErr` from step 10.

Ordered:
1. `state, err := s.classifyMigrationState(ctx)` (impl `internal/store/migration_runner.go`); error propagated unwrapped (`downgrade.go`).
2. **Refusal**: `state.phase != phaseManaged` → the plain "not goose-managed" error, **no snapshot taken** (`downgrade.go`).
3. `done := &storage.Downgraded{From: state.appliedVersion}`. **No-op**: `targetSchemaVersion == done.From` → `done`, nil error, no snapshot (`downgrade.go`).
4. **Refusal**: `targetSchemaVersion > state.appliedVersion` → `&DowngradeTargetAheadError{Current: state.appliedVersion, Target: targetSchemaVersion}` (`downgrade.go`).
5. **Refusal**: `targetSchemaVersion < baselineVersion` → `&DowngradeBelowBaselineError{Target: targetSchemaVersion}` — refused **before invoking goose**, so the destructive baseline Down is unreachable from this entry point (`downgrade.go`, rationale).
6. **Refusal**: `!state.support.Covers(targetSchemaVersion, state.appliedVersion)` → `&DowngradeSpanUnsupportedError{Current: state.appliedVersion, Target: targetSchemaVersion, Support: state.support}`, no snapshot. `state.support` is `version.CarriedSchemaSupport()` as `classifyMigrationState` read it (`migration_runner.go`); `Covers(lo, hi)` is `s.Min <= lo && hi <= s.Max` (`internal/version/version.go`), the same predicate `UpgradeTargetBehindError` selects its remedy with (`upgrade.go`). Step 5 runs first, so this step refuses only an applied version above `support.Max` (`downgrade.go`).
7. The snapshots land in `dbsnapshot.DirFor(s.doltRootDir)` — the **same directory** migration snapshots use, because every `dbsnapshot` function derives it from the database directory (`dbsnapshot.Take` → `DirFor`, `internal/dbsnapshot/snapshot.go`).
8. `guard := newSnapshotGuard(s.doltRootDir, formatDowngradeSnapshotLabel(time.Now()))`; `snap, err := guard.ensure(ctx)` → `dbsnapshot.Take(ctx, databaseDir, label)` (`downgrade.go`; guard at `migrate_snapshot.go`). Error → `"downgrade: %w"` (which itself wraps `"snapshot before migration: %w"`, `migrate_snapshot.go`). Then `done.Snapshot = snap.Name`.
9. `done.Reversed, err = s.applyDownMigrations(ctx, targetSchemaVersion)`; on **any** error → `&DowngradeRollbackError{Snapshot: snap, Cause: err}` (`downgrade.go`).
10. `s.pruneAutomaticSnapshots()`, the one automatic-snapshot retention rule (`inventory-store-sync.md` §3.8); error → `done.PruneErr = "prune downgrade snapshots: %w"`, and the pipeline still returns nil error, because the reverse has committed (`downgrade.go`).
11. Return `done`, nil error.

Summarized refusal contract, verbatim from the doc comment (`downgrade.go`): "Refusals (no snapshot taken): target == current applied: no-op, reverses nothing. target > current applied: DowngradeTargetAheadError. target < baselineVersion: DowngradeBelowBaselineError. this binary's schema support does not cover target through current applied: DowngradeSpanUnsupportedError. workspace not in phaseManaged: a plain error (no goose log to reverse)."

### 4.7 `applyDownMigrations(ctx, target int64) (int, error)` — `downgrade.go`

Returns how many Down steps goose applied; on an error, those before it, counting a step whose Down ran before a later check or its Dolt commit failed (`downgrade.go`).

1. `provider, err := newGooseProvider(s.db)` (impl `internal/store/migration_runner.go`); error → `"construct downgrade provider: %w"`.
2. Unbounded loop, counting `reversed` from 0, incremented as soon as `downOne` returns without error:
   a. `current, err := s.recordedMigrationVersion(ctx)` (impl `migration_runner.go`); error propagated (`downgrade.go`).
   b. `if current <= target` → `return reversed, nil` (`downgrade.go`).
   c. `downOne := provider.Down`, replaced by `migrationDownForTest` when non-nil (`downgrade.go`).
   d. `result, err := downOne(ctx)`.
      - `errors.Is(err, goose.ErrNoNextVersion)` → `&DowngradeIncompleteError{Current: current, Target: target}` (`downgrade.go`).
      - any other error → `&downgradeMigrationFailedError{Version: current, Cause: err}` (`downgrade.go`).
   e. `result == nil` → `"down-migrate v%d: goose returned nil result"` (current) (`downgrade.go`).
   f. `result.Source == nil` → `"down-migrate v%d: goose result has nil Source"` (current) (`downgrade.go`).
   g. `s.commitWorkingSet(ctx, downgradeCommitMessage(result))` (impl `internal/store/commit_lock.go`); error → `"commit downgrade revert of v%d: %w"` (`result.Source.Version`, err) (`downgrade.go`).
   h. Loop repeats — the loop re-reads the recorded version each iteration to decide whether to continue; the count only reports.

Commit message: `downgradeCommitMessage(result) = fmt.Sprintf("downgrade: revert v%d %s", result.Source.Version, filepath.Base(result.Source.Path))` (`downgrade.go`), stated as symmetric with `migrationCommitMessage`'s `migrate: v<N> <file>` shape (`downgrade.go`).

### 4.8 What downgrade modifies

- `goose_db_version` rows (mutated by goose's `Down`, "the same way Up does", `downgrade.go`).
- Whatever DDL/DML each migration's Down section performs.
- One Dolt commit per reversed step via `commitWorkingSet`.
- One new snapshot directory under `<storageDir>/snapshots`, plus pruning of downgrade-labeled snapshots beyond 10.

### 4.9 Exact test assertions (downgrade)

Fixture `openWorkspaceForDowngrade` opens a fresh workspace at registry-max via `Open(ctx, <tmp>/dolt, "test-workspace-id")` (`downgrade_test.go`). `snapshotCount` counts via `dbsnapshot.List` and **fails the test** if any `dbsnapshot.IsProducerArtifactName(e.Name())` entry (stranded `.tmp`/`.reserve`) is present (`downgrade_test.go`).

- `TestAppliedSchemaVersionMatchesRecorded`: `AppliedSchemaVersion` == `recordedMigrationVersion`, and the recorded version is `> 0`.
- `TestAppliedSchemaVersionZeroForNonManaged`: after `DROP TABLE goose_db_version`, `AppliedSchemaVersion` must be **0**.
- `TestDowngradeTargetEqualIsNoOp`: `Downgrade(ctx, current)` reports `storage.Downgraded{From: current}` with a nil error, and the snapshot-count delta is **0**.
- `TestDowngradeTargetAheadRefused`: `Downgrade(ctx, current+5)` reports `{From: current}` and → `errors.As` a `*DowngradeTargetAheadError` with `Current == current` and `Target == current+5`; snapshot delta **0**.
- `TestDowngradeBelowBaselineRefused`: `Downgrade(ctx, baselineVersion-1)` reports `{From: current}` and → `*DowngradeBelowBaselineError` with `Target == baselineVersion-1`; message must contain `"would destroy the workspace"`; snapshot delta **0**.
- `TestDowngradeRollbackOnFailure` (**not parallel** — installs the package-level hook): `Downgrade(ctx, registryMax-1)`, hook returns `errors.New("synthetic down failure")`; result must be `*DowngradeRollbackError` that `errors.Is` the synthetic cause, beside a report `{From: registryMax, Reversed: 0, Snapshot: rb.Snapshot.Name}`; `rb.Snapshot.Name` and `rb.Snapshot.Path` non-empty; `os.Stat(rb.Snapshot.Path)` must succeed; `rb.Error()` must contain the literal `"lit snapshots restore "+rb.Snapshot.Name`.
- `TestDowngradeHappyPathSteppedAndCommitted` (parallel): `Downgrade(ctx, registryMax-2)` with the real Down sections. Asserts: recorded version lands exactly at `registryMax-2`; snapshot-count delta exactly **1**; the report is `{From: registryMax, Reversed: 2, Snapshot}` with `Snapshot` an `IsDowngradeSnapshotName` that exists in the snapshots dir; the commit log (`dolt_log()`, read through a fresh read-only connection after the store is closed) holds, for each registry file whose version is above the target, `fmt.Sprintf("downgrade: revert v%d %s", v, e.Name())`; and exactly 2 such files exist.
- `TestDowngradeFailurePartWayReportsTheStepsApplied` (**not parallel**): two hooks — the real `provider.Down` then a failure, and the real `provider.Down` returning a result with no `Source` — each make `Downgrade(ctx, registryMax-2)` → `*DowngradeRollbackError` beside the report `{From: registryMax, Reversed: 1, Snapshot: rb.Snapshot.Name}`; recorded version is `registryMax-1`.
- `TestDowngradeSnapshotFailureReportsTheVersionItRead`: the snapshots dir chmod `0o555`; `Downgrade(ctx, registryMax-1)` errors and reports `{From: registryMax}`.
- `TestDowngradePruneFailureReportsTheCommittedReverse`: ten older planted downgrade snapshots, the oldest holding a file and chmod `0o555`; `Downgrade(ctx, registryMax-1)` returns nil error and reports `{From: registryMax, Reversed: 1, Snapshot, PruneErr}` naming the snapshot it took, with `PruneErr` containing `"prune downgrade snapshots"`; the applied version is then `registryMax-1`.
- `TestDowngradeIncompleteWhenGooseExhausted` (**not parallel**): hook returns `goose.ErrNoNextVersion`; `Downgrade(ctx, registryMax-1)`'s error is a `*DowngradeRollbackError` whose `Cause` is `errors.As`-able to `*DowngradeIncompleteError` with `Current == registryMax`, `Target == registryMax-1`.
- `TestDowngradeSpanUnsupportedRefused`: `stampGooseVersionAhead` (`migration_runner_test.go`) records `registryMax+1` and commits; `Open` succeeds; `Downgrade(ctx, registryMax)` reports `{From: registryMax+1}` and → `*DowngradeSpanUnsupportedError` equal to `{Current: registryMax+1, Target: registryMax, Support: {Min: baselineVersion, Max: registryMax}}`; snapshot delta **0**; recorded version still `registryMax+1`.
- `TestIsDowngradeSnapshotNameSymmetry`: with `migName = "1700000000000000000-pre-migrate-1700000000000000001"` and `dgName = "1700000000000000000-lit-downgrade-1700000000000000001"` — `IsMigrationSnapshotName(migName)` true / `IsDowngradeSnapshotName(migName)` false; `IsDowngradeSnapshotName(dgName)` true / `IsMigrationSnapshotName(dgName)` false.
- `TestDowngradeUntouchedOpen`: a no-op `Downgrade`, `Close`, then re-`Open` yields the identical recorded version.
- `TestDowngradeRequiresGooseManaged`: after `DROP TABLE goose_db_version` + a commit, `Downgrade(ctx, baselineVersion)` errors with a message containing `"not goose-managed"`; snapshot delta **0**; and the error must **not** be `errors.As`-able to `*DowngradeRollbackError`.
- Compile-time guards: `_ error = (*DowngradeTargetAheadError)(nil)`, `(*DowngradeBelowBaselineError)(nil)`, `(*DowngradeRollbackError)(nil)` (`downgrade_test.go`).


---

## Locking, Remote Cache, and the Vendored Dolt Driver

All paths below are relative to `/Users/bmf/code/links-issue-tracker`.

---

### 1. The lock primitive: `github.com/promptctl/primitives/filelock`

A module dependency (`go.mod` names its version). Every lit-minted lock in `internal/store` goes through `filelock.Acquire`.

#### 1.1 `Acquire` contract

`filelock/filelock.go` — `func Acquire(ctx context.Context, lockPath string, exclusive bool, maxAttempts int, delay time.Duration) (func() error, bool, error)`

Sequence, in order:

1. `filelock/filelock.go` — if `maxAttempts < 1`, returns `(nil, false, error)` with message `filelock: maxAttempts must be >= 1, got %d`. It does **not** read as contention.
2. `filelock/filelock.go` — if `ctx.Err() != nil` at entry, returns `(nil, false, ctx.Err())` **before any attempt**, on a free lock as well as a held one.
3. `filelock/filelock.go` — `os.MkdirAll(filepath.Dir(lockPath), 0o755)`; failure returns `ensure lock dir: %w`.
4. `filelock/filelock.go` — `os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)`; failure returns `open lock file: %w`. **The lock file is created if absent and its content is never written or read — it is a zero-byte file. No PID, no timestamp, no holder metadata is ever stored in any lit lock file** (`filelock/filelock.go` is the only write-mode open, and nothing writes to `file`).
5. `filelock/filelock.go` — loop `attempt` from `0` to `maxAttempts-1`:
   - `filelock/filelock.go` `tryLockFile(file, exclusive)`.
   - On success (`filelock/filelock.go`): builds a `release` closure (`filelock/filelock.go`) that runs `unlockFile(fd)` then `fd.Close()` and returns `errors.Join` of `release file lock: %w` and `close file lock fd: %w`. Then re-checks `ctx.Err()` (`filelock/filelock.go`); if done, releases the just-taken hold and returns `errors.Join(ctxErr, release())`. Otherwise returns `(release, true, nil)`.
   - On a non-would-block error (`filelock/filelock.go`): returns `lock %s: %w` joined with any FD-close error (`joinWithClose`, `filelock/filelock.go`).
   - `filelock/filelock.go` — the sleep is **skipped after the final attempt**.
   - `filelock/filelock.go` — `SleepWithContext(ctx, delay)`; a cancellation mid-sleep returns `(nil, false, ctx.Err())` joined with any close error.
6. `filelock/filelock.go` — after exhaustion, closes the FD; a close failure returns `close file lock fd: %w`.
7. `filelock/filelock.go` — if `ctx.Err() != nil`, returns it (cancellation wins over contention).
8. `filelock/filelock.go` — otherwise returns `(nil, false, nil)`: **contention is a value, not an error**.

`maxAttempts == 1` is the non-blocking probe and never sleeps (`filelock/filelock.go` doc, enforced by the `attempt+1 == maxAttempts` break at `filelock/filelock.go`).

#### 1.2 Platform implementation

- POSIX (`filelock/filelock_posix.go`): `syscall.Flock(fd, LOCK_SH|LOCK_NB)` for shared, `LOCK_EX|LOCK_NB` for exclusive. `EWOULDBLOCK` maps to the internal `errWouldBlock` sentinel (`filelock/filelock.go`). Unlock is `syscall.Flock(fd, LOCK_UN)` (`filelock/filelock_posix.go`).
- Windows (`filelock/filelock_windows.go`): `LockFileEx` over the whole address space (`low=0xFFFFFFFF, high=0xFFFFFFFF`, `filelock/filelock_windows.go`) with `LOCKFILE_FAIL_IMMEDIATELY = 0x1` (`filelock/filelock_windows.go`) and `LOCKFILE_EXCLUSIVE_LOCK = 0x2` (`filelock/filelock_windows.go`). `ERROR_LOCK_VIOLATION = 33` (`filelock/filelock_windows.go`) maps to `errWouldBlock`.

**Stale handling: there is none, by design.** A hold lives on the open file description, so any process death (SIGKILL included) releases it in the kernel; nothing in the package or in `internal/store` inspects mtime, PID, or age (`filelock/filelock.go`; `internal/store/doc.go`).

#### 1.3 The second surface, `filelock.Lock` (not used by the store locks)

`filelock/lock.go` — a reusable exclusive handle. Sentinels: `ErrLocked = errors.New("filelock: lock is held")` (`filelock/lock.go`), `ErrTimeout = errors.New("filelock: timed out waiting for lock")` (`filelock/lock.go`). Poll interval `10 * time.Millisecond` (`filelock/lock.go`). `TryLock` (`filelock/lock.go`) is one attempt; `Lock` (`filelock/lock.go`) polls forever; `LockWithTimeout` (`filelock/lock.go`) polls until the deadline then returns `ErrTimeout` — a non-positive timeout is a single immediate attempt. Re-locking a handle that already holds returns `ErrLocked` (`filelock/lock.go`). `Unlock` of an unheld handle returns `filelock: unlock of an unheld lock` (`filelock/lock.go`).

#### 1.4 Tests pinning the primitive

- `filelock/filelock_test.go` shared holders coexist on independent FDs.
- `filelock/filelock_test.go` a single-attempt exclusive probe against a live shared holder returns `(acquired=false, err=nil)`, and acquires once the holder releases.
- `filelock/filelock_test.go` an already-done context is refused on a free lock and a held lock alike, with `context.Canceled`, and the free lock is left free.
- `filelock/filelock_test.go` cancellation during a retry sleep surfaces `context.Canceled` (budget used: 500 attempts × 20ms, cancel at 50ms).
- `filelock/filelock_test.go` `maxAttempts` of `0` and `-1` are loud errors.

---

### 2. The store's lock stamping boundary

`internal/store/workspace_lock.go` — `acquireStoreLock(ctx, lockPath, exclusive, maxAttempts, delay)` is the **single** place `filelock.Acquire`'s `acquired=false` value becomes a domain error:

```go
release, acquired, err := filelock.Acquire(ctx, lockPath, exclusive, maxAttempts, delay)
if err != nil { return nil, err }
if !acquired { return nil, ErrWorkspaceBusy }
return release, nil
```

`internal/store/workspace_lock.go` — `var ErrWorkspaceBusy = errors.New("workspace busy")`. Every store lock's contention wraps this sentinel; `errors.Is(err, ErrWorkspaceBusy)` is the uniform discriminator.

`internal/store/workspace_lock_test.go` (`TestWorkspaceBusyErrorsWrapSentinel`) pins that both `acquireWorkspaceShared` and `LockWorkspaceExclusive` refusals satisfy `errors.Is(err, ErrWorkspaceBusy)` (the shared arm also accepts a `"deadline exceeded"` string when the test's 200ms context expires first).

#### 2.1 Declared acquisition order

`internal/store/doc.go` — outermost to innermost:

```
workspace → bootstrap → Dolt's own .dolt/noms/LOCK → commit → snapshot producer beacon
```

A holder of an inner lock never waits on an outer one (`internal/store/doc.go`). Two locks sit outside the order: the sync-push lock, because every acquisition of it is a non-blocking probe so nothing ever waits on it (`internal/store/doc.go`); and the mirror liveness beacon, whose acquisitions all happen holding nothing (`internal/store/doc.go`).

`internal/store/doc.go` states one tolerated deviation: a GC-contention retry rotates the store's connection mid-mutation, re-acquiring Dolt's LOCK under the held commit lock, bounded at `HolderWait()` strictly inside every commit-lock waiter's budget (`commitLockWaiterBudget(d)`).

`internal/store/doc.go` — ONE HOME: every lit-minted lock file sits at `dirname(databasePath)`, so a `lit snapshots restore` that rotates the dolt directory cannot move the lock out from under acquirers. Three stated exceptions: the snapshot producer beacon (inside `snapshots/`), the adopt-pending marker (inside the dolt root), and Dolt's own journal `LOCK`.

`internal/store/doc.go` — lit formerly minted a second lock `.links-engine.lock` for "one write-capable engine per path"; it is retired, and the name is deliberately not reused.

---

### 3. The workspace lock

#### 3.1 Path

`internal/store/workspace_lock.go`:

```go
func WorkspaceLockPath(databasePath string) string {
    cleaned := filepath.Clean(databasePath)
    return filepath.Join(filepath.Dir(cleaned), ".links-workspace.lock")
}
```

Literal filename: `.links-workspace.lock`, a **sibling** of the dolt root directory.

#### 3.2 Modes, budgets, and errors

| Function | Mode | wait | poll | Total budget | On contention |
|---|---|---|---|---|---|
| `acquireWorkspaceShared` (`workspace_lock.go`) | shared | `d.HolderWait()` (`internal/deadline/deadline.go`) | `deadline.LockPollInterval` = 100ms (`internal/deadline/deadline.go`) | 2.3s shipped of unchanged holders (`holdWait`, `lock_holder.go`) | wrapped error, see below |
| `LockWorkspaceShared` (`workspace_lock.go`) | shared | same — delegates to `acquireWorkspaceShared` | same | same | same |
| `LockWorkspaceExclusive` (`workspace_lock.go`) | exclusive | `0` (`workspace_lock.go`) | — | single non-blocking attempt | wrapped error, see below |

Exact contention messages:

- Shared (`workspace_lock.go`):
  `a lit operation is rebuilding this workspace's Dolt directory (e.g. snapshots restore, an init backlog adopt, or lifeboat recover); retry after it completes: %w`
- Exclusive (`workspace_lock.go`):
  `another lit process is using this workspace; close other lit commands and retry: %w`

Both wrap `ErrWorkspaceBusy` via `%w`.

Meaning of the two modes (`workspace_lock.go`): shared marks **directory readers** (store opens, raw dumps, snapshot file walks); exclusive marks **directory rotators** (operations that displace, swap, or rebuild the dolt directory). The exclusive mode refuses immediately on contention with any shared holder rather than waiting (`workspace_lock.go`).

`acquireWorkspaceLock` (`workspace_lock.go`) is the shared body: `acquireStoreLock(ctx, WorkspaceLockPath(doltRootDir), exclusive, maxAttempts, delay)`.

#### 3.3 Tests pinning workspace-lock behavior

- `workspace_lock_test.go` shared holders coexist.
- `workspace_lock_test.go` exclusive refuses while shared is held.
- `workspace_lock_test.go` shared refuses while exclusive is held.
- `workspace_lock_test.go` exclusive is released after `Store.Close()`.
- `workspace_lock_test.go` (`TestOpenForReadAcquiresLockBeforeStat`) — `OpenForRead` takes the shared lock **before** its database-exists stat, so a concurrent restore that transiently renames the database dir away yields a workspace-busy refusal, never a false `ErrWorkspaceNotInitialized`.
- `workspace_lock_test.go` `OpenSync` holds the workspace lock.
- `workspace_lock_test.go` exclusive holds serialize.

---

### 4. The commit lock

#### 4.1 Path

`internal/store/commit_lock.go`:

```go
func commitLockPathForDolt(databasePath string) string {
    cleaned := filepath.Clean(databasePath)
    return filepath.Join(filepath.Dir(cleaned), ".links-commit-flock.lock")
}
```

Literal filename: `.links-commit-flock.lock`, sibling of the dolt directory. Exported as `CommitLockPath(databasePath)` (`commit_lock.go`).

`commit_lock.go` records why the historical name `.links-commit.lock` is **burned and must not be restored**: O_EXCL-era binaries `os.Remove` that path on release and on 10-minute age eviction, and an unlink under a live flock splits the lock across two inodes so the next acquirer runs concurrently with the orphaned holder.

#### 4.2 Budget and errors

`commit_lock.go`:
```go
func commitLockWaiterBudget(d deadline.Deadlines) time.Duration {
	return d.HolderWait() + rotationReserve(d)
}
```
= 2.3s + (2.3s + 1s) = **5.6s** shipped of unchanged holders, always **exclusive** (`commit_lock.go`). `commit_lock.go` states the sizing rationale: the ordinary holder is a mutation, the longest one a mutation that suffered a GC-contention rotation, and the budget must strictly exceed `rotationReserve(d)` so the rotation's re-open gives up before the peer waiting on the commit lock does; a snapshot copy, a restore or a retention prune holding longer fails a waiter naming it.

`acquireCommitLockAtPath` (`commit_lock.go`):
```go
release, err := acquireStoreLock(ctx, stderr, storageDir, lockPath, true, commitLockWaiterBudget(d))
if err != nil { return nil, wrapCommitLockContention(err) }
```

`wrapCommitLockContention` (`commit_lock.go`) attaches guidance **only** when `errors.Is(err, ErrWorkspaceBusy)`; every other error, cancellation included, passes through untouched:

> `another lit process is writing to this workspace (a concurrent mutation or snapshot still running); retry after it completes: %w`

`LockCommitPath(ctx, stderr, d, databasePath)` (`commit_lock.go`) is the external entry for callers with no open Store (e.g. `lit snapshots new`/`restore`); it routes to the same `acquireCommitLockAtPath`.

#### 4.3 Re-entrancy

`commit_lock.go` — `type commitLockContextKey struct{}`. `acquireCommitLock` (`commit_lock.go`) checks `commitLockHeldSince(ctx)`; if the marker is present it returns the ctx unchanged with a no-op release (`commit_lock.go`), so a nested `commitWorkingSet` inside a held mutation never queues behind its own hold. On a fresh acquire it returns `context.WithValue(ctx, commitLockContextKey{}, time.Now())`, the time the hold began (`commit_lock.go`).

#### 4.4 Release settlement

`SettleCommitLockRelease(opErr, releaseErr)` (`commit_lock.go`):
- `releaseErr == nil` → return `opErr`.
- `opErr != nil` → `errors.Join(opErr, releaseErr)`.
- `opErr == nil, releaseErr != nil` → prints to **stderr**:
  `lit: commit lock release failed after the operation completed (the hold is gone; nothing to redo): %v\n` (`commit_lock.go`)
  and returns `nil` — a durable success is never retroactively failed.

`withCommitLock` (`commit_lock.go`) defers the release so it fires on panic too (`commit_lock.go`).

#### 4.5 Tests pinning commit-lock behavior

- `commit_lock_test.go` `TestAcquireCommitLockNeverEvictsLiveHolderByAge`.
- `commit_lock_test.go` `TestAcquireCommitLockIgnoresDeadResidue`.
- `commit_lock_test.go` `TestWrapCommitLockContention`.
- `commit_lock_test.go` `TestSettleCommitLockRelease`.
- `commit_lock_test.go` `TestATransientCommitFailureRerunsTheMutationOnce`.
- `commit_lock_test.go` `TestADoltCommitThatFailsLeavesNothing`.
- `commit_lock_test.go` `TestACancelDuringACommitIsNotAFailure`.
- `commit_lock_test.go` `TestAWriteLeavesTheManifestAlone`.
- `commit_lock_test.go` `TestAMutationLeavesItsConnectionInAutocommit`.
- `commit_lock_test.go` `TestCommitWorkingSetOnceRendersStamp` — see §5.4.

---

### 5. Mutation sequencing and Dolt commit rendering (commit_lock.go)

#### 5.1 `commitStamp`

`commit_lock.go`:
```go
type commitStamp struct {
    Message    string
    Date       time.Time // non-zero → --date; Dolt parses to second granularity, sub-second truncates
    Author     string    // non-empty → --author "Name <email>", replacing the session identity
    AllowEmpty bool      // → --allow-empty
}
```

#### 5.2 `withMutation` / `withStampedMutation`

`commit_lock.go` — `withMutation(ctx, message, fn)` = `withStampedMutation(ctx, commitStamp{Message: message}, fn)`.

`commit_lock.go` — `withStampedMutation` runs `attemptMutation`, under one held commit lock, inside `retryTransientGCContention`:

1. `s.db.BeginTx(landing, nil)`, on `context.WithoutCancel(ctx)` — error wrapped `begin %s tx: %w` with the message (`commit_lock.go`).
2. `defer tx.Rollback()` (`commit_lock.go`).
3. `fn(ctx, tx)`, with `ctx` carrying this attempt's own `hearingKey` queue — error returned unwrapped (`commit_lock.go`).
4. `ctx.Err()`, then `s.commitWorkingSetOnce(landing, tx, stamp)`, on `fn`'s transaction (`commit_lock.go`).
5. `tx.Commit()`, ending the transaction the DOLT_COMMIT left empty — a failure prints to stderr and the attempt still succeeds (`commit_lock.go`).
6. `hear(ctx, heard...)` hands the queue on (`commit_lock.go`).

A failed attempt rolls back, so a retry **re-runs `fn`** on the state it first read (`commit_lock.go`). The lock is acquired and released exactly once (`commit_lock.go`).

#### 5.3 `commitWorkingSet`

`commit_lock.go` — `commitWorkingSet(ctx, message)` takes the commit lock and runs `commitWorkingSetOnce(ctx, s.db, commitStamp{Message: message})` under `retryTransientGCContention`.

#### 5.4 `commitWorkingSetOnce` — the single Dolt-commit boundary

`commit_lock.go`:

1. `commit_lock.go` — optional `s.commitWorkingSetHookForTest` runs first; its error aborts.
2. `commit_lock.go` — `trimmed := strings.TrimSpace(stamp.Message)`; if empty, **defaults to the literal `"links mutation"`** (`commit_lock.go`).
3. `commit_lock.go` — base args: `{"-Am", trimmed}` (i.e. `DOLT_COMMIT` always stages all with `-A`).
4. `commit_lock.go` — `if stamp.AllowEmpty` append `"--allow-empty"`.
5. `commit_lock.go` — `if !stamp.Date.IsZero()` append `"--date", stamp.Date.UTC().Format(time.RFC3339)`.
6. `commit_lock.go` — `if stamp.Author != ""` append `"--author", stamp.Author`.
7. `commit_lock.go` — `s.db.QueryRowContext(ctx, buildProcedureCall("DOLT_COMMIT", len(args)), args...).Scan(&commitHash)`.
8. `commit_lock.go` — an error whose lower-cased text contains `"nothing to commit"` is **success with no commit** (returns `nil`).
9. `commit_lock.go` — anything else goes to `wrapCommitWorkingSetError`.

Argument order is therefore always: `-Am <message> [--allow-empty] [--date <RFC3339 UTC>] [--author "Name <email>"]`.

`TestCommitWorkingSetOnceRendersStamp` (`commit_lock_test.go`) pins the effect with `Date = 2025-03-07T09:30:45Z`, `Author = "prov-author <prov@example.test>"`, `AllowEmpty = true`, `Message = "stamped provenance probe"`, then asserts via `SELECT committer, email, date, message FROM dolt_log('HEAD') LIMIT 1` (`commit_lock_test.go`) that `committer == "prov-author"`, `email == "prov@example.test"`, the date equals the stamp to the second, and the message matches verbatim.

#### 5.5 Transient online-GC contention

`commit_lock.go` — `var ErrTransientGCContention = errors.New("transient online-gc contention")`.

`retryTransientGCContention` (`commit_lock.go`) runs the operation at most twice, with one connection rotation between and no sleep:
- `classifyTransientGCError(operation(ctx))`; anything but `ErrTransientGCContention` (`nil` included) is returned as is (`commit_lock.go`).
- If `time.Since(heldSince) + rotationReserve(d) + firstRun >= commitLockWaiterBudget(d)`, no rotation: `exhaustedContentionError(err)`. `heldSince` is when the commit lock was taken (`commitLockHeldSince`, the lock's context marker; a ctx without it is refused before the operation runs), and `firstRun` projects the second run at the first run's cost (`commit_lock.go`).
- Prints `lit: the store connection failed (<error>); reopening it and retrying once` to stderr (`commit_lock.go`).
- `rotate(ctx)` — the connection rotator (`s.reconnect`); a rotate error returns immediately (`commit_lock.go`).
- Returns `exhaustedContentionError(classifyTransientGCError(operation(ctx)))`.

`waitWithContext` (`remote_io.go`), the sleep the remote-I/O retry passes around, delegates to `filelock.SleepWithContext`.

Classification predicates:
- `isManifestReadOnlyError` (`commit_lock.go`): lower-cased error text contains **both** `"cannot update manifest"` **and** `"read only"`.
- `isOnlineGCResetError` (`commit_lock.go`): lower-cased text contains **both** `"online garbage collection"` **and** `"reconnect"`. The GC-specific phrase is required so the unrelated cluster-role-transition error (which also says "please reconnect") is not misclassified (`commit_lock.go`).
- `isTransientGCContentionError` (`commit_lock.go`) = either of the two.

`transientGCContentionError` (`commit_lock.go`) wraps and its `Is(target)` returns `target == ErrTransientGCContention` (`commit_lock.go`).

`wrapCommitWorkingSetError` (`commit_lock.go`) wraps every commit error as `dolt commit working set: %w`, and additionally tags it as transient when `isTransientGCContentionError`.

`exhaustedContentionError` (`commit_lock.go`): if the surviving error is a manifest-read-only, promote it to `WorkspaceWriteBlockedError{Cause: err}`; otherwise pass through unchanged. A persistent GC-reset (not manifest-read-only) is **not** reclassified.

`WorkspaceWriteBlockedError` (`commit_lock.go`) has one field `Cause error`; `Error()` (`commit_lock.go`) is exactly:

> `another lit process is holding this workspace open for writing; the store stayed read-only across every retry, so this write could not proceed (backend detail: %v)`

`Unwrap()` returns `Cause` (`commit_lock.go`).

---

### 6. Other lit-minted lock paths in workspace_lock.go

#### 6.1 Sync-push single-flight lock

- Path (`workspace_lock.go`): `<dirname(databasePath)>/.links-sync-push.lock`.
- `TryAcquireSyncPushLock(databasePath)` (`workspace_lock.go`): `filelock.Acquire(context.Background(), path, true /*exclusive*/, 1, 0)` — a **non-blocking, single-attempt** exclusive probe returning `(release, acquired bool, err)`. `acquired == false` means another mirror holds it and the caller coalesces by doing nothing (`workspace_lock.go`). Note it uses `context.Background()`, not a caller ctx.
- Pinned by `workspace_lock_test.go` (`TestTryAcquireSyncPushLockIsSingleFlight`) and `workspace_lock_test.go` (path is a sibling of dolt).

#### 6.1a Receive single-flight lock

- Path (`workspace_lock.go`): `<dirname(databasePath)>/.links-sync-receive.lock` (`receiveLockPath`).
- `TryAcquireReceiveLock(databasePath)` (`workspace_lock.go`): `filelock.Acquire(context.Background(), path, true /*exclusive*/, 1, 0)` — non-blocking, single attempt; `acquired == false` means another automatic receive is running and the caller does nothing.

#### 6.2 Mirror liveness beacon

- Path (`workspace_lock.go`): `<dirname(databasePath)>/.links-sync-mirror.lock`.
- Budget (`workspace_lock.go`): `d.HolderWait()`, 2.3s shipped of unchanged holders.
- `HoldMirrorBeacon(ctx, stderr, d, databasePath)` (`workspace_lock.go`): `acquireStoreLock(ctx, stderr, storageDir, path, false /*shared*/, d.HolderWait())`. On `ErrWorkspaceBusy` it deliberately **does not propagate the sentinel** (`workspace_lock.go`), returning instead:
  > `mirror liveness beacon held exclusively past every probe window (a foreign process holding %s?)`
  with the beacon path interpolated.
- `MirrorBeaconVerdict` (`workspace_lock.go`) is an `int` enum: `BeaconUnheld = 0`, `BeaconAnswered = 1`, `BeaconObstructed = 2` (`workspace_lock.go`). `String()` (`workspace_lock.go`) returns `"unheld"`, `"answered"`, `"obstructed"`, and for any other value `fmt.Sprintf("unnamed MirrorBeaconVerdict(%d)", int(v))`.
- `ProbeMirrorBeacon(databasePath)` (`workspace_lock.go`) — two single-attempt probes with `context.Background()`, **shared first, exclusive last**:
  1. `filelock.Acquire(ctx, path, false, 1, 0)`. Error → `(BeaconUnheld, "probe mirror liveness beacon (shared step): %w")` (`workspace_lock.go`). Not acquired → `(BeaconObstructed, nil)` (`workspace_lock.go`). Release failure → `(BeaconUnheld, "release mirror liveness beacon probe (shared step): %w")` (`workspace_lock.go`).
  2. `filelock.Acquire(ctx, path, true, 1, 0)`. Error → `(BeaconUnheld, "probe mirror liveness beacon: %w")` (`workspace_lock.go`). Not acquired → `(BeaconAnswered, nil)` (`workspace_lock.go`). Release failure → `(BeaconUnheld, "release mirror liveness beacon probe: %w")` (`workspace_lock.go`).
  3. Otherwise `(BeaconUnheld, nil)`.
- Pinned by `workspace_lock_test.go` (`TestMirrorBeaconLivenessProof`) and `workspace_lock_test.go` (path is a sibling of dolt).

#### 6.3 Dolt's own journal lock

- Path (`workspace_lock.go`): `filepath.Join(filepath.Clean(databasePath), doltDatabaseName, ".dolt", "noms", "LOCK")` — i.e. `<databasePath>/<doltDatabaseName>/.dolt/noms/LOCK`. This is **Dolt's** file, not lit-minted, and is the ONE HOME exception stated at the mint site (`workspace_lock.go`).
- Budget (`workspace_lock.go`): `d.HolderWait()` → **2.3s** shipped of unchanged holders, polled every `deadline.LockPollInterval` = 100ms. Not a figure of its own: it is the same wait the write engine open gives the same holder.
- `LockDoltJournalExclusive(ctx, stderr, d, databasePath)` (`workspace_lock.go`):
  1. `requireInitializedWorkspace(databasePath)` **first**, before any acquisition (`workspace_lock.go`). It reads the workspace root, not the journal directory: on `os.ErrNotExist` it returns the package sentinel `ErrWorkspaceNotInitialized` (`workspace_initialized.go`), whose text begins:
     `lit workspace is not initialized`.
     Any other stat failure returns `stat database dir: %w`.
  2. `os.Stat(filepath.Dir(lockPath))` second (`workspace_lock.go`) — this helper contends on Dolt's lock and never mints Dolt's tree, so an absent noms directory is refused rather than created. Under an existing root that absence is a damaged or half-deleted Dolt tree, **not** an uninitialized repository, so it is never reported as the sentinel; every failure here returns `stat dolt journal dir: %w` and reaches the unclassified-fault default.
  3. `acquireStoreLock(ctx, stderr, workspaceStorageDir(databasePath), lockPath, true /*exclusive*/, d.HolderWait())`.
  4. On `ErrWorkspaceBusy`, wraps (preserving the sentinel):
     `another process is holding this workspace's Dolt store open; retry after it completes: %w` (`workspace_lock.go`).
- Engine-open interaction stated at `workspace_lock.go` and `internal/store/doc.go`: a **read** engine opens eagerly inside `openStoreConnection`, read-only, without trying the journal lock; a **write** engine opens eagerly inside `openStoreConnection`, **refuses** the read-only fallback, and retries boundedly (`HolderWait()`, 2.3s shipped of unchanged holders). A live write Store holds the journal lock for its entire lifetime.

---

### 7. Remote cache (`internal/store/remotecache.go`)

#### 7.1 What is cached and where

Dolt gives every **git-backed** remote its own bare-repo mirror at
`<base>/<sha256(url|ref)>/repo.git`, where `<base>` is the store's mirror base (`MirrorBase(mirrorRoot, doltRootDir)`, `mirrorbase.go`), and never deletes one (`remotecache.go`).

Constant: `dbsnapshot.RemoteCacheDirName = "git-remote-cache"` (`internal/dbsnapshot/snapshot.go`).

Base path (`remotecache.go`):
```go
func gitCacheRootFor(doltRootDir string) string {
    return filepath.Join(doltRootDir, doltDatabaseName)
}

func (s *Store) remoteCacheBase() string {
    return s.mirrorBase
}

func legacyRemoteCacheBase(doltRootDir string) string {
    return filepath.Join(gitCacheRootFor(doltRootDir), dbfactory.DoltDir, dbsnapshot.RemoteCacheDirName)
}
```
`gitCacheRootFor(doltRootDir)` is the root Dolt's SQL provider hands the engine's `GitCacheBaseFor`, and the identity a mirror base is named by (`mirrorBaseIdentity`, `mirrorbase.go`); its last segment is `doltDatabaseName`, **not** the workspace id (`remotecache.go`). `legacyRemoteCacheBase` is the in-repository mirror location under the database directory; nothing writes there, and `pruneRemoteCache` removes whatever it holds (`collectLegacyRemoteCache`, `remotecache.go`).

Mirror root and mirror base (`mirrorbase.go`). A store's mirrors live outside the repository, because Git refuses a `GIT_DIR` longer than PATH_MAX−40 (220 characters on Windows) and a mirror inside the repository sits 118 to 152 characters below its root (`mirrorbase.go`):
- `MirrorRootOf(env)`: `LIT_MIRROR_ROOT` (`MirrorRootEnvVar`) when set, which must be absolute (`%s=%q is not an absolute path`), cleaned; otherwise `<user cache dir>/lit/m`; a cache dir that cannot be located → `locate the git mirror root: %w (set %s to choose one)`. `openStoreConnection` (every store open), `newDoltConnector`, `LandFetchedHead` and the CLI's clone take (`cloneLiveStore`) read it (`store.go`, `fetched_head.go`, `sync_bg.go`); the `Store` keeps it as `mirrorRoot` and its base as `mirrorBase` (`store.go`).
- `MirrorBase(mirrorRoot, doltRootDir)` = `<mirrorRoot>/<first 16 hex of sha256(identity)>` (`mirrorBaseName`, `mirrorBaseKeyLen = 16`), where the identity is `filepath.Clean(gitCacheRootFor(doltRootDir))`, the database directory (`mirrorBaseIdentity`).
- Each base holds a file `root` (`rootFileName`) naming the database directory it serves; it is not a cache key, so the prune never reads it as a mirror. `ensureMirrorBase` creates the base (`0o755`) and writes the root file unless it already records that directory (`create git mirror base %s: %w`, `record the database a git mirror base serves (%s): %w`); every producer of a base goes through it. The engine's `GitCacheBaseFor` is `mirrorBaseOpenedBy`, which ensures the base and, since Dolt's callback returns no error, hands back the path even when the ensure failed, leaving the failure to Dolt's write of the mirror there.
- `readMirrorBases(mirrorRoot)` lists the directories under the root that hold a root file and whose name is `mirrorBaseName` of the directory it records; anything else under the root is no base and is never removed. An absent root holds no bases; a root that cannot be read → `read git mirror root %s: %w`; a base whose root file cannot be read is left out and reported (`read git mirror base %s: %w`).
- A base is removed (`removeCounting`) entries first and its root file last, so a removal that fails partway leaves a base the next collection finds again.
- `SeedCloneMirrors(ctx, mirrorRoot, liveRoot, cloneRoot)`: a clone take, under its hold, ensures the clone's base and copies into it (`dbsnapshot.CloneTree`) each live mirror the live base holds — the cache-key directories `listRemoteCacheKeys` reads, never the root file or Dolt's spools; a live store that keeps no mirror gives the clone no base (`read git remote cache %s: %w`, `copy the live git mirror %s to the clone's base %s: %w`). `RemoveCloneMirrors(mirrorRoot, cloneRoot)` removes the clone's base (`remove the clone's git mirror base %s: %w`). `SweepMirrorBasesUnder(mirrorRoot, dir)` removes every base whose database lies under `dir` (`remove git mirror base %s of %s: %w`); an unreadable base does not fail it.

#### 7.2 Key derivation

lit does not derive a key itself. `(*Store).remoteMirrorKeys(ctx)` (`remotecache.go`) runs `SELECT name, url, params FROM dolt_remotes` and maps each git-backed remote's **name** → the key read off `dbfactory.GitRemoteCacheKey(earl.Parse(url), params)` with the params `openParams` builds, Dolt's own path of the remote's cache repository, `mirrorRepo(base, key)` = `<base>/<key>/repo.git`, so the remote's `--ref`, which is part of the hash, is honored. `(remoteDialer).openParams(name, url, raw)` decodes the params column and hands it, with the name and url, to Dolt's `env.Remote.DBFactoryParams`, the builder the engine's provider uses, with the store's `remoteDialer` as the dialer (`remotecache.go`). The dialer names the mirror base (`GitCacheBase`, which Dolt sets as `GitCacheRootParam`), the database directory (`GitCacheRoot` = `gitCacheRootFor`, whose Dolt config supplies the git remote history settings), and no info branch (`GitRemoteInfoBranchDisabled`, which Dolt sets as `DisableGitRemoteInfoBranchParam`), and refuses a gRPC dial: `lit opens a gRPC remote only through its engine`. `remoteDialer.configure` sets the same settings on the engine's `embedded.Config`: `GitCacheBaseFor` (`mirrorBaseOpenedBy`) and `DisableGitRemoteInfoBranch`. `mirrorKeyOf(base, repo)` takes the key as the repository's parent directory name and refuses a repository anywhere but `mirrorRepo(base, key)`: `dolt keeps a remote's cache repository at %s, which is not a mirror under %s`. `decodeRemoteParams(name, raw)` reads the params column: `NULL`, and JSON `null` (Dolt's rendering of a remote with no params), are no params; otherwise it is JSON-decoded into `map[string]string`, the type of `env.Remote.Params`. A remote whose URL is not git-backed — `GitRemoteCacheKey` fails with `dbfactory.ErrNotGitRemote` (fork patch 8, `FORKS.md`), matched with `errors.Is` — has no entry. Errors wrap as `list dolt remotes: %w`, `scan dolt remote: %w`, `decode params of remote %q: %w`, `params of remote %q (%s): %w`, `parse the url of remote %q (%s): %w`, `derive cache key of remote %q (%s): %w`, `remote %q: %w` (around `mirrorKeyOf`'s), `iterate dolt remotes: %w`.

`isRemoteCacheKey(name)` (`remotecache.go`): length must equal `sha256.Size*2` = **64**, the name must equal its own lower-casing, and it must hex-decode. Anything else was not written by dbfactory and is never deleted.

`listRemoteCacheKeys(base)` (`remotecache.go`): `os.ReadDir(base)`; `fs.ErrNotExist` → `(nil, nil)` (a store that never opened a git remote); other errors → `read git remote cache %s: %w`. Only entries that are directories **and** pass `isRemoteCacheKey` are returned.

#### 7.3 Live and abandoned

`splitMirrors(keys map[string]string, onDisk []string) (live, abandoned []string)` (`remotecache.go`): a directory is live when some configured remote's key names it and abandoned otherwise; both are sorted. A configured remote with no directory changes neither. The prune deletes from `abandoned`; the ref sweep (7.7) sweeps `live`.

`(*Store).readAbandonedMirrors(ctx, base)` (`remotecache.go`) reads `remoteMirrorKeys` and `listRemoteCacheKeys(base)`, returning the first error, and returns `splitMirrors`'s `abandoned`.

#### 7.4 Execution

`(*Store).pruneRemoteCache(ctx)` (`remotecache.go`) — **runs without the commit lock** (`remotecache.go`): takes `readAbandonedMirrors` over `remoteCacheBase()` (on error, an outcome with `Problem = err.Error()`), otherwise `collectAbandonedMirrors(base, abandoned, read)` with `read` reading the abandoned set again; it returns that outcome joined (`joinPruneOutcomes`: counts and bytes summed, non-empty problems joined with `"; "` in order) with two more collections:
- `collectLegacyRemoteCache(doltRootDir)`: `removeTreeCounting(legacyRemoteCacheBase(doltRootDir))`, the in-repository cache; its freed bytes are `Reclaimed`, a removal counts as one (`Removed = 1`), and a failure is `remove the in-repository git remote cache: %v`.
- `sweepOrphanedMirrorBases(mirrorRoot)`: every base `readMirrorBases` lists whose Dolt root, the parent of the database directory it records, no longer exists (the repository was deleted) is removed with `removeCounting`, each counted once with its freed bytes; a failure is `remove git mirror base %s of deleted %s: %v`, and unreadable bases and a root that cannot be read are its problems. It reads the Dolt root rather than the database directory because an adopt sets the database directory aside and clones a new one in its place while the mirror is in use (`mirrorbase.go`).

`collectAbandonedMirrors(base, abandoned, reread)` (`remotecache.go`):
1. For each key in `abandoned` (sorted): call `reread()`; on error append `re-check abandoned mirror %s: %w` and **stop** the loop; skip the key if the fresh read does not name it; else `collectAbandonedMirror(base, key)`, add its bytes to `Reclaimed` whatever it returned, and increment `Removed` when collected.
2. A removal failure appends to `problems` and the loop continues, so one permanently unremovable directory is not a head-of-line blocker (`remotecache.go`). `outcome.Problem = strings.Join(problems, "; ")` (`remotecache.go`).

`collectAbandonedMirror(base, key) (reclaimed int64, collected bool, err error)` (`remotecache.go`) calls `removeTreeCounting(base/key)`; a failure → `remove abandoned mirror %s: %w`, with the bytes freed before it still returned.

`removeTreeCounting(path)` (`remotecache.go`) removes depth first with `os.Lstat`, `os.ReadDir` and `os.Remove`, returning the sizes of the non-directory entries this call unlinked and whether it unlinked `path`. A child that fails does not stop its siblings: every child is attempted, and the failures are returned joined (`errors.Join`) with `path` left in place. A path already gone (`fs.ErrNotExist` at any step) counts for nothing and is not an error.

`bytesUnder(root)` (`remotecache.go`) walks with `filepath.WalkDir` and sums `info.Size()` of non-directory entries; an absent root or an entry that vanishes mid-walk (`fs.ErrNotExist`) reads zero, and any other failure is returned. The ref sweep, the chunk-store reading and the store's footprint measure with it.

`mirrorGit(ctx, gitDir, spec, args...)` (`remotecache.go`) is every git command lit runs on a mirror: `gitcmd.Command(ctx, spec, "--git-dir", <gitDir>, <args…>)`, which runs `git -c core.longpaths=true --git-dir <gitDir> <args…>` and, on a cancelled ctx, ends git and every process it started. `mirrorFetch(ctx, gitDir, source, refspecs...)` (`remotecache.go`) is a fetch into one mirror from another, through `mirrorGit`: `fetch --no-tags --quiet --upload-pack "git -c core.longpaths=true upload-pack" <source> <refspecs…>`; git starts a local source's upload-pack without the caller's `-c` settings.

`(*Store).SyncRemoteMirrorHolds(ctx, remote, commits)` (`remotecache.go`) — no network:
1. Empty `commits` → `(false, nil)`.
2. `s.SyncListRemotes(ctx)`; a name not configured → `remote %q is not configured on this store`.
3. `remoteMirrorKeys(ctx)`: an error → the error; no key for the remote (not git-backed) → `(false, nil)`.
4. `<remoteCacheBase>/<key>/repo.git` absent → `(false, nil)`; other stat failure → `stat git mirror of remote %q: %w`.
5. `gitDirHoldsCommits`: one `mirrorGit(ctx, <dir>, gitcmd.Spec{Stdin: <commits>}, "cat-file", "--batch-check")` over the commits, one per stdin line; git failing → `ask git mirror %s for %d commit(s): %w`; an answer count that differs from the input → `ask git mirror %s: %d answer(s) for %d commit(s): %q`; true only when every answer starts `<commit> commit `.

#### 7.5 Outcome and reporting

```go
type remoteCacheCollection struct {
    Removed   int
    Reclaimed int64
    Problem   string
}
type remoteCachePruneOutcome remoteCacheCollection
```
(`remotecache.go`)

`remoteCacheCollection.report(job, one, many)` (`remotecache.go`) — four exact branches, shared by the prune and the ref sweep (7.7):
- `Problem != "" && (Removed > 0 || Reclaimed > 0)`: `%s: removed %d %s (%s), then failed: %s` (job, count, `one`/`many`, reclaimed, problem)
- `Problem != ""`: `job + ": " + o.Problem`
- `Removed > 0 || Reclaimed > 0`: `%s: removed %d %s, reclaimed %s`
- default: `""` (empty exactly when the job looked and found nothing to do)

`remoteCachePruneOutcome.Report()` (`remotecache.go`) = `report("remote-cache prune", "abandoned mirror", "abandoned mirrors")`.

`storage.FormatBytes(n int64)` (`internal/storage/footprint.go`): below `1024` renders `%d B`; otherwise divides by 1024 repeatedly and renders `%.1f %ciB` with the unit letter drawn from `"KMGTPE"` — i.e. `KiB`, `MiB`, `GiB`, `TiB`, `PiB`, `EiB`. The remote-cache reports, compaction's `signalsDelta`, the collection report and the footprint all spell sizes through it.

#### 7.6 Tests pinning remote-cache behavior

- `remotecache_test.go` collects abandoned mirrors.
- `remotecache_test.go` is not blocked by one stuck mirror.
- `remotecache_test.go` the abandoned set follows the remotes, not a snapshot.
- `remotecache_test.go` collects beside a configured remote never pushed or fetched through.
- `remotecache_test.go` keeps the mirror a failed first push left behind.
- `remotecache_test.go` keeps the mirror of a remote added with `--ref`.
- `remotecache_plan_test.go` `splitMirrors` abandons only what no remote names, and every mirror when no remote is configured.
- `remotecache_plan_test.go` already-gone directory is treated as done.
- `remotecache_plan_test.go` reclaims what it removes.
- `remotecache_plan_test.go` a failure names the key.
- `remotecache_plan_test.go` a stuck file does not stop its siblings, and the bytes freed before a failure are kept.
- `remotecache_plan_test.go` the loop deletes only what the fresh read abandons, and stops when the read fails.
- `remotecache_plan_test.go` `TestGitRemoteCacheKeyPreservesHomeRelativePath` — this repository's own home-relative `git+ssh://git@github.com/./…` remote keys to the directory Dolt wrote for it.
- `remotecache_plan_test.go` `isRemoteCacheKey` rejects foreign names.
- `remotecache_plan_test.go` `Report()` semantics.

#### 7.7 Orphaned instance-ref sweep

Dolt's git blobstore names two refs per open instance with the instance's UUID — `refs/dolt/remotes/<remote>/<ref>/<uuid>` and `refs/dolt/blobstore/<remote>/<ref>/<uuid>`. When the process's last hold on the mirror's store is released, its `Teardown` records the remote head its cache last took, fetched or pushed, in the one anchor per remote ref, `refs/dolt/remotes/<remote>/<ref>/last`, with a compare-and-swap against the anchor's value at open (an anchor another store moved since is left as it is), then deletes both instance refs and the legacy anchor `refs/dolt/last-known/<remote>/<ref>` (fork patch 7, `FORKS.md`). Between operations a mirror therefore holds only its anchors; an instance ref on disk belongs to a store that was never torn down (`remotecache_refs.go`).

`anchorRef(remoteRef)` (`remotecache_refs.go`) is `trackingRefNamespace` + `<remote>/<ref>` + `/` + `anchorLeaf` (`"last"`).

`classifyMirrorRef(ref)` (`remotecache_refs.go`) reads each mirror ref name as one `mirrorRefKind`, with the anchor of the remote ref it is about: a name under `legacyAnchorNamespace` (`refs/dolt/last-known/`) with a non-empty `<remote>/<ref>` is `refLegacyAnchor`, an older lit's anchor; a name under `trackingRefNamespace` (`refs/dolt/remotes/`) or `localRefNamespace` (`refs/dolt/blobstore/`) with a non-empty `<remote>/<ref>` before its last `/` is `refAnchor` when it is under `trackingRefNamespace` and ends `/last`, and `refTrackingInstance` or `refLocalInstance` when it ends in a UUID that round-trips through `uuid.Parse` to the identical canonical string (braced, URN and undashed spellings are refused). Anything else is `refUnknown`, never copied or deleted. Each kind carries two facts: `orphaned`, true for both instance kinds and `refLegacyAnchor`, and `heldByRemote` — the ref names a state the remote held — true for `refTrackingInstance` and `refLegacyAnchor`, never a local ref.

`(*Store).sweepOrphanedRefs(ctx)` (`remotecache_refs.go`) → `refSweepOutcome`: reads `remoteMirrorKeys` and `listRemoteCacheKeys`, and sweeps `splitMirrors`'s `live` mirrors, sorted; mirrors of unconfigured remotes are left to the prune. Every mirror is attempted; each failure is recorded as `mirror <key>: <error>` and the problems are joined with `"; "`. A key-reading or cache-listing failure returns an outcome carrying only that problem.

`sweepMirror(ctx, gitDir)` (`remotecache_refs.go`) for one mirror:
1. `listMirrorRefs(ctx, gitDir)` (`fetched_head.go`: `git for-each-ref --sort=-committerdate --format=%(refname) %(objectname) refs/dolt/`); no orphaned refs → `(0, 0, nil)` with nothing else run.
2. One `git update-ref --stdin` transaction: `create <anchor> <object>` for each remote ref whose anchor is absent, taking the object of its newest (first-listed) orphan that `heldByRemote` — a local ref is never recorded; then `delete <ref> <object>` for every orphaned ref. Any failure aborts the whole transaction, an anchor that appeared since the listing included → `delete %d orphaned ref(s): %w: <output>`.
3. `git gc --prune=now --quiet`. Failure → `git gc after removing %d orphaned ref(s): %w: <output>`, reported with the removed count.
4. `Reclaimed` = `bytesUnder(gitDir)` before step 2 minus after step 3.

Called only from `compactWithinLock`, after its rotation succeeds (`rotateAfterGC`: no remote database is open, because the engine reached none or `reconnect` closed the one it had), under the commit lock — so `SyncCompact` (`lit sync compact`, the backstop's `MaintainIfDue`) and `SyncCompactAndPush` both sweep (`sync.go`).

`refSweepOutcome` is a named type over `remoteCacheCollection`; `Report()` renders through `report("remote-cache ref sweep", "orphaned ref", "orphaned refs")`. `plus(next)` sums `Removed` and `Reclaimed` and joins non-empty problems with `"; "`, so a second run of the mutation body under the GC-contention retry does not replace the first run's account (`remotecache_refs.go`).

Tests (`remotecache_refs_test.go`): `TestSweepCollectsOrphanedInstanceRefsAndKeepsTheNewestTrackingRefAsTheAnchor`; `TestSweepKeepsAnExistingAnchor`; `TestSyncCompactAndPushReportsTheSweep`; `TestSyncCompactSweepsAndReportsItInDetail`; `TestBackgroundReceiveLandsTheClonesAnchor`; `TestSweepMovesAnOlderLitsAnchorToTheAnchor` (a mirror holding `refs/dolt/last-known/<remote>/<ref>` holds only the anchor after the sweep: at the legacy ref's object when it had no anchor, at its own when it had one).

---

### 8. The vendored Dolt driver (`internal/vendor/dolthub-driver`)

#### 8.1 What it is

A vendored copy of `github.com/dolthub/driver/v2` — a `database/sql` driver for an **embedded** Dolt engine (no server process). Package name `embedded` (`driver.go`). Module path is upstream's, `github.com/dolthub/driver/v2` (`go.mod`). Registered under the driver name `"dolt"` in `init()` (`driver.go`).

`go.mod` records the vendored-from baselines, `github.com/dolthub/dolt/go v0.40.5-0.20261206014549-92f19680c734` and `github.com/dolthub/go-mysql-server v0.20.1-0.20261204225830-7d4864597635` (`go.mod`), and mirrors the top-level fork replaces so a standalone build also uses the promptctl forks (`go.mod` replace lines): `github.com/dolthub/dolt/go => github.com/promptctl/dolt/go v0.40.5-0.20261208033047-6e57e8aa4a49` and `github.com/dolthub/go-mysql-server => github.com/promptctl/go-mysql-server v0.20.1-0.20261206064633-0be54331e430`.

#### 8.2 DSN grammar

`ParseDataSource(dataSource)` (`data_source.go`):
- Must start with the literal `file://` (`data_source.go`); otherwise `datasource url '%s' must have a file url scheme` (`data_source.go`).
- Everything after `file://` up to the first `?` is the **directory**; the rest is parsed with `url.ParseQuery` (`data_source.go`).
- Param **names are lower-cased**; values are not (`data_source.go`).
- `ParamIsTrue(name)` (`data_source.go`) is true only when the param exists, has exactly one value, and that value lower-cases to `"true"`.

`ParseDSN(dsn) (Config, error)` (`parse_dsn.go`):
1. `ParseDataSource`.
2. Directory must exist and be a directory: `'%s' does not exist` (`parse_dsn.go`) or `%s: is a file. need to specify a directory` (`parse_dsn.go`).
3. `commitname` required: `datasource %q must include the parameter %q` (`parse_dsn.go`); exactly one value: `param %q must have exactly one value` (`parse_dsn.go`).
4. `commitemail` required, same two messages (`parse_dsn.go`).
5. `database` optional, but if present must have exactly one value (`parse_dsn.go`).
6. `multistatements` and `clientfoundrows` via `ParamIsTrue` (`parse_dsn.go`).
7. The full lower-cased param map is preserved in `Config.Params` (`parse_dsn.go`).

Recognized param names (`driver.go`):
`commitname`, `commitemail`, `database`, `multistatements`, `clientfoundrows`. `driver.go` also names two presence-flag params, `disable_singleton_cache` and `fail_on_journal_lock_timeout`; `ParseDSN` keeps them in `Config.Params`, which the connector never reads (`connector.go`).

Example DSN from the doc comment (`driver.go`):
`file:///User/brian/driver/example/path?commitname=Billy%20Bob&commitemail=bb@gmail.com&database=dbname`

Tests: `parse_dsn_test.go` basics param names are case-insensitive requires commitname and commitemail validates directory exists and is a dir; `data_source_test.go`.

#### 8.3 `Config`

`config.go`. Fields: `DSN`, `Directory` (required), `CommitName`/`CommitEmail` (required — used as Dolt commit metadata), `Database`, `MultiStatements`, `ClientFoundRows`, `Params`, `BackOff backoff.BackOff`, `JournalReadOnly`, `GitCacheBaseFor func(root string) string`, `DisableGitRemoteInfoBranch`, `Version`.

`BackOff` semantics (`config.go`): nil → engine open attempted **once**; non-nil → retries on retryable errors, and **implies** failing fast on a held journal lock (unless `JournalReadOnly`, whose open never contends for the lock). Every open bypasses Dolt's singleton cache, with or without a `BackOff` (`connector.go`). Implementations are stateful; the connector calls `Reset()` before use.

`GitCacheBaseFor` and `DisableGitRemoteInfoBranch` are passed to the forked engine's `engine.SqlEngineConfig` fields of the same names (`connector.go`): the directory a database's git remote caches live in, given the database's root (nil keeps them under the root), and whether every git remote opens with no info branch.

#### 8.4 Connector

`NewConnector(cfg)` (`connector.go`) validates: `config.Directory is required` (`connector.go`), `config.CommitName is required` (`connector.go`), `config.CommitEmail is required` (`connector.go`); defaults `cfg.Version` to `defaultDoltVersion = "0.40.17"` (`connector.go`); re-validates the directory with the same two messages (`connector.go`).

`Connect(ctx)` (`connector.go`): `getOrOpenEngine(ctx)` → `newLocalContext(se, context.Background())` — the session never holds the Connect context → `SetCurrentDatabase(cfg.Database)` when non-empty (`connector.go`) → if `ClientFoundRows`, OR `mysql.CapabilityClientFoundRows` into the session client capabilities (`connector.go`) → returns a `*DoltConn`.

`getOrOpenEngine` (`connector.go`): a single shared engine per connector, guarded by `c.mu` plus an `openCh` channel so concurrent Connects wait on the in-flight open rather than racing. `connector is closed` (`connector.go`) if `Close` already ran; a waiter aborts on `ctx.Done()` returning `ctx.Err()` (`connector.go`). If the open succeeds after `Close`, the engine is immediately closed (`connector.go`).

`Close()` (`connector.go`) sets `closed`, nils the engine and channel, does **not** block on an in-flight open, and closes the engine if one exists.

`openEngineWithRetry` (`connector.go`):
- Dolt user config is a map with `config.UserNameKey → cfg.CommitName` and `config.UserEmailKey → cfg.CommitEmail` (`connector.go`) — **this is the commit author identity the embedded engine stamps**.
- `engine.SqlEngineConfig{IsReadOnly: false, ServerUser: "root", Autocommit: true, GitCacheBaseFor: cfg.GitCacheBaseFor, DisableGitRemoteInfoBranch: cfg.DisableGitRemoteInfoBranch}` (`connector.go`).
- `dbfactory.DisableSingletonCacheParam` on every open, and exactly one journal-lock key: `dbfactory.JournalReadOnlyParam` when `cfg.JournalReadOnly`, else `dbfactory.FailOnJournalLockTimeoutParam` when `cfg.BackOff != nil`, else none (`connector.go`); each sets its `dbfactory` key in `seCfg.DBLoadParams` as a presence flag `struct{}{}` (`connector.go`).
- `fs.WithWorkingDir(cfg.Directory)` (`connector.go`).
- If `BackOff == nil`, one call to `open(ctx)` (`connector.go`).
- Else `BackOff.Reset()`, wrap with `backoff.WithContext(bo, ctx)`, and `backoff.Retry`: a retryable error is returned for retry, anything else is wrapped `backoff.Permanent` (`connector.go`). On failure the **last underlying error** is returned in preference to backoff's own (`connector.go`).

`isRetryableOpenErr(err)` (`retryable_open_err.go`) — exactly one shape: `errors.Is(err, nbs.ErrDatabaseLocked)` (`retryable_open_err.go`). Everything else is permanent.

`openSqlEngine` (`driver.go`):
- Takes `openSem`, a one-slot channel shared by every connector in the process, for the whole open, env load and engine construction both; a waiter whose ctx ends first returns `ctx.Err()` (`driver.go`).
- `LoadMultiEnvFromDir(ctx, cfg, fs, ".", version, seCfg.DBLoadParams)` — passes `"."` because `fs` is already rooted at `dir` — which hands the params to `env.MultiEnvForConfigAndDirectory` as its `dbLoadParams`, so they reach the database loads (`driver.go`).
- `seCfg.EngineVariables = sqle.NewEngineVariables()`, a fresh bundle per attempt; persisted global variables are not loaded from Dolt config (`driver.go`).
- `engine.NewSqlEngine(ctx, mrEnv, seCfg)`; on failure `mrEnv.Close(ctx)` and the error is returned (`driver.go`). A database whose load failed comes back as `CollectDBs`' error, `failed to load database %q: %w`, wrapping the load error (Dolt's engine package, `utils.go`), so a held lock's `nbs.ErrDatabaseLocked` reaches the backoff as an error rather than a panic.

`(*doltDriver).Open(dsn)` (`driver.go`) always returns `dolt SQL driver does not support Open()`; only `OpenConnector` (`driver.go`) works.

#### 8.5 Local modifications, and upstream behavior lit relies on (behavior-affecting)

1. **Telemetry removed outright** — `connector.go`: upstream fired an unconditional goroutine (`emitUsageEvent`) that dialed `eventsapi.dolthub.com` over gRPC on every engine open, gated only by an env var read at package init. The emission path, its env-gated opt-out, its once-per-24h rate-limit file, and every import that served it are **deleted**, not defaulted off.

2. **Process-wide open semaphore** (upstream's) — `driver.go`: `var openSem = make(chan struct{}, 1)` serializes every `openSqlEngine` across connectors, the env load and `engine.NewSqlEngine` both, **even for unrelated database paths**; a waiter returns `ctx.Err()` when its ctx ends first. Queries against already-opened engines are unaffected. Pinned by `open_serialization_test.go` (`TestOpenSemSerializesConcurrentOpens`, `TestOpenSemRespectsContextCancellation`).

3. **`MySQLError` replaces `github.com/go-sql-driver/mysql`'s** ("Patch 3") — `mysql_error.go` is original promptctl work, MIT (`mysql_error.go`), removing an MPL-2.0 SBOM coordinate. Exported fields: `Number uint16` (the protocol's own width) and `Message string`; **no SQL state field**. The unexported `cause` holds the engine error it was translated from, and `Unwrap()` returns it, so `errors.Is` and `errors.As` reach Dolt's own sentinels (`mysql_error.go`). `Error()` renders `"Error " + strconv.FormatUint(uint64(Number),10) + ": " + Message` (`mysql_error.go`), MySQL's conventional form. `translateError` (`errors.go`) is its only producer: `sql.CastSQLError(err)` → `&MySQLError{Number: uint16(vitessErr.Num), Message: vitessErr.Message, cause: err}`; `nil` in, `nil` out. Tests: `errors_test.go`.

4. **Retryable-open plumbing** — `retryable_open_err.go` ("Patch 5": lock contention is the only retry signal), the `JournalReadOnly` `Config` knob ("Patch 2", `config.go`) beside upstream's `BackOff`, and the `DBLoadParams` mapping (`connector.go`). Pinned by `config_load_params_test.go` (`TestConfigDBLoadParamMapping`), a table of four cases over (fail-fast, read-only), each also requiring the cache bypass: `{"no lock param by default", …, false, false}`, `{"backoff fails fast on a held lock", …, true, false}`, `{"read-only alone", …, false, true}`, `{"read-only under a backoff", …, false, true}` (`config_load_params_test.go`). `openconnector_retry_test.go` pins that with `backoff.WithMaxRetries(backoff.NewConstantBackOff(0), 10)` an open failing 3× with `nbs.ErrDatabaseLocked` eventually succeeds and calls ≥ 4 pins that with no BackOff the open is attempted **exactly once** and the error satisfies `errors.Is(err, nbs.ErrDatabaseLocked)` pins that a 150ms `Connect` context bounds the retry (elapsed < 2s).

5. **A failed database load is an open error** (upstream's) — `driver.go` (see §8.4): the load params reach the env loads through `LoadMultiEnvFromDir`, and a load that fails comes back from `engine.NewSqlEngine` as `CollectDBs`' error wrapping it, so the retryable lock error reaches the backoff. Pinned by `lock_contention_test.go` (`TestMultiDBLockContention`: a second open of a parent directory whose subdirectory database is write-locked returns an error instead of panicking).

6. **Relative path passed as `"."`** (upstream's) — `openSqlEngine` passes `"."` rather than `dir` because the connector already rooted the filesystem at `cfg.Directory` (`driver.go`, `connector.go`). Pinned by `relative_path_test.go`, both of which assert that re-applying the directory (`LoadMultiEnvFromDir(..., "data/myapp"...)` / `..., cfg.Directory...`) **fails** because the doubled path does not exist.

7. **A first-row error reaches `Next()`** (upstream's) — `statement.go`: `doltStmt.QueryContext` returns the row iterator without reading ahead, so a non-idempotent iterator's first-row error is what the caller's first `doltRows.Next` returns, translated, never an empty result set (`rows.go`). Pinned by `peek_error_test.go` (`TestDoltRowsNextSurfacesFirstRowError`: the error is returned and the iterator driven exactly once; `TestQueryFirstRowErrorIsNotAnEmptyResult`: through `database/sql`, never `sql.ErrNoRows`).

8. **Test seams left as package vars** (upstream's; production leaves them nil): `newLocalContextForConnector` (`connector.go`) and `openSqlEngineForConnector` (`driver.go`).

9. **`newResult` error precedence** (upstream's) — `result.go`: the iteration error wins over a `Close` failure; a close failure is only reported when iteration succeeded.

10. **No caller's cancellation outlives its call** ("Patch 4") — `connector.go`, `conn.go`: `Connect` builds the session with `newLocalContext(se, context.Background())`, never on the Connect context. Each statement runs on a per-query context derived from its caller's ctx (`DoltConn.beginQuery`: `gmsCtx.WithContext(ctx)` with a fresh PID from `globalQueryPid`, registered with the process list); `doltStmt` and `doltMultiStmt` implement `ExecContext`/`QueryContext`, and their context-free `Exec`/`Query` return `Exec called on doltStmt; use ExecContext` (and the `Query`/`doltMultiStmt` counterparts). Arguments bind by name, a named argument under its own name and a positional one as `v<ordinal>` (`namedArgsToBindings`, `statement.go`). `BeginTx` runs `begin` on its ctx; `Commit`/`Rollback` run on the session's own context. Every query's iterator is closed on its query context detached from cancellation (`callbackOnCloseIter.Close`, `context.WithoutCancel`), so an autocommit statement, which commits inside that close, either completes or is cancelled in its work with nothing written. Pinned by the driver's `cancellation_test.go` (a statement cut at any point of its run lands nothing and leaves no transaction on the session), which CI's `Test vendored driver` step runs, lit's `internal/store` `TestStoreOutlivesTheContextItWasOpenedUnder` and `internal/cli` `TestMirrorPushHoldsNothingOnTheLiveStore`.

11. **The fork's git-remote knobs reachable from `Config`** ("Patch 6") — `config.go`, `connector.go`: `GitCacheBaseFor` and `DisableGitRemoteInfoBranch` (§8.3). Pinned by `config_load_params_test.go` (`TestConfigGitRemoteKnobsReachTheEngine`).

#### 8.6 Query, statement, and rows behavior

`DoltConn.Prepare(query)` (`conn.go`) picks multi- vs single-statement from `cfg.MultiStatements` (single when `cfg` is nil) and runs nothing; `PrepareContext` is `Prepare`. Each query's run (`queryWithBindings`, `conn.go`) opens its per-query context (`beginQuery`, which first ends any query still active on the connection), sets its query time to `time.Now()`, and runs `QueryWithBindings`; the iterator it returns ends the query in the process list when closed.

`prepareMultiStatement` (`conn.go`) splits with `gms.NewMysqlParser()`'s `Parse(ctx, remainder, true)` loop, **skipping** `sqlparser.ErrEmpty` statements (`conn.go`), and wraps every error with `translateError`.

`DoltConn.Close()` (`conn.go`) returns `nil`: it ends the active query, if any, and removes the connection from the process list; the engine belongs to the connector. `Ping` runs `select 1` and reports any failure as `driver.ErrBadConn`; `IsValid` is false and `ResetSession` returns `driver.ErrBadConn`, so a session is never reused (`conn.go`).

`DoltConn.Begin()` (`conn.go`) delegates to `BeginTx` on the session's context with `LevelSerializable`, `ReadOnly: false`. `BeginTx` (`conn.go`) accepts **only** `LevelSerializable` or `LevelDefault`; anything else returns `isolation level not supported '%d'` (`conn.go`). It then runs the literal SQL `begin` (`conn.go`). Pinned by `smoke_test.go`.

`doltTx.Commit()` runs `commit` (`transaction.go`); `Rollback()` runs `rollback` (`transaction.go`); both on the session's context, and both translate a close error.

`doltStmt` (`statement.go`): `Close()` returns nil (`statement.go`); `NumInput()` returns `-1` (`statement.go`).

`namedArgsToBindings(args)` (`statement.go`): no args → no bindings; a named arg binds under its name, a positional one as `v<ordinal>` (`v1`, `v2`, …), each via `sqltypes.BuildBindVariable` → `BindVariableToValue` → `sqlparser.ExprFromValue`.

`doltStmt.ExecContext` (`statement.go`) runs the query and drains the iterator through `newResult`. `newResult` (`result.go`) sums `types.OkResult.RowsAffected` into `affected` and takes the **last** `InsertID` into `last` (`result.go`). `LastInsertId`/`RowsAffected` return those with a nil error (`result.go`).

`doltStmt.QueryContext` (`statement.go`) returns a `doltRows` over the iterator, schema and per-query context, without reading a row. `doltRows.Close` (`rows.go`) drains a statement that yields no result set before closing it, because DML and DDL run as their iterator is read.

`isQueryResultSet(sch)` (`statement.go`): true when the schema is non-nil and is not the OK-result schema (`types.IsOkResultSchema`).

`doltRows.Next` (`rows.go`) type conversions, in order (`rows.go`): a value with `ValueContext(context.Context)` → that, on the per-query context (error → `error processing column %d: %w`); `driver.Valuer` → `v.Value()` (error → `error processing column %d: %w`); `types.GeometryValue` → `Serialize()`; schema column of `gms.EnumType` → `Convert` then `At(int(v.(uint16)))`, with errors `could not convert to expected enum type for column %d: %w` and `not a valid enum index for column %d: %v`; schema column of `gms.SetType` → `Convert` then `BitsToString(v.(uint64))`, errors `could not convert to expected set type for column %d: %w` and `could not convert value to set string for column %d: %w`; otherwise the raw value. A column-count mismatch returns `mismatch between expected column count and actual column count` (`rows.go`).

`doltMultiRows` (`rows.go`) implements `driver.RowsNextResultSet`: `HasNextResultSet()` is `(currentIdx+1) < len(rowSets)` (`rows.go`); `NextResultSet()` closes the current set and advances past non-result-set statements, returning `io.EOF` when exhausted (`rows.go`).

`doltMultiStmt.ExecContext` (`statement.go`) stops at the first error and otherwise returns the **last** result (`statement.go`). `doltMultiStmt.QueryContext` (`statement.go`) builds lazy producers and advances to the first statement that actually yields a result set, closing each one before it (`statement.go`).

#### 8.7 Standalone query splitter

`query_splitter.go` provides `QuerySplitter` (`query_splitter.go`) with `Next()` (`query_splitter.go`, returns `io.EOF` when exhausted, trims whitespace) and `HasMore()` (`query_splitter.go`). `parseNext` (`query_splitter.go`) splits on `;` while tracking a `RuneStack` of open delimiters `(`, `"`, `'`, `` ` `` (`query_splitter.go`): inside a quote, the matching close pops **unless** preceded by a literal backslash (`query_splitter.go`); inside `(`, a `)` pops and any open rune pushes (`query_splitter.go`). Unterminated input returns the whole remaining length (`query_splitter.go`). Pinned by `query_splitter_test.go`. Note: `DoltConn.prepareMultiStatement` uses the gms parser (`conn.go`), not this splitter.

#### 8.8 Suppression of Dolt's human output (lit-side)

`internal/store/dolt_output.go` — a package `init()` sets `doltcli.CliOut = io.Discard`. Rationale stated at `dolt_output.go`: the embedded engine's "N of M chunks complete" redraw (with cursor-control escapes) that `DOLT_CLONE` and `DOLT_FETCH` emit during `init adopt` and `sync pull/fetch` defaults to `os.Stdout`, which is lit's parseable result channel. It is **suppressed**, not relocated to stderr, because lit already owns a single progress voice (`progressf` in `internal/cli/progress.go`). Dolt's error channel `cli.CliErr` is **left untouched** (`dolt_output.go`). Tests: `internal/store/dolt_output_test.go`.

#### 8.9 Column encoding (lit-side)

`internal/store/dolt_column_encoding.go` — a package `init()` sets `typeinfo.UseAdaptiveEncoding = false`, so every TEXT, BLOB and JSON column a store creates is address-encoded. Rationale stated at `dolt_column_encoding.go`: Dolt creates those columns adaptive-encoded by default, a table schema holding one carries a marker that every Dolt older than that default refuses (`table has unknown fields`), and every released lit up to v0.29.0 embeds such a Dolt while checkouts on different lit versions share one remote. Columns already adaptive-encoded keep reading as they are; the switch governs only the columns lit creates. Test: `TestNoColumnAStoreCreatesIsAdaptiveEncoded` (`dolt_column_encoding_test.go`) opens a migrated store's database at rest and fails on any adaptive-encoded column in any table, and on a store that holds no address-encoded string column for the check to read.

---

### 9. The storage contract assertions (`internal/store/contract.go`)

`contract.go` — compile-time assertions that make the contract a constraint on the engine:

```go
var (
    _ storage.Store = (*Store)(nil)

    _ storage.Syncer         = (*Store)(nil)
    _ storage.Reconciler     = (*Store)(nil)
    _ storage.Checkpointer   = (*Store)(nil)
    _ storage.Repairer       = (*Store)(nil)
    _ storage.SchemaMigrator = (*Store)(nil)
    _ storage.Importer       = (*Store)(nil)
    _ storage.RawExecutor    = (*Store)(nil)
)
```

Dolt offers all seven capabilities; `storage.Offered` reads this set back at runtime (`contract.go`). The package exports **no** storage vocabulary aliases — this engine's files spell those types `storage.X`, so the engine is reached through the contract or not at all (`contract.go`). What remains exported beyond the `Store` methods is Dolt-era workspace machinery addressed by **filesystem path** rather than engine handle: the workspace and commit flocks, the mirror beacons, bootstrap and remote adoption, snapshot naming, and lifeboat recovery (`contract.go`).


---

