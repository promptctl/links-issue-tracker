# `lit` CLI — Issue-Facing Command Behavioral Inventory

Derived exclusively from Go source under `/Users/bmf/code/links-issue-tracker`.
Every claim carries a `file:line` citation. Paths are relative to the repo root.

Out of scope (covered elsewhere): `init`, `sync*`, `doctor`, `upgrade`, `downgrade`,
`backup`, `snapshots`, `stores`, `lifeboat`, `hooks`, `quickstart*`, managed sections,
`version`, build status, `claims*` internals, `workflows*`, workflow events, owner
notify, agents-internal, automation trace, detach. Where an in-scope command *calls
into* one of those, the call and its observable effect are recorded here.

---

## PART 1 — SHARED PLUMBING

### 1.1 Entry point and global argument handling

- `Run(ctx, inv)` is the package entry (`internal/cli/cli.go`); `inv` is the `Invocation` (directory, args, environment, stdin, stdout, stderr, worker launcher) (`internal/cli/invocation.go`).
  It first refuses an `Invocation` whose `Stdin`, `Stdout` or `Stderr` is nil, before opening its event, with an error naming that stream. It then refuses one whose `Env` is the zero `Env` (`Env.IsZero`), the one a literal that leaves `Env` out holds, with `the invocation was given no environment`, one whose `Workers` is nil with `the invocation was given no worker launcher`, and one whose `Env` carries no run facts (`Env.Facts().IsZero()`, a `runfacts.Facts` only `runfacts.Of` or `runfacts.Parse` builds) with `the invocation was given no run facts`; then it runs `parseGlobalArgs` (`cli.go`), then builds the cobra root
  (`cli.go`), sets args/out/err, sets `SilenceErrors = true` and
  `SilenceUsage = true` (`cli.go`), and executes.
- `pflag.ErrHelp` and the internal `errHelpHandled` sentinel are swallowed and
  converted to a nil return, i.e. exit 0 (`cli.go`; sentinel defined at
  `cli.go`).
- `parseGlobalArgs` (`cli.go`) scans the flag-shaped args before the first
  positional: a literal `--` among them is consumed and scanning stops
  (`cli.go`); a `--output` or `--output=<x>` among them returns
  `unsupportedOutputFlagError()` (`cli.go`); the first token that is not
  flag-shaped stops the scan. Effect: the removed `--output` flag is rejected in
  *global* position before any command runs.
- `unsupportedOutputFlagError()` returns
  `UnsupportedError{Message: "--output is no longer supported; omit it for text output"}`
  (`cli.go`).

### 1.2 Root command

- `Use: "lit"`, `Long: "Agent-native issue tracker"`, `Args: cobra.ArbitraryArgs`,
  `DisableFlagParsing: true` (`cli.go`). The root's RunE parses its own argv
  against its flag set (only `-h/--help`, which the root declares itself so it
  exists before cobra routes) with interspersing off, so flags count as the root's
  only up to the first positional (`cli.go`).
- A positional reaching the root → `UnknownCommandError{Command: <first positional>}`
  (`cli.go`), whether or not a help flag stands before or after it:
  `lit bogus --help`, `lit -h bogus` and `lit bogus --nosuchflag` all refuse
  `bogus`, exit 3.
- A help flag with no positional prints cobra's root `Help()` (`cli.go`).
- Bare `lit` with no args: resolves the workspace from cwd (`cli.go`). If the
  error is `OutsideWorkspaceError` it prints cobra's `Help()` (`cli.go`);
  any other error is returned (`cli.go`); otherwise it renders and prints
  the quickstart guidance — byte-identical to `lit quickstart` (`cli.go`).
- Cobra's default `completion` command is disabled (`cli.go`); cobra's built-in
  `help` command remains.
- Root flag errors are wrapped as `UsageError` so an unknown global flag exits
  `ExitUsage`: the root's own parse does this in RunE, and `SetFlagErrorFunc`
  does it for cobra's `help` command, the one command cobra still parses
  (`cli.go`).

### 1.3 Command registry

- The whole command tree is a table: `commandSpecs(ctx, stdout, stderr) []CommandSpec`
  (`register.go`). Each `CommandSpec` carries `Name`, `Summary`, `Long`,
  `GroupID`, `Run`, `Subcommands`, `Hidden` (`register.go`).
- `applyRegistry` adds every group then every command (`register.go`).
- `buildPassthroughCommand` (`register.go`) creates each cobra command with
  `DisableFlagParsing: true` and `Args: cobra.ArbitraryArgs`. **Consequence:** cobra
  does not parse any per-command flags; each handler parses its own argv slice.
  `CommandSpec` carries no `Long`: because cobra parses no flags here, it cannot
  render a command's page either, so `lit help <cmd>` is rewritten in argv to
  `lit <cmd> --help` (`rewriteHelpCommand`, `cli.go`) and the leaf renders both the
  description and the real flag table. Descriptions are embedded under
  `internal/cli/helptext/`; `init`'s is `helptext/init.txt`, `update`'s is
  `helptext/update.txt`.
- Help groups, in order (`register.go`):
  `bootstrap` "Human Bootstrap", `operations` "Agent Operations",
  `structure` "Dependencies & Structure", `data` "Sync & Data",
  `maintenance` "Setup & Maintenance", `retention` "Issue Retention",
  `guidance` "Guidance & Tooling".

### 1.4 Wrappers: how a handler gets a store

- `r.appCmd(access, fn)` → `runWithApp` with a fixed access mode
  (`register.go`); `r.appCmdDynamic` computes the mode from argv
  (`register.go`).
- `r.wsCmd(fn)` → `acquireFromWD` (workspace metadata only, no store)
  (`register.go`).
- `r.familyCmd(family)` resolves `args[0]` against the family table *before*
  opening anything, then parses the row's leaf and opens the app in the row's
  access mode (`register.go`).
- `r.wsFamilyCmd(family)` same, but workspace-mode (`register.go`).
- `r.transitionCmd(spec)` → `transitionLeaf(spec)` under `app.AccessWrite`
  (`register.go`).
- `runWithApp` (`cli.go`):
  - The invocation's directory (`WorkingDir.Path`); an unreadable one → `fmt.Errorf("get cwd: %w", err)` (`cli.go`).
  - `app.Open` failing with `workspace.ErrNotGitRepo` →
    `OutsideWorkspaceError{Message: "links requires running inside a git repository/worktree"}`
    (`cli.go`).
  - The handler runs with a deferred `ap.Close()` (`cli.go`).
  - **After a successful write command** (`accessMode == app.AccessWrite`), the
    mutation sync-staleness warning is printed at this one seam
    (`cli.go`, `printMutationSyncStalenessWarning` at
    `sync_staleness.go`).
  - Then `maybeAutoSyncAfterCommand(ctx, accessMode, ws)` runs (`cli.go`).
  - Both only run when the command returned nil (`cli.go`).
- `acquireFromWD` / `resolveWorkspace` (`register.go`, `cli.go`):
  same `OutsideWorkspaceError` translation (`cli.go`).

### 1.5 Family dispatch (`commandFamily[P]`)

- `resolve(args)` (`register.go`): with **zero args**, or an args[0] that
  matches no row, it returns `UsageError{Message: f.usage}` (exit 2). A help
  flag at args[0] returns the family's `help()`: `HelpRequestedError{Usage:
  f.usage, Detail: f.detail}`, the family's `detail` (text embedded under
  `internal/cli/helptext/`) printed above its usage line. Matching is exact
  string equality; no trimming. A matched row carrying `retired` returns that
  `RetiredCommandError` before its `nestedHelp` check and before its payload
  is read, in a family of any row type. A row whose `nestedHelp` is set — the
  nested family's own `help()` — answers `<family> <row> --help` with it
  (`register.go`).
- `subcommandSpecs()` projects every row with `Hidden` and `Retired` stated;
  a retired row is `Hidden` (`register.go`). `visibleSubcommands(subs)` drops
  `Hidden` rows at every depth for the completion projection (`completion.go`).
- `nestUnder(subs, name, children)` panics if `name` is absent
  (`register.go`).

### 1.6 Per-command flag parsing (`cobraFlagSet`)

- `newCobraFlagSet(use)` builds a throwaway cobra command that declares its own
  `-h`/`--help` bool flag, with all output discarded (`flagset.go`).
- Registration helpers: `String`, `Bool`, `Int` (`cli.go`), `StringArray`
  (repeatable, never comma-split — `cli.go`), `StringOptional`
  (`--flag` with no value takes `defaultIfPresent`, absent takes
  `defaultIfAbsent` — `cli.go`).
- `parseFlagSet(fs, args, stdout)` (`flagset.go`) is the single parse boundary:
  - A `--help` or `-h` that parses as true prints `"Usage of <use>:\n"`
    followed by `PrintDefaults()` **to stdout** and returns `errHelpHandled`
    → exit 0 (`flagset.go`); `--help=false` and `-h=false` are no request.
  - A `*pflag.NotExistError` whose parsed name the leaf declared retired with
    `fs.Retire` (from `--name` or `--name=<x>`; not `--namex`, and not `-name`,
    which pflag reads as a shorthand group) → `UnsupportedError` carrying that
    leaf's sentence → exit 3 (`flagset.go`). `registerActor` retires `assignee`
    with ``"--assignee does not name who is acting here; name yourself with --by <name> (CLAUDE_CODE_SESSION_ID wins when set), or change a ticket's assignee with `lit update <id> --assignee <name>`"`` (`cli.go`), inert on a leaf that registers its own
    `--assignee`; `next` retires `continue` (`next.go`) →
    ``UnsupportedError{Message: "--continue is retired; claim routing already serves your checkout's lanes first in `lit next` — run `lit next` with no flag"}``
    → exit 3 (`flagset.go`).
  - Every other parse error — unknown flag, missing value, invalid value, bad
    syntax — → `UsageError{Message: err.Error()}` → exit 2 (`flagset.go`).
    A leaf-position `--output` is an ordinary unknown flag here; only
    `parseGlobalArgs` maps `--output` to `UnsupportedError`.

### 1.7 Positional/flag splitting (`splitArgs`)

`splitArgs(args []string, positionalCount int, fs *cobraFlagSet)`
(`flagset.go`):
- Any token starting with `-` goes to the flag slice; it consumes the *next*
  token as its value only when the flag set says that flag takes one —
  `flagTakesValue` (`flagset.go`) resolves the token against the command's
  flags and applies `takesValue` (`flagset.go`), which is pflag's own rule:
  an empty `NoOptDefVal` means the flag consumes the following token whatever
  that token looks like.
- A `--` terminator ends flag scanning: every token after it is a positional
  whatever it looks like, up to `positionalCount`; tokens past that ceiling stay
  in the flag stream and are refused as surplus.
- The first `positionalCount` non-flag tokens become positionals; any extra
  non-flag tokens are appended to the **flag** slice, where
  `refuseSurplusPositionals` (`register.go`) refuses them.

### 1.8 Exit-code taxonomy

Constants (`exit.go`):

| Name | Value |
|---|---|
| `ExitOK` | 0 |
| `ExitGeneric` | 1 |
| `ExitUsage` | 2 |
| `ExitValidation` | 3 |
| `ExitNotFound` | 4 |
| `ExitConflict` | 5 |
| `ExitNoWork` | 6 |
| `ExitCorruption` | 7 |

`ExitCode(err)` is `ExitOK` for a nil error and otherwise the code carried by
the reason `commandErrorReason(err)` returns (`exit.go`), so an error's code is
decided by the classification order in §1.9. Each `commandReason` is declared
with its code (`error_output.go`):
- 1: `batch_landed_then_failed`, `bulk_partial_failure`, `command_failed`, `migration_failed`, `remote_unreachable`, `transient_gc_contention`, `workspace_busy`, `workspace_write_blocked`
- 2: `usage_error`
- 3: `migration_partially_applied`, `migration_quarantined`, `outside_git_workspace`, `purge_unconfirmed`, `retired_command`, `schema_shape_refused`, `stored_prefix_refused`, `takeover_unconfirmed`, `template_shape_refused`, `unknown_command`, `unsupported_flag`, `validation_refused`, `workspace_not_initialized`, `workspace_schema_ahead`
- 4: `entity_not_found`, `version_not_found`
- 5: `merge_conflict`, `owner_approval_required`, `restore_would_overwrite`, `sync_divergence`
- 6: `no_ready_work`, `scope_exhausted`, `scope_narrowed`, `state_already_holds`
- 7: `corruption_detected`, `parent_cycle`, `store_root_missing`

Error types defined in `errors.go`: `RestoreOverwriteError`, `MergeConflictError`,
`CorruptionError{Message string; Cause error}` — `Error()` is `Message`,
`Unwrap()` is `Cause`, the typed fault behind the failure when the check named
one (`doctor.go` sets a `storage.ParentCycleError`), `UsageError`,
`UnknownCommandError` — message `unknown command "<x>"`,
`UnsupportedError` with a single `Message`
field, `RetiredCommandError` — message
`the "<cmd>" command has been retired; <replacement>`,
`OutsideWorkspaceError`. `BulkError` in
`bulk.go`. Value refusals use `model.ValidationError`, defined beside the
rules in `internal/model/validation.go`.

### 1.9 Error output convention

`WriteCommandError(stderr, err)` (`error_output.go`) — called from
`cmd/lit/main.go` as the process exit path:
- Line 1: `%v\n` (`err.Error()`, which may itself span lines). The exit code
  is the process's exit status; the reason is recorded on the invocation
  event (`invocationEnd`, `invocation_event.go`), not printed.
- Then, only when non-empty: `remediation: %s\n`.

`commandErrorReason(err)` maps type → reason string (`error_output.go`). Its
first check is a `*store.SchemaConvergenceError` anywhere in the tree, read
off the failed step's act: `ActRestoreSnapshot` →
`migration_partially_applied`; `ActEscalate` → `schema_shape_refused`;
`ActClearCause` → the checks below over the whole error, with
`migration_failed` in place of `command_failed` when none matches
(`typedErrorReason(err, unnamed)`). Every other check runs in
this order and the first match wins, so an error that wraps several of these
types gets the reason of the earliest one:
1. `*storage.LandedBatchError` → `batch_landed_then_failed`
2. `storage.NotFoundError` → `entity_not_found`
3. `storage.VersionNotFoundError` and `storage.PlanDigestNotFoundError` → `version_not_found`
4. `MergeConflictError` → `merge_conflict`
5. `RestoreOverwriteError` → `restore_would_overwrite`
6. `model.SchemaAhead` (`*store.UnsupportedSchemaVersionError`, `*store.DowngradeSpanUnsupportedError`, `*store.RemoteSchemaAheadError`, which a remote-schema-ahead `SyncFailureError` unwraps to) → `workspace_schema_ahead`
7. `SyncFailureError` → `sync_divergence`
8. `store.RemoteUnreachableError` → `remote_unreachable`
9. `ownerApprovalRefusalError` → `owner_approval_required`
10. `storage.ParentCycleError` → `parent_cycle` (also reached through a `CorruptionError` whose `Cause` is one)
11. `nbs.ErrManifestRootNotHeld` (matched with `errors.Is`) → `store_root_missing`
12. `CorruptionError` → `corruption_detected`
13. `UnknownCommandError` → `unknown_command`
14. `RetiredCommandError` → `retired_command`
15. `UsageError` → `usage_error`
16. any error implementing `model.Refusal` → `validation_refused`
17. `templateShapeError` → `template_shape_refused`
18. `model.StateRequestError` → `state_already_holds` when its `Satisfied()`
    is true (for `ContainerActionError`: the epic has at least one child, its
    derived state already equals the requested one, and no child remains
    unfinished; for `RetentionError`: the `Retain` cell says so), otherwise
    `validation_refused`
19. `Exhausted` → `scope_exhausted`
20. `Narrowed` → `scope_narrowed`
21. `NoWork` → `no_ready_work`
22. `UnsupportedError` → `unsupported_flag`
23. `takeoverUnconfirmedError` → `takeover_unconfirmed`
24. `purgeUnconfirmedError` → `purge_unconfirmed`
25. `OutsideWorkspaceError` → `outside_git_workspace`
26. `errors.Is(err, store.ErrWorkspaceNotInitialized)` → `workspace_not_initialized`
27. `*store.QuarantineBlockError` → `migration_quarantined`
28. `workspace.StoredPrefixError` → `stored_prefix_refused`
29. `errors.Is(err, workspace.ErrIssuePrefixRefused)` → `validation_refused`
    (`StoredPrefixError` unwraps to this sentinel; step 28 catches it first)
30. `BulkError` → `bulkReason`: the reason every item the run ran classifies
    as (by this same classifier) when they all share one — so only when no
    item landed — else `bulk_partial_failure`
31. `store.WorkspaceWriteBlockedError` → `workspace_write_blocked` (it unwraps
    to `store.ErrTransientGCContention`; this step catches it first)
32. `errors.Is(err, store.ErrWorkspaceBusy)`,
    `errors.Is(err, workspace.ErrConfigBusy)` or `errors.Is(err, backup.ErrBusy)`
    → `workspace_busy`
33. `errors.Is(err, store.ErrTransientGCContention)` → `transient_gc_contention`
34. anything else → `command_failed`

`commandErrorRemediation(reason)` (`error_output.go`), verbatim strings. An
empty string means no `remediation:` line is printed:
- `unknown_command`: "Run `lit --help` (or `lit help <command>`) to select a supported command path."
- `retired_command`: "" (empty — message is self-contained)
- `usage_error`: "Run the command with `--help` and retry with valid arguments."
- `unsupported_flag`: "Do not retry unchanged — this flag is refused on every run. Drop it and use what the message above names instead."
- `entity_not_found`: "Verify the target ID exists with `lit ls` or `lit show <id>`."
- `version_not_found`: "" (empty — the `storage.VersionNotFoundError` message names how many versions there are and where the current text is)
- `merge_conflict`: "Sync and retry after resolving conflicts."
- `restore_would_overwrite`: "Rerun with `--force` to restore anyway: the restore first takes a backup of the workspace it replaces, and `lit backup list` names it."
- `sync_divergence`: "" (empty — the `SyncFailureError` message carries the steps)
- `remote_unreachable`: "The remote host was unreachable over the network; credentials are not the problem, and lit already retried with backoff. Check connectivity to the remote host (for SSH remotes: `ssh -o BatchMode=yes git@<host>`), then retry once the network path is restored."
- `template_shape_refused`: "Edit the template override the message names so it is either plain content with no LIT INTEGRATION markers or exactly one whole marked block, or delete the override to fall back to lit's bundled default. The command itself is fine; rerunning it unchanged repeats this refusal."
- `stored_prefix_refused`: "Run `lit prefix set <prefix>` to preview the repair — the preview lists the prefixes this store's issue ids already use — then rerun it with `--apply`. The command itself is fine; rerunning it unchanged repeats this refusal."
- `validation_refused`: "Do not retry unchanged — this refusal is deterministic and will repeat until the command or the data changes. The error message above states the rule it enforces; adjust the command to satisfy it."
- `workspace_busy`: "" (empty — each wrapping message carries its own retry guidance)
- `owner_approval_required`: "" (empty — the refusal message carries the steps)
- `parent_cycle`: "Do not retry unchanged: the loop stays until one of its parent edges is replaced. Break it the way the message above names, then rerun the command."
- `store_root_missing`: "Do not retry, and do not run `lit doctor`: the store's journal lost the root its manifest names, and every command that opens the store refuses the same way. `lit snapshots list` names the snapshots this workspace holds, and `lit snapshots restore <name>` sets the damaged store aside and puts that snapshot in its place. \<agent-instructions>A restore discards everything written after the snapshot was taken: restore only when the user directs it, and until then surface this refusal to the user as blocking.\</agent-instructions>"
- `corruption_detected`: "Run `lit doctor --fix integrity` and retry. \<agent-instructions>This command is idempotent and safe to run without confirmation.\</agent-instructions>"
- `transient_gc_contention`: "Retry once: online garbage collection held the store for a moment. If it fails the same way again, surface it to the user as blocking."
- `migration_failed`: "Retry the command: the next open runs the step the message names again from the state it left, and converges. If it fails the same way again, surface it to the user as blocking."
- `migration_partially_applied`: "Do not retry, and run no other lit command first: every command opens the store and runs this migration again on top of its partial changes. Run `lit snapshots restore <name>` with the snapshot the message above names — it holds the workspace as it was just before this open migrated it, and restore moves the current store aside rather than deleting it — then rerun the command."
- `schema_shape_refused`: "Do not retry unchanged — this workspace's stored shape is one lit does not converge on its own, and every command that opens the store repeats this refusal. The message above names the shape. \<agent-instructions>Repairing a stored shape by hand is the user's call: surface this refusal to the user as blocking.\</agent-instructions>"
- `workspace_write_blocked`: "Wait a moment and retry: a normal command releases the store in well under a second. If it fails the same way again, surface it to the user as blocking."
- `scope_narrowed`: "Do not retry unchanged — routing is deterministic and repeats this answer while the filter stays. Run `lit next` without the filter, as the message says, to be handed the ticket it names."
- `scope_exhausted`: "Do not retry unchanged — routing is deterministic and repeats this answer until the work named above moves. Act on what the message names — the route it offers, or the rows off your focus path — or finish or hand off what you already hold."
- `no_ready_work`: "Do not retry unchanged — routing is deterministic and repeats this answer until something in the backlog moves. That is the backlog's state, not a fault. If `--type`, `--labels`, `--assignee`, or `--status` narrowed this run, drop the filter and ask again. If a `focus` label narrowed it, `lit next --all` routes over the whole queue for one run and `lit label rm <id> focus` lifts the scope. Otherwise `lit backlog --all` shows the whole queue and who holds what, and `lit new` adds work if it is genuinely empty."
- `state_already_holds`: "No action is needed — the command asked for a state the workspace is already in. Do not retry: running it again cannot change the answer, and `lit doctor` has nothing to diagnose because nothing is broken."
- `takeover_unconfirmed`: "Rerun with `--take` to take the lane over, or run `lit next` for work nobody else holds. `--take` on `lit move` acts on the ticket and leaves the hold where it is; `lit start <id> --take` moves the hold to you. \<agent-instructions>Taking over a lane another checkout holds right now overrides that checkout's work: pass `--take` only when the user directs the takeover.\</agent-instructions>"
- `purge_unconfirmed`: "Rerun with `--yes` to purge it, or run `lit delete <id>` to remove it reversibly. \<agent-instructions>A purge cannot be undone and reaches every store lit syncs with: pass `--yes` only when the user directs the purge.\</agent-instructions>"
- `outside_git_workspace`: "Run the command inside a git repository/worktree with links initialized."
- `workspace_not_initialized`: "" (empty — the `store.ErrWorkspaceNotInitialized` message names `lit init` and what it does)
- `workspace_schema_ahead`: "Do not retry unchanged — this lit is older than the schema it was asked to operate on, this workspace's or the remote's it syncs with, and rerunning the command with the same binary repeats this refusal. The message above names the supported path. \<agent-instructions>Installing a different lit replaces it for every workspace on this machine, and any snapshot rollback the message offers discards data: take such a path only when the user directs it, and until then surface this refusal to the user as blocking.\</agent-instructions>"
- `migration_quarantined`: "Do not retry unchanged — a migration this workspace has pending failed and is quarantined, and every command that opens the store refuses until the quarantine is cleared or a snapshot taken before the failure is restored. The message above names both. \<agent-instructions>Restoring a snapshot discards everything written since it was taken, and clearing the quarantine lets a migration that already failed run again: take either path only when the user directs it, and until then surface this refusal to the user as blocking.\</agent-instructions>"
- `batch_landed_then_failed`: "Do not run it again — every write it made landed, and running it again writes each one a second time, creating its created issues again. If a later command fails, run `lit doctor` for diagnostics."
- `bulk_partial_failure`: "Do not re-run the command unchanged — any item it does not list landed, as did any it names as landed, and running it again applies those items again. Each listed item names beside its id the reason its single command answers with; act on each as that reason calls for, and re-run with only the ids that still need it: an item refused by a rule repeats its refusal until what refused it changes, an item whose state already holds needs nothing, and an item that met a fault can be re-run once the fault clears. A run that stopped because stdout refused a landed item's report names the ids it never reached; re-run with only those once stdout can take the output."
- default: "Retry the command. If it still fails, run `lit doctor` for diagnostics."

### 1.10 Progress channel

`progressf(stderr, operation, format, args...)` writes `lit: <operation>: <text>\n`
to `stderr`, the stderr its invocation was given (`progress.go`).
Stdout stays the result channel.

### 1.11 Identity resolution (assignee / actor)

- `resolveIdentity(explicit)` (`cli.go`): if env
  `CLAUDE_CODE_SESSION_ID` is non-empty (after trim), the identity is
  `"claude_" + sessionID`, **overriding any explicit value**; otherwise the
  trimmed explicit value.
- `registerActor(fs)` (`cli.go`) declares a `--by` string
  flag (default `""`, usage `byUsage`) and returns a resolver closure. The raw
  flag value is never exposed (`cli.go`).
- Empty actor is normalized by the store to `"unknown"`
  (`internal/store/store.go`).

Commands that register `--by`: `update` (`cli.go`), every transition via
`transitionLeaf` (`cli.go`), `comment add` (`cli.go`), `import`
(`cli.go`), `dep add` (`dependency.go`), `label add`
(`issue_relations.go`), `parent set` (`issue_relations.go`), `bulk label`
(`bulk.go`), and every bulk transition via `bulkTransitionLeaf` (`bulk.go`).

### 1.12 Success-output breadcrumb

`emitBreadcrumb(w, token)` prints `deeper guidance: lit quickstart <token>`
(`quickstart_topics.go`). It **panics** if the token is not a registered
quickstart topic (`quickstart_topics.go`).

Breadcrumbs are emitted by: `new` → `"new"` (`cli.go`), `followup` → `"new"`
(`cli.go`), `update` → `"update"` (`cli.go`), `rank` → `"update"`
(`cli.go`), `rank set` → `"update"` (`cli.go`), `dep add`/`dep rm` →
`"update"` (`dependency.go`), `label add`/`label rm` →
`"update"` (`issue_relations.go`), `parent set`/
`parent clear` → `"update"` (`issue_relations.go`),
and transitions via the table below.

`transitionBreadcrumbTopics` (`cli.go`): `start` → `"work"`,
`done` → `"done"`, `close` → `"done"`. Absent for `open`, `archive`,
`unarchive`, `delete`, `restore` → no breadcrumb (`cli.go`). `purge` emits no
breadcrumb (`purge.go`), and neither does `verdict` (`verdict.go`).

### 1.13 Sync-staleness banners

- Read commands print `printStalenessWarning(ctx, w, ws, store, now)` FIRST,
  before their payload: `backlog` (`workable.go`), `next` (`next.go`),
  `show` **only in full-detail mode** (`cli.go`) — deliberately suppressed
  under `--field` so the machine-parseable output isn't corrupted.
  Defined at `sync_staleness.go`.
- Write commands get `printMutationSyncStalenessWarning(stdout, ws, now)` after
  the handler succeeds and after the engine closes (`cli.go`,
  `sync_staleness.go`).

### 1.14 Workflow event dispatch

Every dispatch is `workflows.Dispatch(env, stdout, stderr, ws, o)`, with the invocation's stdout and stderr.
Occasion builders (`workflow_events.go`):
- `showTicketOccasion` → `EventShowTicket`, carries IssueID + Labels
- `backlogOccasion` → `EventShowBacklog`, no IssueID/Labels
- `nextPulledOccasion` → `EventNextPulled`
- `ticketCreatedOccasion` → `EventTicketCreated`
- `ticketUpdatedOccasion` → `EventTicketUpdated`; never carries Entered/Exited
  because `update` rejects `--status`
- `commentAddedOccasion` → `EventCommentAdded`
- `transitionOccasion(action, before, after)` → looks up
  `transitionEvents` (`start`→`EventWorkStarted`, `move`→`EventStatusMoved`,
  `done`→`EventWorkFinished`, `close`→`EventTicketClosed`,
  `reopen`→`EventTicketReopened`), sets `Entered` to the status after when it
  differs from the status before and `Exited` to the status before when it
  differs from the one after (`ticketState.states`: the ticket's status;
  only a leaf transitions, and every leaf holds one); **panics** on a
  non-retention action with no entry.

Retention actions (archive/unarchive/delete/restore) fire no event:
`transitionOccasion` returns `fires = false` for them (`workflow_events.go`). `purge` fires none either (`purge.go`), nor does `verdict` (`verdict.go`).

### 1.15 Prefix / ID resolution

There is **no fuzzy or short-prefix ID resolution anywhere in `internal/cli`.**
Issue IDs are passed verbatim to the store (e.g. `cli.go`,
`cli.go`). A wrong ID yields `storage.NotFoundError` → exit 4.

The word "prefix" in this codebase means the *cosmetic ID prefix* on new IDs
(`lit prefix`, §2.24) — `ap.Workspace.IssuePrefix.Mintable()` is passed into
`CreateIssue` (`lit new`, `lit followup`; `cli.go`) and `ImportTree`/`BulkApply`
(`cli.go`); a stored prefix the rules refuse makes each of them return the
`StoredPrefixError` before the store is written. `lit init` reads it the same way
before any effect (`init.go`).

The only "does the literal look like a subcommand" disambiguation is in `rank`:
`args[0] == "set"` routes to `rank set`, justified because real IDs always carry a
prefix (`cli.go`).

### 1.16 Output rendering primitives (`output.go`)

- `contextIndent` = four spaces (`output.go`).
- `historyTimestampLayout` = `"Jan 2, 2006 3:04 PM MST"` (`output.go`),
  rendered in **local** time (`output.go`).
- `printIssueSummary` — the one-line success form used by `new`, `followup`,
  `update`, `rank`, and every transition:
  `"%s [%s/%s/%s/%s] %s%s\n"` = `id [state/type/topic/priority] title[labels]`,
  the row through `singleLine` (`output.go`). Labels render as `" [a,b]"` or
  empty (`output.go`).
- `formatIssueState(issue)` = `statusWord(issue)` (a leaf's status name, an
  epic's derived category token), then `":" + resolution` when
  the close recorded one (`resolutionSuffix`, shared with `issueStanding`),
  then `"+archived"` or `"+deleted"` when retention says so — never both
  (`output.go`). The list `state` column renders this cell (`columns.go`).
- `defaultColumns()` default column set = `id, state, topic, title`
  (`columns.go`). Valid column names: `id, state, type, topic, priority,
  title, rank, assignee, labels, updated_at, created_at, parent, blocked`
  (`columns.go`). An unknown name is a `UsageError` naming it and the valid
  set; an empty selection gives the default set (`columns.go`).
- `formatIssueColumns` renders each selected column through its registry entry
  and passes the joined row through `singleLine`, so no cell can start a row of
  its own (`output.go`); the per-column renderers live in `columnRegistry`
  (`columns.go`): `priority` uses
  `Priority.String()` (normal/urgent); `assignee` and `labels` render `-` when
  empty; `updated_at`/`created_at` render RFC3339; `parent` renders the parent id
  or `-`; `blocked` renders the literal token `blocked` or `-`
  (`blockedLabel`, `output.go`).
- `printIssueLines` joins columns with `" | "` (`output.go`).
- `printIssueTable` writes an UPPERCASED tab-joined header then rows through a
  `tabwriter` (minwidth 2, tabwidth 2, padding 2, space pad) (`output.go`).
- `emptyDash(s)` → `"-"` when blank (`output.go`).
- `printLabels` prints labels comma-joined on one line (`output.go`).
- `humanizeCoarseDuration` buckets: ≥48h → `"%d days"`, ≥2h → `"%d hours"`,
  ≥2m → `"%d minutes"`, else `"under a minute"` (`output.go`).
- `indentLines(s, prefix)` prefixes every line, trailing newlines stripped
  (`output.go`).
- `writeJSON(w, v)` uses `json.Encoder` with two-space indent (`cli.go`).
  **`export` is the only command in this scope that emits JSON** (`cli.go`).
  There is no `--json` / `--output` mode anywhere; `--output` is explicitly
  rejected (§1.1, §1.6).

### 1.17 Vocabularies (sealed sets used by flags)

- Issue types: `task, feature, bug, chore, epic` (`internal/model/issue_type.go`).
  `ParseIssueType` lowercases and trims; error text
  `"issue type must be <oxford-or list>"` (`issue_type.go`).
  `epic` is the only container type (`issue_type.go`).
- Priorities: `0` normal, `1` urgent (`internal/model/priority.go`), both
  spellings held in one `priorityVocabulary` table (`priority.go`).
  `ParsePriority` gates the int payloads (`priority.go`) and
  `ParsePriorityName` gates the `--priority` flag, the latter
  lowercasing and trimming, then taking the display word or the decimal. Both
  reject anything else with the shared
  `"priority must be normal (0) or urgent (1)"` (`priority.go`).
- Status categories: `not_started, active, finished`; error
  `unknown status category "<x>" (valid: not_started, active, finished)`
  (`internal/model/lifecycle/status_set.go`).
- Statuses: the workspace's status set (`model.StatusesOf`,
  `internal/model/statuses.go`), by default `open` (not started), `plan`,
  `impl`, `review`, `merge` (active), `closed` (finished). A name is spelled
  `[a-z][a-z0-9_-]*`, at most 32 characters, never a category token
  (`ParseStatusName`, `internal/model/lifecycle/status_set.go`); a name the set
  does not define → `"<x>" is not a status of this workspace (statuses: <names>)`.
- Resolutions: `duplicate, superseded, obsolete, wontfix`; error
  `"resolution must be one of: duplicate, superseded, obsolete, wontfix"`
  (`internal/model/lifecycle/resolution.go`).
- Relation types: `blocked-by, parent-child, related-to`; error
  `"relation type must be blocked-by, parent-child, or related-to"`
  (`internal/model/relation_type.go`).
- The write-path `--type` and `--priority` flags call `model.ParseIssueType` and
  `model.ParsePriorityName` directly; both refuse with `model.ValidationError` →
  exit 3 and the `validation_refused` remediation. `--priority` is a string flag
  so the word form reaches `ParsePriorityName` — a pflag `ParseInt` refused it with
  a bare error that fell through to the default "Retry the command"
  (links-cli-bvko).
  The read path (`lit ls`) parses `--type` with `model.ParseIssueTypes`
  (`internal/model/issue_type.go`) and `--status` with
  `storage.ParseStatusCriteria` (`internal/storage/status_criteria.go`), and wraps either failure in
  `model.ValidationError` → exit 3 (`listLeaf`, `cli.go`).
- `issueTypeChoices()` renders `task|feature|bug|chore|epic` into flag help
  (`cli.go`), and `priorityChoices()` renders `normal|urgent` the same
  way — into both the `--priority` help string and the `followup`
  and `update` usage lines, so neither can drift from the parse gate.
- `splitCSV` splits on `,`, trims each part, drops empties, returns nil for a
  blank input (`cli.go`).

### 1.18 Readiness / workability — the exact predicate

**Step 1 — candidate set** (`classifyWorkable(ctx, graph storage.IssueGraph, requiredFields)`, `cli.go`):
`graph.Live()` — the live issues of the caller's `ReadIssueGraph` read
(`model.InPlay`: neither archived nor deleted, and not `finished`), each with
its relations, and nothing a caller narrowed (`cli.go`). They come in tree
order, the store's default `rank` ordering. The returned `workableGather`
carries `graph`, which `keepRows` keeps whole while it releases the dropped
rows' annotations and relations (`queue_facts.go`).

**Step 2 — leaves only**: `isWorkable` keeps issues whose
`Capabilities().Status != nil` (i.e. leaves, not containers) and that are
`InPlay()` — not finished, not archived or deleted (`cli.go`). Epics are therefore never workable rows.
The leaves go to `annotateRelations(ctx, graph, requiredFields, leaves)`, the
graph answering its relation reads, the climb to the epics above, and the
dependency order (`cli.go`).

**Step 3 — annotators** applied via `annotation.Annotate` (`cli.go`), in this
order: the `blocking` set (1–3), then 4–6.
1. `newFieldAnnotator(requiredFields)` — from `config.Load(...).Ready.RequiredFields`
   (`cli.go`). Empty policy → no-op annotator (`ready_state.go`).
   A required field name that is not a key of `model.RequirableWireFields()` →
   `ValidationError{"required field %q does not exist on issue"}`
   (`ready_state.go`). `RequirableWireFields` maps each `issueJSON` wire field
   not tagged `inheritanceOf` to itself, and adds each field tagged
   `inheritanceOf:"<field>"` to that field's list, so `labels` maps to `labels`
   and `inherited_labels`, and `inherited_labels` is no key (`model.go`). For
   each required field the issue's kind can hold (`HoldsWireField`) of which no
   listed wire field is set, it emits a `MissingField` annotation
   (`ready_state.go`). "Set" means: non-nil, and for strings non-blank, for
   arrays/maps non-empty; anything else counts as set (`isRequiredFieldSet`,
   `ready_state.go`).
2. `newPrerequisiteAnnotator(related, held.ancestry.pending)` — emits
   `prerequisitesOf(related[issue.ID], pending)`, each as its kind with the
   ticket's id as message: `OpenDependency` for each `InPlay()` `BlockedBy`,
   sorted by ID (`openDependencies`), then `EarlierSiblingPending` for the one
   latest-ranked sibling satisfying `isEarlierSameLaneSibling`, the higher id
   breaking a rank tie (`lanePrerequisites`), among `pending` under
   `model.LaneOf(issue, parent).Epic()`, which keys nothing for a parent that is
   not an epic (`ready_state.go`).
   `isEarlierSameLaneSibling(sib, leaf) := sib.ID != leaf.ID && sib.Lane == leaf.Lane && sib.Rank < leaf.Rank`
   (`ready_state.go`). `pending` is each loaded epic's **unfiltered**
   `InPlay()` children (`pendingSiblingsByEpic`, `ready_state.go`), built once
   by `fetchContainerAncestry` through `fetchHeldAncestry(ctx, memo, details)`
   (`cli.go`), so siblings hidden by `--assignee/--type/--labels` still gate.
   `related` is the epics' relations with the subjects' `details` over them.
3. `newBlockingLabelAnnotator()` — emits `NeedsDesign` for any issue carrying
   the label `needs-design` and `External` for any carrying `external`, each
   with the label as its message, in the order the annotation registry
   declares the two kinds; each kind's `ReservedLabel` blocker names its label
   (`ready_state.go`; the kinds in `internal/annotation/annotation.go`, the
   blocker in `internal/annotation/blocker.go`).
4. `newRankInversionAnnotator(details, dependencyOrderOnce(ctx, st))` — for
   each `openDependencies` entry, `RankInversion{Message: dep.ID}` when
   `dependencies.Inverted(issue, dep)` — tree order lists the dependency after
   the issue, the edge is one the order holds, and the two do not sit in one group
   (`storage.DependencyOrder`, read through `Store.DependencyOrder` on the
   first ask and reused for the rest of the pass, `cli.go`).
5. `newOrphanedAnnotator(orphanedThreshold)` — only for issues in the `active`
   category with `time.Since(UpdatedAt) >= 6h`; message
   `"<status> for <dur truncated to minute> with no update"`, the ticket's status name
   (`ready_state.go`; threshold constant `orphanedThreshold = 6 * time.Hour`
   at `ready_state.go`).
6. `newEpicBlockAnnotator(details, held, blocking)` — for each epic in
   `held.ancestry.above.of(issue.ID)`, nearest first, annotates the epic's
   issue (`epicAncestry.epic`, which panics for an epic it did not load) with
   the `blocking` annotators, once per epic per pass, and keeps
   `ClassifyReadiness(...).BlockingReasons()`. Each reason is emitted on the
   issue as `{Kind, Message: Detail, Via: epic}`, except one that
   `waitsOnOtherWork` whose ticket `held.holdsBack` says does not hold the
   issue back (`ready_state.go`).
   `held` is a `heldAncestry`, built by `fetchHeldAncestry` from an
   `epicAncestry`: the relations of every epic above the issues, keyed by epic
   id, each epic's pending children, each epic's gates (the tickets of
   `prerequisitesOf(epic, pending)`), and each issue's chain of epics.
   `fetchContainerAncestry` builds them all.
   `climbContainers` loads `parentEpicIDs` of the subjects, then of each loaded
   level, one fetch per level, until a level names no epic it has not loaded.
   `chainsAbove` gives each subject its chain, `storage.EpicsAbove`: the
   container parents nearest first, ending at a parent that is not a container,
   a stored parent loop refused as `storage.ParentCycleError`; a step onto an
   issue `climbContainers` did not load panics.
   `epicAncestry.inheritedGates` returns the gates of every epic above the
   subject, other than the subject itself, deduplicated, sorted by ID.
   `fetchHeldAncestry` then loads the wait graph once with `fetchWaitGraph`: a
   breadth-first walk of `fetchWaitLinks` from every gate over links that hold,
   keyed by waiter. `settleWaits` computes, in memory, the ids
   each gate waits on, and each blocker the graph's inherited links name, each
   closure containing its blocker. An inherited link holds unless its blocker
   waits on its waiter, so the closures are the alternating fixpoint: `upper`
   starts as the closure over every link; `lower` is the closure over the links
   `upper` lets hold, the next `upper` the closure over the links `lower` lets
   hold, until `upper` is unchanged, which is returned. `holdsBack(gate,
   subject)` is false when the gate's closure contains the subject, so a
   blocker never holds back an issue it waits on, itself included, and panics
   for a gate `settleWaits` did not settle.

`annotateIssues(ctx, st, requiredFields, issues, seeds...)` reads the issues'
relations with `fetchIssueRelations` and annotates them as that read returned
them, through `annotateRelations` (`cli.go`). `annotateRelations(ctx, st relationReader,
requiredFields, subjects []storage.IssueRelations, seeds...)` annotates each
subject as its relations' `Issue`, in the order given; `relationReader` is
`GetRelationsByIDs` and `DependencyOrder`, which `storage.Store` and
`storage.IssueGraph` both answer (`cli.go`). The seeds prime the memo
`fetchHeldAncestry` reads through, with `details` copied in last; `buildEpicContext`
passes the epic's relations (`cli.go`, `epic_context.go`).

**Focus stamp** (`focusQueue(ctx, queue workableGather)`, `ready_state.go`): run by `gatherWorkableQueue`
on the output of `classifyWorkable`, and by nothing else — not `annotateIssues`,
the epic plan, `lit ls --columns blocked`, or the `lit stores --counts` rollup
(`cli.go`). It appends `FocusPath{Message: goalID}`, after every readiness
annotation, to each row on a focused goal's prerequisite closure, and returns
`focusedQueue{workableGather, scope}` with `scope = focusScopeOf(path)`. Its
goals are `focusGoals` over `queue.graph.Live()`'s issues, and its relations
come from `queue.graph.GetRelationsByIDs` seeded with `queue.loaded`, so the
walk reads the store not at all. The `workableGather`'s `graph`, the
`ReadIssueGraph` read `gatherWorkableQueue` classified the queue from, is what
the claim context reads too.
`gatherWorkableAnnotated` narrows the rows with `keepRows` and carries the scope
through unchanged (`cli.go`).

**Focus path derivation** (`fetchFocusPathGoals(ctx, goals []model.Issue, fetch relationsFetch, seeds...)`, `ready_state.go`):
`goals` are the caller's; `focusGoals(issues)` keeps the issues carrying label
`focus` themselves (`FocusLabel = "focus"`, `ready_state.go`), so an issue
holding it only by inheritance from a focused epic is not a goal of its own.
BFS over the prerequisite DAG, one `fetchWaitLinks` expansion per level. The
`path` map doubles as the visited set, so shared prerequisites attribute to the
first goal reached and cycles terminate. Relations are memoized through
`memoizeRelations` over `fetch`, primed with the seeds; `focusQueue` passes
the queue's `loaded` — every relation the memo `annotateRelations` built for
`fetchHeldAncestry` read.

**Wait links** (`fetchWaitLinks`, `ready_state.go`): for each frontier
issue, in frontier order, a `waitLink{waiter, prereq, holds, kind}` for
each `InPlay()` `BlockedBy` (`waitDependency`), each `epicAncestry.inheritedGates` entry over
the frontier's `fetchContainerAncestry` (every gate, before `holdsBack` drops
any; `waitInherited`), each `InPlay()` child of a container (`waitChild`), and each earlier same-lane
sibling in the ancestry's `pending` under a container parent (`waitEarlierSibling`). `holds` is true for a child link,
and for any other link only when the waiter is not a container. A frontier id
missing from the fetch → `storage.NotFoundError`. The focus walk
follows every link; `fetchWaitGraph` keeps only links that hold.

**Step 4 — readiness classification** (`ClassifyReadiness`, `readiness.go`):
each annotation is dispatched on its declared `ReadinessRole`:
- `RoleBlocking` → appended to `blocking`
- `RoleOrphaned` → sets `orphaned = true`
- `RoleRankInversion` → appended to `rankInversions`
- `RoleNone` → contributes nothing (this is where `FocusPath` lands)
- anything else → **panics** with
  `"ClassifyReadiness: annotation carries an unclassified kind: <kind>"`
  (`readiness.go`).

`IsReady() := len(blocking) == 0` (`readiness.go`). So an issue is **ready**
iff it has no annotation of a blocking kind: `MissingField`, `OpenDependency`,
`EarlierSiblingPending`, `NeedsDesign`, `External`, whether about the issue
itself or passed down by an epic above it, which raises it on the issue with
`Via` naming the epic (`newEpicBlockAnnotator` judges each epic above by the
issue's own annotator set). `DependencyIDs()` returns the ids of the
`OpenDependency` reasons, own and passed down, each once, and
`DependencyLabels()` the same reasons with ` (via epic <epic>)` appended to each
one passed down, which the backlog and `lit next` print on their `blocked by:`
lines (`readiness.go`).

**Step 5 — canonical ordering** (`cli.go`): the rows arrive in the listing's
default `rank` order — tree order, so every epic's leaves sit together at the
epic's own place — and one sort is applied:
1. `sortByPriority` — stable, urgent (higher `Priority`) first
   (`ready_state.go`).
Then `enrichWithParentEpic` sets `ParentEpic{ID,Title}` on rows whose parent is a
container (`ready_state.go`). Focus does not reorder rows: the `FocusPath`
annotation is read as a scope (`focusScope.onPath`, `ready_state.go`), never as
a sort key.

**Partition used by rollups**: `partitionWorkable` (`ready_state.go`):
the `active` category wins first (even if also blocked); else not-ready → blocked;
else ready.

`applyLimit(issues, limit)` truncates when `limit > 0` (`ready_state.go`).

---

## PART 2 — COMMANDS

### 2.1 `lit new` — Create an issue

- Registration: `{Name: "new", Summary: "Create an issue", GroupID: "operations"}`,
  `app.AccessWrite` (`register.go`). Handler `newLeaf` (`cli.go`).
- Flags (`cli.go`):

| Flag | Type | Default | Effect |
|---|---|---|---|
| `--title` | string | `""` | Issue title. Help: "Issue title" |
| `--description` | string | `""` | "Issue description" |
| `--prompt` | string | `""` | "Reusable agent prompt for the work this issue captures" |
| `--plan` | string | `""` | `planUsage` (`cli.go`): "How the work will be done, for a law review before it starts: the mechanism it touches, what it adds there, what it removes. Each edit is a new version; `lit verdict` records a review of one" |
| `--description-file` | string | `""` | "Read --description from this file, or from stdin when it is -" (`registerLongText`, `longtext.go`) |
| `--prompt-file` | string | `""` | "Read --prompt from this file, or from stdin when it is -" |
| `--plan-file` | string | `""` | "Read --plan from this file, or from stdin when it is -" |
| `--type` | string | `task` | "Issue type: task\|feature\|bug\|chore\|epic" |
| `--topic` | string | `""` | "Required immutable issue topic slug (1-2 words; stable area of focus; e.g., 'refactor' or 'field-history')" |
| `--parent` | string | `""` | "Epic the ticket lives inside — required for every type but epic, which may be top-level or inside another epic; child IDs become parentID.\<hash>" |
| `--priority` | string | `normal` | "Priority: normal\|urgent", the choice list derived from `model.Priorities()` via `priorityChoices()`. A string, not an int, deliberately: an `fs.Int` let pflag's `strconv.ParseInt` refuse the display word before lit's own gate ran (links-cli-bvko). The decimal spelling is still accepted, by `ParsePriorityName` rather than by pflag |
| `--assignee` | string | `""` | "Assignee" (trimmed, `cli.go`) |
| `--labels` | string | `""` | "Comma-separated labels" (split by `splitCSV`) |
| `--lane` | string | `""` | "Lane key partitioning an epic's children into parallel rank-ordered sub-sequences; shared lane serializes, distinct lane parallelizes" |
| `--top` | bool | `false` | "Promote the new issue to the top of its frame (the default appends it to the bottom)" |

- `--top` maps to `storage.RankTop`; unflagged uses the zero `RankPlacement`
  (`rankPlacement`, `cli.go`).
- **Surplus positionals refused before `newLeaf` runs**: `refuseSurplusPositionals`
  (`register.go`), called from `parseLeaf` (`register.go`).
- Validation order: `--type` then `--priority`, both `ValidationError` → exit 3
  (`cli.go`).
- Store refusals (surfaced through `CreateIssue`, `internal/store/store.go`),
  each a `model.ValidationError` → exit 3:
  blank title → `"title is required"` (`store.go`); blank/short/long topic
  → `"topic is required"` / `"topic must be at least N characters after
  normalization"` / `"topic must be at most N characters after normalization"`
  (`internal/issueid/slug.go`); a leaf with no `--parent` → `storage.RejectLeafWithoutParent`
  and a `--parent` naming anything but an epic → `storage.RejectParentThatIsNotAContainer`
  (`internal/storage/containment.go`); a `--parent` id that does not exist → a
  not-found error (`store.go`). Labels are canonicalized, de-duplicated and
  sorted (`internal/store/labels.go`).
- Side effects: creates the issue; dispatches `EventTicketCreated`
  (`cli.go`); the store commit is Dolt-side.
- Output: `printIssueSummary` line then the `deeper guidance: lit quickstart new`
  breadcrumb (`cli.go`). Plus the mutation staleness banner from
  `runWithApp` (§1.13).

### 2.2 `lit followup` — File a follow-up beside a just-closed ticket, in its epic

- Registration `register.go`, `app.AccessWrite`. Handler `followupLeaf`
  (`cli.go`).
- Flags (`cli.go`): `--on` (string, `""`, "Required id of the ticket this
  follows up (typically the just-closed ticket)"), `--title` (required), `--description`,
  `--prompt`, `--description-file`, `--prompt-file`, `--type` (default `task`), `--parent` (string, `""`, "Epic to file
  the follow-up in; defaults to the parent of --on, beside it"), `--topic`,
  `--priority` (default 0), `--assignee`, `--labels`, `--top`. No `--lane`.
- Refusal: blank `--on` or blank `--title` (after trim) →
  `UsageError{"usage: lit followup --on <id> --title <text> [--description <text> | --description-file <path|->] [--prompt <text> | --prompt-file <path|->] [--topic <slug>] [--type <task|feature|bug|chore|epic>] [--parent <epic-id>] [--priority <normal|urgent>] [--assignee <user>] [--labels <csv>] [--top]"}`
  → exit 2 (`cli.go`).
- Reads the `--on` ticket via `GetRelationsByIDs([onID])`; a missing ticket is not-found → exit 4
  (`cli.go`).
- Defaults derived from the `--on` ticket: blank `--topic` inherits its `Topic`
  (`cli.go`); blank `--description` becomes
  `"Follow-up surfaced at the close of <origin.Issue.ID>: <origin.Issue.Title>"`
  (`cli.go`).
- Creates with `ParentID` = the trimmed `--parent`, or when blank the `--on`
  ticket's parent id (`""` when it has none), and `FollowsUp = origin.Issue.ID`
  (`cli.go`), dispatches
  `EventTicketCreated`, prints the summary line, emits breadcrumb `new`
  (`cli.go`).
- Surplus positionals refused by `refuseSurplusPositionals` (`register.go`),
  called from `parseLeaf` (`register.go`), before `followupLeaf` runs.

### 2.3 `lit ls` — List issues

- Registration `register.go`. **Not** wrapped by `appCmd`; the raw runner
  is `runList(ctx, stdout, lsSurface, args)` so `--at` can target a foreign store
  outside the current workspace (`register.go`, `cli.go`).
  `lsSurface` is `listSurface{name: "ls"}`, a surface with no positionals
  (`cli.go`); `lit children` runs the same `runList` over
  `childrenSurface` (§2.16).
- Summary text: "List issues (rank by default; --at \<store-dir> lists a discovered
  store read-only)" (`register.go`).

**Store routing** (`runList`, `cli.go`):
- `runList` builds the leaf and the `--at` value pointer with `listLeaf(surface)`
  (`cli.go`), parses argv with `parseLeaf` (`cli.go`), then reads the
  positionals with `listPositionals` (`cli.go`). Every step below runs
  after the parse, so `lit ls --help` and a malformed flag are answered before any
  store opens. pflag owns the flag grammar: a bare `--` ends flag parsing, so a
  later `--at` is a positional, and a trailing `--at` with no value is refused by
  the parse as a `UsageError` → exit 2 (`flagset.go`).
- Presence of `--at` is `l.fs.Changed(lsAtFlag)`, where `lsAtFlag = "at"`
  (`cli.go`).
- `--at` is a path flag, resolved in `parseLeaf` by `resolveFlagPath` (`pathflag.go`):
  a value blank-after-trim or starting with `-` → `UsageError{"--at needs a path, got %q"}`;
  any other is trimmed and resolved against the invocation's directory.
- If `--at` is present, opens `app.OpenLocationForRead(ctx, workspace.LocationFromStorageDir(atDir))`;
  a failure becomes `fmt.Errorf("open store at %q read-only: %w", atDir, …)` with the resolved path,
  wrapping the open error marked with holder contention for that location
  (`cli.go`). The store is closed on return (`cli.go`). The work runs
  with `noReadyPolicy`, which returns no required fields (`cli.go`).
- With no `--at`, opens the cwd workspace store through `runWithApp` with
  `app.AccessRead`, and the work runs with `workspaceReadyPolicy(ap)`
  (`cli.go`).

**Flags** (declared in `listLeaf`, `cli.go`; read in its `work` closure,
`cli.go`). "Only if visited" means the flag appears on the command line
(`fs.Visit`, `cli.go`).

| Flag | Type | Default | Effect |
|---|---|---|---|
| `--at` | string | `""` | Declared so the parse accepts it (`cli.go`); `listLeaf` returns its value pointer to `runList` (`cli.go`), which routes on it. The work closure does not read it |
| `--status` | string array | `nil` | Status criteria via `storage.ParseStatusCriteria` — comma-separated and/or repeated, each trimmed fragment a category token (`not_started`, `active`, `finished`) or a status name; a misspelled name → `ValidationError{"parse --status: " + err}` → exit 3 (`cli.go`). A name the workspace's set does not define is refused by the store's read (`CheckStatusCriteria`, `internal/storage/status_criteria.go`). A category matches tickets and epics in it; a name matches only tickets in that status. Help: "Filter by status, comma-separated or repeated: a status of the workspace, or a category: not_started|active|finished" |
| `--type` | string array | `nil` | Type set via `model.ParseIssueTypes` — comma-separated and/or repeated, every fragment parsed, so a blank or unknown member is refused and named; refusal → `ValidationError{"parse --type: " + err}` → exit 3 (`cli.go`) |
| `--assignee` | string array | `nil` | Assignees, comma-separated and/or repeated, read by `storage.ParseNames` (`parseAssigneeSet`) → `Assignees` (ORed); a blank slot → `model.ValidationError{"--assignee needs a user in every slot, e.g. --assignee <user>"}` → exit 3 (`cli.go`) |
| `--search` | string array | `nil` | One `SearchTerms` entry per occurrence, trimmed and **never comma-split** (`parseSearchTerms`), so every term must match; a blank occurrence → `model.ValidationError{"--search needs text in every occurrence, e.g. --search <text>"}` → exit 3 (`cli.go`) |
| `--ids` | string array | `nil` | Issue ids, comma-separated and/or repeated, read by `storage.ParseNames` exactly as `--parent` is → `filter.IDs`; a blank slot (`--ids=`, `--ids a,`) → `model.ValidationError{"--ids needs an issue id in every slot, e.g. --ids <issue-id>"}` → exit 3 (`cli.go`; `internal/storage/selects.go`) |
| `--parent` | string array | `nil` | Issue ids, comma-separated and/or repeated; `storage.ParseNames` splits each occurrence on commas and collects the ids of all occurrences, then the surface's positionals are appended → `filter.ParentIDs` (direct children, ORed). A blank slot (`--parent=`, `--parent ", "`, `--parent a,`) → `model.ValidationError{"--parent needs an issue id in every slot, e.g. --parent <epic-id>"}` → exit 3, checked before the positionals are appended, so `lit children <id> --parent=` is refused too. An id naming no issue → `NotFoundError` from the store → exit 4 (`cli.go`; `store.go`) |
| `--labels` | string array | `nil` | Labels, comma-separated and/or repeated, read by `storage.ParseNames` → `LabelsAll` (ALL must match, so each added label narrows); a blank slot → `model.ValidationError{"--labels needs a label in every slot, e.g. --labels <label>"}` → exit 3 (`cli.go`) |
| `--has-comments` | bool | `false` | Only if visited; sets the pointer to the flag's value — so `--has-comments=false` filters to issues *without* comments (`cli.go`) |
| `--include-archived` | bool | `false` | `filter.IncludeArchived` (`cli.go`) |
| `--include-deleted` | bool | `false` | `filter.IncludeDeleted` (`cli.go`) |
| `--updated-after` | string | `""` | Only if visited; read by `query.ParseTimestamp`; its `model.ValidationError` wrapped `parse --updated-after: %w` → exit 3 (`cli.go`) |
| `--updated-before` | string | `""` | Only if visited; read by `query.ParseTimestamp`; its `model.ValidationError` wrapped `parse --updated-before: %w` → exit 3 (`cli.go`) |
| `--query` | string | `""` | Query language (see below). A blank query parses to an empty filter, so `Parse` and `Merge` run on every listing and a flag-only filter meets the same whole-filter rules (`cli.go`) |
| `--sort` | string | `""` | `storage.ParseSortSpecs`, applied when non-blank after trim (`cli.go`) |
| `--columns` | string | `""` | CSV of column names, lowercased, via `parseColumnSelection` (`cli.go`, `columns.go`) |
| `--format` | string | `lines` | `lines` or `table` via `parseListFormat` (`cli.go`) |
| `--limit` | int | `0` | `filter.Limit`, read by `query.ParseLimit` before the query merge; a negative value → `limit must be non-negative, got %d` wrapped `parse --limit: %w` → exit 3 (`cli.go`, `query.go`) |

- Flag help for `--query` (verbatim): "Query language: status:closed,active
  resolution:wontfix type:task has:comments sort:rank:asc limit:5 archived deleted
  text" (`cli.go`).
- `--sort` help: "Sort fields, e.g. rank:asc,updated_at:desc" (`cli.go`).
  `ParseSortSpecs` splits on `,`, skips blank fragments, then reads
  `field[:asc|desc]` (a bare field is ascending); an unrecognized direction →
  `model.ValidationError{"unsupported sort direction %q"}` → exit 3
  (`internal/storage/sort.go`).
- `--columns` help: "Comma-separated output columns: " followed by the sorted
  registry names (`cli.go`, `columns.go`). An empty selection (or one
  holding only commas) is the default `id,state,topic,title`
  (`columns.go`). An unknown name →
  `UsageError{"unknown --columns name %q; valid columns: %s"}` → exit 2
  (`columns.go`). Valid names: `assignee`, `blocked`, `created_at`, `id`,
  `labels`, `parent`, `priority`, `rank`, `state`, `title`, `topic`, `type`,
  `updated_at` (`columns.go`).

**`--query` grammar** (`internal/query/query.go`):
- `Parse` trims the input and tokenizes it (`query.go`). The tokenizer
  splits on space, tab and newline and honors single and double quotes, which it
  strips; an unterminated quote → `"unterminated quote in query"`
  (`query.go`). `Parse` returns every refusal as a `model.ValidationError`
  carrying the underlying message, so each exits 3 (`query.go`).
- Terms (`applyTerm`, `query.go`): `status:<status-or-category>[,...]` (via
  `storage.ParseStatusCriteria`, as `--status`), `resolution:<res>` (via `model.ParseResolution`),
  `type:<type>[,<type>...]` (via `model.ParseIssueTypes`),
  `assignee:<v>[,<v>...]`, `id:<v>[,<v>...]`, `parent:<v>[,<v>...]`,
  `label:<v>[,<v>...]` (the last four via `storage.ParseNames`, the reader the matching flag uses; a blank
  slot, such as bare `parent:` →
  `model.ValidationError{"parent: needs an issue id in every slot, e.g. parent:<epic-id>"}`,
  `query.go`), `has:comments` (any other `has:` →
  `unsupported has: filter %q`), `sort:<spec>` (via `storage.ParseSortSpecs`),
  `limit:<int>` (non-numeric → `limit must be an integer, got %q`; negative →
  `limit must be non-negative, got %d`), bare `archived`, bare `deleted`, and any
  term beginning `updated` (`query.go`). Anything else becomes a free-text
  search term (`query.go`).
- `updated` terms (`applyTimeTerm`, `query.go`; `splitComparator`,
  `query.go`): the comparator is one of `>=`, `<=`, `>`, `<`, `:`; a missing
  comparator or empty value is wrapped `parse updated term %q`; a value
  `query.ParseTimestamp` refuses → `timestamp must be RFC3339, got %q`. `>=` and
  `>` both set updated-after; `<=` and `<` both set updated-before; `:` with a
  valid timestamp → `updated supports only >=, >, <=, <`.
- `query.Merge(filter, parsed.Filter)` (`query.go`): statuses, types,
  assignees, parent ids and sort keys dedupe-merge, flag values first
  (`mergeSlice`, `query.go`); resolutions, search terms, ids and labels
  plain append; `IncludeArchived`/`IncludeDeleted` OR; `Limit` overwritten when the
  query limit > 0. Conflicting `has-comments` → `conflicting has-comments filters`;
  conflicting time bounds → `conflicting updated-after filters <t1> and <t2>`
  (`query.go`). `Merge` ends with `validateFilter`: `UpdatedAfter > UpdatedBefore` →
  `updated-after cannot be greater than updated-before` (`query.go`). `Merge`
  returns each refusal as a `model.ValidationError`, so each exits 3, and `lit ls`
  runs it even with no `--query`.

**Default active-work filter** (`cli.go`): if after all merging both
`filter.Statuses` and `filter.Resolutions` are empty, statuses default to
the categories `not_started` and `active`. A resolution filter alone therefore *does not* get clamped
(so `--query resolution:wontfix` reaches closed issues).

**Relation columns**: after `ListIssues` (`cli.go`), `listDerivedColumns`
(`cli.go`) loads the data for the highest source any selected
column declares (`columnSourceFor`, `columns.go`; sources
`sourceIssue < sourceRelations < sourceReadiness`, `columns.go`). `parent`
declares `sourceRelations` and `blocked` declares `sourceReadiness`; every other
column is `sourceIssue` (`columns.go`).
- `sourceIssue`: no load; the cell map is nil (`cli.go`).
- `sourceRelations`: `fetchIssueRelations` batch-loads relations for the listed
  issues, and `parentColumnsFor` sets only `parentID` (`cli.go`,
; `ready_state.go`).
- `sourceReadiness`: calls the policy for required fields, runs `annotateIssues`,
  and `readinessColumnsFor` sets `parentID` from the relation graph and
  `blocked = !ClassifyReadiness(row.Annotations).IsReady()` (`cli.go`;
  `workable.go`). A policy error fails the command. Over `--at`,
  `noReadyPolicy` supplies no required fields.
- A missing cell renders as the zero `derivedColumns` (`output.go`):
  `parent` renders `-` for an empty id, and `blocked` renders `blocked` when set
  and `-` otherwise (`columns.go`, `output.go`).

**Output**: `parseColumnSelection` and then `parseListFormat` run at the top of the
work closure, before the query (`cli.go`). `parseListFormat`
(`output.go`) lowercases and trims the value and looks it up in
`listFormats` (`output.go`): `lines` → `printIssueLines` (columns joined with
`" | "`, no header, `output.go`), `table` → `printIssueTable` (uppercased
tab-aligned header, then rows, `output.go`). Anything else, including an
explicit empty value, → `ValidationError{"unsupported --format \"<x>\" (valid: lines, table)"}`
→ exit 3, reason `validation_refused`. The `--format` help string ("Output format:
lines|table") is built from the same map (`cli.go`, `output.go`).

- Stray positionals: the leaf declares `positionals: 0` (`cli.go`), and
  `listPositionals` reads pflag's leftover arguments and refuses any count other
  than 0 → `UsageError{"usage: lit ls [flags]  (got N positional arguments: [...])"}`
  → exit 2, checked after the parse and before any store opens (`cli.go`,
). `lit ls stray` is refused this way, and so is `lit ls -- --at <dir>`,
  whose two tokens after `--` are positionals.

### 2.4 `lit show` — Show issue details

- Registration `register.go`, `app.AccessRead`. Handler `showLeaf`
  (`cli.go`).
- Args: exactly one positional id; flag `--field` (string, `""`, help:
  "Comma-separated field names (e.g. description) to print with no surrounding
  context; omit for the full detail view") (`cli.go`).
- Refusals: `len(positional) != 1` →
  `UsageError{"usage: lit show <id> [--field <name>[,<name>...]]"}` → exit 2
  (`cli.go`).
- Sync-staleness banner is printed first **only when `--field` is blank**
  (`cli.go`).
- Reads `GetIssueDetail(id)`; missing → exit 4 (`cli.go`).
- Dispatches `EventShowTicket` in **both** modes (`cli.go`).

**`--field` mode** (`printIssueFields`, `output.go`):
- Accepted field names and their renderings (`issueFieldNames`, `output.go`):
  `id`, `title`, `description`, `prompt`, `plan`, `type`, `topic`,
  `priority` (`Priority.String()`), `status` (`statusWord`: a leaf's status
  name, an epic's derived category token), `assignee` (raw, may be empty), `labels` (comma-joined, no
  spaces), `rank`, `lane`, `follows_up`, `created_at` (RFC3339), `updated_at`
  (RFC3339).
- Names are lowercased and trimmed (`output.go`).
- Unknown name →
  `UsageError{"unknown --field \"<x>\"; valid fields: <sorted list>"}` → exit 2,
  and **nothing is printed** because all fields are resolved before any write
  (`output.go`, sorted list from `sortedIssueFieldNames`,
  `output.go`).
- Exactly one field → the bare value, no label (`output.go`).
- Two or more → `name: value` lines, in the requested order, each value
  through `singleLine` except a long text field's (`storage.LongTextFields`:
  `description`, `prompt`, `plan`), which keeps its lines (`output.go`).
- No epic context, no parent block, no siblings (`cli.go`).

**Full-detail mode** (`printIssueDetail`, `output.go`), in exact order:
1. `<id>\n<title>\n\n`, the title through `singleLine`, then
   `type: …`, `topic: …`, `priority: …`, `labels: …` (comma-space joined, `-` if
   none), `archived: …` (RFC3339 or `-`), `deleted: …` (`output.go`).
2. If the issue is a **leaf** (`Capabilities().Status != nil`):
   `status: <statusWord>` and `assignee: <value or ->`; plus `resolution: <res>` only
   when a close recorded one (`output.go`).
   If it is a **container**: `children: %d finished, %d active, %d not started (%d total)`
   (`output.go`).
   Either way, then each line of `claim` — the ticket's lane claim line when the
   lane is held, none otherwise — which `showLeaf` reads through
   `laneClaimLines` (`claims_context.go`) and passes as
   `printIssueDetail(w, detail, claim []string)` (`cli.go`, `output.go`).
3. `unblocks: <ids>` — the IDs from `detail.Blocks` that are still `InPlay()`;
   omitted when empty (`output.go`, `openUnblockIDs` at `output.go`).
4. The `parent` group — one optional issue adapted to a slice and rendered by
   the shared group renderer, so the parent line carries a standing marker like
   every other relation line: `\nparent:\n- <id> [<standing>] <title>\n`, and,
   when the parent has one, its description indented by two spaces
   (`output.go`, `optionalGroup` at `output.go`).
5. `\ndescription:\n<text>\n` when non-empty (`output.go`).
6. `\nprompt:\n<text>\n` when non-empty (`output.go`).
7. The plan section (`printCurrentPlan`, `output.go`), printed only when the
   plan is non-empty: `\nplan (<label>, digest <digest>):\n<plan>\n`, where
   `<digest>` is `model.DigestPlan(plan)` — the 64 hex digits `lit verdict
   --plan` names the text by (§2.30) — and `<label>` is
   `planVersionLabel(storage.TextVersions(issue, events, storage.PlanField()),
   <digest>)` — `v<n>`, the number `lit history` shows the current text under. Then the reviews of that text: the entries of
   `detail.PlanReviews` whose `Judges(plan)` holds, in their order. None →
   `reviews of plan <label>: none — lit verdict records one\n`; otherwise
   `reviews of plan <label>:\n` then per review
   `- <verdict> [<reviewer> @ <Jan 2, 2006 3:04 PM MST, local>] laws: <laws>\n`,
   the reviewer through `singleLine`, `<laws>` from `joinLaws` (§2.30). Reviews
   of other plan texts are not printed here.
8. Group blocks, each rendered as `\n<label>:\n` followed by
   `- <id> [<standing>] <title>` lines, each through `singleLine`, and omitted entirely when empty
   (`printIssueGroup`, `output.go`), in this order:
   `children` (`output.go`), `blocked_by` (`output.go`),
   `blocks` (`output.go`), `redirect` (single optional target adapted to a
   slice, `output.go`, `optionalGroup` at `output.go`),
   `related` (`output.go`).
   `<standing>` is `issueStanding` (`output.go`): the retention name
   when the issue is frozen, else its state, and a closed state carries the
   resolution the close recorded as a `:<resolution>` tail —
   `[closed:duplicate]`, `[closed:superseded]`, `[closed:obsolete]`,
   `[closed:wontfix]` — with a bare `[closed]` for a close that recorded none.
   There is deliberately **no** `siblings` group here (`output.go`).
9. `\ncomments:` then `- <id> [<createdBy>] <body>` with each line of the body
   after its first indented two spaces (`hangLines`, `output.go`).
10. **No** history block — history lives behind `lit history` (`output.go`).
11. Then `writeEpicContext` appends the epic plan block (§2.5). The block is
    **resolved before step 1 writes anything** (`cli.go`), so the body and
    the block are all-or-nothing: a failure to build the block exits nonzero with
    neither printed, rather than after a partial body. The claim lines are read
    after the block is resolved and also before step 1 (`cli.go`), so a failure to
    read the lane's claim likewise prints no body. The staleness banner and any
    fired show-ticket workflow body are written before that point either way.

### 2.5 Epic-context block appended by `lit show`

`resolveEpicContext` (`epic_context.go`) and `writeEpicContext`
(`epic_context.go`):
- `epicViewFor(issue, parent)` (`epic_context.go`): a container shows its
  own children with no focused child; a leaf whose parent is a container shows the
  parent's plan with itself focused; anything else returns nil and **nothing is
  printed**.
- The target is resolved first, so the `ready.required_fields` policy is read
  from the store's config in force (`readyRequiredFields` → `readConfig`, `cli.go`)
  **only when a plan slice exists**. An issue in no epic reads no config, so an
  apply this lit cannot run on (for example one a newer lit made, with
  `snapshot.retention_budget <= 0` to this lit) does not affect `lit show` on it; for
  an epic member the same refusal fails the command, before any output.
- Prints a leading blank line then `renderEpicContext(ec)` (`epic_context.go`);
  a nil context (no plan slice) writes nothing.

`buildEpicContext` (`epic_context.go`):
- `GetRelationsByIDs([epicID])`; a missing epic → `storage.NotFoundError`
  (`epic_context.go`).
- The children run through `annotateIssues` (`cli.go`) — the same annotator set
  the workable pipeline uses — seeded with the epic's relations, which batches
  their relations; a child listed but absent → `storage.NotFoundError`.
- Per child, `classifyChildStatus(child, ClassifyReadiness(row.Annotations))`:
  any child that is frozen or not in the `not_started` category renders the
  word `issueStanding` composes, bracketed — archived/deleted → `[archived]` /
  `[deleted]`; otherwise its status name and, for a close that recorded a
  resolution, `:<resolution>` (`[review]`, `[closed]`, `[closed:wontfix]`). A
  not-started child gets the readiness verdict — ready →
  `[ready]`, otherwise `[blocked: <reason>[; <reason>…]]` over every blocking
  reason the annotation registry minted, phrased by `BlockingReason.Phrase`
  (`readiness.go`): `blocker <id> still open`, `earlier sibling <id> still
  open`, `missing <field>`, `needs-design`, `external`, and for a reason an
  epic above passes down, the epic's phrase followed by ` (via epic <epic>)`.
- Cross-epic edges: for the epic node and every child that is not closed, each
  open `BlockedBy` outside the epic membership set becomes a `BlockedFromOutside`
  edge, and each open `Blocks` outside becomes a `BlocksOutside` edge
  (`epic_context.go`). Membership = the epic id plus all child ids
  (`epicMemberIDs`, `epic_context.go`). Edges are sorted by
  (blocked, blocker) (`epic_context.go`).

`renderEpicContext` output shape (`epic_context.go`):
```
Epic: <epicID> — <epicTitle>
Why: <first non-blank line of epic description, leading '#'s stripped>

Children:
<child lines>
[Cross-epic dependencies block]
```
- The `Epic:` line and every child line go through `singleLine`
  (`epic_context.go`).
- `firstLine` strips whitespace and leading `#` characters (`epic_context.go`).
- Child line (`renderChildLine`, `epic_context.go`):
  `"    "` gutter (or `"  ▶ "` when focused), the status marker padded to
  `statusMarkerWidth` = `len("[closed]")` = 8, a longer marker overflowing it
  (`epic_context.go`), one space, the id, two
  spaces, the title, then `"  [lane: <lane>]"` when the lane is non-empty
  (`laneTag`, `epic_context.go`), then `"   (you are here)"` when focused.
- No children → `"  (none)\n"` (`epic_context.go`).
- Cross-epic block, omitted entirely when both directions are empty
  (`epic_context.go`):
```

Cross-epic dependencies:
  Blocks outside the epic:
    <blocked> blocked by <blocker>
  Blocked from outside the epic:
    <blocked> blocked by <blocker>
```
  Each subsection is omitted when its slice is empty (`epic_context.go`).

### 2.6 `lit history` — State-transition history

- Registration `register.go`, `app.AccessRead`. Handler `historyLeaf`
  (`cli.go`).
- Flags: `--version <field>@<n>`, given at most once (a repeat is refused, as on every `String` flag, `flagset.go`).
- Refusal: `len(positional) != 1` →
  `UsageError{"usage: lit history <id> [--version <field>@<n>]"}` → exit 2 (`cli.go`).
- `--version`, when given, is parsed before the store is read
  (`parseVersionRef`, `output.go`): the field must be one of
  `storage.LongTextFields()` — the editable fields whose row in the field
  table declares `LongText`, today `description`, `prompt` and `plan` (`fields.go`) —
  and the number an integer ≥ 1 in plain decimal digits (no sign, no leading
  zero); anything else is a `UsageError` → exit 2,
  whatever the id names.
- Reads `GetIssueDetail(id)` (`cli.go`).
- Output (`printIssueHistory`, `output.go`):
```
<id>
<title>

history:
```
  then `printHistoryTrail` (`output.go`): per event
  `- [<actor> @ <Jan 2, 2006 3:04 PM MST, local>] <action> <reason>` with newlines
  in the reason escaped to `\n`; an event with no `Action` displays the literal
  `update` (`output.go`). Then per change,
  `    <field>: <from or -> → <to or ->` (`output.go`) — except a change to a
  long text field, which prints each side as `v<n>`, its version number, or
  `-` when empty, and no text (`versionLabel`, `output.go`).
- Each entry of `detail.PlanReviews` is one more row of the same trail,
  `- [<reviewer> @ <Jan 2, 2006 3:04 PM MST, local>] verdict <pass|fail> on plan <label> — laws: <laws>`,
  the reviewer through `singleLine`, `<laws>` from `joinLaws` (§2.30), and
  `<label>` from `planVersionLabel(versions["plan"], review.PlanDigest)`
  (`output.go`): `v` and the 1-based index of the first plan version whose
  `model.DigestPlan` equals the digest, or, when none does,
  `of a text its history does not hold (<digest>)`. No plan text is printed.
  Event rows and review rows are stable-sorted together by their `CreatedAt`
  (`slices.SortStableFunc`, `time.Time.Compare`), events first in the input, so
  on an equal instant an event precedes a review (`printHistoryTrail`,
  `output.go`).
- Then, when any long text field holds a version other than its current
  text, a blank line, `versions:`, and per such field in table order
  `    <field>: <N> versions — lit history <id> --version <field>@<n> prints one`
  (`1 version` when N is 1) (`output.go`).
- An empty event slice prints just the header (`output.go`).
- With `--version <field>@<n>`: prints version n's text bare, newline-terminated
  (`printFieldVersion`, `output.go`). The versions are `storage.TextVersions`
  (`internal/storage/plan_review.go`): each distinct non-empty text the field's changes move
  between — `from`, then `to`, in event order — then the issue's current text
  if not already among them, so a field never changed holds one version. n
  past them is `storage.VersionNotFoundError` → exit 4, reason `version_not_found`,
  message
  ``<id> has no <field>@<n>: its record holds <N> versions of <field>, numbered from 1; `lit show <id> --field <field>` prints the current text``.

### 2.7 `lit update` — Update issue fields

- Registration `register.go`, `app.AccessWrite`. Handler `updateLeaf`
  (`cli.go`). Description: `helptext/update.txt`, which points at
  `lit import --path <file.yaml>` for editing many issues.
- Flags (`cli.go`): `--title`, `--description`, `--prompt`, `--plan` (help
  `planUsage`, as on `lit new`), `--description-file`, `--prompt-file`,
  `--plan-file`, `--type` (default `""`), `--priority` (int, default 0), `--assignee`, `--labels`,
  `--lane`, `--status` (registered only to intercept it; help text
  "(removed) change status with the transition verbs: lit start|done|close|open"),
  `--reason` ("Reason recorded on the field-change event"), and `--by`.
- Refusals:
  - `len(positional) != 1` → `UsageError` with the usage line
    ``"usage: lit update <id> [--title <text>] [--description <text> | --description-file <path|->] [--prompt <text> | --prompt-file <path|->] [--plan <text> | --plan-file <path|->] [--type <task|feature|bug|chore|epic>] [--priority <normal|urgent>] [--assignee <user>] [--labels <csv>] [--lane <key>] [--reason <text>] (to edit many issues' fields: `lit import --path <file.yaml>`)"``
    (`cli.go`); the parenthetical is `bulkEditGuidance` (`bulk.go`), shared with
    `lit bulk`'s usage.
  - `--status` present (detected via `fs.Visit`) → `UsageError{statusViaVerbsGuidance}`
    → exit 2. Verbatim text: "lit update no longer changes status — the transition
    verbs are the single enforcer of the transition guardrails. Use: `lit start
    <id>` (claim → the first active status), `lit done <id>` (finish → the first finished status), `lit close <id>
    --resolution <duplicate|superseded|obsolete|wontfix>` (close with an outcome),
    `lit open <id>` (reopen)" (`cli.go`).
  - No field flag at all → `UsageError{"lit update requires at least one field flag; " + usage}`
    → exit 2 (`cli.go`). Note `--reason` alone does not count: `Reason`
    is set unconditionally but `Change.IsEmpty()` governs (`cli.go`,
    `cli.go`).
- **Only visited flags are applied.** Each visited flag sets a pointer on
  `storage.UpdateIssueInput` (`cli.go`):
  - `--title` / `--description` / `--prompt` / `--plan` set the raw value (no trimming at
    the CLI) (`cli.go`); `--description-file` / `--prompt-file` / `--plan-file` set the file's or
    stdin's raw bytes the same way, refusing blank text (`longtext.go`).
  - `--type` parses via `model.ParseIssueType` → `model.ValidationError` on a bad
    value (`cli.go`).
  - `--priority` parses via `model.ParsePriorityName` (`cli.go`).
  - `--assignee` is trimmed and honored **verbatim** — session-identity resolution
    is deliberately *not* applied here, so an empty value clears the assignee
    (`cli.go`).
  - `--labels` CSV replaces the whole label set (`cli.go`).
  - `--lane` trimmed (`cli.go`).
- The `Change.Actor` is `resolveActor()` — session identity else `--by` else `""`
  (which the store normalizes to `unknown`) (`cli.go`).
- Applies via `Store.Apply(ctx, id, change)` (`cli.go`).
- Dispatches `EventTicketUpdated` (`cli.go`), prints the summary line,
  emits the `update` breadcrumb (`cli.go`).

### 2.8 `lit rank` — Reorder an issue's rank

- Registration `register.go`, `app.AccessWrite`, dispatched by `rankDispatch`
  (`cli.go`) to `rankLeaf`.
- If `args[0] == "set"`, `rankDispatch` returns `rankSetLeaf()` with `args[1:]` (`cli.go`).
- Flags (`cli.go`): `--top` (bool, "Move to highest rank"),
  `--bottom` (bool, "Move to lowest rank"), `--above` (string, "Rank above this
  issue ID"), `--below` (string, "Rank below this issue ID").
- Refusals:
  - `len(positional) != 1` →
    `UsageError{"usage: lit rank <id> --top|--bottom|--above <id>|--below <id>"}`
    → exit 2 (`cli.go`).
  - Number of *visited* mode flags ≠ 1 →
    `ValidationError{"exactly one of --top, --bottom, --above, --below is required"}`
    → exit 3 (`cli.go`). Note this counts presence, not truthiness, so
    `--top=false` still counts.
  - Surplus positionals refused by `refuseSurplusPositionals` (`register.go`),
    called from `parseLeaf` (`register.go`).
- Store calls (`cli.go`): `RankToTop`, `RankToBottom`,
  `RankAbove(issueID, *above)`, `RankBelow(issueID, *below)`. The relative forms
  return a `storage.RankMove{MovedID, AnchorID}`.
- **Frame substitution reporting** (`cli.go`):
  - If `move.MovedID != issueID`:
    `"<issueID> is inside <MovedID>; ranked the epic <MovedID> instead, leaving its internal order unchanged\n"`
  - If a named anchor was given and `move.AnchorID != namedAnchor`:
    `"<namedAnchor> is inside <AnchorID>; ranked relative to the epic <AnchorID> instead\n"`
  - (Asserted in `rank_frame_test.go`.)
- Then re-reads `GetIssue(move.MovedID)`, prints its summary line, emits the
  `update` breadcrumb (`cli.go`).

### 2.9 `lit rank set <id1> <id2> [...]`

- Handler `rankSetLeaf` (`cli.go`). Declares `positionals: allPositionals`
  (`cli.go`), the unbounded ceiling defined at `register.go`.
- Refusal: fewer than 2 positionals →
  `UsageError{"usage: lit rank set <id1> <id2> [<id3> ...]"}` → exit 2
  (`cli.go`).
- Calls `Store.RankSet(ctx, positional)` — atomic; stacks the named issues at the
  top in the given order (`cli.go`, doc at `cli.go`).
- Output, by `printRankSet` (`cli.go`, shared with `lit import`'s YAML
  bulk path): for each resolution where `RankedID != NamedID`,
  `"<NamedID> is inside <RankedID>; ranked the epic <RankedID> instead, leaving its internal order unchanged\n"`;
  then `"ranked %d %s at the top of %s in order: <comma-joined RankedIDs>\n"`,
  the noun `issue` for one id and `issues` otherwise, the frame by
  `frameLabel`; then the `update` breadcrumb (`cli.go`).

### 2.10 Transition commands — `start`, `done`, `close`, `open`, `move`, `archive`, `unarchive`, `delete`, `restore`

All nine route through one handler `transitionLeaf(spec)`
(`cli.go`), registered via `r.transitionCmd(spec)` with
`app.AccessWrite` (`register.go`).

Registry rows and summaries:
- `start` — "Start a ticket: assign it to you (see --by) and claim its lane for this checkout", group `operations` (`register.go`)
- `done` — "Finish work (success path; from any non-closed state)" (`register.go`)
- `close` — "Close without finishing (wontfix / obsolete / duplicate; from any non-closed state)" (`register.go`)
- `open` — "Reopen issue(s)" (`register.go`)
- `move` — "Move a ticket to another status of its category" (`register.go`)
- `phase` is retired: `retiredSpec("phase", …)` keeps it registered and
  hidden, and running it returns `RetiredCommandError` → exit 3, reason
  `retired_command`: ``the "phase" command has been retired; a ticket's phase is its status now: move it with `lit move <id> --to <status>` `` (`register.go`, `errors.go`).
- `archive` — "Archive issue(s)", group `retention` (`register.go`)
- `unarchive` — "Unarchive issue(s)" (`register.go`)
- `delete` — "Delete issue(s)" (`register.go`)
- `restore` — "Restore deleted issue(s)" (`register.go`)

The `retention` group also holds `purge`, which is not a transition and does not
route through `transitionLeaf` — §2.29.

**Common flags on every transition** (`cli.go`):
`--reason` (string, `""`, "Transition reason") and `--by`.

**Per-spec flags** (`cli.go`):
- `start`, `move` and `done` add `--take` (bool,
  `false`, help "Confirm acting on a ticket whose lane another checkout holds
  right now (required for non-interactive callers; without it an interactive
  terminal is prompted instead)"), registered once by `withHoldGate`
  (`claims_takeover.go`). `start`'s action is
  `model.Start{Assignee: actor()}`, `actor` being the `--by` resolver
  `transitionLeaf` passes to `registerFlags` (`cli.go`).
- `move` adds `--to` (string, `""`, "Status to move the ticket to (required):
  another status of the category it is in"); the value goes through
  `model.ParseStatusName`, a refusal (a blank `--to` included) →
  `UsageError{"<usage>\n<parse error>"}` → exit 2, and the action is
  `model.Move{To: name}` (`moveSpec`, `cli.go`). A name the workspace's set
  does not define (`UnknownStatusError`) and one in another category
  (`CategoryMoveError`, naming `lit start`, `lit done` (or `lit close`), or
  `lit open`) are refused by `Apply` (`internal/model/lifecycle/status_states.go`).
- `close` adds `--resolution` (string, `""`, "Close resolution (required):
  duplicate|superseded|obsolete|wontfix") and `--of` (string, `""`, "Canonical
  ticket a duplicate/superseded close redirects to (required for those, rejected
  otherwise)") (`registerCloseOutcomeFlags`, `cli.go`).
- `done`, `open`, `archive`, `unarchive`, `delete`, `restore` register **no**
  extra flags — `fixedAction` (`cli.go`). Passing e.g.
  `lit done --resolution x` is therefore an unknown-flag `UsageError` → exit 2.

**Argument handling** (`cli.go`): after parsing, exactly one remaining
positional is required; otherwise `errors.New("usage: lit <name> <id> [--reason <text>]")`
— a **plain error**, so exit code 1, not 2.

**Sequence** (`transitionLeaf`, `cli.go`; the pre-read, the hook, `Apply` and the
`afterApply` call run in `applyTransition`, `cli.go`, which every `lit bulk`
transition row runs per id — §2.21):
1. `GetIssue(issueID)` pre-read (`cli.go`) — missing → exit 4.
2. `buildAction()` (`cli.go`).
3. `authorize(ctx, stdout, ap, issueID, prior)` — §2.11 (`cli.go`).
4. The `afterApply` the hook returned is called after step 5 with the
   written ticket and the `Handover` `Apply` reported. For `start` its notice
   is `transferNotice(standing, handover)` (`claims_context.go`): when `Apply`
   reported a handover and the lane's standing names its predecessor as the
   holder (`Handover.Live`, `internal/claims/claimant.go`),
   `"claim transferred: %s -> %s\n"` with both sides rendered by
   `describeClaimant` (`claims_render.go`),
   which names the assignee when there is one, the checkout via `nameCheckout`
   (`claims_render.go`) when there isn't or alongside it, and the
   literal `"the public checkout"` — never `"(unassigned)"` — for a prior
   claimant with no assignee and no minted token. A failed `Apply` returns
   before it, so it announces nothing.
5. `actor := resolveActor()`; `Store.Apply(ctx, issueID, Change{Action, Actor, Reason})`
   (`cli.go`).
6. If the action is a `StatusAction`, dispatch the transition occasion
   (`cli.go`).
7. Write the transfer notice string, then `printIssueSummary`
   (`cli.go`).
8. If the action is a `StatusAction` and the written issue's category is
   `model.CategoryFinished` (`done`, `close`, and a `move` between finished
   statuses), re-read `GetIssueAdjacency` and print the close adjacency block
   (`cli.go`) — §2.12.
9. Breadcrumb per `transitionBreadcrumbTopics` (`cli.go`).

**Close outcome validation** — `closeOutcomeFromFlags(resolution, target, usage)`
(`cli.go`), shared with `bulk close` through `closeSpec` (`cli.go`, `bulk.go`):
- `model.ParseResolution` failure → `UsageError{"<usage>\n<parse error>"}` → exit 2
  (`cli.go`). For `lit close`, the usage string is
  `"usage: lit close <id> --resolution <duplicate|superseded|obsolete|wontfix> [--of <canonical-id>] [--reason <text>]"`
  (`cli.go`). A missing `--resolution` therefore fails through this path —
  `--resolution` is effectively required.
- Redirecting resolutions (`duplicate`, `superseded`) with a blank `--of` →
  `UsageError{"closing as <res> redirects to a canonical ticket — name it with --of"}`
  (`cli.go`).
- A non-blank `--of` on a terminal resolution (`obsolete`, `wontfix`) →
  `UsageError{"--of applies only to duplicate/superseded closes, not <res>"}`
  (`cli.go`).
- Outcome construction: `duplicate` → `model.Duplicate{Of: target}`;
  `superseded` → `model.Superseded{By: target}`; `obsolete` → `model.Obsolete{}`;
  `wontfix` → `model.Wontfix{}` (`cli.go`). An unreachable default
  returns `fmt.Errorf("resolution %q has no close outcome", parsed)`
  (`cli.go`).

**Store-level refusals reaching every transition:**
- An archived or deleted issue rejects any status action with
  `model.FrozenIssueError`: ``issue <id> is archived, so its status cannot
  change: run `lit unarchive <id>` first`` (or `deleted` and `lit restore`)
  (`internal/model/model.go`). For `start` it answers before the takeover
  gate, so a frozen ticket in a lane another checkout holds is refused, not
  offered a takeover (`claims_takeover.go`).
- A container (epic) rejects any status action with `ContainerActionError`
  (`internal/model/model.go`).
- The redirect target must exist, must not be the closing issue itself, and must
  not be deleted: `"closing as <res> requires a canonical target issue to redirect
  to"`, `"cannot redirect <id> to itself"`, `"cannot redirect <id> to <target>:
  the canonical issue is deleted"` (`internal/store/store.go`,
).
- `archive` on a deleted issue → `"cannot archive deleted issue"`;
  `unarchive` on a deleted issue → `"cannot unarchive deleted issue"`
  (`internal/model/lifecycle/retention.go`).
- **There is no from-state precondition on `done`.** `Store.Apply` performs no
  status-precondition check (`internal/store/store.go`), and
  `applyStatusAction` refuses only a `move` (to an undefined status, by
  `Move.Target` in `internal/model/lifecycle/action.go`, or across categories)
  (`internal/model/lifecycle/status_states.go`). A transition into
  the category the ticket is already in, or a move to its own status, leaves
  the status unchanged, and one that also leaves the claimant unchanged records nothing
  (`status_states.go`, `internal/store/store.go`).
- **`done` reads no plan review.** `doneSpec.authorize` → `withHoldGate(authorizeDone)`; past the hold gate, `authorizeDone` owes nothing: it prints no notice and records no fact. Plan reviews are recorded and read by nothing on the done path.

### 2.11 The hold gate on `lit start`, `lit move` and `lit done`

`startSpec`, `moveSpec` and `doneSpec` are built with `withHoldGate`, which
runs `authorizeHold(ctx, inv, ap, issueID, prior, action, *take)`
(`claims_takeover.go`) ahead of the verb's own hook:
1. `landable(prior, action, self, set, at)` — `claims.PlanStatus` under the
   status set in force, at the gate's instant `at` — so a transition that cannot land is refused first; one that
   records nothing is not gated, except a `start`.
2. `LaneFamily(issueID)`, parsed by `claims.NewLane(issueID, family)`, then
   `gatherCheckouts(env, stdout, ap)`.
3. `relationOf(standing, ownAttribution(ap))` (`claims_takeover.go`), the one
   reading of a standing against this checkout, shared with routing:
   - `Held` by this checkout, whichever session acts in it, or anything that is
     not `Held` (`Unclaimed`,
     which is also what a lane whose claim has expired derives) → no ceremony:
     the transition proceeds and prints nothing about the lane.
   - `Held` by another checkout → `confirmFreshTakeover`
     (`claims_takeover.go`) on the line `heldByLine` renders,
     `<id> is held by <checkout> (verified: <verb> <issue-id> <age> ago)`, the
     parenthesis being `claimEvidence` (`claims_render.go`):
     - `--take`, at a terminal or not → proceeds; `"<line> — taking over (--take)\n"`
       is printed after Apply, ahead of what the verb itself prints.
     - Non-interactive stdout (`!isTerminal(stdout)`) and no `--take` →
       `takeoverUnconfirmedError` "<line> — pass --take to take it over"
       → exit 3, reason `takeover_unconfirmed`.
     - Interactive and no `--take` → `askYesNo(stdin, stdout, line+"\ntake it over?")`, `stdin` the invocation's
       (`claims_takeover.go`) prints `"<line>\ntake it over? [y/N] "`, reads a
       line from stdin; a read error other than EOF →
       `"read confirmation: %w"`; an answer not starting with `y`
       (case-insensitive, trimmed) → `takeoverUnconfirmedError` "takeover declined" → exit 3,
       reason `takeover_unconfirmed`.
4. Returns what the start owes after Apply: the `--take` takeover line, if any, then
   `transferNotice(standing, handover)`
   (`claims_context.go`), which is `claim transferred: <old> -> <new>`, each side a
   checkout, when `Apply` reported a handover to another checkout and the standing
   names the handover's predecessor as the lane's holder, and empty otherwise. `transitionLeaf` writes it after Apply
   (`cli.go`), so a start on a lane whose claim has expired, or that a later start
   elsewhere in the lane took, announces no transfer, whatever the row's history
   records.

There is no "stale-informed" path. Until links-claims-y6yz an expired claim derived
its own standing, and `start` on such a lane printed the lapsed holder's claim line
tagged `(stale)` plus `check for unmerged branches or PRs on this lane before building
on it`; an expired claim is not a claim, so both the standing and the printout are gone.

Claim line format — `formatClaimLine(cc, lane, now)` (`claims_render.go`):
returns `false` (no line) for anything but a `Held` lane — an `Unclaimed` lane,
including one whose claim has expired, prints nothing. Otherwise
`"<prefix> · <evidence>[ · <lane progress>]"` (`claimLineOf`) where:
- prefix (`claimPrefix`, `claims_render.go`), first match wins:
  `"claimed by this checkout"` when `relationOf(held, self)` is `laneOurs`;
  `"claimed by another checkout on this machine: <path> (<branch or
  'detached HEAD'>)"` when the holder resolves to a live local worktree;
  `"claimed elsewhere: <name>"` for another identified holder, `<name>` being
  `nameCheckout(by)` (`claims_render.go`), the stream's first 8 chars; and
  `"claimed: the public checkout (unaddressed)"` when `by` is the zero
  Attribution (an unattributed establishing event), which has no address
- evidence: `claimEvidence(held, now)` (`claims_render.go`),
  `"verified: <verb> <issue-id> <age> ago"` from `held.LastActivity` — `<verb>`
  is `string(Action)`, the event's verb as `lit history` records it: `start`,
  `done` or `move`;
  `<age>` is
  `humanizeCoarseDuration(now - LastActivity.At)`
- lane progress: `"<activeID> in progress, <done>/<total> done"` or
  `"<done>/<total> done"`; empty for a zero LaneProgress
  (`claims_render.go`).

`gatherClaimContext` (`claims_context.go`) builds evidence from the queue's
issue graph — **all** issues including archived and deleted, and each one's
parent — and all events (`readEvidence`, `claims_context.go`), reads config,
enumerates live checkouts. If checkout enumeration fails it prints to **stdout**:
`"warning: could not enumerate local checkouts (<err>) — claim liveness check and local addresses skipped, freshness alone governs\n"`
and continues with zero local checkouts (`claims_context.go`).

### 2.12 Close/done adjacency block

`printCloseAdjacency(w, adjacency)` (`output.go`), printed after the summary
line for `done` and `close`, each group omitted when empty:
- `\nparent:\n- <id> [<state>] <title>` (`output.go`)
- `\nsiblings:` — only the `InPlay()` siblings (`output.go`)
- `\nredirect:` — the redirect target if any (`output.go`)
- `\nrelated:` (`output.go`)
- `\nunblocks: <comma-joined ids of still-live dependents>` (`output.go`)

### 2.13 `lit backlog` — Workable backlog

- Registration `register.go`, `app.AccessRead`, handler
  `workableLeafFn(backlogView)`. Summary: "List the workable backlog in
  priority/rank order (blocked items inline)".
- `backlogView` preset (`workable.go`):
  `hasLimit: true`, `hasColumns: true`, render = `printBacklogOutput`
  (rows reach it in the gather's order, by priority, then rank), columns = `id, state, title` (the projection when
  `--columns` names none; `lit ls` and `lit next` default to
  `defaultColumns()`, `id, state, topic, title`), occasion = `backlogOccasion()`.
- Flags (`workableLeaf` → `registerWorkableFilter`, `workable.go`):

| Flag | Type | Default | Effect |
|---|---|---|---|
| `--assignee` | string array | `nil` | Assignee set, comma-separated and/or repeated, via `parseAssigneeSet` as on `lit ls` |
| `--type` | string array | `nil` | Type set, comma-separated and/or repeated, via `parseIssueTypeSet` as on `lit ls` |
| `--status` | string array | `nil` | "Filter by status, comma-separated or repeated: an unfinished status of the workspace, or a category: not_started\|active" |
| `--labels` | string array | `nil` | Label set (ALL must match), comma-separated and/or repeated, via `parseLabelSet` as on `lit ls` |
| `--all` | bool | `false` | "Ignore the focus scope and list the whole queue" |
| `--limit` | int | `0` | "Limit results" — applied **after** ordering; read by `query.ParseLimit`, so a negative value → `parse --limit: %w` → exit 3 (`workable.go`) |
| `--columns` | string | `""` | "Comma-separated output columns" |

- Refusal: any positional argument → `UsageError{view.usage()}` (`workable.go`).
  `usage()` builds `"usage: lit backlog [--type ...] [--status ...] [--labels ...] [--assignee <user>] [--all] [--limit N] [--columns ...]"`
  (`workable.go`).
- `--status` takes the grammar `lit ls --status` takes, parsed by
  `parseUnfinishedStatusFlag` (`cli.go`), which parses with `parseStatusFlag`
  and checks the criteria against the status set in force: a status name the workspace does not define → the
  `UnknownStatusError` refusal; `finished`, or a status the set puts in
  finished → `"<x> matches only finished tickets, and this lists unfinished
  work: name not_started, active, or a status in one"`; both
  `model.ValidationError` prefixed `parse --status: ` → exit 3
  (`storage.CheckUnfinishedCriteria`, `status_criteria.go`).
- A bad member of `--type`, `--assignee` or `--labels` (unknown type, blank
  slot) → `model.ValidationError` → exit 3, the same refusal `lit ls` gives
  (`workableFilterFlags.parse`, `workable.go`; `cli.go`).
- Prints the sync-staleness warning first (`workable.go`).
- Runs the shared workable pipeline (§1.18) via `gatherWorkableAnnotated`
  (`workable.go`), then `gatherClaimContext` over the queue's `graph`
  (`workable.go`). The focus scope
  then partitions the rows,
  `scopeFor(all).owning(ownScope(cc.standings, cc.self)).partition(rows, details)`
  (`ready_state.go`), which reads each row's lane as
  `model.LaneOf(row.Issue, details[row.ID].Parent)`: `--all` resolves to the
  zero `focusScope`, which holds every row; otherwise a row is in scope when it
  is on the focus path or its lane is one this checkout holds or another lane
  of that lane's epic (`ownWork.covers`, `next_route.go`). The excluded rows
  are counted in the notice and recorded by id on the event.
  Order, keep and `--limit` run on the in-scope rows, in that order.
- Dispatches `EventShowBacklog` after rendering (`workable.go`).

**Output** (`printBacklogOutput`, `backlog.go`):
1. The `backlogPreamble` verbatim (`backlog.go`):
```
Backlog by priority, then rank, highest first; blocked rows keep their place, so the order shows why.
Rows are indented under their epics; a line under an epic holds for every row beneath it.
ready: nothing blocks it · queued: waits for the row directly above it · blocked: waits for something else. Any other reason a row waits for is under it or on its epics' lines.
A lane another checkout holds refuses `lit start` without --take. Use `lit next` to pick work.
```
2. The focus notice, one line, printed on every run (`focusNotice.line`,
   `backlog.go`): a scope clause, an own-work clause, then a trim clause. The scope clause is
   one of:
   - unfocused, nothing trimmed: `Nothing is hidden: every workable item is listed.`
   - unfocused, `--limit` trimmed rows: `Every workable item is in scope.`
   - focused, `--all` given: `Focus is on %s; this run bypassed it and lists the whole queue.`
   - focused: `Focused on %s — listing only its unfinished prerequisite path and this checkout's lanes with the rest of their epics, by priority, then rank; %d workable row(s) outside them are not shown (%s for the whole queue).`

   The first `%s` is the focus goals' ids joined by `", "`
   (`focusScope.describe`, `ready_state.go`), `%d` is the count of rows the
   partition excluded, and the last `%s` is the escape `` `lit backlog --all` ``,
   backticks included (`workable.go`). The own-work clause is empty when no
   kept row is off the focus path, else a space and then
   `Off that path but in this checkout's lanes or their epics: %s.`,
   where `%s` is the ids of the rows kept before `--limit` that the scope
   holds only through `ownWork.covers`, joined by `", "` (`ownClause`,
   `backlog.go`). The trim
   clause is empty when `--limit` cut nothing, else a space and then
   `--limit trimmed this run: %d more workable row(s) are not shown.`, where
   `%d` is the rows `--limit` cut after keep (`trimClause`, `backlog.go`).
3. A rule of 80 `─` characters, then a blank line (`backlog.go`).
4. If no row survived: one line from `focusNotice.emptyLine` (`backlog.go`) —
   `(nothing workable on the focus path — %d row(s) off it, %s to see them)`,
   with the excluded count and the same escape, when the scope is
   active, `--all` was not given and the partition excluded at least one row;
   else `(backlog empty)`. The output does not stop there: step 7 still runs.
5. Otherwise, the rows in order, laid out under their epics by
   `layoutBacklog` (`backlog.go`), a pure function from the view's input to
   its lines and how many rows it judged each verdict; `printBacklogOutput`
   only writes the lines, and hands the counts to the runner, which records
   them as `<view>.rows_ready`, `.rows_queued` and `.rows_blocked`
   (`verdictCounts.record`). Each row is read once into a `printedRow`
   (`printedRowsOf`, `backlog.go`): its path, its lane and its blocking
   reasons, which the headers above it and its own verdict both read. The
   path is the epics above it, outermost first (`epicPathsOf`, read off the
   gather's `epicChains` and the epics' loaded relations); a row without a
   path or without relations panics (`epicPaths.of`). One indent is four
   spaces (`contextIndent`, `output.go`); a line at depth `d` starts with `d`
   indents (`indentAt`).
   - Before each row, the epic headers on screen are cut back to the longest
     prefix they share with the row's path (`sharedDepth`), and each epic of
     the path past it opens: a header line `<epicID>  <epicTitle>` at its
     depth, then that header's reason lines one indent deeper. A run of an
     epic that resumes after other rows interrupted it opens its header
     again; a row under no epic sits at depth 0.
   - A header's reasons are the reasons the epic passes down (`Via` = the
     epic) that EVERY row of its run carries — the rows from here on whose
     path has the epic at that depth — compared by kind, detail and the epic
     they came through (`sharedPassedReasons`, `sameReason`). The header line
     words them as the epic's own, with no ` (via epic …)` suffix
     (`epicHeader.reasonLines`); the reasons it holds keep their `Via`.
   - The row line: `"%s%2d. %-7s  %s"` — the row's indent, the right-aligned
     1-based index, the verdict padded to the widest verdict's width
     (`verdictWidth`, read off the `verdicts` table), then the resolved
     columns joined by two spaces.
   - The verdict (`judgeRow`, `backlog.go`) reads the row's blocking reasons,
     the id of the row printed directly above it (`backlogRun.row`) and the
     headers open above it: `ready` when there is no reason; `queued` when
     one reason is an earlier same-lane sibling (`Via` empty) whose id is the
     row above; `blocked` otherwise. A reason a header states still counts
     toward the verdict. `judgeRow` also returns the reasons the screen does
     not already say: all of them less that sibling, which the row above is,
     and less any reason an open header states (`epicHeader.stating`).
6. Then the row's context block, one indent deeper than the row, each line
   omitted when empty:
   - the reasons `judgeRow` left it to say, as `reasonLines` (`backlog.go`)
     says them — on a row or on a header alike:
     - `blocked: <reasons joined by "; ">` — the non-dependency reasons
       through `BlockingReason.Phrase` (`nonDependencyPhrases`): `missing
       <field>` for `MissingField`, `needs-design` for `NeedsDesign`,
       `external` for `External`, and `earlier sibling <id> still open` for
       `EarlierSiblingPending`, each followed by ` (via epic <epic>)` when
       passed down and not stated on a header
     - `blocked by: <ids joined by ", ">` (`dependencyLabels`,
       `readiness.go`, through `idListLine`, `output.go`, the formatter
       `lit next`'s `blocked by:` line uses), likewise suffixed when passed
       down
   - `<status>: <age truncated to minute>[ (ORPHANED)]` for rows in the
     `active` category, `<status>` the row's status name (`inProgressSuffix`
     at `ready_state.go`); the `(ORPHANED)` suffix is withdrawn when somebody
     holds the row's lane, since the claim line beneath names them
   - the claim line, stated once per run of a lane (`backlogRun.advance`,
     `openingRun`, `backlog.go`): a row prints it only when its lane differs
     from the row above's, and the first row is compared against an empty
     run. `<claim line>` when the lane is Held, or `unclaimed` when it is not
     and the row above's lane is (`claimStatement`, `backlog.go`)
   - `unblocks: <ids of rows that depend on this one>` — derived from the
     classified open-dependency facts of the whole workable queue, before any
     narrowing, so the line survives a filter or a limit that cuts the
     dependent row (`deriveQueueFacts` at `queue_facts.go`, read back through
     `queueFacts.Unblocks` at `queue_facts.go`)
7. Finally, when the whole workable queue holds at least one rank inversion —
   counted by `queueFacts.RankInversions` (`queue_facts.go`) before any
   narrowing, so a scope, filter or `--limit` does not lower it:
   ``"\nWarning: %d rank inversion(s) — dependencies ranked below their dependents. Run `lit doctor --fix` to repair. <agent-instructions>This command is idempotent and safe to run without confirmation.</agent-instructions>\n"``
   (`printRankInversions`, `ready_state.go`).

Lane for the claim line is `model.LaneOf(entry.Issue, details[entry.ID].Parent)`
(`backlog.go`).

### 2.14 `lit next` — Print the next workable leaf

- Registration `register.go`, `app.AccessRead`, handler `nextLeaf`
  (`next.go`). Summary: "Print the next workable leaf to lit start, serving this checkout's lanes first".
- Flags (`registerWorkableFilter` in `next.go`):

| Flag | Type | Default | Effect |
|---|---|---|---|
| `--assignee` | string array | `nil` | as `backlog` |
| `--type` | string array | `nil` | as `backlog` |
| `--status` | string array | `nil` | "Filter by status, comma-separated or repeated: an unfinished status of the workspace, or a category: not_started\|active" |
| `--labels` | string array | `nil` | as `backlog` |
| `--all` | bool | `false` | "Ignore the focus scope and route over the whole queue" |

- The filter flags go through the same `workableFilterFlags.parse` refusals as
  `backlog` (`next.go`). **No** `--limit`,
  **no** `--columns`.
- Refusal: any positional → `UsageError{nextUsage}` → exit 2, where `nextUsage` =
  `"usage: lit next [--type ...] [--status ...] [--labels ...] [--assignee <user>] [--all]"`
  (`next.go`), declared as the leaf's `usage` rather than checked inline
  (`next.go`).
- Retired flag: `--continue` is intercepted at the shared parse boundary as
  `UnsupportedError` → exit 3, message
  ``"--continue is retired; claim routing already serves your checkout's lanes first in `lit next` — run `lit next` with no flag"``
  (`next.go`).
- Prints the sync-staleness warning first (`next.go`).
- Parses the filter into `asked` (`workableFilter.criteria`), then gathers the
  whole workable queue, unfiltered — rows, relation details, **and the focus
  scope** — via `gatherWorkableQueue` (`next.go`, `cli.go`), then the claim
  context over the queue's `graph` (`next.go`), and then routes (`next.go`):
  `routeNext(rows, details, epics, cc.standings, cc.self, scope.scopeFor(*all), asked)`.
  `scopeFor(true)` returns the zero `focusScope`, which holds every row
  (`ready_state.go`).

**`NextOutcome`** — a sealed sum interface (`next_route.go`,
`next_route.go`) with **eight** cases:

| Case | Fields | Meaning |
|---|---|---|
| `ServedFromClaim` | `Row` | a ready ticket in a lane this checkout already holds — step 1 (`next_route.go`) |
| `ResumedOwnWork` | `Row` | a ticket already in flight in a lane this checkout holds, handed back to its holder — also step 1 (`next_route.go`) |
| `ServedFromEpicLane` | `Row`, `Lane model.LaneID` | a pick from a different lane of the same epic this checkout already holds a lane in — step 2. The epic is `Lane.Epic()`; there is no `Epic` field (`next_route.go`) |
| `ServedFromNewLane` | `poolPick` (`Row`, `Lane model.LaneID`, `Scope focusScope`) | a ticket in a lane this checkout does **not** hold — produced by step 4 alone; `Scope` is the scope the pool was partitioned by (`next_route.go`) |
| `ServedFromDependency` | `Row`, `Lane model.LaneID`, `Gates string` | step 1b's or 2b's on-path dependency; `Gates` is the id of the blocked row it unblocks, so the pick explains itself (`next_route.go`) |
| `ServedPastExhaustion` | `poolPick`, `Exhaustion Exhausted` | the checkout's own epic(s) have open work, none of it reachable, and the global pool has a ready ticket outside them — step 3 (`next_route.go`) |
| `ServedPastNarrowing` | `poolPick`, `Narrowing Narrowed` | steps 1–2b serve nothing the filter selects, the same steps over the whole queue would serve `Narrowing.Hidden`, and the global pool has a ready ticket the filter selects — step 3 (`next_route.go`) |
| `Exhausted` | `Epics []string`, `Progress claims.Progress`, `Blocked []blockerReach`, `Held []rowReach`, `OffPath []string`, `Narrowing *Narrowed` | the same, with nothing the filter selects ready in the global pool either — step 3; `Narrowing` is the pool's pick over the whole queue, if any, and `OffPath`, set only when there is none, is the rows outside the scope a focus label withheld from the pool (`next_route.go`) |
| `Narrowed` | `Hidden annotation.AnnotatedIssue` | no step serves a row the filter selects, and the same steps over the whole queue serve `Hidden` — step 3, with nothing the filter selects ready in the global pool either, or step 4 (`next_route.go`) |
| `NoWork` | `Unreachable []rowReach`, `OffPath []string` | the global pool produced nothing — step 4; `OffPath` is the rows a focus label kept out of the pool (`next_route.go`) |

`Exhausted`, `Narrowed` and `NoWork` implement `error` and travel outward as themselves
rather than being rendered into a generic error (`next_route.go`,
`next_route.go`).

**Admission** — `capacityFor(row, standing, self) capacity`
(`next_route.go`) is the single eligibility verdict. The three capacities
are `routeAround`, `serveWork`, `resumeWork` (`next_route.go`). With
`relation = relationOf(standing, self)` (`claims_takeover.go` —
`laneOurs` requires `self.Present() && held.By == self`, so a checkout with
no minted token never reads a lane as its own, even one the public checkout
itself holds), `started = row.Category() == model.CategoryActive` and
`readiness = ClassifyReadiness(row.Annotations)`:

1. `relation == laneHeldForeign` or `readiness.AwaitsOutside()` → `routeAround`.
2. `!started` → `readiness.IsReady()` ? `serveWork`: `routeAround`.
3. `started` and `relation == laneOurs` → `resumeWork`.
4. `started`, otherwise (`laneUnclaimed`) → `serveWork`.

An in-flight row in a lane nobody holds is abandoned by definition — whoever
started it no longer holds a claim there — and is served on that fact alone; the
orphan annotation does not enter routing. A lane whose claim has expired is
`Unclaimed` and so `laneUnclaimed`, whoever held it, this checkout included.
Only `laneHeldForeign` is routed around. Servability is not gated on the `not_started` category.

**Routing precedence** — `routeNext(rows, details, epics, standings, self, scope focusScope)`
(`next_route.go`). `rows` are already in rank order (§1.18).
`laneOf(row) = model.LaneOf(row.Issue, details[row.ID].Parent)`
(`next_route.go`);
`verdict(row) = capacityFor(row, standings.Of(laneOf(row)), self)`
(`next_route.go`);
`reachFor(row) = reachOf(row, standings.Of(laneOf(row)), self)`
(`next_route.go`);
and, once the checkout holds a lane,
`workToward = workTowardEach(rows, details, epics)` (`next_route.go`), the
gathered rows indexed by each id they are work toward: their own, and every
epic above them.
`pickFrom(from, serves, inScope, accept ...capacity)` keeps the first row of
`from`, in rank order, that `serves` admits, whose lane `inScope` admits and
whose verdict is in `accept` (`next_route.go`). `accept` is a **set**, never a preference order —
rank order is the only tiebreak routing applies (`next_route.go`).
`own := ownScope(standings, self)` is an `ownWork`, read from the
**standings** and not from the gathered rows (`next_route.go`):
`own.holds(lane)` is a lane this checkout holds, and `own.covers(lane)` is
that or any lane of a held lane's epic. `scope = scope.owning(own)` before the
pool is partitioned (`next_route.go`).

If `own.holdsAny()` (`next_route.go`), steps 1–2b run as one closure,
`ownSteps(serves)`, first with `serves` = `asked.Selects` and then, if that
serves nothing, over every row; both dependency walks read every row either way:

1. **Own lanes**, accepting `{serveWork, resumeWork}`, whichever the backlog ranks
   first (`next_route.go`). `resumeWork` → **`ResumedOwnWork{Row}`**;
   `serveWork` → **`ServedFromClaim{Row}`**.
   - 1b. Else `onPathDependency(gatingDependencies(rows, laneOf, own.holds, reachFor, workToward), serves, reachFor, workToward, laneOf)`
     — work toward the first dependency gating one of our own lanes that
     `reachFor` reads `reachTakeable` (`next_route.go`), drawn from
     `gatingDependencies`, which collects the distinct open dependency IDs of
     the in-scope **open** rows in rank order, each as a `depReach` whose
     `Best` is the `reading` of the highest `reachFor` among `workToward[id]`,
     carried by the first row in rank order with it, or nil when that is empty
     (`next_route.go`) →
     **`ServedFromDependency{Row: work, Lane: laneOf(work), Gates: dep.Gates, Via: dep.Via, Blocker: dep.ID}`** (`next_route.go`), the `Gates` being the blocked row the dependency gates and `work` the first row of `workToward[dep.ID]` the run may serve that `reachFor` reads `reachTakeable` — the dependency itself or, for an epic, a ticket under it.
2. Else **the rest of our epic, in lanes we do not already hold** — predicate
   `own.covers(lane) && !own.holds(lane)`, accepting
   `serveWork` → **`ServedFromEpicLane{Row, Lane: laneOf(row)}`**.
   - 2b. Else, with `gating := gatingDependencies(rows, laneOf, own.covers, reachFor, workToward)`,
     `onPathDependency(gating, serves, reachFor, workToward, laneOf)` →
     **`ServedFromDependency`**, as in step 1b.
3. Else, if steps 1–2b over every row serve a row, that row is `Hidden`: step
   4's pick → **`ServedPastNarrowing{poolPick: pick, Narrowing: Narrowed{Hidden}}`**,
   else → **`Narrowed{Hidden}`**. Otherwise `exhausted := Exhausted{Epics, Blocked, Held}` (`next_route.go`), where
   `Epics` is `slices.Sorted(maps.Keys(own.epics))` and `Blocked` is
   `blockersOf(gating, workToward)` — the walk step 2b declined; `blockersOf`
   drops the gated id and marks each entry `Clearable`. `Held` is `heldByThemselves` over the rows whose lane `own.covers` admits: in rank order, the rows `reachOf` classifies `reachHeldByItself` or `reachAwaitingOutside` that `IssueReadiness.HeldByItself()` reports held by a reason about the row itself (a reserved label, a missing field) rather than by a dependency or an earlier sibling. When step 4's pick finds nothing, `OffPath` is set to
   the focus-excluded rows, a `withheldRows`, none of them ours since the
   scope owns our work. If step 4's pick finds a row →
   **`ServedPastExhaustion{poolPick: pick, Exhaustion: exhausted}`**;
   else, if the pool over every row picks one, `Narrowing` is set to
   `&Narrowed{Hidden: pick.Row, Scope: pick.Scope}` in place of `OffPath`; → **`exhausted`**. The pick
   is outside our epic by construction.

Step 4 is reached directly by a checkout holding no lanes:

4. **The global pool, focus-scoped.** `pool, offPath := scope.partition(rows, details)`
   (`next_route.go`, `ready_state.go`), then
   `pickFrom(pool, selected, func(model.LaneID) bool { return true }, serveWork)` →
   **`ServedFromNewLane{poolPick{Row, Lane: laneOf(row), Scope: scope}}`**.
   Else, the same pick over every row → **`Narrowed{Hidden: pick.Row, Scope: pick.Scope}`**.
   Else → **`NoWork{Unreachable: passedOver(<pool rows asked selects>, reachFor), OffPath: <offPath rows asked selects>}`**
   (`next_route.go`), where `passedOver` stamps every walked pool row with
   `reachFor(row)` (`next_route.go`) and `OffPath` is a `withheldRows`, the
   scope-excluded rows with no reach kind, which diagnostics name by id
   (`withheldRows.ids`) and the event records as read rows (`next_route.go`,
   `next_event.go`).

Steps 1-3 walk every gathered row; step 4 walks the focus-scoped pool. The row
set is passed to `pickFrom` explicitly at each step so that difference stays
visible (`next_route.go`).

**`reachKind`** (`next_route.go`) — what one row is to this checkout right
now, declared from least to most this checkout can do: `reachAwaitingOutside`,
`reachNotReady`, `reachHeldByItself`, `reachHeldFresh`, `reachTakeable`.
`reachTakeable` is also the length of `reachNotes` and `reachKindNames`, so
neither has a slot for it. `reachOf(row, standing, self)` answers
`reachTakeable` when `capacityFor(...) != routeAround`, `reachAwaitingOutside`
when `ClassifyReadiness(row.Annotations).AwaitsOutside()`, `reachHeldFresh` when
`relationOf(...) == laneHeldForeign`, `reachHeldByItself` when
`ClassifyReadiness(row.Annotations).HeldByItself()`, else `reachNotReady`
(`next_route.go`). `rowReach{ID string, Row annotation.AnnotatedIssue, Kind reachKind}`
(`next_route.go`) is what `Exhausted` and `NoWork` carry.

`showsTheHolder` (`next_route.go`) is ``" — `lit show` it names the holder and the work that verifies the claim"``, the end of a held row's note in both diagnostics.

`exhaustedNotes` (`next_route.go`), with no `reachTakeable` entry — exhaustion reports the very walk step 2b declined:
- `reachHeldFresh`: ``"on your path but claimed by another checkout right now"`` + `showsTheHolder`
- `reachNotReady`: ``"on your path but not startable right now — `lit show` it"``
- `reachAwaitingOutside`: ``"on your path but waiting on an event outside this repository — `lit show` it names the event"``

`poolNotes` (`next_route.go`):
- `reachHeldFresh`: ``"in progress or claimed in a lane another checkout holds right now"`` + `showsTheHolder`
- `reachNotReady`: ``"not startable right now — `lit show` it names what blocks it"``
- `reachAwaitingOutside`: ``"waiting on an event outside this repository — `lit show` it names the event"``

The two lists that are not kinds carry one note each (`next_route.go`):
`outOfViewNote`, ``"on your path but outside this view — `lit show` it"``, for a
`Blocked` entry with no `Best`, and `offFocusPathNote`,
``"off the focus path this run answered over — `lit next --all` to route over the whole queue"``,
for `OffPath`.

`describeReach(rows, lead, notes)` renders `"<lead><names> (<note>)"` for each kind
that has rows, joined by `"; "`, from the highest `reachKind` down
(`next_route.go`). An entry's name is its `ID`, or `"<Row.ID> under <ID>"` when
it carries a `Row` whose id differs — a dependency read through a ticket under it
(`rowReach.name`, `next_route.go`). `nameCapped` names at most `maxNamedPerKind = 12` items and
otherwise appends `" and <n> more"` (`next_route.go`).

**Terminal messages.** `Exhausted.scope()` (`next_route.go`) names the scope:
`"epic(s) <Epics joined by ", ">"` when `Epics` is non-empty, else
`"your claimed lane(s)"`. `Exhausted.home()` is ``"with `lit new --top`"``
when `Epics` is empty, else `"under the epic with "` +
``"`lit new --parent <epic> --top`"`` for each epic, joined by `" or "`.
`Exhausted.Blocked` (`blockersOf`) holds one `blockerReach` per gating
dependency, in walk order: its `depReach`, and `Clearable`, true when none of
its `workToward` rows has `AwaitsOutside()`, or is open with any
`Prerequisites()` — so always true for one out of view.
`Exhausted.stay()` is empty when no `Blocked` entry is `Clearable` (so when
`Blocked` is empty too), else the one route
``"to stay, file the ticket that clears a blocker <home()>, then make that blocker blocked by it with <edges>"``,
the edges being ``"`lit dep add <id> --blocked-by <new>`"`` for each
`Clearable` entry, through `nameCapped` with `" or "`.
`Exhausted.why()`:
- `"no ready work in <scope> (<progress>) — <clauses>"`, the progress being `formatProgress(Progress)` — `"<done>/<total> done"` over every lane of the scope, closed tickets included and archived and deleted ones left out — and the clauses being the non-empty ones of `describeReach(<each Blocked entry's Best>, "blocked by ", exhaustedNotes)`, `"blocked by <ids> (<outOfViewNote>)"` for the `Blocked` entries with no `Best`, and `describeReach(Held, "held here: ", exhaustedNotes)`, joined by `"; "`
- All three empty: `"no ready work in <scope> (<progress>) — nothing in it is left to do"` when `Done == Total`, else `"no ready work in <scope> (<progress>) — nothing else is queued behind what's already in progress"`

`Exhausted.outside()`: `Narrowing.Error()` when `Narrowing` is set, else
``"`lit next` has nothing ready outside it either"`` when `OffPath` is empty, else
`"nothing on the focus path outside it is ready either: <OffPath> (<offFocusPathNote>)"`.

`Exhausted.Error()`: `"<why()>; <outside()>"`, then each `stay()` route,
joined by `" — "`.

`NoWork.Error()` (`next_route.go`):
- `Unreachable` and `OffPath` both empty: `"no ready work"`
- `OffPath` non-empty:
  `"no ready work on the focus path — the backlog is not empty, and each row below says why this run did not serve it: <rows>"`
- Otherwise: `"no ready work — the backlog is not empty, but nothing in it is startable here: <rows>"`

`<rows>` is `describeReach(Unreachable, "", poolNotes)` followed by
`"<OffPath> (<offFocusPathNote>)"` when `OffPath` is non-empty, joined by `"; "`.

Both map to `ExitNoWork` = **6** (`error_output.go`), with reasons
`scope_exhausted` and `no_ready_work` respectively (`error_output.go`).

**Rendering** — `renderNextOutcome(w, outcome, details, cc, primaryClone)` (`next.go`):
- `ServedFromClaim` → no announcement at all (`next.go`).
- `ResumedOwnWork` → `resumeAdvice(o.Row, cc)` + `"\n"` (`next.go`). The
  checkout of the row's latest start decides which of two sentences: when it is
  another checkout than this one,
  `"<RowID> is already in progress in a lane you hold, started by <checkout> — read its history before you continue it"`;
  otherwise, or when the row records no start,
  `"<RowID> is already in progress in a lane you hold — continue where you left off"`.
- `ServedFromEpicLane` → `startAdvice(o.Row, o.Lane, place)`
  + `" (a second lane of an epic you already hold a lane in)\n"`.
- `ServedFromNewLane` → `o.advice(place)` + `"\n"`.
- `ServedFromDependency` → the same `startAdvice(...)` + `dependencyReason(o)` + `"\n"`:
  `" (gates %s, which is on your path)"` on `Gates` when `Blocker == Row.ID`,
  else `" (it is in epic %s, which gates %s on your path)"` on `Blocker`, `Gates`.
- `ServedPastExhaustion` → `"<why()>\n"`, then the `stay()` routes followed by `"move on to the top ready ticket outside it: <o.advice(place)>"`, joined by `"\nor "`, then `"\n"`.
- `ServedPastNarrowing` → `"<o.Narrowing.Error()>\nor take the top ready ticket the filter selects, outside the work you hold: <o.advice(place)>\n"`.
- `Exhausted`, `Narrowed`, `NoWork` → returned as themselves; no ticket printed.
- Any other outcome type → panic.

`startAdvice(row, lane, place)` (`next.go`) is one sentence with an optional
lead clause. `object, named := lane.Describe()`, `object = "it"` when not named,
and `<where>` is `place.where()` (below):
- ``"<where>run `lit start <id>` to claim <object>"``
- in progress: ``"<id> is in progress and nobody holds it — <where>run `lit start <id>` to claim <object>"``

The ``run `lit start` `` sentence goes through `singleLine`, since `<object>` can
name a lane key.

The lead clause says only what the standing proves — routing serves an
active row from a lane this checkout does not hold only when nobody holds
that lane — and nothing about who left the row or when.

`poolPick.advice(place)` (`next.go`) is `startAdvice(Row, Lane, place)` followed by
`focusScope.pickClause()`: nothing for the whole queue, and under a `focus`
label ``" (focused on <goals>: picked from the focus path alone — `lit next --all` to route over the whole queue)"``, the goals joined by `", "`.

`LaneID.Describe() (string, bool)` (`model.go`):
- solo lane → `("", false)`
- empty key → `("the default lane of epic <epic>", true)`
- otherwise → `("lane <key> of epic <epic>", true)`

On a served row, `renderNextOutcome` calls `printNextSummary(w, row, cc, lane)`
with `lane = model.LaneOf(row.Issue, details[row.ID].Parent)` (`next.go`),
which prints the **default columns** (`id state topic title`) joined by two
spaces (`ready_state.go`, `columns.go`), then `printInlineDeps`
(`ready_state.go`): `    epic: …`, `    blocked by: …`, the claim line,
and `    unblocks: …` — but `next` passes a **nil** unblocks map, so the unblocks
line never appears (`ready_state.go`). It then returns
`nextPulledOccasion(row.Issue)` (`next.go`, `workflow_events.go`),
dispatched as `EventNextPulled` (`next.go`).

`renderNextOutcome(w, outcome, details, cc, actingAs, primaryClone)` first takes
`place := placeFor(outcome, primaryClone)` (`next_place.go`); the leaf reads
`primaryClone` once and passes it to `recordNextEvent` too, which takes the same
`placeFor` for the event. `placeFor` is total over the sealed sum and panics
on an unnamed variant: `ServedFromClaim`, `ResumedOwnWork`, `ServedFromEpicLane`
and `ServedFromDependency` → `startHere`; `ServedFromNewLane` →
`startOffPrimaryClone` in the primary clone, `startHere` in a linked worktree;
`ServedPastExhaustion` → the `ServedFromNewLane` place when
`o.Exhaustion.OwnProgress.Finished()` (`Done == Total`, `internal/claims/evidence.go`;
`OwnProgress` is `evidence.ScopeProgress(own.holds)`, `next_route.go`),
else `startBesideHeldWork`; `ServedPastNarrowing` → `startBesideHeldWork`;
`Exhausted`, `Narrowed`, `NoWork` → `startNoPick`. `startAdvice(row, lane, place)`
prefixes `place.where()` to ``"run `lit start <id>` to claim <object>"``:
empty for `startNoPick` and `startHere`, ``"from a worktree of its own off the trunk (not the primary clone, where every session starts), "`` for
`startOffPrimaryClone`, ``"from a worktree of its own off the trunk (not this checkout, whose own work is unfinished), "`` for `startBesideHeldWork`.
`recordNextEvent` sets the event facts `next.start_place` (`here`,
`worktree_off_primary_clone`, `worktree_beside_held_work`, or `null` for
`startNoPick`) and `next.primary_clone`.

`lit next` performs **no writes** — it is registered `app.AccessRead`
(`register.go`). `startAdvice` names what a subsequent `lit start` would
claim; this command claims nothing.

### 2.15 `lit orphaned` — quiet active issues

- Registration `register.go`, `app.AccessRead`. Handler `orphanedLeaf`
  (`cli.go`). Summary: "List active issues with no recent updates".
- Flags: `--assignee` (string array, comma-separated and/or repeated, via
  `parseAssigneeSet` as on `lit ls`; a blank slot → exit 3) (`cli.go`).
- Refusal: any positional → `UsageError{"usage: lit orphaned [--assignee <user>]"}`
  → exit 2 (`cli.go`).
- Query: `Statuses` = the `active` category, assignee filter, no archived, no deleted
  (`cli.go`). Containers dropped via `filterWorkableIssues`, which keeps the
  issues `isWorkable` accepts (`cli.go`).
- Annotates with `newOrphanedAnnotator(orphanedThreshold)` only (`cli.go`) and
  keeps rows where `ClassifyReadiness(...).IsOrphaned()` (`cli.go`).
- Sorted oldest-`UpdatedAt` first (`cli.go`).
- Output (`printOrphanedText`, `cli.go`):
  - Empty → `"No orphaned issues."`
  - Otherwise, per row: columns `id | state | topic | assignee | title` joined by
    `" | "`, then `" | Last Update: <age truncated to minute>"`.

### 2.16 `lit children <parent-id>`

- Registration `register.go`: `runList(ctx, stdout, childrenSurface, args)`,
  the same entrypoint and leaf as `lit ls` (§ `lit ls` above). Summary: "List an
  issue's direct children by rank (`lit ls --parent <id>`; takes every ls flag)".
- `childrenSurface = listSurface{name: "children", positionals: []string{"<parent-id>"}}`
  (`cli.go`). `listLeaf(surface)` names the flag set after the surface and
  declares every `ls` flag, so `lit children --help` lists them (`cli.go`).
- Refusal: the leaf declares `positionals: 0`, so every token reaches pflag
  (`cli.go`), and `listPositionals` reads the positionals from pflag's leftover
  arguments, `l.fs.cmd.Flags().Args()`. Because pflag knows which flags are
  booleans, the id is found before or after any flag, including after
  `--include-archived` or `--`. Each positional is trimmed. A count other than 1,
  or a positional that is blank after trimming, →
  `UsageError{"usage: lit children <parent-id> [flags]  (got N positional arguments: [...])"}`
  (the list printed with `%q`) → exit 2, checked after the parse and before any
  store opens (`cli.go`).
  A blank or `-`-prefixed `--at` → `UsageError{"--at needs a path, got %q"}`
  (`pathflag.go`).
- Filter: the positional is appended to the `--parent` ids (`cli.go`), so
  `lit children <id> [flags]` builds the filter `lit ls --parent <id> [flags]` builds
  and prints the same output. The `ls` defaults apply: statuses default to
  the categories `not_started` and `active` when no status or resolution filter is set
  (`cli.go`), archived and deleted children are excluded unless
  `--include-archived`/`--include-deleted`, and the default columns are
  `id,state,topic,title`. A parent id naming no issue → `NotFoundError` → exit 4.

### 2.17 `lit comment` — Add / remove comments

Family `commentFamily`, usage `"usage: lit comment <add|rm> ..."` (`cli.go`).
Both subcommands are `app.AccessWrite`. Missing/unknown subcommand → the bare
usage string as a `UsageError` → exit 2 (`resolve`, `register.go`).

**`lit comment add <id> (--body <text> | --body-file <path|->)`** (`commentAddLeaf`, `cli.go`):
- Flags: `--body` (string, `""`, "Comment body"), `--body-file` (string, `""`,
  "Read --body from this file, or from stdin when it is -"), `--by`.
- Refusal: `len(positional) != 1` →
  `UsageError{"usage: lit comment add <id> (--body <text> | --body-file <path|->)"}` → exit 2
  (`cli.go`).
- Refusals from `readLongTexts` (`longtext.go`), which `parseLeaf` runs before the workspace
  opens, so these come before any store refusal, each a `UsageError` → exit 2:
  both flags given → `"--body and --body-file both supply the same text; give one of them"`;
  an unreadable path → `"read --body-file: <os error>"`; a file or stdin whose text is blank
  (after trim) → `"--body-file <path> supplied no text"`;
  two fields of one invocation naming stdin →
  `"only one field can read stdin, and <flags> each name it; give the others a path"`. A failed
  stdin read is a plain error → exit 1. The event records `text_source.body` as `absent`,
  `inline`, `file` or `stdin`.
  `lit new`, `lit followup` and `lit update` resolve `--description`/`--prompt` the same way,
  and `lit new` and `lit update` `--plan` too (event fact `text_source.plan`).
- Writes through `addComment` (`cli.go`), shared with `bulk comment`:
  `Store.AddComment`, then the event fact `comment.id`, the new comment's id.
- The body parses through `model.ParseCommentBody` (`internal/model/comment.go`)
  before the store is called: a blank body (after trim) →
  `model.ValidationError{Message: "comment body is required"}` → exit 3. A missing
  issue → exit 4 (`store.go`).
- The comment id is `"cmt-" + uuid` and `CreatedBy` empty is normalized to
  `"unknown"` (`store.go`).
- Dispatches `EventCommentAdded` (`cli.go`).
- Output: `printComment` → `commentLine` → `"<issueID> <commentID>\n"` (`cli.go`).
  **No breadcrumb.**

**`lit comment rm <comment-id>`** (`commentRmLeaf`, `cli.go`):
- No flags (not even `--by`).
- Refusal: `len(positional) != 1` →
  `UsageError{"usage: lit comment rm <comment-id>"}` → exit 2 (`cli.go`).
- Store: blank id → `model.ValidationError` `"comment id is required"` → exit 3; unknown id →
  `storage.NotFoundError{Entity: "comment", ID: id}` → exit 4
  (`internal/store/store.go`).
- Output: `"<issueID> <commentID>\n"` for the deleted comment (`cli.go`).

### 2.18 `lit label` — Manage labels

Family `labelFamily`, usage `"usage: lit label <add|rm> ..."`
(`issue_relations.go`); both `app.AccessWrite`.

**`lit label add <issue-id> <label>`** (`issue_relations.go`):
- Declares `positionals: 2` (`issue_relations.go`); `parseLeaf` splits once.
  `--by` registered.
- Refusal: `len(positional) != 2` →
  `UsageError{"usage: lit label add <issue-id> <label>"}` → exit 2
  (`issue_relations.go`).
- Calls `applyLabelEdit(ctx, ap, issueID, storage.AddLabel{Name, Actor: resolveActor()})`,
  which runs `Store.Apply` and sets `label.changed` on the command's event —
  `false` for a label the issue already holds (`issue_relations.go`); the set is
  canonicalized by `storage.ApplyIssueFields` (`internal/storage/fields.go`).
- Output: the resulting full label set, comma-joined on one line
  (`printLabels`, `output.go`), then the `update` breadcrumb.

**`lit label rm <issue-id> <label>`** (`issue_relations.go`):
- Same shape, `--by` registered. Usage `"usage: lit label rm <issue-id> <label>"`.
- Calls `applyLabelEdit` with `storage.RemoveLabel{Name, Actor: resolveActor()}`;
  prints the remaining labels and the `update` breadcrumb.

Reserved label semantics: `needs-design` and `external` block readiness (§1.18, `ready_state.go`);
`focus` marks a goal for focus-path ordering (`ready_state.go`).

### 2.19 `lit parent` — Manage parent relationships

Family `parentFamily`, usage `"usage: lit parent <set|clear> ..."`
(`issue_relations.go`); both `app.AccessWrite`. Group `structure`
(`register.go`).

**`lit parent set --child <id> --parent <id>`** (`issue_relations.go`):
- Flags: `--child` ("Child issue ID (required)"), `--parent` ("Parent issue ID
  (required)"), `--by`.
- Refusals, in order: blank `--child` or blank `--parent` →
  `UsageError{"usage: lit parent set --child <id> --parent <id>"}` → exit 2
  (`issue_relations.go`).
- Calls `Store.SetParent(SetParentInput{ChildID, ParentID, CreatedBy})`
  (`issue_relations.go`). A `--parent` already the child's only parent is
  the store's `storage.RelationExistsError` → exit 6, `state_already_holds`
  (`internal/storage/errors.go`).
- Output: the edge rendered through the *same* sentence `dep` uses —
  `"<child> child of <parent>"` (`issue_relations.go`, via
  `depRelationLine`, `dependency.go`) —
  then the `update` breadcrumb.

**`lit parent clear <child-id>`** (`issue_relations.go`):
- No flags. Refusal: `len(positional) != 1` →
  `UsageError{"usage: lit parent clear <child-id>"}` → exit 2
  (`issue_relations.go`). Surplus positionals refused by
  `refuseSurplusPositionals` (`register.go`) before `parent clear`'s work runs.
- Calls `Store.ClearParent(childID)`, which refuses a leaf (`storage.RejectDetachingALeaf`, exit 3), answers an epic with no parent with `storage.RelationAbsentError` (satisfied, exit 6), and detaches an epic; prints `ok` then the `update` breadcrumb.

### 2.20 `lit dep` — Manage dependency edges

Family `depFamily`, usage `"usage: lit dep <add|rm|ls> ..."` (`dependency.go`).
`add`/`rm` are `app.AccessWrite`, `ls` is `app.AccessRead`. Group `structure`
(`register.go`).

**`lit dep add <id> --blocked-by <blocker-id> | --related-to <peer-id>`** (`dependency.go`):
- One positional, the issue the edge starts from. Relation flags come from
  `edgeFlags`, declared by `registerEdgeFlags`: `--blocked-by` ("Issue that
  must close before this one can start", `model.RelBlockedBy`) and
  `--related-to` ("Issue this one is related to (no ordering)",
  `model.RelRelatedTo`); `--by`. `parent-child` has no flag — `lit
  parent set`/`clear` own that edge.
- Refusals, in order:
  1. Surplus positionals → `refuseSurplusPositionals` (`register.go`); no
     positional →
     `UsageError{"usage: lit dep add <id> --blocked-by <blocker-id> | --related-to <peer-id>"}`
     → exit 2 (`dependency.go`).
  2. Not exactly one relation flag given → the same `UsageError` → exit 2
     (`registerEdgeFlags`, `dependency.go`). A flag given with an empty value
     still counts as given, and then refuses the same way. A flag given twice is
     refused while parsing: each edge flag is a `String`, and every `String`
     flag's second `Set` fails (`once`, `flagset.go`), so the parse returns
     `UsageError{"invalid argument \"<value>\" for \"--blocked-by\" flag: given more than once"}`
     → exit 2.
  3. Self-loop `id == value` → `model.ValidationError{Message: fmt.Sprintf("dep add: self-loop rejected (%s %s %s)")}`
     (issue, relation type, other) → exit 3 (`dependency.go`). A transitive
     cycle is refused by the store's `AddRelation`, not here.
  4. An edge the graph already holds — a `related-to` named either way round
     included — is the store's `storage.RelationExistsError`, a satisfied
     `model.StateRequestError` → exit 6, `state_already_holds`
     (`internal/storage/errors.go`), answered before the rule below judges it.
  5. For `blocked-by` only, the store's `AddRelation` refuses an edge that
     orders work inside one epic — both endpoints non-container issues
     directly under one epic, or an endpoint inside the other's epic at any
     depth, climbing only through epic parents — with
     `ValidationError{storage.SameEpicBlocksRejectionMessage}` → exit 3
     (`storage.RejectBlocksWithinEpic`, `internal/storage/edges.go`). Verbatim
     message:
     "Do not set a blocked-by relationship between an epic and any issue beneath it, or
     between two non-epic issues directly under the same epic.  Use rank to specify
     that one issue must be completed before another issue"
     (`internal/storage/edges.go` — note the double space).
- Endpoint orientation: the positional is `SrcID` and the flag's value `DstID`,
  the stored order — `lit dep add A --blocked-by B` stores
  "A blocked-by B" (`dependency.go`, `internal/model/relation_type.go`).
- Output: `depRelationLine(rel)` then the `update` breadcrumb
  (`dependency.go`). `depRelationLine` prints `"<src> <verb> <dst>"` with the
  verb from `relationReading` (`dependency.go`), which panics on a type it has
  no reading for:
  - `blocked-by` → `"<src> blocked by <dst>"`
  - `parent-child` → `"<src> child of <dst>"`
  - `related-to` → `"<src> related to <dst>"`

**`lit dep rm <id> --blocked-by <blocker-id> | --related-to <peer-id>`** (`dependency.go`):
- Same positional and relation flags, no `--by`; same refusals 1–2 with the
  usage string `"usage: lit dep rm <id> --blocked-by <blocker-id> | --related-to <peer-id>"`
  (`dependency.go`). No self-loop or same-epic check.
- Calls `Store.RemoveRelation(id, value, rt)`; prints `ok` and the `update`
  breadcrumb (`dependency.go`).

**`lit dep ls <issue-id> [--type ...]`** (`dependency.go`):
- One positional; `--type` (string, `""`, "Filter relation type:
  blocked-by|parent-child|related-to").
- Refusal: `len(positional) != 1` →
  `UsageError{"usage: lit dep ls <issue-id> [--type blocked-by|parent-child|related-to]"}`
  → exit 2 (`dependency.go`).
- A non-blank `--type` is parsed (bad value errors); blank means no filter
  (`dependency.go`).
- Output: one `depRelationLine` per relation, in `storage.RelationOrdering`
  (`ListRelationsForIssue`, `dependency.go`). No breadcrumb, no header, empty output for none.

### 2.21 `lit bulk` — Bulk issue operations

Family `bulkFamily`, usage ``"usage: lit bulk <label|comment|start|done|close|open|archive|unarchive|delete|restore> ... (to edit many issues' fields: `lit import --path <file.yaml>`)"``
(`bulk.go`). Group `operations` (`register.go`).
Rows: `label`, `comment`, `start`, `done`, `close`, `open`, `archive`, `unarchive`, `delete`, `restore` (all write), and hidden
`import` (`retiredSubcommand`: retired, projected `Hidden`).

**Shared `--ids`** — `registerBulkIDs` (`bulk.go`), declared once for every
bulk row: a string array, comma-separated and/or repeated, read by
`storage.ParseNames`, so `--ids A --ids B` acts on both. A blank slot →
`model.ValidationError{"--ids needs an issue id in every slot, e.g. --ids <issue-id>"}`
and no flag at all → `model.ValidationError{"--ids is required"}`, each → exit 3
before any id is acted on.

**Shared failure semantics** — `runBulkOver(ctx, stdout, ids, op)` (`bulk.go`):
- Applies `op` to each id **in order**, each under its own
  `telemetry.Occurrence` scope (`telemetry.go`): the facts and counts `op`
  records land in the scope, and one `bulk.items` entry per id the run reaches
  is appended to the event — `bulk.item.id`, `bulk.item.error`
  (`telemetry.ErrorText`), `bulk.item.reason` (the item error's reason token,
  null for a landed item), `bulk.item.report_error` (the error writing a landed
  item's report, else null), `bulk.item.facts`, `bulk.item.counts` (`bulk.go`),
  with what the item's error declares about itself (`model.ErrorRecord`)
  recorded into the scope. The event's fact `bulk.not_run` lists the ids the
  run never reached, `[]` when it reached them all.
- `op` returns the item's notice and error. Each success writes the notice and
  then `"<id> ok\n"` to stdout; a write error stops the run at that item, as
  `bulkStop{IssueID, Unprinted, Err, NotRun}` (`bulk.go`).
- Each item that did not land is collected; **unlanded items never reach
  stdout** (`bulk.go`).
- If any did not land, or the run stopped, returns
  `BulkError{Ran, Unlanded, Stopped}` (`bulk.go`), whose reason and exit code
  are those every item shares when none landed, else `bulk_partial_failure` /
  exit 1 (`error_output.go`) — always the latter for a stopped run, whose
  stopping item landed — and whose message is
  `"bulk operation: <n> of <ran> item(s) did not land: <id> (<reason>): <err>; …"`,
  `<n>` counting the ids not reached, the list absent when every item ran
  landed, followed by the sentence
  `". <id> landed and stdout did not print <quoted part> of its report, which stopped the run before <ids>: <err>"`
  for a stopped run (`bulk.go`), printed by `WriteCommandError` to stderr with
  that reason's remediation (§1.9).

**`lit bulk label <add|rm> --ids <csv> --label <name>`** (`bulkLabelLeaf`,
`bulk.go`):
- Nested family `bulkLabelFamily`, usage `"usage: lit bulk label <add|rm> ..."`
  (`bulk.go`).
- With zero args after `label` → `errors.New(bulkLabelFamily.usage)` → exit 1
  (`bulk.go`).
- Flags parsed from `args[1:]`: `--ids` (`registerBulkIDs`), `--label`
  ("Label name"), `--by` (`bulk.go`).
- **Error precedence is deliberate** (`bulk.go`): a bad or missing `--ids`
  (below) → exit 3; then blank `--label` →
  `ValidationError{"--label is required"}` → exit 3; only *then* is an unknown
  add/rm action resolved (`bulk.go`).
- `add` and `rm` call `applyLabelEdit` with `storage.AddLabel` /
  `storage.RemoveLabel` and the resolved actor, so each `bulk.items` entry
  carries `label.changed` (`bulk.go`).

**`lit bulk comment --ids <csv> (--body <text> | --body-file <path|->)`**
(`bulkCommentLeaf`, `bulk.go`):
- Flags: `--ids` (`registerBulkIDs`), `--body` and `--body-file`
  (`registerLongText`, read once by `readLongTexts` before the workspace
  opens, with `comment add`'s refusals), `--by` (`bulk.go`).
- Usage `"usage: lit bulk comment --ids <id,id,...> (--body <text> | --body-file <path|->)"`
  (`bulk.go`).
- One body and actor for every id. The body parses through
  `model.ParseCommentBody` once, before any id runs: a blank body is one
  `"comment body is required"` refusal (exit 3), with no `bulk.items` entry and
  no comment written. Each id runs `addComment` (`cli.go`), the step
  `commentAddLeaf` runs: `Store.AddComment`, then the fact `comment.id` in the
  id's `bulk.items` scope. The comments an issue already has are untouched.
- Each landed id's notice is `commentLine` → `"<issueID> <commentID>\n"`
  (`cli.go`), written before `"<id> ok\n"`.
- **No workflow events** (`EventCommentAdded` is not dispatched).

**`lit bulk <start|done|close|open|archive|unarchive|delete|restore> --ids <csv> [<verb flags>] [--reason <text>]`**
(`bulkTransitionLeaf(spec)`, `bulk.go`; rows built from `startSpec`, `doneSpec`,
`closeSpec`, `openSpec`, `archiveSpec`, `unarchiveSpec`, `deleteSpec`,
`restoreSpec`, `cli.go`):
- Flag set name `"bulk " + spec.name` (`bulk.go`).
- Flags: `--ids` (`registerBulkIDs`), `--reason` ("Lifecycle reason"), `--by`,
  then the spec's own: `spec.registerFlags` (close: `--resolution`, `--of`)
  and `spec.authorize` (start: `--take`) (`bulk.go`).
- Usage `"usage: lit bulk <spec.name> --ids <id,id,...><spec.synopsis> [--reason <text>]"`,
  the arity refusal's sentence and the usage the spec's flag parsing quotes
  (`bulk.go`); for close, `"usage: lit bulk close --ids <id,id,...> --resolution <duplicate|superseded|obsolete|wontfix> [--of <canonical-id>] [--reason <text>]"`.
- Refusal order: `--ids` (exit 3), then the action built from the flags
  (close's outcome gate, exit 2), before any id is read (`bulk.go`).
- One action, actor and reason for every id. Each id runs
  `applyTransition` (`cli.go`), the step `transitionLeaf` runs: `GetIssue`,
  `readTicketState`, the spec's authorize hook, `Store.Apply`,
  `readTicketState` again, the owed notice and statusline facts. Its notice is
  written to stdout before `"<id> ok\n"` (`bulk.go`).
- **No workflow events, no summary, no close-adjacency block, no breadcrumb** on the bulk path.

**`lit bulk import`** (hidden, retired) →
`RetiredCommandError{Command: "bulk import", Replacement: bulkImportRetirementGuidance}`
→ exit 3 (`bulk.go`). Guidance verbatim:
"use `lit backup restore --path <export.json>` — it owns the same export-restore
mechanism `bulk import` duplicated" (`register.go`). The row is built by
`retiredSubcommand` (`register.go`), and `resolve` returns a row's `retired`
error before any parse or workspace open, so the pointer is returned even
outside a git repository (`register.go`; asserted in `retired_command_test.go`).

### 2.22 `lit export`

- Registration `register.go`, `app.AccessRead`. Summary: "Write the whole
  workspace out as one versioned JSON export (the data-export primitive;
  `backup restore` reads it back)".
- Handler `exportLeaf` (`cli.go`): no flags of its own; parses argv (so
  `--help` works and any flag is an unknown-flag `UsageError`); calls
  `Store.Export(ctx)`; writes the result as **two-space-indented JSON** to stdout
  (`cli.go`, `writeJSON` at `cli.go`).
- No positional check.

### 2.23 `lit import --path <file>`

- Registration `register.go`, `app.AccessWrite`, group `operations` (beside
  `update` and `bulk`). Summary: "Create or edit many issues from one .yaml file
  (`lit ls --format yaml` writes it), or create them from a JSON tree spec".
- Handler `importTreeLeaf` (`cli.go`).
- Flags: `--path` (string, `""`, "Path to a JSON tree-spec file or a YAML bulk
  create/update file"), `--by` (`cli.go`).
- Refusals: blank `--path` (after trim) →
  `UsageError{importUsage}` → exit 2. `importUsage` verbatim:
  ``"usage: lit import --path <tree-spec.json | bulk-file.yaml> (run `lit import --help` for both formats)"``
  (`cli.go`).
- `--path` is an input file (`registerInputFile`, `inputfile.go`): `parseLeaf` reads it before
  the workspace opens, so an unreadable path is refused ahead of any store refusal as
  `UsageError{"read --path: <os error>"}` → exit 2 (`readFlagFile`, `inputfile.go`).
- **Format is selected by the file extension** (lowercased) (`cli.go`):
  - `.yaml` / `.yml` → `runImportBulk`
  - anything else → `runImportTreeJSON` (`cli.go`).
- Both paths pass the resolved actor (session, else `--by`); it authors every
  create and every update the file holds (`cli.go`).

**JSON tree path** (`runImportTreeJSON`, `cli.go`):
- `storage.ParseImportTreeSpecs(data)` then
  `Store.ImportTree(ctx, prefix, actor, specs)`.
- Documented spec shape (`cli.go`): an array of records each with
  `local_id`, optional `parent` (a local_id), optional `blocked_by` (array of
  local_ids), `title`, `type`, `topic`, `priority`.
- Output: `"imported %d issues\n"` then, per mapping, `"  <local> -> <real>\n"`
  (map iteration order is unspecified) (`cli.go`).
- `import.created` is set on the event before the error is checked, so a
  refused tree counts what landed: nothing (`cli.go`).

**YAML bulk path** (`runImportBulk`, `cli.go`):
- `storage.ParseBulkSpecs(data)`.
- Calls `Store.BulkApply(ctx, prefix, actor, specs)`.
- Documented YAML shape (`cli.go`): one document per issue separated by
  `---`; optional `local_id` for intra-file references; `id` present means
  **update** that issue instead of creating; `parent` may name a local_id or a
  real issue ID.
- Output (`cli.go`):
```
created <n> issues
  <ref> -> <realID>
  ...
updated <n> issues
  <id>
  ...
```

### 2.24 `lit prefix set <new-prefix> [--apply]`

- Registration `register.go`, workspace-mode (`wsFamilyCmd`). Group
  `maintenance`. Summary: "Manage the cosmetic issue ID prefix". It opens the
  store itself for the census (below), so it also runs before the store
  exists.
- Runs in a workspace whose stored prefix the rules refuse: it reads
  `PrefixState.Stored()`, never `Mintable()`, so it is the repair
  `stored_prefix_refused` names.
- `prefixFamily` (`prefix.go`), dispatched by `resolve` (`register.go`): a
  first argument of `-h`/`--help` that parses as true answers help; any other invocation whose
  `args[0]` is not the literal `set` (including no args) →
  `UsageError{"usage: lit prefix set <new-prefix> [--apply]"}` → exit 2.
- `prefixSetLeaf` (`prefix.go`): one positional, flag `--apply` (bool, false,
  "Apply the rename (without this flag, prints a preview)").
  - `len(positional) != 1` → the same usage `UsageError`
    (`prefix.go`).
  - `workspace.ConfiguredPrefix(requested)` failure →
    `ValidationError{Message: fmt.Sprintf("invalid prefix %q: %v", requested, err)}` →
    reason `validation_refused`, exit 3 (`prefix.go`). Typed so a deterministic
    refusal does not reach the unclassified default's retry-then-doctor remediation.
- After the prefix validates, `readWorkspaceIDPrefixCensus`
  (`prefix_census.go`) opens the store with `engine.Open(ctx, engine.ReadOnly,
  ws.DatabasePath, ws.WorkspaceID)`. An open failing with
  `store.ErrWorkspaceNotInitialized` is the census of an absent store, rendered
  `none (no store yet)`; any other open failure is returned; a close error is
  returned only when nothing else failed. On an open store, `readIDPrefixCensus` reads
  every issue's id and topic through `ListIssueIdentities` (archived and
  deleted included, nothing hydrated, so a parent loop cannot stop it) and
  counts each by the prefix its id carries: `issueid.PrefixOf(root, topic)` reads
  `<prefix>-<topic>-<hash>` backwards using the topic the root issue stores, and
  a child id counts under its root's prefix. The hash must be base36 with a
  length in `[MinHashLength, MaxHashLength]`. An id that is not that rendering
  (a legacy shape, a child whose root is gone) counts as `unreadable`. The
  census renders as `<prefix>:<n>,…` descending by count, ties by prefix, with
  `unreadable:<n>` last, or `none` for an empty store. A read failure →
  `fmt.Errorf("read issue ids for the prefix census: %w", err)`.
- Three outcomes (`prefixSetTextOutput`, `prefix.go`), each followed by the
  census line `  issue ids in this store use: <census>`:
  - Normalized == current → `"issue_prefix: <p> (prefix unchanged)\n"`
    (`prefix.go`).
  - Changed, no `--apply` →
    ```
    issue_prefix: <old> -> <new> (preview)
      issue ids in this store use: <census>
      preview only — pass --apply to write config.json. Existing issue IDs keep their old prefix; only new issues use the new one.
      Run with --apply to write config.json.
    ```
    (`prefix.go`).
  - Changed with `--apply` → `workspace.UpdateConfig` writes `IssuePrefix`; a
    failure → `fmt.Errorf("update workspace config: %w", err)`; success prints
    `"issue_prefix: <old> -> <new> (applied)\n"` (`prefix.go`).

### 2.25 `lit workspace`

- Registration `register.go`, workspace-mode. Summary: "Show workspace
  metadata". Handler `workspaceLeaf` (`cli.go`).
- No flags of its own; parses argv so `--help` works.
- Output: one `key: value` line per field, in this exact order
  (`cli.go`): `workspace_id`, `issue_prefix`, `git_common_dir`,
  `storage_dir`, `database_path`, `dolt_repo_path`, `traces_dir`.
  `issue_prefix` is `PrefixState.Stored()`, the text `config.json` carries,
  legal or not.

### 2.26 `lit completion <bash|zsh|fish>`

- Registration `register.go`. Group `guidance`. Summary: "Generate shell
  completion script". Its own advertised subcommands come from
  `completionFamily.subcommandSpecs()`.
- `completionFamily` — usage `"usage: lit completion <bash|zsh|fish>"`, rows
  `bash`, `zsh`, `fish` (`cli.go`).
- `runCompletion(ctx, stdout, args)` (`cli.go`): a missing or unknown shell →
  `UsageError{completionFamily.usage}` via `resolve` → exit 2; a help flag after
  the shell → that shell's help; a token after the shell → a usage refusal
  naming the shells; otherwise writes the generated script to stdout.
- `completionRenderer(shell)` panics for any shell not in the switch
  (`completion.go`).

**Completion model** (`commandCompletionModel`, `completion.go`): projects
`commandSpecs`, drops every `Hidden` spec, and appends a synthetic
`{Name: "help", Summary: "Help about any command"}` row. Retired commands never
appear in completion.

`familyNodes` flattens every command/subcommand that has children into
(trigger-word → children) pairs at any depth, de-duplicating by name and
**unioning** children when a word appears under two parents (e.g. `label` as both
a top-level command and a `bulk` subcommand) (`completion.go`).

- **bash** (`completion.go`): defines `_lit_completions` using
  `_init_completion`, a `commands` variable holding the top-level names, a
  `case "${prev}"` with a `lit)` arm and one arm per family node, and a fallback
  `compgen -W "${commands}"`. Ends with `complete -F _lit_completions lit`.
- **zsh** (`completion.go`): `#compdef lit`, a `commands` array of
  `'name:summary'` entries (single quotes in the summary escaped as `'\''`,
  `completion.go`), `_arguments '1:command:->command' '2:subcommand:->subcommand'`,
  a `_describe` for commands and a per-command `_values` arm for each command that
  has subcommands (only **top-level** commands' direct subcommands, not the
  flattened nodes).
- **fish** (`completion.go`): `complete -c lit -f`, one
  `__fish_use_subcommand` line with the top-level names, and one
  `__fish_seen_subcommand_from <name>` line per family node.

Subcommand trees fed into the registry (`register.go`): `sync` nests
`remote` and `reconcile`; `bulk` nests `label`. Explicit literals: `workflows`
declares `show`, `edit`, `dry-run` (`register.go`).

### 2.27 Retired commands (hidden, dispatchable)

Registered with `Hidden: true` and a `retiredCommandRun(command, replacement)`
handler that runs nothing and returns `RetiredCommandError` → exit 3
(`register.go`). Hidden specs are excluded from root `--help` and from
completion (`register.go`, `completion.go`).

| Command | Group | Replacement guidance (verbatim) | Citation |
|---|---|---|---|
| `ready` | operations | "use `lit backlog` for the ranked queue (blocked items shown inline) or `lit next` for the single leaf to start" | `register.go` |
| `queue` | operations | same as `ready` | `register.go` |
| `assign` | operations | "reassigning is a field write: use `lit update <id> --assignee <name>` (with an optional `--reason`)" | `register.go` |
| `ls-at` | maintenance | "use `lit ls --at <store-dir>` — listing a discovered store read-only is now a flag on `ls`, not a separate command" | `register.go` |
| `overview` | maintenance | "use `lit stores --counts` — the cross-project ready / in-flight / blocked rollup is now a flag on `stores`" | `register.go` |
| `bulk import` | (bulk family) | "to edit tickets in bulk, read them out with `lit ls --format yaml` and write them back with `lit import --path <f.yaml>`; `lit backup restore --path <export.json>` replaces the whole workspace from an export, the restore `bulk import` duplicated" | `bulk.go`, `register.go` |

Full error message form: `the "<command>" command has been retired; <replacement>`
(`cli.go`). Reason `retired_command`, remediation empty
(`error_output.go`). Asserted in
`retired_command_test.go`.

Retired **flags** (intercepted by the shared parser, §1.6): `--output` anywhere
(`cli.go`) and `--continue` (`cli.go`), both
`UnsupportedError`; `lit update --status` (`cli.go`), a `UsageError`.

### 2.28 `lit quickstart` (in-scope only as it is the bare-`lit` default)

`quickstartLeaf` (`cli.go`) — flags `--refresh` (bool),
`--eject` (string-optional; present-with-no-value = `"all"`), `--force` (bool),
plus at most one positional topic.
- More than one positional → refused by `refuseSurplusPositionals` (`register.go`),
  called from `parseLeaf` (`register.go`), before `quickstartLeaf`'s work
  (`cli.go`) runs, using `quickstartUsage`, where
  `quickstartUsage = "usage: lit quickstart [<topics|…>] [--refresh] [--eject[=LIST]] [--force]"`
  built from the topic token list (`quickstart_topics.go`).
- `--refresh` with `--eject` → `UsageError{"usage: --refresh and --eject are mutually exclusive"}`
  (`cli.go`).
- `--force` without `--eject` → `UsageError{"usage: --force is only valid with --eject"}`
  (`cli.go`).
- A topic positional combined with any flag →
  `UsageError{"usage: lit quickstart <topic> takes no flags"}` (`cli.go`).
- An unknown topic →
  `UsageError{"usage: unknown quickstart topic \"<x>\" (must be one of: <tokens>)"}`
  (`cli.go`).

### 2.29 `lit purge <id> [--yes]`

Registry row: `purge` — "Permanently remove an issue and everything it owns",
group `retention`, `Run: r.appCmd(app.AccessWrite, purgeLeaf)` (`register.go`).
Description: `helptext/purge.txt`.

`purgeLeaf` (`purge.go`):
- Flags: `--yes` (bool, `false`, "Confirm the purge (required for
  non-interactive callers; without it an interactive terminal is prompted
  instead)") and `--by` (`registerActor`, `cli.go`), resolved through
  `resolveIdentity` into the purge record's actor.
- `positionals: 1`, usage `"usage: lit purge <id> [--yes]"`. No positional →
  `UsageError{"usage: lit purge <id> [--yes]"}` → exit 2; a surplus positional →
  `refuseSurplusPositionals` `UsageError` → exit 2.

**Sequence** (`purge.go`):
1. `ap.Store.GetIssue(ctx, id)` — missing → `storage.NotFoundError` → exit 4,
   reason `entity_not_found`, before any confirmation is asked for.
2. `confirmPurge(stdout, issue.ID, *yes)`:
   - `--yes` → proceeds, at a terminal or not.
   - Non-interactive stdout (`!isTerminal(stdout)`) and no `--yes` →
     `purgeUnconfirmedError` "purging <id> cannot be undone; pass --yes to confirm it"
     → exit 3, reason `purge_unconfirmed`.
   - Interactive and no `--yes` → `askYesNo(stdin, stdout, …)`, `stdin` the invocation's (`claims_takeover.go`)
     prints `"<id>: a purge removes it, its comments, labels, history and edges for good, here and in every store it syncs to\npurge it? [y/N] "`
     (no title), reads a line from stdin; a read error other than EOF →
     `"read confirmation: %w"`; an answer whose trimmed lowercase form does not
     start with `y` → `purgeUnconfirmedError` "purge declined" → exit 3, reason
     `purge_unconfirmed`.
3. `ap.Store.Purge(ctx, storage.PurgeInput{IssueID: issue.ID, Actor: resolveActor()})`.
   An issue whose purge would leave a child leaf with no parent edge (deleted
   and archived children counted; a child epic, or a leaf with another parent,
   does not count) → `model.ValidationError` from
   `storage.RejectPurgeOfOccupiedContainer` → exit 3, reason `validation_refused`.
4. Event counts: `telemetry.Record(ctx, nil, result.EventRecord())`
   (`PurgeResult.EventRecord`, `internal/storage/issues.go`) — `purge.comments`
   (`Comments`), `purge.plan_reviews` (`PlanReviews`), `purge.labels` (`Labels`),
   `purge.edges` (`Relations`), `purge.events` (`Events`); no facts.
5. Prints `"purged %s (comments=%d labels=%d edges=%d events=%d plan_reviews=%d)\n"` with the
   purged id and `PurgeResult`'s `Comments`, `Labels`, `Relations`, `Events`, `PlanReviews`.
   The title is not printed.

No workflow occasion is dispatched and no breadcrumb is emitted. As a write
command, the mutation sync-staleness warning and post-command auto-sync follow
a successful run (§1.4).

`purgeUnconfirmedError{Message}` (`purge.go`) → exit 3 (`error_output.go`), reason
`purge_unconfirmed` (`error_output.go`).

### 2.30 `lit verdict <id> <pass|fail> --plan <digest> [--law <token>]...`

Registry row: `verdict` — "Record a law review of one version of an issue's
plan: pass or fail, citing laws", group `operations`,
`Run: r.appCmd(app.AccessWrite, verdictLeaf)` (`register.go`).

`verdictLeaf` (`verdict.go`):
- Flags: `--plan` (string, `""`, "The digest of the plan text the review
  judged, as `lit show` prints it beside the plan's version (required)"); `--law` (string array, no
  default, never comma-split, "A law the verdict cites, by its token
  (one-source-of-truth); repeat for each law; a fail cites at least one"); `--by`
  (`registerActor`, `cli.go`), resolved through `resolveIdentity` into the
  reviewer.
- `positionals: 2`, usage
  `"usage: lit verdict <id> <pass|fail> --plan <digest> [--law <token>]..."`.
  Fewer than two positionals, or `--plan` empty (absent included) →
  `UsageError` with that line → exit 2; a surplus positional →
  `refuseSurplusPositionals` `UsageError` → exit 2.

**Sequence** (`verdict.go`):
1. `ap.Store.AddPlanReview(ctx, storage.AddPlanReviewInput{IssueID: positional[0], Plan: <--plan>, Verdict: positional[1], Laws: <each --law>, CreatedBy: resolveActor()})`
   — every value the raw string given; the command parses none of them.
   A missing issue → `storage.NotFoundError` → exit 4. The engine then calls
   `storage.PlanReviewOf` (`internal/storage/plan_review.go`), which returns
   the first refusal in this order:
   1. `model.ParsePlanVerdict(Verdict)` — anything but `pass`/`fail` after a
      trim → `model.ValidationError` `verdict must be pass or fail, got "<raw>"`
      → exit 3.
   2. Each law in order through `model.ParseLaw` — the first token outside
      `^[a-z][a-z0-9]*(-[a-z0-9]+)*$` after a trim → `model.ValidationError`
      `a law is its token, lower-case words joined by hyphens (one-source-of-truth), got "<raw>"`
      → exit 3; so `--law a,b` is refused, not split. No `--law` → an empty
      list. The laws are then sorted and deduplicated (`model.CanonicalLaws`).
   3. A `fail` citing no law → `model.ValidationError`
      `a failing verdict cites at least one law the plan breaks` → exit 3.
   4. `model.ParsePlanDigest(Plan)` (`internal/model/plan_review.go`) — the
      trimmed text outside `^[0-9a-f]{64}$` → `model.ValidationError`
      ``a plan is named by its digest, the 64 hex digits `lit show` prints beside its version, got "<raw>"``
      → exit 3.
   5. A digest equal to `model.DigestPlan` of none of
      `storage.TextVersions(issue, events, storage.PlanField())` →
      `storage.PlanDigestNotFoundError{IssueID, Digest}`
      (`<id> has no plan text with digest <digest>; …`) → exit 4, reason
      `version_not_found`.
   A blank reviewer is stored as `unknown`; the id is `rvw-<uuid>`.
2. Event facts: `verdict.value` (the verdict), `verdict.plan_digest` (the
   review's `PlanDigest`), `verdict.laws` (the count of stored laws).
3. Prints `"%s %s: %s on plan %s — laws: %s\n"` — issue id, review id,
   verdict, the review's `PlanDigest`, and `joinLaws(review.Laws)`.

`joinLaws(laws []model.Law) string` (`output.go`): the tokens joined by `", "`,
or `-` (`emptyDash`) when there are none. It is also how `lit show`'s plan
section (§2.4) and `lit history`'s review rows (§2.6) print laws.

No workflow occasion is dispatched and no breadcrumb is emitted. As a write
command, the mutation sync-staleness warning and post-command auto-sync follow
a successful run (§1.4). A refused verdict records nothing (`verdict_test.go`).

---

## PART 3 — CROSS-CUTTING OBSERVATIONS (behavioral, non-editorial)

1. **JSON output exists on exactly one command in this scope**: `lit export`
   (`cli.go`). Every other command emits line-oriented text. `--output` is
   rejected globally and per-command (§1.1, §1.6).
2. **Surplus positionals are refused for every command**: `refuseSurplusPositionals`
   (`register.go`), called once from `parseLeaf` (`register.go`) before any
   leaf's work runs — `new`, `followup`, `ls`, `rank`, `export`, `children`, and
   `parent clear` included.
3. **Family dispatch errors are plain errors (exit 1), not `UsageError` (exit 2)**
   (`register.go`), unlike the per-command usage refusals which are
   `UsageError` (exit 2). Likewise `transitionLeaf`'s wrong-arity refusal
   (`cli.go`) and `runCompletion`'s (`cli.go`) are exit 1.
4. **`--help` output goes to stdout, not stderr**, and exits 0
   (`cli.go`).
5. **Assignee identity diverges by command on purpose**: `start` resolves through
   `resolveIdentity` (env `CLAUDE_CODE_SESSION_ID` wins) (`cli.go`);
   `update --assignee` writes the trimmed literal, empty meaning clear
   (`cli.go`). `new`/`followup` also write the trimmed literal
   (`cli.go`).
6. **Claim state never blocks anything except `lit start` on a fresh foreign
   hold.** `backlog` renders claims as visibility only (`backlog.go`); `next` routes by claim but never writes (`next_route.go`);
   `start` is the only gate (`cli.go`, `relationOf` at
   `claims_takeover.go`).
7. **Three functions panic on unreachable states** and would abort the process:
   `ClassifyReadiness` on an unclassified annotation kind (`readiness.go`),
   `renderNextOutcome` on an unhandled outcome type (`next.go`),
   `transitionOccasion` on an unmapped lifecycle action (`workflow_events.go`),
   `emitBreadcrumb`/`quickstartBreadcrumb` on an unknown topic
   (`quickstart_topics.go`), `completionRenderer` on an unknown shell
   (`completion.go`), `nestUnder` on a missing nest point (`register.go`),
   and `store.planLifecycleAction` on an impostor action
   (`internal/store/store.go`).
