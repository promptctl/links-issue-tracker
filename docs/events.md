# The events file

Every lit invocation appends one line to a per-user file saying which command
ran, where, how it ended, and what the command decided. When you need to know
afterwards what a command did — what `lit next` told a session an hour ago, or
how often a command failed and why — read this file. A command's own output
says what it did once, to whoever ran it; the events file keeps that, and adds
what the output leaves out, such as a failure's reason.

## Where the file lives

The file is `$XDG_STATE_HOME/links-issue-tracker/events.jsonl`, or
`~/.local/state/links-issue-tracker/events.jsonl` when `XDG_STATE_HOME` is unset.
There is one file per user, not per repository: every checkout and every
repository on the machine appends to it, and so does an invocation outside any
repository, such as `lit version`. The `cwd` on each line says where it ran.
Only you can read the file: it is created with mode `0600`, in a directory
created with mode `0700`.

Each line is one complete JSON object, written in a single append, so lines
from commands finishing at the same moment never interleave. Once the file
grows past 8 MiB, the next invocation renames it to `events.jsonl.1`, replacing
any earlier `.1`, and starts a new file. Invocations take turns at this through
a lock file, `events.jsonl.lock`, so two of them never both rotate.

If lit cannot write the line, it prints a warning on stderr and the command's
own result is unchanged.

## What a line holds

This is the line `lit next` left after picking a ticket, spread over several
lines here for reading:

```json
{
  "event": "lit next",
  "trace_id": "c9ec05b836ebd4321e619173f658160d",
  "span_id": "a3f1c07be2d94581",
  "service": "lit",
  "version": "0.15.0",
  "commit": "90c0d2c",
  "pid": 96452,
  "cwd": "/home/dev/src/app",
  "flags": [],
  "started_at": "2026-10-15T14:42:02.943313Z",
  "duration_ms": 103,
  "outcome": "ok",
  "exit_code": 0,
  "sink": "file",
  "sink_rotation": "none",
  "counts": {"git.lit_spawns": 5, "next.rows_gathered": 1, "rank.ancestry_deepest": 1, "rank.ancestry_levels": 2, "rank.ancestry_links": 84, "rank.longest_key": 0, "statusline.bytes": 199},
  "facts": {
    "next.outcome": "served_from_new_lane",
    "next.picked": "app-auth-082.oa5",
    "next.picked_focus_goals": [],
    "next.dependency_path": [],
    "next.exhausted_epics": [],
    "next.exhausted_progress": {"done": 0, "total": 0},
    "next.exhausted_own_progress": {"done": 0, "total": 0},
    "next.blocked": [],
    "next.held": [],
    "next.off_path": [],
    "next.unreachable": [],
    "next.stay_offered": false,
    "next.start_place": "worktree_off_primary_clone",
    "next.primary_clone": true,
    "next.own_claims": [],
    "statusline.changed": ["next"],
    "statusline.rollup_progress": null,
    "statusline.status": null,
    "statusline.created": false,
    "statusline.exclude_added": false,
    "statusline.replaced": null,
    "statusline.error": null
  },
  "occurrences": {
    "dolt.journal_warnings": [],
    "git.cancels": [],
    "git.gc_failures": [],
    "lock.holds": [],
    "lock.records": [],
    "lock.waits": [],
    "rank.ancestry_conflicts": [],
    "rank.ancestry_loops": [],
    "rank.respaces": []
  }
}
```

| Field | Meaning |
| --- | --- |
| `event` | The command that ran, by its full path: `lit next`, `lit sync push`. An invocation that never reached a command, such as an unknown command name, is `lit`. |
| `trace_id` | A 32-hex-digit id. An invocation gets a random one, different for every invocation, unless a process that spawned it handed it a `TRACEPARENT` (below), in which case it is that process's. |
| `span_id` | A random 16-hex-digit id, different for every invocation. |
| `parent_span_id` | Present only on an invocation another lit process spawned: the `span_id` of the invocation that spawned it. The on-change mirror and the automatic receive run as processes of their own after the command that started them has returned, so each leaves its own event. That command hands the worker its trace in the W3C `TRACEPARENT` environment variable, so the worker's event has the command's `trace_id`, and a failed mirror push is tied to the write that caused it. Every lit invocation hands its own `trace_id` and `span_id` in `TRACEPARENT` to every process it starts, so the lit run that a hook starts under a worker names the worker as its parent. Any lit run with a `TRACEPARENT` set in its environment joins that trace the same way. |
| `service` | Always `lit`. |
| `version`, `commit` | The binary's stamped version and commit. Both are empty for a build that was not stamped, such as `go build`. |
| `pid`, `cwd` | The process and the directory it ran in. |
| `flags` | The names of the flags given, in alphabetical order. Flag values are never recorded, because a value can be a ticket title, a comment body, or a pasted secret. |
| `started_at`, `duration_ms` | When the invocation started, in UTC, and how long it ran. |
| `outcome` | `ok`, `error`, `panic`, or `interrupted`: still running when the grace after a Ctrl-C or `SIGTERM` ran out, so lit exited without finishing. |
| `exit_code` | The process's exit code; `2` for a panic; `130` or `143` for an interrupted invocation (128 plus the signal number). |
| `reason` | Present only on a failure: the reason token that tells apart failures sharing its exit code (see the [CLI reference](cli-reference.md)). |
| `error` | Present unless the outcome is `ok`: the error message as lit printed it, which can quote a value you typed, the panic value, or, for an interrupted invocation, the signal (`SIGINT` or `SIGTERM`) whose grace ran out. |
| `sink` | Where the line was written. Always `file`. |
| `sink_rotation` | What happened to the file's size cap before this line was appended: `none`, `rotated` (this is the first line of a new file), or `failed` (the file keeps growing past its cap). |
| `sink_rotation_error` | Present only when `sink_rotation` is `failed`: why. |
| `counts` | The command's counts. A count of zero is written as `0`, so "ran and found none" is distinguishable from a command that does not count that thing. Every invocation counts `git.lit_spawns`: the git commands lit itself ran for it, `0` when none. Git that Dolt starts inside a fetch or push is not in it. |
| `facts` | What the command decided, under keys prefixed with the command's name, with `statusline.` for what it wrote to the statusline file, with `store.` for the size of the store it ran against, with `workflows.` for the workflow occasion it fired, with `config.` for its config check, with `workspace.` for resolving its workspace, with `prefix.` and `prefix_census.` for its issue prefix, or with `schema_ahead.` for a refusal because the workspace's schema is ahead of this lit. An invocation whose environment carries a `TRACEPARENT` lit cannot read (only version `00` is read) starts a trace of its own and records `trace.parent_error`, why it refused the value; the key is absent when there was no `TRACEPARENT` or it was read. A command that reads its git remotes records, once, on the first read: `remotes.refused`, each remote lit refuses mapped to why (`name_character`, `path_through_filesystem`, `home_relative_path`, `drive_relative_path`, `surrounding_whitespace`), `{}` when none; `remotes.resolved`, each remote whose relative path URL was made absolute mapped to that absolute path, `{}` when none; and `remotes.without_url`, the remotes git lists with no fetch URL, sorted, `[]` when none. `lit sync pull` records `pull.state`, its settle's state or, with nothing to pull from, its skip (`no_sync_remote`, `remote_empty`), and `pull.base` when it settled: where the settle's base came from, `merge_base` along shared history, `fork_point` across a re-root, or `none`; `pull.remote_schema_ahead`, the remote head's schema version when it is newer than this lit supports, or `0` when it is not; `pull.remote_read_only`, whether this lit may not write that head, judged as an open judges a workspace; `pull.remote_min_writer_schema`, the head's minimum writer schema, `0` when none was recorded or the head is not newer or cannot be read; `pull.remote_min_writer_schema_error`, why that minimum is not a schema version, or `null`; `pull.remote_missing_shape`, the tables and columns this lit reads that the head lacks, `[]` when none; and `pull.remote_read_error`, why what the head holds could not be read to judge it, or `null`. A head that could not be judged is neither writable nor read-only: `pull.remote_read_only`, `pull.remote_min_writer_schema`, `pull.remote_min_writer_schema_error` and `pull.remote_missing_shape` are `null`, and it is no reason to stop the pull. A landing adopts the head at any schema, a push at the remote's own schema lands, and a reconcile replays onto a newer head this lit may write; a read-only head is refused, and a reconcile onto a head that could not be judged fails with why, which a retry can clear. A command that settled which branch of its sync remote it syncs against records `sync.branch_source`, the answer that decided: `override` (`LINKS_DEBUG_DOLT_SYNC_BRANCH`), `remote_head` (git's `refs/remotes/<remote>/HEAD`), or `advertised` (the remote's HEAD, asked by the sync). A command that settled which branch its freshness reads report on (doctor, a read command's banner, `lit sync fetch`'s follow) records `freshness.branch_source`: `override`, `remote_head`, or `recorded` (what a sync here last learned from the remote). One command can record both; each is absent when no answer named a branch. An automatic receive that asked its remote whether it moved records `receive.remote_check_error`: null when the remote answered, else why it could not tell. A `lit import` file refused at a write records `import.head`, the commit the file started from, which the workspace still holds. |
| `occurrences` | What can happen more than once in one invocation, under keys of their own: one entry per occurrence, in the order they happened. A key that was looked at and found nothing is `[]`; an absent key was not looked at. A `lit bulk` command records `bulk.items` here, one entry per issue it ran. A sync command records `push.outcomes`, `receive.outcomes`, `reroot.follows`, `collection.records`, `reroot.declines`, `reroot.cuts_not_found`, `fork_point.records`, `remote.removals`, `reconcile.bases`, `reconcile.snapshot_prunes`, `settled_last.writes` and `history_bound.records` here, and the on-change mirror `mirror.live_store_steps`, one per cycle that took its clone. A command whose store looked to see if a compaction was owed records `compaction.passes`: one entry per pass it attempted, with `compaction.depth`, `compaction.ran` and `compaction.rotation` (`connection` for a pass that kept its engine and never let go of `LOCK`, `engine` for one that closed its engine and opened another because that engine had reached a remote, and `""` for a pass that never ran or could not get its connection back). The compaction backstop looks on any write when its interval has passed, so `[]` there is a look that owed nothing. A pass owed and refused before it reached the store writes no key, and is on the trail as an error. A command whose store looked for writes a failed commit left staged, as a sync does before it reads its freshness, an import does before it writes, and a write open does when its migration gate finds a failed migration's changes still in the working set, records `stranded_writes.commits`: one entry per commit it landed over them, with `stranded_writes.tables`, the tables they touched. A command whose store looked for a throwaway branch a batch, a reconcile or a history bound writes on, as an import does before it writes, records `scratch.deletes`: one entry per branch it deleted, with `scratch.branch`, `scratch.cause` (`orphan` for one a killed run left, which is how an import killed partway shows on the next import's event, or `finished` for one the run that made it was done with) and `scratch.error` (null when the branch went). Every automatic receive puts exactly one entry on `receive.outcomes`, whose `receive.decision` says how it ended, a skip included, with `receive.remote` (`""` before one was chosen), `receive.error` (null when none) and `receive.remote_schema_ahead`, the remote head's schema version when its settle read it newer than this lit supports, or `0` when it is not or the receive stopped before its settle (`receive.stopped` says where), with `receive.remote_read_only`, `receive.remote_min_writer_schema`, `receive.remote_min_writer_schema_error`, `receive.remote_missing_shape` and `receive.remote_read_error`, which say of that head what the `pull.remote_` keys of the same names say. Every invocation records `git.cancels`: one entry per git run that its context ended, lit's own or one Dolt started. Each entry has `git.cancel.cause` (the context's error), `git.cancel.processes` (how many processes the cancel ended, git and what it started; `0` when git had already exited), `git.cancel.survivors` (how many of those were still running 5s after the kill; null when no count was taken), `git.cancel.kill_error` (null when the kill succeeded) and `git.cancel.output_cut` (whether git's output was still open 1s after the processes the cancel ended had exited or been counted as survivors, and lit stopped reading it). Every invocation also records `git.gc_failures`: one entry per `git gc` a git-remote store the invocation opened ran in its mirror when the store was closed and that failed, a gc its timeout ended included (that gc is also a `git.cancels` entry), and one per gc lock the close could not take for a reason other than another process holding it, or gc marker it could not write. Each entry has `git.gc_failure.mirror` (the mirror's git dir), `git.gc_failure.exit_code` (git's exit status when git exited with one, `-1` when a signal ended it, else `0`), `git.gc_failure.output` (what the gc printed, trailing newlines trimmed; `(no output)` when git printed nothing, `""` when no git ran; past 64 KiB, a `... (truncated; showing last 65536 bytes)` line and the last 64 KiB) and `git.gc_failure.error` (why the run ended). A store gcs its mirror at most once a day, and a gc that failed leaves it owed: a close an hour or more after the failure tries it again, until one completes. A gc its timeout ended waits a day, like one that completed. Every invocation also records `dolt.journal_warnings`: one entry per recoverable problem a store's journal reported when the invocation opened it, so a problem that outlasts the open, such as an index a read cannot repair, has an entry for each open. Each entry has `dolt.journal_warning.store` (the directory of the store's Dolt chunk store, such as a workspace's `.dolt/noms`, since one invocation can open several stores) and `dolt.journal_warning.error` (what the journal reported), such as a read that could not read the journal's index and read the whole journal instead (`error reading chunk journal index <path>, rebuilding from journal: ...`), or a journal whose tail does not parse (`invalid journal record length: ...`). A command reports these here and not on stderr, and it runs all the same. Every invocation also records `lock.waits`, `lock.holds` and `lock.records`, described in [What a store lock records](#what-a-store-lock-records). A key's prefix names the command or part of lit that recorded it, not its map: `history_bound.window_error` is a fact, set once, and `history_bound.records` is an occurrence, one entry per push. |

A command that records no counts or facts of its own writes only `git.lit_spawns`, `rank.ancestry_deepest`, `rank.ancestry_levels`, `rank.ancestry_links` and `rank.longest_key` in `counts`, only the facts resolving its workspace recorded (below) in `facts`, and only `"dolt.journal_warnings": []`, `"git.cancels": []`, `"git.gc_failures": []`, `"lock.holds": []`, `"lock.records": []`, `"lock.waits": []`, `"rank.ancestry_conflicts": []`, `"rank.ancestry_loops": []` and `"rank.respaces": []` in `occurrences`, plus a `lock.records` entry for each holder-recording lock it took, and `compaction.passes` and the backstop's `lock.holds` entry when the compaction backstop looked. Those facts are the `workspace.` and `config.` keys when it resolved a workspace; only `workspace.config_lock_wait_ms`, and `workspace.config_settle` if it settled, when resolving failed at or under the config lock; and none, so `facts` is `{}`, when it never reached the lock.

## What `lit next` records

Every `lit next` that reaches a decision writes every key below, empty when it
does not apply. A run that fails before deciding, such as one given an invalid
filter, writes `"outcome": "error"` and none of these keys.

| Key | Meaning |
| --- | --- |
| `next.outcome` | How the pick was reached: `served_from_claim`, `resumed_own_work`, `served_from_epic_lane`, `served_from_new_lane`, `served_from_dependency`, `served_past_exhaustion`, `served_past_narrowing`, `exhausted`, `narrowed`, or `no_work`. |
| `next.picked` | The ticket id it printed, or `null` when it picked nothing. |
| `next.picked_focus_goals` | The focus goals whose prerequisite path the pool was narrowed to, when the global pool served the pick. Empty for a pick over the whole queue, for a pick from your own lanes or epic, and when it picked nothing. |
| `next.dependency_path` | For `served_from_dependency`, how the pick clears the way: the ticket of yours it unblocks, each prerequisite between — an epic followed by the ticket under it the walk went through — then the dependency the pick is work toward, which is the pick itself or the epic it sits under. Empty for every other outcome. |
| `next.exhausted_epics` | The epics whose open work it found unreachable. |
| `next.exhausted_progress` | How far the stopped scope had come, counted over every lane of it: `done` is how many of its tickets are closed and `total` is how many there are, archived and deleted tickets left out. Both are `0` when no scope stopped. |
| `next.exhausted_own_progress` | The same count over only the lanes this checkout holds: whether its own work was unfinished, which decides `next.start_place` for a pick past the scope. Both are `0` when no scope stopped. |
| `next.blocked` | The prerequisites from outside those epics that block them, at any depth: dependencies, and the earlier ticket of a blocker's own lane. Each entry also carries `clearable`: whether a ticket filed here could free it, which is what the route to stay offers to clear. |
| `next.held` | Tickets in those epics held by something about the ticket itself or an epic above it, such as a reserved label. |
| `next.off_path` | Tickets a focus label kept out of the pick. |
| `next.hidden_by_filter` | The ticket the `--type`, `--status`, `--labels` or `--assignee` filter left out when that is why the run served past its epic or served nothing: the one `lit next` without the filter would hand you. Always set for `served_past_narrowing` and `narrowed`, set for `exhausted` when the filter hid every ready ticket outside the epic, and `null` otherwise. |
| `next.hidden_focus_goals` | The focus goals whose prerequisite path the pool was narrowed to, when the global pool offered the ticket in `next.hidden_by_filter`. Empty when that ticket came from your own lanes or epic, for a pool over the whole queue, and when no filter hid one. |
| `next.unreachable` | When it found nothing at all, every ticket it went past. |
| `next.stay_offered` | Whether its output offered filing a ticket to unblock the epic instead of moving on. |
| `next.start_place` | Where its output said to start the pick: `here`, `worktree_off_primary_clone` (new work served in the primary clone), `worktree_beside_held_work` (a pick from outside unfinished work this checkout holds), or `null` when it picked nothing. |
| `next.primary_clone` | Whether it ran in the repository's primary clone rather than a linked worktree. |
| `next.own_claims` | One entry per lane this checkout holds, with the last `start`, `move` or `done` that verifies the claim. Empty when the checkout holds none. |
| `counts.next.rows_gathered` | How many tickets it chose among: the workable tickets its filter selects. |

Within one backlog, group claims across invocations by all three fields of `lane_id`. Entries
sort lexicographically by `kind`, `epic` and `key`, in that order. Keep
`lane` for display. Older events without `lane_id` have no reliable
grouping key because display wording can change.

```json
{"lane_id":{"kind":"epic","epic":"app-auth-082","key":"api"},"lane":"lane \"api\" of epic \"app-auth-082\"","action":"move","ticket":"app-auth-082.oa5","at":"2026-09-29T02:41:00Z"}
```

| `kind` | `epic` | `key` |
| --- | --- | --- |
| `epic` | Parent ID | Lane name, including `""` for the shared default |
| `ticket_in_epic` | Parent ID | Ticket ID for an independent default lane in Unfiled |
| `standalone` | `""` | Ticket ID |

An explicit lane named after a ticket has kind `epic` even when its key
matches that ticket's `ticket_in_epic` key. The outer `ticket` field names
the issue where the activity happened.

Each entry in the four ticket lists has the same shape:

```json
{"id": "app-auth-082", "ticket": "app-auth-082.oa5", "reach": "held_fresh", "held_via": ["app-auth"]}
```

`id` is the id the output named, `ticket` is the ticket the entry's reach was
read from (the same id, a ticket under an epic, or empty when lit could see
none), `held_via` is every epic above that ticket passing down a reason that
holds it back (empty when every reason is the ticket's own, and `null` when lit
read no ticket for the entry), and `reach` is what this checkout can do about
it:

| `reach` | Meaning |
| --- | --- |
| `held_fresh` | Another checkout holds its lane right now. |
| `held_by_itself` | Not held elsewhere, but held by something about the ticket itself or an epic above it, such as a reserved label or a missing field. |
| `not_ready` | Not held elsewhere, but blocked by further open tickets and nothing about itself. |
| `awaiting_outside` | Labeled `external`: it waits on an event outside this repository. |
| `out_of_view` | Nothing that would clear it was among the tickets this run read, for example an epic with no open ticket under it. A filter never causes it: `lit next` reads every workable ticket and filters only what it hands you. |
| `off_focus_path` | Outside the focus label's scope, so the pick never considered it. |

## What `lit backlog` records

Every `lit backlog` that lists its rows writes the keys below. The three focus
keys are empty when no focus label narrowed the run.

| Key | Meaning |
| --- | --- |
| `backlog.focus_goals` | The focus goals whose prerequisite path the list was narrowed to. Empty when nothing is focused and under `--all`. |
| `backlog.off_path` | Tickets a focus label kept off the list, in the entry shape `next.off_path` uses, each with `reach` `off_focus_path`. A ticket in a lane you hold, or in another lane of that lane's epic, is never among them. |
| `backlog.own_off_path` | The ids of tickets off the focus path that the list kept because they sit in a lane you hold or in another lane of that lane's epic, which another checkout may hold. Read before `--limit`, so a ticket `--limit` cut is still here. |
| `backlog.trimmed` | How many rows `--limit` cut from the list; 0 when it cut none. |
| `counts.backlog.rows_gathered` | How many tickets the list was drawn from: the workable tickets its filter selects, before a focus label or `--limit` narrows them. |
| `counts.backlog.rows_ready` | How many listed rows read `ready`: nothing blocks them. 0 when none did. |
| `counts.backlog.rows_queued` | How many listed rows read `queued`: each waits for the sibling printed directly above it. 0 when none did. |
| `counts.backlog.rows_blocked` | How many listed rows read `blocked`. 0 when none did. |

## What a statusline-file write records

Every command that works on the tickets of the checkout it runs in, such as
`lit next`, `lit start` or `lit show`, records what it did to the checkout's
[statusline file](statusline.md) once it has run, even when it ends in an
error. A command that learned nothing for the file writes nothing to it and
records zero bytes and no changed slots. The keys are present exactly when the
command reached that write: a line without them is either a command that does
not work on this checkout's tickets, such as `lit sync push`, `lit init` or
`lit ls --at`, or one whose `outcome` is `panic` or `interrupted`.

| Key | Meaning |
| --- | --- |
| `statusline.changed` | The file's slots whose records this write changed: `working_on`, `next`, both, or `[]`. A slot re-recorded with the ticket it already held is listed, since its `recorded_at` moved; a slot the command's facts did not reach is not. When the file was replaced, both are listed; when its `working_on` record was dropped, `working_on` is, and `next` as the write changed it. |
| `statusline.rollup_progress` | The rollup progress the file's `working_on` shows after this write, as `{"rollup_completed_count": N, "rollup_total_count": M}`; `null` when nothing was written or `working_on` is `null`. |
| `statusline.status` | The status the file's `working_on` shows after this write, such as `"impl"`, whichever command read it; `null` when nothing was written or `working_on` is `null` or carries no status. |
| `statusline.created` | Whether the file did not exist before this write. |
| `statusline.exclude_added` | Whether this write added the file's entry to the repository's `info/exclude`. Only a write that creates the file adds it, and only when the entry is missing. |
| `statusline.replaced` | Why the file already on disk, or its `working_on` record, could not be read and was rewritten from this command's facts alone, or `null`. |
| `statusline.error` | Why the write failed, or `null`. The command's own result is unchanged; the other keys say what the write had done before it failed. |
| `counts.statusline.bytes` | The size of the file written; `0` when nothing was written. |

## What opening a store records

A command that opens a store to read or change its tickets, and every `lit
sync` command, records what the open did to the store: whether it had to build
the database, and what it did to the store's schema. An open that finds the
schema behind this lit
migrates it forward, taking a recovery snapshot first, then retires the older
recovery snapshots lit took itself as far as the store's size ceiling requires
(it keeps the newest of each kind and at most ten of each), and removes the
oldest Dolt checkpoints past the five of each kind it keeps. An open by a
command that changes tickets, other than a `lit sync` command, also removes the
temp table files a push, fetch or landing left staged when it failed, was cut short or was killed, as
does a read open that hands a store behind this lit's schema to its migration;
it does so only while it holds the store, so no live process's file is
touched. For `lit ls --at`, that store is the one `--at` names, not the
working directory's.

| Key | Meaning |
| --- | --- |
| `bootstrap` | `built` when the open found no database and built it; `built_over_dead_build` when it built it after removing what a lit process that died while building left in its staging directory; `none` when the database was already there, and for opens that only read. |
| `bootstrap.set_aside` | Where the build moved a database directory that held no `.dolt` (a sibling of the store's Dolt directory named `<dolt>.bootstrap-displaced-<nanoseconds>`), with everything in it, before building; `""` when there was none. The open also prints a `warning:` line on stderr naming both paths. |
| `migration.snapshot` | The recovery snapshot the open took before migrating, or `""` when it took none. |
| `migration.snapshot_left_out` | What that snapshot's copy left out: paths relative to the store's Dolt directory, such as `links/.dolt/git-remote-cache` (the remote's mirror, which the first fetch after a restore clones again), `links/.dolt/temptf` (temp table files a dead Dolt process left) and `links/.dolt/noms/LOCK`; `[]` when it left out nothing, and `null` when the open took no snapshot. |
| `migration.prune_error` | Why lit's older recovery snapshots or the migration checkpoints could not be removed after the work they trail committed, or `null`. The command runs all the same, and prints a `warning: old migration snapshots or checkpoints were not removed:` line on stderr. |
| `migration.failed_step` | Recorded only when the open fails: the step of its schema migration that failed, such as `migration`, `migration_reset` or `quarantine_table_shape`. The command's reason is read off this step. A failed open also records `migration.snapshot` (the snapshot it took before the failure, or `""`), `migration.snapshot_left_out` and `migration.prune_error`, and its message names the snapshot and the prune failure. |
| `migration.checkpoint` | Recorded when the open fails in work it ran under a Dolt checkpoint, so that a failure resets the working set to it: a migration (steps `migration`, `commit_migration`, `migration_reset`, `commit_migration_reset`, `record_quarantine`, `commit_quarantine`) or a drift repair (`drift_repair`, `drift_repair_reset`). The checkpoint's name. |
| `migration.recovery_error` | Recorded with `migration.checkpoint`: why the recovery step `migration.failed_step` names failed (the reset to the checkpoint, or recording the quarantine), or `null` when the recovery held. |
| `migration.failed_version` | Recorded when a migration's run or its commit failed (the first six steps above; `migration.failed_step` says which): the migration's version, or `0` when it is unknown. |
| `migration.quarantine_version` | Recorded when the open fails with a migration quarantine in force: the version of the quarantined migration. The open that recorded the quarantine records it, and so does every later open the quarantine refuses (step `check_quarantine`). A quarantine whose recording failed before its row was written is not in force, and is not recorded. |
| `migration.schema_ahead` | The workspace's schema version when it is newer than this lit supports and the open served it anyway, or `0` when it is not newer. |
| `migration.min_writer_schema` | The oldest schema version a lit must support to write that newer workspace, as a migration this lit lacks recorded it, or `0` when none did or the workspace is not newer. A read open serves a workspace whose minimum is above this lit; a write open, and every `lit sync` command, refuses it. |
| `migration.min_writer_schema_error` | Why that minimum is not a schema version, or `null`. A read open serves the workspace; a write open refuses it. |
| `migration.missing_shape` | The tables and columns this lit reads that the workspace's schema lacks, because a newer migration renamed or dropped them, or `[]` when none. |
| `migration.read_only` | `true` when the open served the newer workspace for reading only, because its minimum is above this lit or cannot be read; `false` otherwise. |
| `migration.schema_hold` | The schema version the store's schema hold (`meta.schema_hold`, written by a remote downgrade) keeps it at, as the open read it, or `0` when the store holds none. A migrating open raises no held store past its hold. |
| `writer_record` | What the open did with this checkout's entry in the writer record, the `meta` row `writer:<workspace id>` that names the lit version it writes with, the highest schema that lit carries, and the day the entry was written: `written` when it set the entry over no row or over an entry naming another lit or another schema, a week old or more, or dated after today; `replaced_malformed` when it set it over a row that was not an entry; `current` when the entry already said all that. A read or sync open records `not_reached`. |
| `migration.v8_rows_renamed` | Recorded only when the open applied migration 8, which renames the dependency edge from `blocks` to `blocked-by`: how many edges it renamed. |
| `migration.v8_dropped_check` | Recorded with `migration.v8_rows_renamed`: the name of the CHECK constraint migration 8 dropped from the relations table, `relations_type_check`, or the name the database engine gave it (`relations_chk_<suffix>`) on a store created before lit versioned its schema. |
| `migration.probe_error` | Recorded instead of those two when the open applied migration 8 but could not read them first: why. |
| `temp_table_files.files` | How many temp table files a dead Dolt process left the open removed from `links/.dolt/temptf`; `null` when the open did not look. |
| `temp_table_files.bytes` | How many bytes those files held, or `null` when the open did not look. |
| `temp_table_files.error` | Why some could not be removed, or `null`. The command runs all the same, and prints a `warning: temp table files a dead writer left were not all removed:` line on stderr; the next open that changes tickets tries again. |

`lit stores --counts` opens every store it finds, so it records counts
instead.

| Key | Meaning |
| --- | --- |
| `counts.stores.migrated` | The stores whose open migrated them. |
| `counts.stores.schema_ahead` | The stores at a schema newer than this lit. |
| `counts.stores.read_only` | Those of them this lit reads but does not write. |
| `counts.stores.prune_failures` | The stores whose open could not remove lit's older recovery snapshots or the migration checkpoints after the work they trail committed: a migration or a repair of a recorded migration whose content changed. Each gets a `~ <storage dir>: warning: old migration snapshots or checkpoints were not removed:` line after the table. |
| `counts.stores.temp_table_files_collected` | How many temp table files a dead Dolt process left the opens removed, summed over the stores. A read open removes them only when it hands a store behind this lit's schema to the open that migrates it. |
| `counts.stores.temp_table_files_failures` | The stores whose open could not remove all of them. Each gets a `~ <storage dir>: warning: temp table files a dead writer left were not all removed:` line after the table. |

`lit stores` records what its search for stores visited, with or without
`--counts`, and when the search fails, what it visited before it stopped.

| Key | Meaning |
| --- | --- |
| `counts.discover.directories` | The directories the search visited. It stops at each working tree's root, a directory holding a `.git` entry, and does not look beneath it. |
| `counts.discover.working_trees` | The working trees it reached, each asked once where its store would be. |
| `counts.discover.stores` | The distinct stores it found. Absent when the search failed. |

## What the store a command ran against records

A ticket command (`lit ls`, `lit backlog`, `lit new` and the rest that open
the workspace's store for its tickets) and every `lit sync` command record the
store's size on disk once they have closed it, so a
`duration_ms` read back later says what it was spent over. The reading is the
chunk store, the part `lit doctor` lists as `chunk store`: what every read of
the store runs against, without the recovery snapshots and caches beside it.
It is taken after the close, outside the store's lock, so it never lengthens
the time another writer waits. For `lit ls --at`, the store is the one `--at`
names. The on-change mirror and the automatic receive record the workspace's
store once, when the worker ends, not the clones they push and fetch through.

| Key | Meaning |
| --- | --- |
| `store.chunk_store_bytes` | The chunk store's size in bytes, as the sum of its files' lengths; `null` when it could not be read. |
| `store.chunk_store_bytes_error` | Why it could not be read, or `null`. A store with no chunk store at all is such a failure, never `0`. The command's own result is unchanged. |

## What a store lock records

A command that writes the store holds its Dolt lock (`LOCK`) for as long as
its store is open, and a command that wants a lock another process holds
waits for it. Every invocation records both, as occurrences, and what taking
each lock did to the records that name its holders.

`lock.waits` has one entry for each time the command found a lock held and
waited on it: Dolt's `LOCK`, or one of lit's own (`.links-workspace.lock`,
`.links-bootstrap.lock`, `.links-commit-flock.lock` and the rest). A lock the
command took without waiting has no entry.

| Key | Meaning |
| --- | --- |
| `lock.wait.store` | The storage dir of the store whose lock it is, as `stores.storage_dir` names it: one command can open several stores, `lit stores --counts` several at once. |
| `lock.wait.lock` | The lock's file name. |
| `lock.wait.waited_ms` | How long the command kept finding the lock held: from its first attempt to the last poll that found the lock held. A wait that ended in `acquired` took the lock within one poll after. |
| `lock.wait.progress_seen` | How many times the wait saw the holders in front of it make progress: each new holder taking the lock, and each heartbeat of a holder still working. A wait restarts its clock on each one, so a large number explains a long wait that ended in `acquired`. |
| `lock.wait.stand_still_ms` | How long, at the wait's last poll, the command let the holders in front of it go without progress before failing. It is the allowance the holder stated on the lock under its own run's figures, so two commands waiting on one holder judge it alike; `0` for a command that refuses at once on contention. |
| `lock.wait.stand_still_stated` | Whether a holder stated that allowance. `false` is a holder that states none, such as a foreign `dolt` or a lit older than the statement, judged by the allowance lit ships, or a command that refuses at once. A holder's statement counts only while its holder record stands, which is from the instant it took the lock until it lets go. |
| `lock.wait.list_error` | The latest failure to list the lock's holder records during the wait, or null when every listing succeeded. A listing that failed shows no holder standing, so for that poll the holders in front are judged by the allowance lit ships. |
| `lock.wait.outcome` | `acquired`; `stood_still`, when the holders in front showed no progress for the whole wait and the command failed with `workspace_busy`, naming them; `cancelled`, when the command's context ended first; or `failed`, when an attempt failed for another reason after the lock had been found held. |

`lock.holds` has one entry for each time the command's write engine held
`LOCK`: from the instant Dolt took it to the instant Dolt let it go. A command
that only reads holds none.

A hold is **routine** when the command makes a fixed number of changes,
whatever its input: `lit new`, `lit update`, `lit comment add` and `rm`,
`lit label add` and `rm`, `lit dep add` and `rm`, `lit parent set` and
`clear`, `lit purge`, `lit verdict`, and the single-ticket transitions such as
`lit start` and `lit done`. The compaction backstop's hold is routine too,
because its pass runs under a deadline: it shows as a second entry on the event
of the write that ran it, beside that event's `compaction.passes`. While a
routine hold's engine is working, it writes a heartbeat that the commands
waiting behind it read as progress, so they keep waiting however long a busy
machine makes the hold. Every other write is a long hold and writes no
heartbeat. A command waiting behind a long
hold fails with `workspace_busy` once the hold shows no progress for the wait,
naming the holder.

| Key | Meaning |
| --- | --- |
| `lock.hold.store` | The storage dir of the store whose `LOCK` it is, as for `lock.wait.store`. |
| `lock.hold.lock` | `LOCK`. |
| `lock.hold.routine` | Whether the hold was routine. |
| `lock.hold.held_ms` | How long the command held `LOCK`. |
| `lock.hold.executing_ms` | How much of that the store's engine was working: opening, running statements, holding a transaction open, closing. |
| `lock.hold.longest_idle_ms` | The longest stretch the command held `LOCK` while its engine did no work. A routine hold sends at most one heartbeat into such a stretch, for the work just before it, so a stretch as long as the wait fails the commands waiting behind it. |
| `lock.hold.heartbeats` | How many times the hold announced itself: once when it took `LOCK`, and once per heartbeat after. |
| `lock.hold.heartbeat_failures` | How many of those announcements could not be written. The first failure also prints a line on stderr. The command's own result is unchanged. |

`lock.records` has one entry for each acquisition of a lock that keeps holder
records: `LOCK`, the workspace lock, the bootstrap lock, the commit lock and the
mirror beacon. Other locks keep none and add no entry. Taking a lock
first retires the records of holders that are gone, such as a process that was
killed while it held the lock, then writes a record naming this command as the
holder, which is what a command waiting behind it names. Neither failing costs
the command its lock: the failure is on the entry, and lit prints it on stderr.

| Key | Meaning |
| --- | --- |
| `lock.record.store` | The storage dir of the store whose lock it is, as for `lock.wait.store`. |
| `lock.record.lock` | The lock's file name. |
| `lock.record.sweep_retired` | How many records of holders that were gone it retired. |
| `lock.record.sweep_error` | Why records of gone holders could not all be retired; null when none failed. Every later acquisition tries again. |
| `lock.record.publish_error` | Why the record naming this command could not be written; null when it was. A command waiting behind this one cannot name it. |

## What a rank write records

A write that places or moves a ticket writes it a rank key, and where a spot has
run out of room it respaces the keys around it. Every invocation records both,
for the writes that stood: a write that was refused or rolled back records
nothing.

`rank.longest_key`, in `counts`, is the longest key the command wrote, in
characters, and `0` when it wrote none. A key lit mints stops at 190 characters;
a key a store inherited can be longer, and a `rank set` hands round the keys of
the issues leading the frame.

`rank.respaces` has one entry for each respace.

| Key | Meaning |
| --- | --- |
| `rank.respace.rows` | How many rows it took. A window stops at 256 rows, plus any rows sharing the key that set it off, unless no room exists inside the key limit. |
| `rank.respace.rewritten` | How many of those rows took a new key. |
| `rank.respace.longest_key` | The longest key it left. |
| `rank.respace.ceiling` | How long the key that set it off may grow before its spot counts as crowded. A `longest_key` at or past this is density the window left to key length. |

A read that lists a ticket's blockers, dependents, related tickets or follow-ups, or lists tickets it already knows, reads the parents above them to put them in order, one query a level, ending on the level that finds no more parents. A group of one needs no order, so a read of tickets with at most one of each reads none. A listing not bound to known tickets reads every parent edge in one query, and so do `lit doctor` and what orders the whole queue.

`rank.ancestry_levels`, in `counts`, is how many of those queries the command ran, and `0` when it ran none. `rank.ancestry_links` is the parent edges they returned. Together they are what tree order cost the command: a climb grows with the tickets ordered, and a query that returns every parent edge grows with the store.

Each read builds tree order from the edges it returned, and records what it met. `rank.ancestry_deepest`, in `counts`, is the most ancestors any one ticket had, and `0` when the command built none. A store the write boundary guards holds neither of the next two shapes, but restored or imported data can, and tree order places each rather than refusing. `rank.ancestry_conflicts` has one entry per ticket two or more parent edges claim, with `rank.ancestry_conflict.child` and `rank.ancestry_conflict.parents`, sorted; it lists under the lowest. `rank.ancestry_loops` has one entry per ticket on a loop of parent edges, with `rank.ancestry_loop.child`; a ticket below a loop is placed under it and not listed, since cutting one of the loop's edges repairs it too. Both are `[]` when none was met, and a command that builds tree order more than once lists each ticket once.

## What `lit rank set` records

A `lit rank set` that decided its write records these facts, and so does a `lit import` whose file ranks tickets at the top, which runs the same rank set. One refused before it decides, such as one naming a missing ticket, records none of them.

| Key | Meaning |
| --- | --- |
| `rank_set.frame` | The epic whose children it ordered, or `""` for the top level. |
| `rank_set.named` | How many tickets it was given. |
| `rank_set.rewritten` | How many rank keys it wrote for the tickets it ordered, which hold an epic in place of a named child of it. `0` when the order had already arrived. Keys a respace rewrote to make room are in `rank.respaces`. |
| `rank_set.touched` | How many of those were a named ticket moving to a new place, and stamped as updated; the rest were rewritten under a ticket that stays where it stood. |
| `rank_set.minted` | How many named tickets took a new key above the frame's top, rather than a key handed round among the tickets already leading it. |

A `lit rank set`, or a `lit import` running one, refused because two tickets share a key and the order would write the higher id above the lower records only `rank_set.refused_tie`: the pair, the one it would have written above first.

## What a restore records

A `lit restore`, or a `lit bulk restore`, that brings a ranked ticket back from the trash adds one entry to `rank.restores`, in `occurrences`, for each ticket it brought back. A ticket's rank key stays on it while it is deleted, and a deleted ticket is outside rank space, so another ticket can take that key in the meantime.

| Key | Meaning |
| --- | --- |
| `rank.restore.issue` | The ticket brought back. |
| `rank.restore.holders` | The live tickets holding the key it was deleted with, in the order they list. It took a new key directly before the first of them. `[]` when none did, and it kept its key. |

## What checking the config records

A command runs on the project config in force in its store: an apply of the
committed `.lit/config.toml` that `lit config apply` (or `lit init`) recorded
there, or the built-in defaults when nothing is applied, with the person's
global `config.toml` under either. It records which config it ran on once.
It checks the global file and the config in force for keys that this
version of lit does not read: such a key has no effect, being a
misspelling, a setting lit no longer has, or one a newer lit added. The
command runs all the same, and prints a `warning:` line on stderr for each
key, naming the key and where it is set.

| Key | Meaning |
| --- | --- |
| `config.project` | The config in force the command ran on: `applied:<digest>`, the hex SHA-256 of the applied content; `defaults`; `predates-applies`, a store whose schema is below the one that holds applies, read without migrating it; or `unreadable`, a store that did not open or whose config in force could not be read. A detached sync worker records `launcher:<fact>`, the config its launcher handed it, or `unreadable` when its handoff could not be read. |
| `config.project_error` | Why the config in force could not be read or run on, or `null`. An apply this lit cannot run on, such as one a newer lit made, names the apply and `lit upgrade`. |
| `config.unknown_keys` | Each key that is not a setting, as `{"key": …, "file": …}`, the global file's first, then the config in force's (`file` is `the project config in force`), alphabetically within each; `[]` when there are none. Keys are lowercased. |
| `config.unknown_keys_error` | Why the global file's keys could not be checked, or `null`. The command prints `warning: config keys were not checked:` with the reason. |
| `config.before`, `config.after` | On a `lit sync` command: the config in force as its session opened and as it closed, in `config.project`'s spelling. They differ when a pull, reconcile or take landed another clone's apply. |
| `config.applied` | On `lit config apply`: whether it put a config in force. |
| `config.digest` | On a `lit config apply` that put a config in force: the digest of what it put there. |
| `config.settled` | On a `lit config apply` or `lit init` that put a config in force: how many tickets the apply carried onto the statuses it puts in force, `0` included. |
| `config.settled_moves` | Beside `config.settled`: each ticket the apply carried, as `<id> moved <from> -> <to>`, comma-separated, empty for none. |
| `config.standing` | On `lit config status` and `lit backlog`: how `.lit/config.toml` stands against the config in force: `agrees`, `not_applied` (the committed file is not in force), `uncommitted` (the working file differs from HEAD, new and deleted files included), or `no_file` (an apply is in force and the checkout has no file). |
| `config.standing_error` | On `lit backlog`: why git could not say how `.lit/config.toml` stands, or `null`. The backlog still prints, with a `config: could not tell how` line naming the reason. |

`lit stores` records the fact `stores.workers`, with or without `--counts`:
how many of the search's git queries, and of `--counts`' store reads, run at
once, one per core the Go scheduler runs goroutines on (`GOMAXPROCS`).

`lit stores --counts` records `stores.configs`: one entry per store it counted,
with `stores.storage_dir` and `stores.config`, the config in force the store's
counts ran on in `config.project`'s spelling (`unreadable` when it could not be read).

An automatic receive records the config it ran on on its `receive.outcomes`
entry: `receive.config_before`, as its live session opened (the launcher's,
`launcher:` dropped, when it stopped before that), and
`receive.config_after`, after its settle and any reconcile.

## What a detached sync worker records

A detached sync worker (`lit __mirror-bg`) runs under the run facts the command
that spawned it handed it: the deadlines its holds, waits and sync steps run
under, the released-schema ceiling, and the raise policy.

| Key | Meaning |
| --- | --- |
| `run_facts` | The facts the worker ran under, as `{"deadlines": {…}, "released_schema": {"max": …, "source": …, "bound": "released"}, "raise_policy": {"release": …}, "lit_version": …}`. Each deadline is in nanoseconds, under the name the handoff carries it by. |
| `run_facts.source` | `handed`, facts the spawning command handed the worker, or `own`, the worker's own, when its handoff could not be read and it did no work. |

## What a schema-ahead refusal records

A command ends with reason `workspace_schema_ahead` when a schema it was asked
to operate on is ahead of this lit: the workspace's, or the sync remote's. Which
keys it records says which.

A command refused because the workspace's schema is ahead records both schema
versions, the minimum writer schema, which snapshot the refusal offered as a
lossy rollback, and how many migration snapshots it read to decide. Every key is
present exactly when the command ended in that refusal.

| Key | Meaning |
| --- | --- |
| `schema_ahead.workspace_schema` | The workspace's schema version. |
| `schema_ahead.running_schema_max` | The highest schema version this lit supports. |
| `schema_ahead.min_writer_schema` | The oldest schema version a lit must support to write the workspace. Above `running_schema_max`, it is why a write was refused: a migration this lit lacks changed a write rule. `0` when none was recorded, or when the refusal is that the workspace lacks the shape this lit reads. |
| `schema_ahead.min_writer_schema_error` | Why the minimum writer schema is not a schema version, which refuses the write, or `null`. |
| `schema_ahead.missing_shape` | The tables and columns this lit reads that the workspace's schema lacks, or `[]` when none. |
| `schema_ahead.read_only` | Whether this lit may not write the workspace. |
| `schema_ahead.rollback_snapshot` | The migration snapshot the refusal offered to `lit snapshots restore`, or `""` when it found none holding data this lit opens. |
| `schema_ahead.rollback_lookup_error` | Why snapshots could not be listed or read, or why the search stopped, or `null`. Set beside an offered snapshot when a newer one could not be read. |
| `counts.schema_ahead.snapshots_examined` | The migration snapshots the refusal read, newest first, until it found one to offer. |
| `counts.schema_ahead.snapshots_unreadable` | Those of them it could not read. |

A sync command refused because the remote's schema is ahead, so this lit will
not reconcile with it (a push of a head at the remote's own schema lands),
records the remote, both schema versions, and why this lit may not write the
remote's head.
Every key is present exactly when the command ended in that refusal.

| Key | Meaning |
| --- | --- |
| `schema_ahead.remote` | The remote whose schema is ahead. |
| `schema_ahead.branch` | The branch on that remote. |
| `schema_ahead.remote_schema` | The schema version of the remote branch's head. |
| `schema_ahead.running_schema_max` | The highest schema version this lit supports. |
| `schema_ahead.min_writer_schema` | The head's minimum writer schema, or `0` when none was recorded or the head cannot be read. |
| `schema_ahead.min_writer_schema_error` | Why that minimum is not a schema version, or `null`. |
| `schema_ahead.missing_shape` | The tables and columns this lit reads that the head lacks, or `[]` when none. |
| `schema_ahead.read_only` | Whether this lit may not write the head. |

## What `lit sync forget-writer` records

`lit sync forget-writer <workspace id>` drops a gone checkout's row from the
remote's writer record, on the remote's head by a leased push.

| Key | Meaning |
| --- | --- |
| `writer_record.forgot` | The workspace id whose row the command dropped. Absent when it refused or failed. |

## What a sync-failure block records

A command that ends on a sync-failure block — reason `sync_divergence`, or
`workspace_schema_ahead` for a remote whose schema is ahead — records which
block it was, since every divergence class shares one reason.

| Key | Meaning |
| --- | --- |
| `sync.failure_class` | The block's class: `prose_held`, `diverged_unresolved`, `remote_schema_ahead`, `unrelated_histories`, `id_collision`, `receive_unsettled`, `push_diverged` (`lit sync push` refused because a peer pushed first), `schema_ceiling` (a push refused because it would raise the remote to a commit whose schema is above the schema ceiling for that remote: this lit's released-schema ceiling or the hold the remote's head carries, whichever is lower), `schema_ceiling_lift` (a pull or reconcile refused because settling a commit it read means lifting it above the schema ceiling: this lit's released-schema ceiling or the hold the commit carries, whichever is lower), `schema_raise_requires_release` (a push refused because it would raise the remote's schema and this lit is not a release), or `schema_lowering_requires_hold` (a push refused because it would lower the remote's schema with a head that carries no schema hold; a remote is lowered only by `lit downgrade --remote`). |

## What a reconcile records

Every sync session records `reconcile.snapshot_prunes`: what became of the
older recovery snapshots each time a reconcile's outcome landed, whether from
`lit sync reconcile`, one of its `resolve`, `combine` or `take` verbs, or the
reconcile an automatic receive runs. It is an occurrence list with one value per
landing, oldest first, and `[]` on a session that landed none.

| Key | Meaning |
| --- | --- |
| `reconcile.snapshot_prune_error` | Why lit's older recovery snapshots could not be removed after that landing, or `null` when the prune succeeded, whether or not any were due. The command prints the failure to stderr and keeps what the reconcile landed. |

## What `lit init` records

Init sets its key once the workspace has a database, so an init that stops
before then carries its refusal instead.

| Key | Meaning |
| --- | --- |
| `init.db_created` | `true` when this init built the database or adopted the remote's; `false` when the database was already there, including one another init built while this one waited for it. |
| `bootstrap` | As for [opening a store](#what-opening-a-store-records), for the init's own build: `none` when it adopted the remote's database or found one there. |

## What `lit start` records

A start reads who holds the ticket's lane, confirms a takeover when another
checkout holds it, and then writes. `start.lane_family_issues` and
`start.lane_held` are set before the takeover is confirmed, so a refused
takeover carries them beside its refusal; the other two keys are set once the
write has landed.

| Key | Meaning |
| --- | --- |
| `start.lane_family_issues` | How many issues the start read to learn who holds the lane: the ticket and everything filed under its parent, closed, archived and deleted included. A start's cost follows this and not the store's size, plus the live subtree of any epic among them, which this count does not show. |
| `start.lane_held` | `true` when a checkout held the lane, this one or another; `false` when nobody did, including when the last claim expired. |
| `start.handover` | `true` when the write moved the ticket's claim from whoever last started it to a new holder: another checkout, or a new assignee on the same one. |
| `start.transfer_announced` | `true` when the start printed `claim transferred`. That needs a handover and a lane that still named the previous holder, so it is `false` when that claim had expired, the ticket was finished, or a later start elsewhere in the lane had taken over. |

## What `lit move` records

A move reads the status the issue is in, then moves it. A refused move, such as
one to a status of another category, fails before these keys are set and carries
its refusal instead.

| Key | Meaning |
| --- | --- |
| `move.from` | The status the issue was in. |
| `move.to` | The status the command moved it to, the one `--to` names. |
| `move.changed` | `false` when the issue was already in that status, so nothing was recorded; `true` otherwise. |

## What `lit bulk` records

A bulk command puts one entry on `bulk.items` for each issue in `--ids` it ran,
in the order given, whether the issue's change landed or failed. A run stops at
a landed issue whose `<id> ok` line stdout refuses, so the issues after it have
no entry, and the event's fact `bulk.not_run` lists them in order: `[]` for a
run that reached the last issue. Each entry holds the facts and counts that
issue's change recorded, so a `lit bulk start` entry carries the keys a
`lit start` sets, a `lit bulk done` entry the keys a `lit done` sets, a
`lit bulk comment` entry the `comment.id` a `lit comment add` sets, and a
`lit bulk label` entry the `label.changed` a `lit label add` or `rm` sets.
Those keys never appear at the event's top level.

| Key | Meaning |
| --- | --- |
| `bulk.item.id` | The issue id as given in `--ids`. |
| `bulk.item.error` | The issue's error, or null when its change landed. |
| `bulk.item.reason` | The reason token that error classifies as, the one its single command would end on (`state_already_holds`, `validation_refused`, …), or null when its change landed. The event's own `reason` is the one every item shares when none landed, or `bulk_partial_failure` otherwise. |
| `bulk.item.report_error` | The error writing the issue's `<id> ok` line to stdout, the one that stopped the run, or null when the line was written or the issue's change did not land. |
| `bulk.item.facts` | The facts that issue's change set, and those its error records about itself, as a failed `lit` command's event carries them; `{}` when there are none. |
| `bulk.item.counts` | The counts that issue's change recorded, and those its error records; `{}` when there are none. |

## What `lit comment add` records

| Key | Meaning |
| --- | --- |
| `comment.id` | The id of the comment the command wrote. A refused comment has none. |

## What `lit label add` and `lit label rm` record

| Key | Meaning |
| --- | --- |
| `label.changed` | `false` when the issue already held the label `lit label add` named, so nothing was recorded; `true` when the labels field moved. A refused edit, such as `lit label rm` of a label the issue does not hold, has none. |

## What `lit dep add` and `lit dep rm` record

| Key | Meaning |
| --- | --- |
| `dep.relation` | The relation the edge flag named: `blocked-by` or `related-to`; null when the command stopped before it read one. Absent, with `dep.refusal`, when the command was refused while its flags were parsed (a repeated or unknown flag, a surplus argument); `reason` says why. |
| `dep.refusal` | Which refusal stopped the command: `usage` (no edge flag, or two different ones), `self_loop` (an edge from an issue to itself), `same_epic` (a `blocked-by` edge between two issues of one epic, which rank orders instead), `cycle` (a `blocked-by` edge that would close a dependency cycle), or `not_found` (an issue or, for `lit dep rm`, the edge does not exist); null when no refusal stopped it. |

## What `lit followup` records

| Key | Meaning |
| --- | --- |
| `followup.parent_source` | Where the follow-up's parent came from: `flag` (`--parent`), `on_parent` (the parent of the `--on` ticket), or `none` (the `--on` ticket is top-level and `--parent` was not given). |

## What `lit history` records

| Key | Meaning |
| --- | --- |
| `counts.history.versions.<field>` | A count, per long text field (`description`, `prompt`, `plan`), recorded when `lit history` reads the issue without `--version`: how many texts the field has held, each numbered once. |
| `counts.history.version_changes.<field>` | A count recorded with `counts.history.versions.<field>`: how many of the trail's changes are to that field. |
| `history.version_field` | The field `--version <field>@<n>` named. A malformed reference is a usage error and records none of the `--version` keys. |
| `history.version_number` | The version number `--version` asked for. |
| `history.version_found` | `true` when the field holds that version; `false` when the command refused it as a version the field never held. Absent when the issue could not be read. |
| `counts.history.version_held` | A count recorded with `history.version_found`: how many versions the field holds. |

## What `lit verdict` records

A recorded verdict sets these keys; a refused one has none of them.

| Key | Meaning |
| --- | --- |
| `verdict.value` | `pass` or `fail`. |
| `verdict.plan_digest` | The digest of the plan text the review judged, the one `--plan` names. |
| `verdict.laws` | How many laws the verdict cites, each counted once. |

## What `lit snapshots new` records

| Key | Meaning |
| --- | --- |
| `snapshots.left_out` | What the snapshot's copy left out: paths relative to the store's Dolt directory, such as `links/.dolt/git-remote-cache` (the remote's mirror, which the first fetch after a restore clones again), `links/.dolt/temptf` (temp table files a dead Dolt process left) and `links/.dolt/noms/LOCK`; `[]` when it left out nothing. Absent when the command took no snapshot. |

## What `lit purge` records

A purge counts, under `counts`, the rows that went with the issue.

| Key | Meaning |
| --- | --- |
| `purge.comments` | Comments removed. |
| `purge.plan_reviews` | Plan reviews removed. |
| `purge.labels` | Labels removed. |
| `purge.edges` | Edges to or from the issue removed. |
| `purge.events` | History events removed. |

## What a long-text field records

`lit new`, `lit followup` and `lit update` record where their `--description` and
`--prompt` came from, `lit new` and `lit update` their `--plan` after those, and
`lit comment add` records its `--body` the same way.
Fields are read in that order, and a refusal stops the reading. A field given both
ways, or one of two fields naming stdin, is refused before its key is set. A path
that cannot be read, or a file or stdin whose text is blank, is refused with its
key already set.

| Key | Meaning |
| --- | --- |
| `text_source.<name>` | `inline` for `--<name>`, `file` for `--<name>-file <path>`, `stdin` for `--<name>-file -`, `absent` when the invocation gave neither. |

## What a workflow occasion records

A command that fires a [workflow](workflows.md) occasion records it:
`lit new`, `lit followup`, `lit show`, `lit update`, `lit comment add`,
`lit next` when it hands back a ticket, `lit backlog`, and the lifecycle
transitions `lit start`, `lit done`, `lit close`, `lit open` and `lit move`.
A command that failed before the occasion fired, such as a refused transition,
has none of these keys.

| Key | Meaning |
| --- | --- |
| `workflows.event` | The event the occasion fired, such as `work_started` or `status_moved`. |
| `workflows.entered` | The status the ticket entered: `["plan"]` for a start from `open`, `["review"]` for a move to `review`. `[]` when the command moved no status. |
| `workflows.exited` | The status the ticket left: `["review"]` for a `lit done` from `review`. `[]` when the command moved no status. |
| `workflows.fired` | The ids of the definitions that fired, in the order their guidance was printed; `[]` when none did. |

## What `lit upgrade` records

An upgrade resolves a release, the one `--to` names or the latest published one,
then either keeps this binary (a bare run already on that release), refuses (the
release's schema support ends below the workspace's schema), or installs it. Each
key is set as soon as the command knows it, so a run that stops early still
carries the ones it had.

| Key | Meaning |
| --- | --- |
| `upgrade.tag` | The release the command resolved: the one it installed, kept the binary past, or refused. Set once the tag is known. |
| `upgrade.target_schema_max` | The highest schema version that release supports. Set once the release resolves. |
| `upgrade.running_schema_min` | The lowest schema version this lit supports. Set with the target. |
| `upgrade.running_schema_max` | The highest schema version this lit supports. Set with the target. |
| `upgrade.workspace_schema` | The workspace's applied schema version. Set once it is read, before the install. |
| `upgrade.already_current` | `true` when a bare run kept this binary because it is already on the latest release; `false` when the command went on to install. |
| `upgrade.installed_path` | The path the release was installed to. Absent when nothing was installed. |

`lit upgrade --remote <name>` resolves no release: it lifts this backlog's schema hold and pushes the lifted head, so its keys are these instead, beside the push's own.

| Key | Meaning |
| --- | --- |
| `upgrade.remote` | The remote the lift pushed to. |
| `schema_hold.lifted` | The schema hold the lift removed, or `0` when the backlog held none. |
| `contract_hold.lifted` | The contract hold the lift removed, or `0` when the backlog held none. Nothing was committed when both are `0`. |
| `writer_record` | What the lift's commit did with this checkout's entry in the writer record, as the open's `writer_record` spells it; `not_reached` when the lift committed nothing. |

## What `lit downgrade` records

A downgrade reverses the workspace's schema from its applied version down to the
`--to` release's, and it can do that only when this lit's schema support covers
every version in between. When the workspace is past that support (a newer lit
migrated it, and only that newer lit carries the down-migrations), the command
refuses before it takes a snapshot, with reason `workspace_schema_ahead`. Each key
is set as soon as the command knows it, so a run that stops early still carries
the ones it had.

| Key | Meaning |
| --- | --- |
| `downgrade.tag` | The `--to` release. Set once the tag is known. |
| `downgrade.target_schema_max` | The schema version of the `--to` release. Set once the release resolves. |
| `downgrade.running_schema_min` | The lowest schema version this lit supports. Set with the target. |
| `downgrade.running_schema_max` | The highest schema version this lit supports. Set with the target. |
| `downgrade.workspace_schema` | The workspace's applied schema version, as the reverse read it under the workspace lock and decided from. Set once the reverse has read it, whether the command then succeeds, refuses, or fails; absent, with the snapshot and the count, when it failed before that read. |
| `downgrade.snapshot` | The recovery snapshot taken before the first down-migration, or `""` when none was taken. |
| `downgrade.snapshot_left_out` | What that snapshot's copy left out, as `migration.snapshot_left_out` reads, or `null` when none was taken. |
| `counts.downgrade.reversed` | The down-migrations applied. `0` when none ran; on a reverse that failed part-way, those applied before it stopped. |
| `downgrade.snapshot_prune_error` | Why lit's older recovery snapshots could not be removed after the reverse, or `null`. The downgrade prints the failure as a `warning:` line and still installs the `--to` release. |
| `downgrade.installed_path` | The path the `--to` release was installed to. Absent when nothing was installed. |
| `counts.downgrade.contracts_reverted` | The contracts the downgrade stepped back. |
| `downgrade.contract_hold` | The contract hold the remote form left (no contract above it lands until `lit upgrade --remote`), or `0`: set when it stepped contracts back, which then reversed no forward migration. |
| `downgrade.schema_hold` | The schema hold the reverse left the workspace with: the target under `--remote`; under `--to`, the workspace's existing hold moved to the target, or `0` when it held none. Set with `downgrade.workspace_schema`. |

`lit downgrade --schema <v> [--remote <name>]` resolves no release and installs nothing: when the backlog holds contracts above `v` it steps those back and holds them there, and otherwise it steps this backlog to `v` and holds it there; then it pushes. It records `downgrade.target_schema_max` as `v`, the running schema range, the reverse's keys above, and `downgrade.remote`, the remote it pushed to: the one `--remote` named, or the sync remote; the push's own keys ride beside them. `downgrade.tag` and `downgrade.installed_path` are absent.

## What `lit unquarantine` records

`lit unquarantine` clears the quarantine that this `lit`'s commands opening the
store are refused on. When no quarantine refuses this `lit`, the command exits 6, reason
`state_already_holds`, and its event carries none of these keys. When the clear's
commit fails, the command fails and its event still carries them: the clear is in
force.

| Key | Meaning |
| --- | --- |
| `unquarantine.cleared_version` | The version of the migration whose quarantine was cleared. |
| `unquarantine.next_version` | The version of the migration whose quarantine is still in force, which the next command that opens the store is refused on. Absent when none remains, so the cleared migration runs on the next open. |

## What resolving the workspace records

A command that runs in a workspace resolves it first: it reads `config.json`
holding the config lock, and creates or rewrites it there when it must.

| Key | Meaning |
| --- | --- |
| `workspace.config_lock_wait_ms` | How long the command waited for the config lock, in milliseconds, recorded when resolving failed at or under the lock too; absent when it never reached the lock. |
| `workspace.config_settle` | What it did to `config.json` holding the lock: `created` (there was none), `read` (it was left as found: it held what it should, or a prefix the rules refuse), `prefixed` (it carried no prefix and one was written), or `renormalized` (its prefix was rewritten in the form the rules give it). Absent when resolving failed before it settled. Of two first runs of `lit init` racing, the one that wrote the workspace id says `created` and the other `read`. |
| `workspace.prefix_state` | `legal`, or `refused` for a stored prefix the rules refuse, which refuses minting until `lit prefix set` repairs it. |
| `workspace.prefix_derived` | Whether this resolution derived the prefix from the repository name, which it does once, when `config.json` carries none. |

A command that needs a prefix to mint ids under, and doctor, which exits on a
workspace that cannot mint, also record:

| Key | Meaning |
| --- | --- |
| `prefix.mintable_error` | Why the workspace refused it a prefix, or `null`. |

`lit doctor` and `lit prefix set` count the ids the store holds by the prefix
each carries:

| Key | Meaning |
| --- | --- |
| `prefix_census.counts` | Each prefix mapped to the issues whose ids carry it, archived and deleted included; `{}` when there are none. |
| `prefix_census.unreadable` | Ids whose prefix could not be read back. |
| `prefix_census.no_store` | Whether `lit init` has not created the store yet, so there were no ids to count. |

`lit prefix set --apply` records `prefix_set.config_lock_wait_ms`, how long its
write waited for the config lock.

## What `lit doctor` records

Doctor sets its keys once the report it prints is read, after any `--fix`
repairs have run, so they describe the state the command left behind. The
exceptions are `doctor.reranked`, `doctor.repair_failed` and
`doctor.repair_error`, which the repairs set as they run, and
`doctor.fix_withheld`, which is set from the first report, before any repair.

Every warning line the report prints has a fact of its own: the rank, cycle,
interleaved, refused-block and footprint facts below, or one of the counts here.
`doctor.warnings` is how many warning lines were printed, so a count above zero
that none of those facts accounts for is a warning that has no fact.

| Key | Meaning |
| --- | --- |
| `doctor.duplicate_ranks` | The rank keys more than one non-deleted issue holds, as the status line prints it: a count such as `"0"`, or `"unchecked"` when a parent cycle kept the check from running. |
| `doctor.rank_inversions` | The blocked-by edges between live issues whose dependency tree order lists after its dependent, as the status line prints it: a count, or `"unchecked"`. Edges inside a group of frame-mates whose lifted edges loop are not counted. |
| `doctor.dependency_cycle` | A loop of blocked-by edges between live issues, its members joined by `->` with the first repeated last, `"none"` when there is no loop, or `"unchecked"`. `--fix=rank` refuses while one stands. |
| `doctor.interleaved` | How many interleaved groups the report names, or `"unchecked"`: frame-mates whose issues wait on one another both ways through no loop of their own edges. |
| `doctor.refused_blocks` | How many blocked-by edges between live issues `lit dep add` would refuse today: a count such as `"0"`, or `"unchecked"` when a parent cycle kept the check from running. A reparent or an older import leaves them inside one epic's work. |
| `doctor.footprint_bytes` | The store's size on disk that its size ceiling counts, in bytes: every part but the remote cache; `"unmeasured"` when its size could not be read. |
| `doctor.footprint_ceiling` | The store's size ceiling, in bytes; `"unmeasured"` when its size could not be read. |
| `doctor.over_ceiling` | The part holding the most bytes when the store is over its ceiling, such as `chunk store` or `automatic snapshots`, `"none"` when it is within it, or `"unmeasured"` when its size could not be read. |
| `doctor.tied_rank_keys` | The pairs of rank keys that tie on the index prefix, so reads return the pair in the wrong order: a count such as `"0"`, or `"unchecked"` when a parent cycle kept the check from running. |
| `doctor.invalid_related_rows` | The related-to rows whose ids are not in ascending order, as the status line prints it, a count such as `"0"`. |
| `doctor.orphan_history_rows` | The issue event rows with no issue or event to belong to, as the status line prints it, a count such as `"0"`. |
| `doctor.outside_epic` | The tickets that are not an epic and have no parent, a count such as `"0"`. |
| `doctor.under_non_epic` | The parent links from a ticket to a parent that is not an epic, one per entry the warning line names, a count such as `"0"`. |
| `doctor.fix_withheld` | The `--fix` repairs a parent cycle withheld, such as `["rank"]`; `[]` when none was. Set whether or not `--fix` was given. |
| `doctor.repair_failed` | The repair that failed, such as `"rank"`; null when none did. |
| `doctor.repair_error` | The failed repair's error text; null when no repair failed. |
| `doctor.reranked` | The issues `--fix=rank` gave a new rank key, as an integer. Present only when that repair runs. |

`doctor.warnings`, among the event's counts, is the number of `warning:` lines
the report printed, written when it is `0`.

## Reading the file

`jq` answers most questions directly. The last ten `lit next` decisions made in
one checkout:

```sh
jq -c 'select(.event == "lit next" and .cwd == "'"$PWD"'")
       | {started_at, outcome: .facts["next.outcome"], picked: .facts["next.picked"]}' \
  ~/.local/state/links-issue-tracker/events.jsonl | tail -10
```

How often each command failed, by reason:

```sh
jq -r 'select(.outcome == "error") | "\(.event)\t\(.reason)"' \
  ~/.local/state/links-issue-tracker/events.jsonl | sort | uniq -c | sort -rn
```
