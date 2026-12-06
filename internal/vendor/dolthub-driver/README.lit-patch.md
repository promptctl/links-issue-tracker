# Vendored, patched copy of github.com/dolthub/driver/v2

This directory is a full copy of `github.com/dolthub/driver/v2` whose baseline
is **278c39ebc005's code with dolthub/driver#891's requires**: every file but
`go.mod`/`go.sum` comes from upstream commit `278c39ebc005` (driver `main`), and
the baseline `require` lines are #891's (dolt
`v0.40.5-0.20261206014549-92f19680c734`, go-mysql-server
`v0.20.1-0.20261204225830-7d4864597635`). The top-level `go.mod` requires
`github.com/dolthub/driver/v2 v2.4.2-0.20261202085344-278c39ebc005` and
replaces it with this directory. It is a normal, independent Go module (own
`go.mod`/`go.sum`, upstream's module path) that lives in this repo so the
patches travel with the PRs that need them.

This module's `go.mod` also mirrors the top-level `go.mod`'s fork replaces
(promptctl/dolt, promptctl/go-mysql-server) so a standalone build resolves the
forks lit ships; `tools/licenses` `TestVendoredDriverMirrorsForkReplaces`
checks the mirror and its `go.sum` lines.

## Patches

This copy carries **six** patches. Everything else is upstream's, byte for
byte, except the files the patches below add, change or delete, and upstream's
`.github/` (its release workflow), which is not copied.

### Patch 1 — telemetry removal (`connector.go`, `driver.go`)

Upstream's `openSqlEngine` fires a goroutine (`emitUsageEvent`) on every
embedded-engine open that dials `eventsapi.dolthub.com` over gRPC to report
anonymous usage. Its opt-out is an env var (`DOLT_METRICS_DISABLED`) read once
in a package-level `init()`, which by Go's initialization order runs before any
importing package can set it, so an embedding process can opt out only from the
OS environment before it starts, which lit cannot assume of every invocation.

lit has no product reason to report usage to a third party, so the emission
path is deleted: the goroutine and its call site, the env-var opt-out, the
once-per-24h rate-limit file, and every import that served only them. Search
`connector.go` for `[LAW:effects-at-boundaries]`. Upstream's `TestMain`
in `smoke_test.go`, which only set the opt-out flag, is deleted with it.

### Patch 2 — journal read-only opens (`config.go`, `connector.go`)

`Config.JournalReadOnly` maps to the fork's `dbfactory.JournalReadOnlyParam`
(promptctl/dolt `FORKS.md`): open read-only without trying the exclusive
journal manifest lock, and write nothing. The journal lock param is exactly one
of dbfactory's: `JournalReadOnlyParam` when `JournalReadOnly` is set, otherwise
`FailOnJournalLockTimeoutParam` under a `BackOff` (upstream's rule), otherwise
none. A read-only open never contends for the lock, so a `BackOff` beside it
has nothing to retry. `config_load_params_test.go`
`TestConfigDBLoadParamMapping` pins the mapping.

The params reach the database loads through upstream's plumbing:
`openSqlEngine` passes `seCfg.DBLoadParams` to `LoadMultiEnvFromDir`, which
hands them to `env.MultiEnvForConfigAndDirectory` as its `dbLoadParams`; dolt
sets them on the root env before loading it and clones them into every
subdirectory env it creates. A load that fails (a held lock under fail-fast)
comes back from `engine.NewSqlEngine` as `CollectDBs`' error, wrapping the
load error, so `nbs.ErrDatabaseLocked` reaches the connector's retry.

### Patch 3 — own the error type; drop go-sql-driver/mysql (`errors.go`, `mysql_error.go`, `errors_test.go`, `smoke_test.go`, `gorm_test.go` deleted)

Upstream's `translateError` builds a `github.com/go-sql-driver/mysql`
`*MySQLError`, and lit's `internal/store` reads MySQL error 1146 ("table doesn't
exist") off it (`isMissingTableError`). That would make an **MPL-2.0** module a
permanent row in lit's SBOM to carry two fields across a boundary between two
modules lit owns on both ends.

`mysql_error.go` defines this driver's own `MySQLError` — a server error code
and a message, the two fields the MySQL protocol's ERR packet gives a client a
reason to branch on — and keeps the engine error it was translated from, which
`Unwrap` returns. The engine runs in-process, so that error still carries
Dolt's sentinels, and lit decides Dolt's verdicts (a stale lease, a refused
push, unrelated histories) with `errors.Is` on it, never on the message. It was
written from the protocol and from those call sites, **not** from
go-sql-driver's source, per `design-docs/clean-room-reimplementation.md`. It
carries no SQL state, because nothing here produces one and nothing in lit
reads one.

`Error()` renders `Error <code>: <message>`, the form `smoke_test.go`'s
assertions (e.g. `"Error 1146: table not found: doesnotexist"`) pin;
`errors_test.go` pins the rendering and the kept engine chain.

Two test-only removals keep go-sql-driver/mysql out of `go.mod`:

- **`smoke_test.go`** loses upstream's MySQL-comparison mode
  (`runTestsAgainstMySQL`, `mysqlDsn`, the `if !runTestsAgainstMySQL { … } else
  { … }` sites, the `t.SkipNow()` guards, and the connection swap to
  `sql.Open("mysql", …)`). Enabling it means editing the source and running a
  MySQL server this repo never provisions. Every test remains and runs against
  the Dolt driver. [LAW:dataflow-not-control-flow]
- **`gorm_test.go` is deleted.** It is the sole path to the MPL-2.0 coordinate
  (`driver.test → gorm.io/driver/mysql → go-sql-driver/mysql`) and tests GORM
  compatibility, which lit does not use.

### Patch 4 — no caller's cancellation outlives its call (`connector.go`, `conn.go`)

`database/sql` hands `Connect` the context of whichever call first needed a
connection, and `driver.Connector` documents that context as serving the dial
alone, never to be stored. Upstream builds the connection's session on it
(`newLocalContext(se, ctx)`), and a transaction's `Commit` and `Rollback` run
on the session's context, so once that first caller is cancelled they fail with
`context canceled`; lit's store holds one connection for its whole life. The
patch builds the session on `context.Background()` (`Connector.Connect`).

Upstream runs each statement on its caller's context (`DoltConn.beginQuery`
derives the query context from it), and closes the statement's iterator on that
same context. An autocommit statement commits its implicit transaction inside
that close, and go-mysql-server leaves the transaction on the session when the
commit fails, so a close on a cancelled caller's context would report the
cancellation for a statement whose writes the next statement then commits. The
patch closes every query's iterator on the query context detached from its
cancellation (`callbackOnCloseIter.Close`), so a cancellation lands either in
the work, which writes nothing, or after it, and the statement completes.

`cancellation_test.go` `TestCancelledStatementLandsNothing` cuts a statement at
every Done call of its run, close included, through the caller's own ctx; it
fails if the close inherits the cancellation (a transaction is left on the
session) or if the query context is not derived from the caller's ctx (no cut
lands in the row loop). lit's `internal/store`
`TestStoreOutlivesTheContextItWasOpenedUnder` fails if the session holds the
Connect context.

### Patch 5 — retry only lock contention (`retryable_open_err.go`)

Upstream's `isRetryableOpenErr` retries an open on `nbs.ErrDatabaseLocked` and
also on `os.ErrDeadlineExceeded`. Dolt reports a held `LOCK` only as
`nbs.ErrDatabaseLocked`, so the second case retries an error with no holder
behind it. lit's BackOff (`holdWait`) prints "still waiting for ... held by
..." on the strength of being called, so a non-contention retry would narrate a
wait on a holder that does not exist. Lock contention is the only retry signal;
every other open error surfaces on the first attempt.
`openconnector_retry_test.go` `TestOpenConnectorRetriesOnlyLockContention` pins
it.

### Patch 6 — the fork's git-remote knobs (`config.go`, `connector.go`)

`Config.GitCacheBaseFor` and `Config.DisableGitRemoteInfoBranch` are passed to
the forked engine's `engine.SqlEngineConfig` fields of the same names
(promptctl/dolt adds both): where a database's git remote caches live, given
its root, and whether git remotes open with no info branch.
`config_load_params_test.go` `TestConfigGitRemoteKnobsReachTheEngine` pins it.

## Upstream behavior lit relies on

These need no patch at this baseline; the named test fails if a refresh loses
one.

- **First-row query errors reach `Next()`.** `doltStmt.QueryContext` returns
  the row iterator untouched, so a query whose first row fails reports that
  failure on the caller's first `Next()`, never an empty result or a later
  row. `peek_error_test.go`: `TestDoltRowsNextSurfacesFirstRowError`, and
  `TestQueryFirstRowErrorIsNotAnEmptyResult` through `database/sql`, whose
  second row succeeds.
- **Engine construction is serialized.** Constructing an engine writes
  process-global state in the dolt stack (go-mysql-server's status-variable
  table, the binlog-consumer singleton). `openSqlEngine` holds `openSem` across
  the env load and `engine.NewSqlEngine`. `open_serialization_test.go`
  `TestOpenSemSerializesConcurrentOpens`; end to end, lit's parallelized
  `internal/store` suite under `go test -short -race`.
- **Every open bypasses the singleton cache**, so closing a connector releases
  the journal manifest lock. `TestConfigDBLoadParamMapping` asserts
  `DisableSingletonCacheParam` on every open.
- **A failed database load is an open error, not a panic.**
  `lock_contention_test.go` `TestMultiDBLockContention`.

## Refreshing this copy

When moving to a new upstream baseline:

1. In a clone of `github.com/dolthub/driver`, check out the new commit and
   diff it against the current baseline (`278c39ebc005`) to see what upstream
   changed. If the baseline `go.mod` comes from an open upstream PR (as #891
   here), take that PR's `go.mod`/`go.sum`.
2. Replace every file in this directory with the new upstream's (not
   `.github/`), keeping this README and the lit-only files
   (`mysql_error.go`, `cancellation_test.go`, `config_load_params_test.go`,
   `peek_error_test.go`).
3. Re-apply the six patches against the new code:
   - Patch 1: delete `emitUsageEvent`, its supporting machinery and imports in
     `connector.go`, its call in `driver.go`, and `smoke_test.go`'s `TestMain`.
   - Patch 2: re-add `Config.JournalReadOnly` and its case in
     `openEngineWithRetry`'s lock-param switch. Confirm the params still reach
     the env loads before they load (`LoadMultiEnvFromDir`'s `dbLoadParams`).
   - Patch 3: point `translateError` at this module's `*MySQLError`, re-drop
     the go-sql-driver/mysql references from `errors_test.go` and
     `smoke_test.go` (including `runTestsAgainstMySQL`), and delete
     `gorm_test.go`. Confirm with `go mod tidy && grep -rn "go-sql-driver"
     --include="*.go" --include=go.mod .` returning no import or requirement.
   - Patch 4: build the session on `context.Background()` in
     `Connector.Connect`, and close each query's iterator on its context
     detached from cancellation in `callbackOnCloseIter.Close`. If upstream's
     query-context plumbing moves, keep `cancellation_test.go`'s
     `countingProcessList` wrapping whatever derives the query context.
   - Patch 5: reduce `isRetryableOpenErr` to
     `errors.Is(err, nbs.ErrDatabaseLocked)`.
   - Patch 6: pass `GitCacheBaseFor` and `DisableGitRemoteInfoBranch` from
     `Config` into `seCfg`.
4. Set this `go.mod`'s baseline requires, keep its `go` line at the root's, and
   mirror the root's fork replaces exactly; then `go mod tidy` (with
   `GOFLAGS=-mod=mod GOPROXY=direct` for the promptctl modules if the proxy
   lacks them). A driver-local replace belongs here only while `go mod tidy`
   needs it.
5. Run `go vet ./... && go test -p 2 ./...` here, and `go test -race -p 2
   -run 'Open|Concurren|Serial' ./...`. Each test named above must pass; one
   named under "Upstream behavior lit relies on" that fails means that
   behavior needs a patch again.
6. Update the root `go.mod`'s `github.com/dolthub/driver/v2` require to the
   new upstream pseudo-version.
