# CLI reference

Every `lit` command: synopsis, the flags that matter, and the behavior `--help` can't
tell you. For a guided tour instead of a reference, start with
[Getting started](introduction/getting-started.md).

## Conventions

These hold across the whole CLI; per-command sections below only note deviations.

### Output

Every command prints human-readable text — the one canonical surface, designed to be
read directly by both humans and agents. There is no `--json` flag; the terse default
text *is* the agent interface. Each output line is simple enough to parse when a script
needs one field (e.g. `lit workspace | sed -n 's/^traces_dir: //p'`).

`lit export` and `lit lifeboat dump` are the exceptions: they emit a JSON data structure
as their sole output, because a full database export / raw dump has no text form. They
take no flag — the structured output *is* the command.

### Repeated flags

A flag that takes one value takes it once: `--title a --title b` is a usage error
(exit 2), never a silent choice of one. A flag shown as `<csv>]...` is a set: it takes
a comma list, may be repeated, and each repeat adds to the set.

### Exit codes

Exit codes are a contract, not just 0/1:

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Generic failure |
| 2 | Usage error (bad arguments or flags) |
| 3 | Validation error (missing required value, unsupported value, an upgrade or downgrade target on the wrong side of the workspace's schema), or the environment is not ready for lit (outside a git repository/worktree, inside one where `lit init` has never run, a workspace whose schema is newer than this `lit` supports, or a workspace whose pending migration is quarantined after a failed attempt) |
| 4 | Issue or resource not found |
| 5 | Conflict (e.g. sync merge conflict) |
| 6 | Nothing to hand back (`lit next` had no ticket for you), or nothing to do (the state the command asked for already holds) |
| 7 | Data corruption detected |

Code 3 means the command as issued, or the place it was issued, cannot succeed
unchanged: a value lit does not accept, a working directory that is not a git
repository/worktree, one where `lit init` has never run, a workspace whose schema is
newer than the installed `lit` supports, or a workspace whose pending migration is
quarantined after a failed attempt. Running the same command
again without changing something reproduces the same refusal.

A failed command prints its message to stderr, and a `remediation:` line after it
when the reason has one. The exit status carries the code. The reason is a stable
token, recorded as `reason` on the command's [invocation event](events.md), that tells
apart failures sharing a code — within code 3, `validation_refused`,
`outside_git_workspace` and `workspace_not_initialized` each call for a different act.
Every reason, with the code it arrives on:

| Reason | Code | Failure |
|--------|------|---------|
| `command_failed` | 1 | An unclassified fault |
| `batch_landed_then_failed` | 1 | A file or undo landed whole, then lit could not leave the branch it wrote on; every write stands, so running it again writes each one a second time |
| `bulk_partial_failure` | 1 | Items of a multi-id command answered differently: some landed and some did not, or those that did not land did not land alike; the message names each unlanded item with its reason |
| `remote_unreachable` | 1 | The sync remote could not be reached after retries |
| `workspace_busy` | 1 | Another lit process holds a lock this command needs: the workspace's store, or its `config.json` |
| `workspace_write_blocked` | 1 | Another process holds the store and did not release it |
| `transient_gc_contention` | 1 | The store was briefly contended; one retry usually clears it |
| `migration_failed` | 1 | A step of the store open's schema migration failed in a way the next open recovers from; the message names the step |
| `usage_error` | 2 | Bad arguments or flags |
| `unknown_command` | 3 | No such command |
| `retired_command` | 3 | The command was retired; the message names its replacement |
| `unsupported_flag` | 3 | A retired flag, refused on every run |
| `validation_refused` | 3 | A value or action the rules refuse; the message states the rule |
| `template_shape_refused` | 3 | A template override on disk has the wrong shape |
| `stored_prefix_refused` | 3 | The `issue_prefix` stored in the workspace config is not a legal prefix |
| `takeover_unconfirmed` | 3 | The lane is held by another checkout; `--take` was not passed |
| `ticket_blocked` | 3 | `lit start` refused a blocked ticket; the message names every reason it is blocked and what clears each one |
| `purge_unconfirmed` | 3 | `lit purge` was not confirmed: `--yes` was not passed, or the prompt was declined |
| `outside_git_workspace` | 3 | The working directory is not in a git repository/worktree |
| `workspace_not_initialized` | 3 | The repository has no lit workspace (`lit init` has never run) |
| `workspace_schema_ahead` | 3 | The schema of the workspace, or of the sync remote's head a reconcile would replay onto, is newer than this `lit` supports and this `lit` may not use it as asked (a workspace it cannot read or write, a remote head it may not write) |
| `migration_quarantined` | 3 | A migration this workspace has pending failed and is quarantined, on the run that failed and every one after; the message names both ways to recover |
| `migration_partially_applied` | 3 | A migration step failed and the store may hold its partial changes, which every later open would build on; restore the recovery snapshot the message names before running any other lit command |
| `schema_shape_refused` | 3 | The store holds a shape the open's migration does not converge on its own, so every open repeats the refusal; the message names the shape |
| `entity_not_found` | 4 | The named issue or resource does not exist |
| `version_not_found` | 4 | `lit history --version` named a version past the ones the issue's history records, or `lit verdict --plan` a digest of no plan text it records |
| `merge_conflict` | 5 | A sync merge conflict |
| `sync_divergence` | 5 | Local and remote diverged in a way the message tells you how to resolve |
| `restore_would_overwrite` | 5 | `lit backup restore` would overwrite changes made since the last restore; `--force` restores anyway, after the backup it always takes |
| `write_conflict` | 5 | A change would erase a later write: `lit undo revert` would put back something a later write moved again, or `lit import` of a `lit ls --format yaml` file edits a value another writer changed since the read. The message names each value and the way on |
| `rank_conflict` | 5 | Combining concurrent rank changes would reverse the named placement. The local branch stays unchanged. Compare both orders and correct the placement before reconciling again. |
| `record_conflict` | 5 | A sync, take or restore met records the two sides hold under one key with different content, under a collection that settles no such pair; nothing was written, and the message names each record |
| `owner_approval_required` | 5 | `lit sync reconcile take` would discard one side's issues and needs the owner's approval |
| `no_ready_work` | 6 | `lit next` had no ticket for you |
| `scope_exhausted` | 6 | `lit next` found open work in your claimed epic but none you can reach; the message names what stops it |
| `scope_narrowed` | 6 | `lit next`'s filter left out the ticket it would otherwise hand you, and nothing it selects is ready; the message names the ticket |
| `state_already_holds` | 6 | The state the command asked for already holds |
| `corruption_detected` | 7 | The store failed an integrity check |
| `parent_cycle` | 7 | The store's hierarchy holds a loop, so no epic in it has a state to read; the message names the loop and the `lit parent set` that breaks it |
| `store_root_missing` | 7 | The store's journal lost the root its manifest names, so no command opens the store; the message names the journal and the root, and `lit snapshots restore` replaces the store with a snapshot |

Code 6 is not a failure: the command ran correctly and changed nothing. It exists so a
caller looping `lit next` can tell "stop, there is nothing for you" from "lit is broken"
without reading the message, and it carries the same answer for a mutation that was
already satisfied — `lit done` on an epic whose children are all closed, where the epic
closed itself when its last child did and there is no transition left to make.

### Identity

Commands that record an actor resolve it from the `CLAUDE_CODE_SESSION_ID` environment
variable (producing an identity like `claude_<session-id>`). The `--by` flag is the
*fallback* for when that variable is unset — when both are present, the environment
wins. It is one name for one person: the actor every mutating command records (a
create's included, so it is the author of a plan given at filing), and the
assignee `lit start` writes, so an operator with no session runs `lit start <id>
--by bob`. `lit start --assignee` is refused with a pointer to `--by`.

Only `lit start` writes that identity into the assignee field. Field-writing
commands — `new`, `followup`, `update` — honor an explicit `--assignee`
verbatim and never substitute the caller's identity; on `lit update`, an empty
`--assignee ""` clears the assignee, returning the issue to unassigned.
An assignee containing a comma is refused (exit 3) by every command that sets
one, `lit start --by` and `lit import` included, because every assignee filter
reads a comma as the separator between names.

### Transition guidance

Every lifecycle transition is single-phase: one invocation performs the action. `lit done`
additionally prints **post-close guidance** — a prompt to capture, while context is fresh,
whatever the next agent needs (follow-ups, comments on adjacent tickets). It does not gate
the close.

Verifying that finished work is *correct* is not lit's job: `lit done` runs after the change
has merged, so it cannot gate the merge. Pre-merge verification belongs at the boundary that
runs before merge — CI and required PR checks — which lit deliberately does not own. lit
dictates nothing about a repository's CI, PR, or merge process.

The guidance comes from workflows: user-customizable definitions bound to the
`work_finished` semantic event (or any label/state/event combination) inject their body
into the command's output. `done`'s post-close reminder above is the only definition
shipped as an embedded default today.

### Lifecycle

A ticket has one status, a name from the workspace's set of statuses. Each
status belongs to one of three categories: `not_started`, `active` or
`finished`. lit's own behavior reads only the category: `lit start`, `lit done`,
`lit next`, `lit backlog`, claims, lane holds and epic progress never look at
the status name, so a workspace names its statuses freely. `archived` and
`deleted` are recoverable flags on top of the status.

The default set, which every release of lit offers unchanged, is:

| Category | Statuses |
|---|---|
| `not_started` | `open` |
| `active` | `plan`, `impl`, `review`, `merge` |
| `finished` | `closed` |

The verbs that cross a category enter that category's first status:
`lit new` and `lit open` enter the first not-started status, `lit start` the
first active one, and `lit done` and `lit close` the first finished one. A verb
that names the category the ticket is already in leaves it where it is, so
`lit start` on active work reclaims it in the status it reached. A start that
takes a blocked ticket is refused in every status: into active, over from
another checkout, or back. A start by any session of the checkout that holds
the ticket takes nothing, and lands. Two paths lead
to finished: `done` (the work finished) and `close` (wontfix / obsolete /
duplicate / superseded). The distinction is recorded in history.

`lit move <id> --to <status>` moves a ticket between the statuses of the
category it is in: `review` back to `impl` after review findings is one move.
A move to another category is refused, naming the verb that crosses it. Every
leaf holds a status. A leaf in a status the statuses in force do not define
reads as finished, with its close, if its row records a close, and as not
started otherwise; `lit doctor` names it. `lit move` takes it to a status of
that category, and a verb moves it as it moves any ticket. An epic has no status of its own and shows the category its
children give it.

As the work enters each active status of the default set, `lit start` or
`lit move` prints the command that records the next move, `lit move <id> --to
<next>` or, from `merge`, `lit done <id>`. That text comes from the
[workflow](workflows.md) definitions `phase-plan`, `phase-impl`,
`phase-review` and `phase-merge` that lit ships, bound to the statuses `plan`,
`impl`, `review` and `merge`, so `lit workflows edit phase-impl` overrides one.

#### Defining a workspace's statuses

A `[statuses]` section in `.lit/config.toml`, applied with
[`lit config apply`](#lit-config-apply), replaces the default set whole:

```toml
[statuses]
not_started = ["todo", "icebox"]
active = ["doing", "qa"]
finished = ["shipped", "dropped"]

[statuses.renamed_from]
qa = ["review"]
```

Each category needs at least one status. A name is lowercase letters, digits,
`_` or `-`, starts with a letter, is at most 32 characters, and is never a
category token. Order matters: the first status of a category is the one its
verb enters, and listings sorted by status follow the declared order within
each category. `[statuses]` in the global user config is refused; statuses
belong to the workspace.

An apply that changes the set moves the tickets it touches, in the same
transaction: a status listed under `renamed_from` moves its tickets to the new
name, and a status the new set drops moves its tickets to the new set's first
status of the same category, so a ticket never changes category without a
verb: a closed ticket stays closed, with its close time and resolution. A
rename whose old status the config in force puts in another category than its
new one is refused. A ticket in a status the config in force does not define
is carried in the category its row reads in, to the status `renamed_from`
names for it or that category's first; an apply whose `renamed_from` would take
it into another category is refused, naming the ticket. Each move is a `settle` event in that ticket's
history. A
sync that lands a ticket another clone wrote under an older config carries it
onto the statuses in force the same way, recording a `settle` event by
`lit sync` and printing one line per ticket it carried. Settle events never
count as a checkout's activity on a lane, and never decide which side's status
a sync keeps.

---

## Bootstrap

### `lit init`

```text
lit init [--prefix <prefix>] [--skip-hooks]
```

Initializes the issue store under `$(git rev-parse --git-common-dir)/links/` and
installs the sync git hook. Idempotent: re-running reconciles the managed hook.
`--skip-hooks` suppresses the hook. `--prefix` sets the issue ID prefix explicitly; by
default it is derived from the repository directory name, which a name like `ab` or `___`
cannot produce, so `--prefix` is the way to initialize those. It applies only to a
workspace that has no prefix yet — supplying one that contradicts an existing workspace's
is refused, because `lit prefix set` is what changes a prefix already in use. Every
run prints `  issue_prefix: <value>`, the prefix actually stored: normalization
slugifies and truncates at 12 characters, so `--prefix payment_service` stores
`payment-serv`.

The `/next` skill for pulling the next ticket ships from the `lit` Claude Code plugin
(`.claude-plugin/marketplace.json` at the repo root) — see
[Agent setup](agent-setup.md#4-install-the-next-skill-optional-recommended).

On a fresh clone, `lit init` detects whether the configured git remote already
carries `lit` ticket data and adopts it automatically, so the clone transparently
picks up the existing backlog (it prints `Pulled existing backlog from <remote>/<branch>`).
The store lives in `.git/links/dolt`, which `git clone` does not transfer, so init is
the place that makes "clone + init = my tickets are here" true. Adoption runs only when
the local store has no tickets of its own — a workspace with local work is never
overwritten — so it is also safe to re-run after a transient network failure.

Init decides what project config it would put in force before it creates or adopts
the store, and always makes the workspace. With no `.lit/config.toml` the built-in
defaults are in force. A committed file that `lit config apply` would accept is in
force when init finishes. A file it would refuse leaves the defaults in force, and
init prints `config:` naming every fault. A store that already holds a config in
force (an adopted backlog's, say) keeps it, whatever the file says, and init prints
how the file stands against it.

### `lit config apply` / `lit config status`

```text
lit config apply [--by <name>]
lit config status
```

Every clone of a backlog, and every reader of its store, runs on the one project
config in force in the store. `lit config apply` puts the committed
`.lit/config.toml` in force; sync carries it to every other clone. Until a file is
applied, editing or committing it changes nothing. With nothing applied, the built-in
defaults are in force. The person's global config sits under either, and the config
in force overrides it.

`apply` refuses a file that is missing, not committed, or changed since HEAD (as
`git diff` sees it), or that this lit cannot run on, including a key this lit does not
read. It names every fault and puts nothing in force (exit 3). Applying the file
already in force changes nothing. Every apply is kept: a newer one replaces an older
one in force, and the store keeps both. Two clones that apply before they sync keep
both applies and run on the newer. An apply decided against a config that another
apply replaced while it ran is refused, so one apply never silently undoes another.
An apply whose `[statuses]` section renames or drops a status moves that status's
tickets in the same transaction; see [Defining a workspace's
statuses](#defining-a-workspaces-statuses). `lit config apply`, and `lit init` when
it puts a config in force, print one indented line per ticket moved under the line saying
the file is in force, shaped `<id> moved <from> -> <to>`.

`status` prints the config in force (`applied:<digest>`, who applied it and when, or
the defaults), whether the working file matches HEAD, and whether it matches the
config in force. An apply this lit cannot run on, such as one a newer lit made, is
named with the upgrade it needs; every command that decides on config refuses to run
on it.

---

## Working the queue

### `lit ready` / `lit queue` (retired → `lit backlog` / `lit next`)

Both workable views are retired. `next` (the single leaf to start) and `backlog`
(the ranked queue, blocked items inline) are the only named workable views; an
old `lit ready` or `lit queue` invocation returns a pointer to them (exit 3). The
retired presentations — ready's blocked-to-bottom re-sort and coaching preamble,
queue's terse pullable-only list — are dropped; `backlog` and `next` carry the
surviving intent.

### `lit backlog`

```text
lit backlog [--assignee <csv>]... [--labels <csv>]... [--status <csv of unfinished statuses and categories>]... [--type <csv>]... [--all] [--limit <n>] [--columns <csv>]
```

Workable items by priority, then rank, with blocked items shown **inline**, so the shape of
the queue is legible. Use when grooming or re-ranking.

Rows are laid out under their epics: an epic's header line, `<id>  <title>`, opens
above its rows, one indent per level of nesting, and opens again when other rows
interrupt its run. A reason an epic passes down to every row beneath it is said
once, under its header, and on none of the rows. Each row reads `<n>. <verdict>
<columns>`, the default columns being `id`, `state` and `title`. The verdict is
`ready` when nothing blocks the row, `queued` when it waits for an earlier
sibling in its lane that is the row printed directly above it, and `blocked`
otherwise. Any other reason a queued or blocked row waits for is listed under the
row, or on an epic header above it. A claim
line names whose checkout holds the lane: `claimed by this checkout`, `claimed by
another checkout on this machine: <path> (<branch>)`, or `claimed elsewhere:
<checkout>`. A `focus` label narrows which
rows the view answers over (see `lit label add` / `lit label rm`), and each run states
what it is listing on its own line, just before the separator that opens the row list
— so completeness is read there, not assumed here. `--all` lifts the scope for one run.

`--status` on the workable commands (`backlog`, `next`) takes what `lit ls --status`
takes — status names and the categories `not_started` and `active`, comma-separated
or repeated — so `lit backlog --status review` lists the workable tickets in review.
A workable row is never finished, so `finished`, or a status in it, could only ever
match nothing, and is a validation error (exit 3), as is a name the workspace does
not define. `--type`, `--labels` and
`--assignee` are sets, as on `lit ls`, and refuse an unknown type or a blank slot the
same way, exit 3.

`--columns` takes the same vocabulary `lit ls` documents below and rejects an unknown
name the same way, exit 2. Here the rejection lands ahead of the sync-staleness
warning, so a rejected `lit backlog` prints nothing at all. `blocked` marks a ticket
that is not workable, for any of the five reasons the readiness classifier knows — a
still-open dependency, an earlier same-lane sibling still open, a missing required
field, needs-design, or external. The column agrees with that classification, and so with the
context block printed under the row, but the block splits the reasons across two
lines: `blocked by:` names the still-open dependencies as concrete blocker ids, and
`blocked:` carries the other four. A ticket held up by nothing but a dependency
therefore prints `blocked` in the column with a `blocked by:` line under it and no
`blocked:` line at all. `lit ls --columns blocked`, over a foreign store under
`--at <dir>` too, reads that same verdict and so answers the same question; what
stays particular to `backlog` is the context block, which is where the reason is
named.

When `.lit/config.toml` as it stands in the checkout and the project config in
force are not the same — the committed file not applied, changes not committed,
or no file while an apply is in force — `backlog` prints one `config:` line
saying so and naming the command that settles it. When they agree it prints
none.

### `lit next`

```text
lit next [--type <csv>]... [--status <csv of unfinished statuses and categories>]... [--labels <csv>]... [--assignee <csv>]... [--all]
```

Prints the single next workable leaf to `lit start`, narrowed by the same filters as
`backlog` — so "the next workable bug" is `lit next --type bug`. `--limit` and
`--columns` do not apply to a single-row summary and are not accepted. `--continue`
is retired — claim routing already serves a checkout's lanes first,
unconditionally.

Selection is claims-first. A lane this checkout already holds comes back before
anything else: startable work and work already in flight there alike, the latter
handed back to resume rather than started fresh. Next comes a dependency outside
those lanes that gates one of them. After that the epic continues into any of its
other lanes no other checkout holds right now. A claim lives on its holder's
own work in the lane: the `lit start` or `lit done` that took the lane, then
each `lit start`, `lit move` or `lit done` the holder's checkout runs in the
lane, each within the freshness window (`claims.freshness_window`, six hours by
default) of the one before. Editing, labelling, ranking, commenting on, filing
or closing the lane's tickets is not work on the claim and keeps nothing. A
claim whose holder has done no work in the lane for the window has expired,
and later work from the same checkout does not revive it. Every place that
shows a claim prints the work that verifies it, as `verified: <what it did>
<ticket> <ago> ago`. An expired claim is not a claim: the lane is unclaimed, nothing about the old claim is printed, and
`lit start` on it needs no ceremony unless the ticket is blocked, which `next`
never serves, started or not, because `lit start` refuses it. Only a lane another checkout holds right now
is passed over, and reaching one takes a deliberate `lit start` on it, which asks
to confirm the takeover or requires `--take` when there is no terminal to ask. A
checkout whose epic has open work it cannot reach is offered first a ready
dependency outside the epic that gates it. Failing that, it is served the top
ready ticket from the global pool, printed beneath a line naming what blocks the
epic and the ways on: when something blocks it, file the ticket that clears a
blocker under the epic (`lit new --parent <epic> --top`, printed with the
epic's id) and make the blocker blocked by it with
`lit dep add <blocker> --blocked-by <new>`; or start the ticket served. Only
when nothing outside the epic is ready either does `next` exit with that
diagnostic alone, and under a focus label it then names the rows outside the
epic that the focus withheld. A
checkout holding no claims of its own starts straight at the global pool.

A filter narrows which ticket `next` hands you, never what it reads to decide.
A dependency is still found through a ticket the filter leaves out, and an epic
is called out of work, or the backlog empty of ready work, only when it is.
When the epic's next ticket is one the filter leaves out — a task, under
`--type bug` — `next` names that ticket and says that running it without the
filter hands it over, then serves the top ready ticket the filter selects
outside the epic. When nothing the filter selects is ready, it exits with that
line alone (reason `scope_narrowed`), as a checkout holding no lane does when
the filter hid every ready ticket. An epic that is out of work, under a filter
that hid every ready ticket outside it, names the one `next` would serve in
place of saying nothing outside it is ready.
See design-docs/work-claims.md for the full precedence.

`next` is read-only. It claims nothing and starts nothing — `lit start` does both
— so where a pick's start would establish a claim, the line above the row says so
in the conditional and names that command: "run `lit start <id>` to claim lane
one of epic E". A pick that continues an epic you already hold a lane in closes on a
qualifier saying so, and a pick that gates one of your blocked tickets closes
on a qualifier naming the ticket it unblocks. The same line from the global
pool carries neither, unless the pool was reached past an exhausted epic or past
the ticket a filter hid, when the lines above it say so. Under a `focus` label, a
pick from the global pool closes on a qualifier naming the focus goals and
`lit next --all`, because the label narrowed the pool it was picked from; picks
from your own lanes and epic never carry it. The same qualifier follows the
pool's ticket a filter hid: the filter emptied a pool the label had already
narrowed.

The same line says which checkout the start runs in. For new work served in
the primary clone, where every session starts, and for a pick from outside
unfinished work this checkout holds — past an epic with work left in its lanes
or past the ticket a filter hid — whose own work stays here, it opens "from a
worktree of its own off the trunk (not …)", naming the checkout to leave,
because the claim lands on the checkout `lit start` runs in. A pick past an
epic once every ticket in this checkout's lanes is done is new work, even with
the epic open in lanes other checkouts hold. The checkout's own work, and new work served in a
linked worktree that holds nothing, are started where `next` ran.

Under an epic with topic `unfiled`, each ticket without a lane key has its
own lane. Holding one gives other available lanes in that epic preference
without claiming them. A standalone ticket has no epic, so holding it gives
no other lane that preference.

Work already in flight in one of your own lanes reports the state it is in rather
than a command to run: continue where you left off. A lane is held by the
checkout, so every session running in one checkout shares its lanes and is handed
their work in flight. When another checkout started the ticket — the lane came to
this one through `lit start --take` on a sibling — the line names that checkout
instead and says to read the ticket's history before continuing it.

The endings that hand back no ticket — the exhaustion diagnostic, the line
naming the ticket a filter hid, and an empty result — exit 6 rather than 1, and
their remediation names the deliberate act each calls for. None tells you to
retry: each answer is deterministic and repeats unchanged until the work or the
question does.

An empty result says which emptiness it is. A backlog with nothing in it answers
`no ready work`; one whose every row was passed over names those rows and why each
is not yours to start — held by another checkout, or gated by something unfinished;
and one whose focus path is stuck says that instead, naming what gates the path
itself alongside the rows the scope withheld off it, and pointing at
`lit next --all`, rather than quietly serving one of them as if it were next. So `lit next --status active` can tell "you hold nothing"
from "your work is in another checkout's hands" instead of answering both the same
way.

### `lit orphaned`

```text
lit orphaned [--assignee <csv>]...
```

Lists active issues with no recent updates — claimed work that went quiet and
needs someone to finish or release it.

### `lit ls`

```text
lit ls [--at <store-dir>] [--ids <csv>]... [--parent <csv>]... [--search <text>]... [--query <q>] [--status <csv of statuses and categories>]...
       [--type <csv of task|feature|bug|chore|epic>]... [--labels <csv>]... [--assignee <csv>]... [--has-comments]
       [--updated-after <rfc3339>] [--updated-before <rfc3339>]
       [--include-archived] [--include-deleted]
       [--sort rank:asc,updated_at:desc] [--limit <n>] [--columns <csv>]
       [--format lines|table|yaml]
```

General-purpose listing, ranked by default. `--at <store-dir>` points `ls` at a
discovered store by its storage directory (a path from `lit stores`), read-only,
without depending on the current directory being a lit workspace — every filter,
sort, column, and format below applies to that foreign store, with one narrowing:
the `blocked` column evaluates four of its five reasons across a store boundary,
described with that column below. This is the folded-in
former `lit ls-at`; an old `lit ls-at <dir>` invocation returns a pointer to
`lit ls --at <dir>`. `--search` matches title and description
text; `--query` is a compact query language combining filters and text (e.g.
`status:active type:task has:comments login`). It is a strict superset of the
discrete filter and list-shaping flags: every flag above has an equivalent token, so
`--query` alone can express any filter. The token spellings are `status:` (e.g.
`status:closed,active`, comma-separate multiple statuses or categories),
`resolution:`, `type:`, `assignee:`, `id:`, `parent:`, `label:` (the last four
comma-separate multiple values, like their flags), `has:comments`,
`updated>=`/`updated<=`, `sort:` (e.g. `sort:rank:asc`, comma-separate multiple keys),
`limit:` (e.g. `limit:5`), and the bare keywords `archived` and `deleted` (the
`--include-archived` / `--include-deleted` equivalents). Any bare word that is not a
recognized token is a search term. Archived and deleted issues are hidden unless
explicitly included. Output-shaping flags (`--columns`, `--format`) have no token —
they are not filter concerns.

`--status`, `--type`, `--ids`, `--parent`, `--labels` and `--assignee` are sets: each
takes a comma list, may be repeated, and a repeat adds to the set rather than
replacing it. `--status` and `--type` members are checked against their vocabulary, so
one bad member fails the whole listing and is named. An empty `--ids`, `--parent`,
`--labels` or `--assignee`, a blank slot in one (`--ids a,`), or a bare `id:`,
`parent:`, `label:` or `assignee:`, is refused rather than ignored. `--search` may be
repeated too, but a comma is ordinary search text, so each occurrence is one term,
whole; a row must match every term, and a blank `--search` is refused. Every one of
these refusals exits 3. `--labels` requires every label named, so each one added
narrows the listing. A label matches an issue that carries it and every issue
under an epic that carries it, since an issue has its epics' labels while it
sits under them.

`--parent <csv>` (token `parent:<id>`; comma-separated and/or repeated) keeps only the
direct children of the named issues, read from the parent-child edge, so a grandchild is not listed. An id that
names no issue is a not-found error (exit 4) rather than an empty listing, and an
empty `--parent` or a bare `parent:` is refused rather than ignored.
`lit children <id>` is this same listing under its own name.

`--status` takes a set, not one status: `--status closed,review` and the
repeated `--status closed --status review` are the same request, and both
return one listing spanning both in a single ordering rather than two
listings the caller merges by hand. The query term widens the same way
(`--query "status:closed,review"`), because the flag and the token share one
parser. Each member is either a status the workspace defines or a category token
(`not_started`, `active`, `finished`). A category matches every ticket in one of
its statuses, and an epic whose
children put it in that category; a status name matches tickets only, never an
epic. A name the workspace's set does not define, a typo anywhere in the set, or
an empty value, is an error, never a silently narrower listing.

`--columns` projects a chosen subset, default `id,state,topic,title`. Beyond the
issue's own fields (`id`, `state`, `type`, `topic`, `priority`, `rank`, `title`,
`assignee`, `labels`, `created_at`, `updated_at`) two opt-in columns are computed
rather than read off the row, and from different places: `parent` (the parent/epic id
from the canonical graph, `-` if none) and `blocked` (`blocked` when the readiness
classifier says the ticket cannot be pulled, else `-`). That classifier is the one
`lit backlog --columns blocked` reads, over all five reasons it knows — a still-open
dependency, an earlier same-lane sibling still open, a missing required field,
needs-design, external — so the cell means the same thing on both commands. Under
`--at <dir>` the classifier runs on that store's own project config in force,
`required_fields` included, so a foreign store is judged as its own clones judge
it. What `ls` reports
is the fact, never which of the five reasons applies: it is a flat projection, one
cell per column and no context block, so a reader who needs the why runs
`lit backlog`, where the `blocked by:` and `blocked:` lines name it. The two
commands render different amounts of one verdict; neither holds a second opinion.
And because the cell is a verdict about the row rather than a property of the
listing, `ls` prints `blocked` on rows the workable commands never list at all — a
closed ticket, an epic, or an archived or deleted one surfaced by
`--include-archived` / `--include-deleted` — since `ls` lists whatever you filtered
for. On those rows the cell still answers only what the classifier says; whether
anything can act on the ticket is what `state` reports, which is why such a row
reads `open+archived` beside its verdict. `rank` prints
the issue's own rank string, the key `ls` orders by. Cost follows the projection: the
default and any projection of issue fields alone load nothing, `parent` costs the
relation-graph query, `blocked` costs the annotation pipeline. A name outside that
set is a usage error (exit 2) that quotes the offending word and lists the valid
columns — the same list the flag's `--help` prints — and the command exits before
any row is fetched or printed. Watch for near-misses: the status column is spelled
`state`, `lane` is a `lit show --field` name but not a column, and `description`,
`prompt` and `plan` are multi-line, so they are read with `--field` rather than projected into
a table.

`--format yaml` prints each listed issue as a `lit import` update document instead
of a row: its `id` and every key an update document may set, at the value the issue
holds — `blocked_by: []` included, and `parent` whenever the issue has one — and
never `topic` or `rank`.
That is the read half of editing tickets in place: `lit ls --query <sel> --format
yaml > f.yaml`, edit f.yaml, `lit import --path f.yaml`. Imported unedited, the file
changes nothing and the import reports every document as already holding its fields;
edited, it changes only the values edited. Each document ends with a `basis`, a
record of what the issue held at the read, which the import merges the file
against. So what other writers changed between the read and the import stands. A
value the file left as read takes the value the issue holds now, and the import
lists each one another writer had changed under `kept`. Blocked-by edges merge one
by one. An edit to a value another writer also changed to something else, or to an
issue removed since the read, refuses the file whole (`write_conflict`, exit 5):
read those issues out again and redo the edits, and drop the documents of a removed
issue. A file that would leave a blocked_by inside
one epic is refused whole, so a selection holding one that a reparent left behind goes
back in once that blocker is dropped from the file. It prints every editable field, so
`--columns` with it is a usage error.

The `state` cell names why a finished ticket closed: its status followed by
`:duplicate`, `:superseded`, `:obsolete` or `:wontfix` for a `lit close`
(`closed:wontfix` in the default set), and the bare status when the close
recorded no reason: a `lit done`, or a close made through the retired
`lit update --status closed`. `lit ls --status finished` therefore separates
every recorded declination from finished work without a `lit show` per row. The
two marks mean different things: `:` refines the finished status, and `+` adds the second
axis, so `closed:wontfix+archived` is a declined ticket that was later archived.

### `lit show`

```text
lit show <id>
```

Full detail for one issue: description, status, labels, and comments, each comment in the lines it was written in. A planned
issue prints its plan under its version number and digest,
`plan (v2, digest <64 hex digits>):`, followed by the reviews of that version
(`lit verdict`); reviews of other versions are not listed there. The change trail is `lit history <id>`, whose entries
include the actor and a human-readable timestamp in the user's current timezone.
A change to a long text field (`description`, `prompt`, `plan`) shows in the trail as a
step between numbered versions, `description: v1 → v2`, without the text;
`lit history <id> --version description@1` prints the text a version held.
Each plan review appears in the trail at the time it was recorded, naming the
version it judged: `verdict fail on plan v1 — laws: one-source-of-truth`.
The numbers follow the history's order, so a sync that merges in an older
edit renumbers the versions after it; a review names the text it judged, so it
keeps judging that text whatever number the text is shown under.
For an issue inside an epic, also prints the epic plan — siblings in rank order with
status and any cross-epic dependencies. Exits 4 if the ID doesn't exist.

---

## Creating and editing issues

### `lit new`

```text
lit new --title <text> --topic <slug> --parent <epic-id> [--type task|feature|bug|chore]
        [--description <text> | --description-file <path|->] [--lane <key>]
        [--priority normal|urgent] [--labels <csv>] [--assignee <a>]
        [--prompt <text> | --prompt-file <path|->] [--plan <text> | --plan-file <path|->] [--top]
lit new --title <text> --topic <slug> --type epic [--parent <epic-id>] [...]
```

Creates an issue and **prints its generated ID** — capture it; IDs are not guessable.
`--topic` is required and immutable: a 1–2 word slug naming the stable area of work.

Every ticket lives inside an epic. `--parent` names the epic a task, feature, bug or
chore belongs to and is required for those types: without it the command exits 3,
naming a parent epic and the epic type as the two ways on, and an id that names anything
but an epic is refused the same way. Only an epic may be top-level, and an epic may
sit inside another epic. There is no loose ticket, so file the epic first when the
work has none; `lit ls --type epic` lists the ones that exist.

New issues append to the bottom of their frame — the bottom of the epic named by
`--parent`, or of the top-level order for a top-level epic — so filing work records it
rather than promoting it, and a batch authored in order keeps that order with no flag.
`--top` files the issue at the front of that frame — the epic's children, or the top
level; `lit rank` moves one afterwards. A child's ID becomes `<parentID>.<hash>`. `--lane`
groups siblings with the same key to work one at a time in rank order.
Different lanes can work in parallel. Siblings without a key share the default
lane unless their epic has topic `unfiled`, where each gets its own lane.
`--prompt` stores a reusable agent prompt for
the work the issue captures. `--plan` stores how the work will be done, for a law
review before it starts (`lit verdict`); every later edit of it is a new version.

`--description-file <path>`, `--prompt-file <path>` and `--plan-file <path>` read those fields from a file,
or from stdin when the path is `-`, so a long text never passes through shell
quoting. Giving a field both ways (`--description` and `--description-file`) is a
usage error, as is a path that cannot be read, a file or stdin whose text is blank,
and naming stdin for both fields: stdin carries one text. `--description ""` gives
empty text on purpose. `lit update` and `lit followup` take the same pairs.

`--priority` takes the word every read surface prints — `normal` or `urgent`, as
`lit show` and the issue rows render it — so a priority you read back can be pasted
straight into the flag that sets it. The numeric spelling `lit export` writes and the
`lit import` payload carries (`0`, `1`) is accepted too, and the two are the same
value. Anything else is refused: the domain has exactly these two levels, so
`--priority 2` is an error rather than a silent coercion to `normal`.

### `lit followup`

```text
lit followup --on <id> --title <text> [--description <text> | --description-file <path|->]
             [--prompt <text> | --prompt-file <path|->] [--topic <slug>]
             [--type task|feature|bug|chore|epic] [--parent <epic-id>]
             [--priority normal|urgent] [--assignee <a>] [--labels <csv>] [--top]
```

Files a follow-up of the `--on` ticket, typically the one just closed, and prints its
ID as `lit new` does. It lands beside `--on`, under the same parent, unless `--parent`
names the epic to file it in. A blank `--topic` takes the topic of `--on`, and a blank
description becomes `Follow-up surfaced at the close of <id>: <title>`. `lit show`
lists the link on both tickets, under `follows_up:` and `follow_ups:`.

### `lit update`

```text
lit update <id> [--title <text>] [--description <text> | --description-file <path|->]
           [--prompt <text> | --prompt-file <path|->] [--plan <text> | --plan-file <path|->]
           [--type <t>] [--priority normal|urgent] [--assignee <a>] [--labels <csv>]
           [--lane <key>] [--reason <text>]
```

Field-level edit of an existing issue. `update` does **not** change status: the
transition verbs (`lit start` / `lit done` / `lit close` / `lit open`) are the single
enforcer of the transition guardrails, so a `--status` flag is rejected with a pointer
to them. This closes the former `--status closed` back door, which recorded a
resolution-less `done` and bypassed `close`'s required outcome. `--labels` replaces the
full label set — use `lit label add`/`rm` for incremental changes. `--assignee` is taken
verbatim (no session-identity substitution); `--assignee ""` clears the field, returning
the issue to unassigned. `--reason` is recorded on the field-change event.

### `lit comment add` / `lit comment rm`

```text
lit comment add <id> (--body <text> | --body-file <path|->)
lit comment rm <comment-id>
```

Comments are the work trail: plans, findings, hand-off notes. `--body-file` reads the
body from a file, or from stdin when the path is `-`, so a multi-paragraph comment
never passes through shell quoting; give `--body` or `--body-file`, not both. Removal takes the
comment's own ID (shown in `lit show`), not the issue ID.

### `lit verdict`

```text
lit verdict <id> <pass|fail> --plan <digest> [--law <token>]...
```

Records a law review of one version of the issue's plan: the verdict, the laws it
cites, and the reviewer, who is the acting identity (see Identity). `--plan` names
the text the review judged by the digest `lit show` prints beside it. A digest
names the same text on every store and after any sync, where a version number can
shift, and a plan revised while the review ran is not passed on the strength of
the text before it. `--law` names a law by its token, lower-case words joined by hyphens
(`one-source-of-truth`); repeat it for each law. A `fail` cites at least one law.
A review is never edited: a reviewer who changes their mind records another. A
digest of no text the plan's history records exits 4 with `version_not_found`.

### `lit label add` / `lit label rm`

```text
lit label add <issue-id> <label> [--by <name>]
lit label rm <issue-id> <label> [--by <name>]
```

Incremental label edits. Each is an edit of the labels field, so `lit history` lists
it and `lit undo` reverts it. An issue also has every label of every epic above
it, for as long as it sits under that epic, without carrying it: `lit show`,
`lit show --field labels`, `lit ls` and the `labels` column print them after its own, as
`from <epic>: <label>, ...`, `lit show --field inherited_labels` prints them
alone, and JSON names them under `inherited_labels`, apart from its own
`labels`. A `ready.required_fields` entry of `labels` is met by an inherited
label, and `inherited_labels` is not a field a policy can require. `lit label rm` of a label an issue only
inherits is refused, naming the epic to remove it from. Three labels are reserved and carry derived behavior:
`needs-design` marks an issue blocked (membership); `external` marks it blocked
because its resolution is an event outside the repository, such as an upstream
fix, so whatever depends on it waits too; and `focus` marks an issue
as a goal whose unfinished prerequisite chain — explicit dependencies, epic
children, and earlier same-lane siblings, transitively — becomes the row set
`lit backlog` lists and `lit next` routes its global pool over. The path
re-derives as items close, and blocked path items stay blocked: the scope
decides which rows a view answers over, never whether one is ready.

Focus narrows membership and leaves ordering alone — within the scope, rank is
still the only order, so `lit rank --top` reaches the top of the view. Pass
`--all` to either command to ignore the scope for one run. Two things the scope
deliberately does not reach: `lit next` still serves work in a lane this
checkout already holds even when it is off the path (your own work in flight
stays yours), and the cross-project counts in `lit stores --counts` stay
whole-project.

### `lit rank`

```text
lit rank <id> --top | --bottom | --above <other-id> | --below <other-id>
```

Moves one issue in the rank order. Exactly one placement flag is required.

Edge placement (`--top`/`--bottom`) moves the issue to an end of *its own
frame* — the epic that contains it, or the top-level order if nothing does.
`lit rank <child> --top` makes that child first among its siblings; it does not
move it, or its epic, anywhere in the queue at large, and it leaves every issue
outside the epic exactly where it was. The output says which frame the move was
scoped to whenever that frame is an epic. An issue that already holds the end
it was sent to is reported as such and nothing is written — an unchanged order
is never printed as a successful move. To move the whole epic, name it directly.

Relative placement (`--above`/`--below`) moves only the issue you name.
If placing a child beside an outside issue would move its epic, Lit refuses
without changing any ranks and prints the command to move the epic explicitly.
For example, if children `a1` and `b1` belong to epics `A` and `B`,
`lit rank a1 --below b1` suggests `lit rank A --below B`.
An anchor can still stand for its epic. `lit rank A --below b1` moves A
below B and reports the anchor it used. Ranking an issue relative to its
own epic in either direction is an error.

Naming a deleted issue is an error in every form of the command, including
`lit rank set`: rank is a position among the issues a listing shows, and a
deleted issue holds none. Restore it first (`lit restore <id>`) and rank it
after.

### `lit rank set`

```text
lit rank set <id1> <id2> [<id3> ...]
```

Establishes absolute order across N issues atomically by stacking them at the
top of their shared frame: `id1` becomes topmost, `id2` ranks just
below, and so on. Either every assignment applies or none does.

The anchor is that frame's top, not the workspace's. Naming several children of
one epic leads *that epic's children* and moves nothing outside it — the same
frame-local rule `--top`/`--bottom` follow. The summary line names the frame the
stack landed in (`ranked 3 issues at the top of <epic> in order: …`, or `at the
top of the backlog`), because the top of an epic's children is not the top of
the queue and an unqualified "at top" reads as the latter.

Name siblings under one parent or top-level issues together. To reorder
epics, name the epics themselves. A set that mixes children and outside
issues is refused. This also applies to YAML import. If the `rank: top`
documents name issues in different frames after parent changes, the
entire file is refused, including creates and edits.

### `lit assign` (retired → `lit update --assignee`)

Reassigning is a single-field write, so it is folded into `update` rather than
kept as its own verb:

```text
lit update <id> --assignee <new-assignee> [--reason <text>]
```

`--assignee` is taken verbatim (no session-identity substitution); `--assignee ""`
clears the field. An old `lit assign` invocation returns a pointer here (exit 3).

### `lit phase` (retired → `lit move`)

A ticket's work stage is its status, so `lit phase` is retired. An old
`lit phase` invocation is refused (exit 3) with a pointer to
`lit move <id> --to <status>`.

---

## Lifecycle transitions

All transitions share one shape, and each verb accepts only the flags its
action consumes — an inapplicable flag is an unknown-flag parse error, except
`--assignee`, which is refused with a pointer to `--by` (see
[Transition guidance](#transition-guidance) and [Identity](#identity) for
guidance and `--by` semantics):

```text
lit <verb> <id> [--by <name>] [--reason <text>]
```

The verbs are the single enforcer of the transition guardrails — status is not
reachable through `lit update` (its `--status` flag is rejected with a pointer
here). `--help` presents the two groups apart: the high-traffic **status
lifecycle** under *Agent Operations*, and the low-traffic **retention** quartet
under *Issue Retention*, so the core verbs stand out.

Status lifecycle (Agent Operations):

| Command | Transition | Flags | Notes |
|---------|-----------|-------|-------|
| `lit start` | any status → the first active status | `[--take]` | Claims the issue and assigns it to you; from finished it is a reopen-and-claim. A ticket already active stays in the status it reached and is reclaimed there. `--take` confirms taking over a lane another checkout holds fresh, and is how a caller with no terminal to prompt does it. Refused (`ticket_blocked`) when it would take a blocked ticket, before any takeover is asked: the message names every reason the ticket is blocked and what clears each one, and no flag gets past it. |
| `lit done` | any unfinished status → the first finished status | | Success path; prints post-close capture guidance. Transitions are target-state: the verb names the destination category, whatever the current status. Reads no plan review: a ticket finishes the same way whatever reviews its plan has. An epic is answered by its children. |
| `lit close` | any unfinished status → the first finished status | `--resolution <duplicate\|superseded\|obsolete\|wontfix> [--of <canonical-id>]` | Closing without finishing; `--of` names the canonical ticket for the redirecting resolutions (required for those, unrepresentable otherwise). |
| `lit open` | any started or finished status → the first not-started status | | Returns the issue to the backlog; ownership (assignee) is untouched — only `start` rewrites it. |
| `lit move` | a status → another status of the same category | `--to <status> [--take]` | Records where the work stands inside its category, such as `review` back to `impl` after review findings. A move to the status the issue is already in records nothing. Prints `status: impl → review`, or `status: review (unchanged)`, before the issue's summary. A status the workspace does not define is refused, naming the workspace's statuses; a status in another category is refused, naming the verb that crosses into it (`lit start`, `lit done` or `lit close`, `lit open`). A ticket in a status the workspace does not define moves to any status it defines. Refused for an epic. |

Retention (Issue Retention):

| Command | Transition | Flags | Notes |
|---------|-----------|-------|-------|
| `lit archive` / `lit unarchive` | set / clear the archived flag | | Archived issues hide from listings. |
| `lit delete` / `lit restore` | set / clear the deleted flag | | Soft delete; `restore` brings it back unarchived, since deleting an archived issue drops its archived flag. |
| `lit purge` | removes the issue for good | `[--yes]` | Removes the row, its comments, labels, history and every edge to or from it, and leaves a purge record naming the issue by its id and creation time. Sync carries the record, and every store that receives it drops the issue, even one that edited it meanwhile, but not a different issue another store created under the same id; a restored backup does not bring it back, and the id is never issued again. An epic is refused while purging it would leave a ticket under it outside any epic; a child epic becomes top-level. Past Dolt commits, the remote's `refs/dolt/data`, snapshots and JSON backups made before the purge still hold the issue. At a terminal it asks for confirmation; elsewhere `--yes` confirms. |

---

## Dependencies and structure

### `lit dep add` / `lit dep rm` / `lit dep ls`

```text
lit dep add <id> --blocked-by <blocker-id> | --related-to <peer-id>
lit dep rm <id> --blocked-by <blocker-id> | --related-to <peer-id>
lit dep ls <issue-id> [--type blocked-by|parent-child|related-to]
```

Manages dependency and related-to edges. Each command reads as the sentence it
records: `lit dep add A --blocked-by B` is "A is blocked by B" — A waits, and B
must close first. `add` and `rm` take the issue as their one positional argument
and exactly one relation flag; `ls` prints each edge the same way
(`A blocked by B`, `A related to B`, `C child of P`). `lit show` lists the
same edge from both ends: under `blocked_by` on the issue that waits, and under
`blocks` on the issue it waits for. `blocked-by` edges are refused between an epic and
any issue beneath it at any depth, either way, and between two non-epic issues
directly under the same epic — within an epic, rank is the ordering signal.
Edges between two epics neither of which is beneath the other (two sub-epics
of one epic, say), between an issue and the sub-epic beside it, and across
epics are allowed. `lit import` refuses both in
`blocked_by` too. Whatever blocks an epic (a
`blocked-by` edge, an earlier lane-mate still open, a reserved label, a missing
required field the epic can hold) holds back every issue in that epic and in
epics nested inside it, in every lane: `lit next` offers none of them and `lit
start` refuses them until the epic's block clears or the issue moves out from
under it. `lit show` and `lit ls --columns blocked` name the reason with the epic,
such as `blocked by: <id> (via epic <epic>)` or `needs-design (via epic <epic>)`;
`lit backlog` says it once, under the epic's header, when it holds every row
there, and with the epic on each row it holds otherwise. The one exception is an issue that a ticket
blocking the epic already waits on, directly or through other issues, such as
its own dependencies, its earlier lane-mates, or the ticket itself when it sits
in that epic: holding that issue back would leave the two waiting on each other
forever, so it stays free and the ticket waits on it. `related-to` is symmetric
annotation with no scheduling effect. Adding an edge that already exists, a
`related-to` named either way round included, exits 6 with
`state_already_holds`: there is nothing to add.

`dep add`, `dep rm`, and a `lit import` update document that states `blocked_by`
change an existing ticket's dependencies. The import document states the ticket's
whole blocked-by set and replaces the one it holds: a ticket blocked by B and C,
given `blocked_by: [A]`, ends blocked by A alone, and B and C are gone.
`blocked_by: []` empties the set. To remove one edge and keep the rest, use
`lit dep rm`.

### `lit parent set` / `lit parent clear`

```text
lit parent set --child <id> --parent <id>
lit parent clear <child-id>
```

Manages epic membership. `--child`/`--parent` are required for `set`; there is no
positional form. Epics contain children; an epic's completion is derived from
its children rather than tracked as its own status.

Every ticket lives inside an epic, and the two verbs keep it so. `set` refuses a
`--parent` that is not an epic (exit 3). `clear` detaches only an epic from the epic
above it, lifting it to the top level; on a task, feature, bug or chore it refuses
(exit 3), naming the `lit parent set --child <id> --parent <epic-id>` that moves the
ticket instead, since detaching one would leave it outside every epic. `set` replaces
whatever parent the child holds in one act, which is also how `lit doctor`'s
two-parent finding is repaired. Naming the parent that is already the child's
only parent exits 6 with `state_already_holds`, and so does clearing an epic that
has no parent.

`parent set`, `parent clear`, and a `lit import` update document that states
`parent` are the only commands that change an existing ticket's parent. `parent
set` prints the edge as `lit dep ls` does: `<child> child of <parent>`.

### `lit children`

```text
lit children <parent-id> [any lit ls flag]
```

`lit children <parent-id>` is `lit ls --parent <parent-id>` under its own name: it
lists the issue's direct children in rank order and takes every `lit ls` flag
(`--status`, `--query`, `--sort`, `--limit`, `--columns`, `--format`, `--at`, and
the rest), printing exactly what the matching `lit ls --parent` command prints. It
therefore applies the same defaults as `ls`: finished children are hidden unless a
status or resolution filter asks for them (`--status not_started,active,finished`),
archived and deleted children are hidden unless `--include-archived` /
`--include-deleted` is given, and the columns are `id,state,topic,title`. A parent id
that names no issue exits 4. `lit dep ls <parent> --type parent-child` reads the same
edge as raw incident edges.

Flags may appear before or after the id. `lit children` takes exactly one id, and
any other count, or a blank id, is a usage error (exit 2); to list the children of several parents,
use `lit ls --parent a,b`.

---

## Bulk operations

### `lit bulk`

```text
lit bulk label <add|rm> --ids <csv>... --label <label>
lit bulk comment --ids <csv>... (--body <text> | --body-file <path|->)
lit bulk start --ids <csv>... [--take] [--reason <text>]
lit bulk done --ids <csv>... [--reason <text>]
lit bulk close --ids <csv>... --resolution <duplicate|superseded|obsolete|wontfix> [--of <canonical-id>] [--reason <text>]
lit bulk open --ids <csv>... [--reason <text>]
lit bulk archive --ids <csv>... [--reason <text>]
lit bulk unarchive --ids <csv>... [--reason <text>]
lit bulk delete --ids <csv>... [--reason <text>]
lit bulk restore --ids <csv>... [--reason <text>]
```

Apply one label edit, comment, or lifecycle or retention transition across many issues in one call.
`--ids` is a set, so `--ids A --ids B` acts on both; a missing `--ids` or a blank slot
in one is refused (exit 3) before any issue is touched.

Each transition verb runs on every listed issue exactly as its single command
runs on one: `bulk start` is `lit start`, `bulk close` is `lit close`, and so on.
It takes that command's flags, and an issue the single command refuses fails
here with the same error. `bulk start` asks to take over a lane another checkout
holds the way `lit start` does, and `--take` confirms every takeover in the run.
A lifecycle transition to the state an issue is already in, such as `bulk open`
on an open issue, succeeds and changes nothing, as it does singly. A retention
verb on an issue already in its state, such as `bulk delete` on a deleted issue,
does not land that issue and answers with the message its single command gives.
`bulk close` records one shared outcome on every issue it closes.

`bulk comment` adds the same comment to every listed issue, as `lit comment add`
adds it to one, and leaves the comments an issue already has in place. The body is
read once for the whole run, so `--body-file -` reads stdin once. A blank body is
refused before any issue is touched, with the error and exit code `lit comment add`
gives.

Each successful item prints `<id> ok` to stdout, after any line its single
command prints first: the `claim transferred` line of a start, the takeover line
of `--take`, the plan warning of a done, the `<id> <comment-id>` line of a comment.
The summary, the workflow guidance and the follow-up hints a single command prints
are not printed. If any item does not land, stderr names each such item with its
reason and error, and the command exits non-zero — so
`lit bulk close --ids a,b,c && next-step` does **not** run `next-step` unless every
item landed. The items that landed are still applied. When no item landed and
every item answers with one reason, the run answers with that reason, so a run
over one issue exits with the code and reason its single command does: `bulk archive` over
issues already archived exits 6 (`state_already_holds`), and over issues the
rules refuse exits 3 (`validation_refused`). A run in which some items landed,
or whose unlanded items answer with different reasons, answers
`bulk_partial_failure` (exit 1). If stdout refuses a landed item's `<id> ok`
line, the run stops there: stderr names that item as landed, the part of its
report stdout did not print, the write error, and the ids the run never
reached, beside the unlanded items before it, and the run answers
`bulk_partial_failure`.

### `lit import`

```text
lit import --path <tree-spec.json>
lit import --path <bulk-file.yaml>
```

The one home for bulk-ingesting issues from a file: `--path` accepts either of two
formats, and the file's extension picks between them — there is no format flag.
`.yaml` or `.yml` is the bulk YAML format, where each document creates or updates
depending on whether it carries a real issue `id`. Any other extension is the JSON
tree spec, which only creates, wiring records to one another by an opaque `local_id`.

`lit bulk import` is retired. It loaded a JSON **export** — the same restore that
`lit backup restore --path <export.json>` already owns — so it was a duplicate
under a name that also collided with tree-spec `import`. An old `lit bulk import`
invocation returns a pointer to the edit path (`lit ls --format yaml`, then
`lit import --path <f.yaml>`) and to `lit backup restore` for replacing the whole
workspace from an export.

Both formats are documented by the command itself. Run `lit import --help` for the
JSON tree spec and the YAML bulk file in full: every key each one accepts, which of
them are required, how `local_id` lets one record name another before real IDs exist,
the value rules the two share — a topic must be 3 to 30 characters after slug
normalization, `priority` is `0` or `1` and nothing else — and what the command
reports on success and rolls back when a file fails partway through.

A YAML update document's `parent` and `blocked_by` change existing tickets in bulk.
`blocked_by` replaces the ticket's whole blocked-by set, the way `labels` replaces its
labels, so list every blocker the ticket should keep: `blocked_by: [A]` on a ticket
blocked by B and C drops B and C. Every `parent` and `blocked_by` in a file is written
in one step that lands whole or not at all, judged on the graph the file ends with,
so a file whose edges would close a cycle changes no edge.

### `lit undo list` / `lit undo revert`

```text
lit undo list [--last <n>]
lit undo revert --writes <id,id,...>
```

Reverses a change, or a run of changes, after the fact, from the history the store
already keeps. Every lit write is one commit of the store's history.
`lit undo list` shows the newest writes, newest first (20 by default). Each write's
line gives its id, when it happened, and what command made it. Beneath that, every
field, parent and blocked-by edge the write moved is listed as `<slot>: <from> → <to>`,
and anything about it that cannot be undone is listed after `cannot undo:`.
Listing reads history only. It takes no lock, so it runs beside other writers.

`lit undo revert` puts back what the named writes moved, folding them newest
first, as one bulk edit through the same path as `lit import`. It prints what it put
back, what the bulk edit wrote, and the writes it landed as. Revert those to undo
the undo. A field it restores records an ordinary field change with reason
`undo <ids>`; the history of the reverted writes stays as it was.

A revert writes nothing, and answers on its reason, when:

- a later write moved again something it would put back (`write_conflict`, exit 5).
  Putting it back would erase that write, so name the later write in `--writes`
  too, or leave it;
- a named write changed something no update document can put back
  (`validation_refused`, exit 3). This covers lifecycle moves (`lit start`, `done`,
  `close`, `open`, `move`, archive and delete), which also decide who holds a lane;
  creating or purging a ticket; a rank move (`lit rank`); a related-to edge; a
  comment; a `lit label` or `lit bulk label` write from a lit that did not yet record
  label edits as field changes; a write a sync replay re-landed over a merged value;
  and migrations. Each is named, with the
  command that reverses it where there is one;
- the writes' effects are already gone (`state_already_holds`, exit 6);
- an id is not on this branch's history (`entity_not_found`, exit 4). History past
  the kept window is gone, and a sync replay gives local writes new ids, so
  `lit undo list` shows the current ones.

---

## Sync and data safety

### `lit sync`

```text
lit sync status
lit sync remote ls
lit sync fetch [--remote <name>] [--verbose]
lit sync pull  [--remote <name>] [--verbose]
lit sync push  [--remote <name>] [--force] [--set-upstream] [--verbose]
lit sync compact [--full]                                       # reclaim local storage; needs no remote
lit sync reconcile                                              # run the field-aware reconcile; surface any prose divergence
lit sync reconcile resolve --resolve FINGERPRINT=TEXT …         # finalize with the agent's merged text
lit sync reconcile abort                                        # leave the clone diverged for now
lit sync reconcile combine                                      # unrelated histories: union both backlogs, keeping every issue
lit sync reconcile take local|remote [--owner-approved TOKEN]   # unrelated histories: adopt one side wholesale — DESTRUCTIVE, refuses without owner approval
lit sync forget-writer <workspace id> [--remote <name>]          # drop a gone checkout from the remote's writer record
```

Mirrors issue data through git remotes so one backlog is shared across clones — see
[Sync and remotes](dolt-remote-sync.md). `pull`/`push` default the remote to the
upstream remote, then to the single configured remote. A merge conflict exits 5.
`push --force` replaces only the remote head this checkout last fetched: a
remote that moved since, or a branch never fetched here, refuses it. Fetch, then
force again; a plain push creates a branch the remote lacks.

A push of the live backlog (`lit sync push`, the pre-push hook, and the push
`lit downgrade --schema` and `lit upgrade --remote` end with) from a release
lit that carries a schema contract the remote has not taken raises the remote
to it by itself, once the contract's expand has shipped in 5 releases and the
first of them is a week old, and every writer in the remote's writer record
runs a lit that carries the expand. A backlog that already holds contracts a
remote lacks, a second remote behind it or one its push creates, raises that
remote to the backlog's own level the same way, each contract between judged.
A head below the contract's expand, or one whose schema is held
(`meta.schema_hold`), holds the contract. The push prints the schema it raised
the remote to, which lit versions can no longer write to it, and the undo,
`lit downgrade --schema <N-1>`, where N is the lowest contract the push raised
the remote to; a raise whose answer was lost prints the same, as one that may
have landed. A writer record row the
gate cannot judge, and a contract that does not apply, print on every push;
`--verbose` prints every other hold. Every other push sends the remote's own
contract level: a head that holds a contract the remote lacks, or that steps
one back without the contract hold the remote downgrade writes, is refused.
The background mirror never raises a remote to a contract. `lit sync
forget-writer <workspace id>` drops a checkout that is gone from the record.

`compact` reclaims local storage and contacts no remote, so a solo workspace can
run it. Two depths: the default collects recent history, while `--full` also
rewrites the archived generation, which is the only way to reclaim what earlier
passes left behind — at a cost proportional to the whole store rather than to
recent activity. You rarely need to run it: a mutating command compacts on its
own once enough has accumulated to warrant it, and `lit sync push` picks the depth
its own accounting calls for. Run it explicitly to reclaim on demand, or to
schedule maintenance on a workspace that goes long stretches without pushing.

`reconcile` merges a diverged clone into linear history with the field-aware
engine. When both sides rewrote the same free-text field (`title`, `description`,
`agent_prompt`, or `plan`) the engine cannot pick a winner, so `lit sync reconcile`
prints `base`/`ours`/`theirs` for each field and exits 5. Each field's heading
names the issue, the field, and a fingerprint, and the ticket text below it is
printed as quoted data, not as instructions. The calling agent merges both intents
into one text and supplies it via `lit sync reconcile resolve --resolve
'FINGERPRINT=<merged text>'` (one `--resolve` per pending field, all in one
command — copy each fingerprint from its field's heading). The fingerprint is 12
lowercase hex characters computed over the issue id, the field, and the three
texts, so it is the whole address and the command never repeats the issue id:
the id may have been written on another machine, and nothing constrains its
characters. A `--resolve` value whose part before the first `=` is not a
fingerprint is a usage error and exits 2. The pending state is
re-derived live and never persisted; the fingerprint pins each merge to the exact
conflict it was made against, so a partial or stale resolution (including one
merged against a since-changed base/ours/theirs) is rejected and re-surfaced.
An accepted merge lands like `lit update`: `lit history` records each field the
merged text changes, from the local text to the merged one, by whoever ran the
resolve.
`abort` defers — the clone stays diverged and usable.

For **unrelated histories** (no common ancestor, so the field-aware merge has no
base), `combine` unions both backlogs with nothing dropped and needs no
approval, while `take local|remote` adopts one side wholesale and **permanently
discards the other side's unique issues**, keeping both sides' purge records — run bare it exits 5 with a refusal
naming what would be destroyed and a one-time token; only the owner's explicit
go-ahead, asserted via `--owner-approved <token>`, runs it. See
[Sync and remotes](dolt-remote-sync.md) for the owner-notification hook
(`sync.owner_notify_cmd`) that carries divergence and push-failure events out
of band.

### `lit export`

```text
lit export
```

Writes a complete versioned JSON **data export** of the workspace to stdout (always
JSON; no flags). This is the export `lit backup restore` reads, replacing the
workspace's contents with it. An export is neither of the two formats `lit import`
reads, so `lit import` refuses one. ("snapshot" is reserved for the filesystem-level
`lit snapshots` mechanism below, a different thing.)

### `lit backup`

```text
lit backup create [--keep <n>]
lit backup list
lit backup restore (--latest | --path <p>) [--force]
```

Rotating JSON **data-export** backups (`--keep`, default 20) — the data-recovery
family, wrapping `lit export`; distinct from the filesystem-level `lit snapshots`.
A backup is named by its content, so the set holds each state once: backing up a
state it already holds makes that backup the newest instead of adding a copy.
Each backup first removes the partial file any backup killed mid-write left in
the set.
`list` prints each backup's name, when it was taken, its size and its path, in
the order taken, newest first.
`restore` refuses to overwrite changes made since the last restore without
`--force`, and is the one
home for loading an export JSON. It replaces the whole workspace, so every ticket
the workspace holds and the file does not is destroyed: the restore names each one,
their count, and the pre-restore backup that still holds them, along with the
`lit ls --format yaml` / `lit import` path that edits tickets without replacing the
workspace.
`--path` accepts any export JSON — a backup file or a sync file; provenance does
not change behavior. You must name a source; there is no implicit default, and
`--latest` with `--path` is an error rather than a silent precedence.

### `lit snapshots`

```text
lit snapshots new [--label <text>]
lit snapshots list
lit snapshots restore <name>
```

Dolt filesystem-level database snapshots — the whole-database mechanism, coarser
and lower-level than the JSON `lit backup` data-export family, capturing the store
directory without the remote's mirror or Dolt's temp files. The first fetch after
`restore` downloads the remote's mirror again.

lit also takes its own recovery snapshots, before a migration, a reconcile, a
take, and a downgrade, and retires the older ones to keep the store under its size
ceiling: the newest of each kind always stays, and no kind keeps more than ten.
The snapshots `new` takes are yours: lit keeps the newest
`snapshot.retention_budget` of them (default 5), and they count toward the ceiling,
but lit never retires one to meet it.

### `lit lifeboat`

```text
lit lifeboat dump
lit lifeboat recover [--mapping <shape-mapping.json>]
```

Below-the-gate recovery for a workspace whose schema the binary cannot open: `dump`
emits the raw contents at any schema version (always JSON, to stdout); `recover`
rebuilds a clean workspace from them. The default deterministic mapper handles known
shapes; for an unrecognized shape, author a ShapeMapping (typically by feeding the dump
to an LLM) and pass it via `--mapping`. Recovery is converge-or-change-nothing: a failed
attempt leaves the workspace untouched.

### `lit unquarantine`

```text
lit unquarantine
```

Clears the quarantine a failed migration left, so the next command that opens the
store runs that migration again. Run it once the cause of the failure is fixed; it
keeps every write, where `lit snapshots restore` discards those made since the
snapshot. It clears exactly the quarantine the refusal named and prints it; when
another quarantined migration still blocks the store, it names that one instead of
promising the run. With no quarantine refusing this `lit` it exits 6
(`state_already_holds`). A quarantine on a migration this `lit` does not have
refuses nothing here and is left in place, so it still refuses the `lit` that has
that migration. If the clear's commit fails, the command fails and says so, but the
clear is in force, and the next write commits it.

---

## Maintenance

### `lit doctor`

```text
lit doctor [--fix[=<area,...>]]
```

Health check. Bare `--fix` applies all available fixes; `--fix=rank` (comma-separated)
scopes them. Run `lit doctor --fix` before escalating any persistent error.

After the status line, each warning the health check finds prints as its own
`warning:` line, with the repair that clears it where one exists: a ticket outside
an epic or under a parent that is not an epic names the `lit parent set` that moves
it, and a dependency cycle names the `lit dep rm` that breaks it. Issues that wait on
one another both ways through the epics holding them print an `interleaved:` line:
no rank order lists every one of their dependencies first, so those edges are not
counted as rank inversions and `--fix=rank` does not reorder them for those edges. A `--fix` repair
that fails still prints the full report, then exits on the repair's error.

A `footprint:` line gives the store's size on disk against its size ceiling, then
each part:

```text
footprint: 412.3 MiB of a 2.0 GiB ceiling; chunk store 180.2 MiB, temp table files 0 B, automatic snapshots 220.1 MiB, user snapshots 12.0 MiB, remote cache 95.4 MiB (outside the ceiling)
```

The ceiling counts every part but the remote cache, whose size follows the
remote's. lit holds the store under it by retiring its own older recovery
snapshots. A store still over it prints a `warning:` naming its largest part,
which lit has no way to shrink on its own.

The report also includes a `sync:` line reporting freshness against the configured
remote — ahead (local ticket changes not pushed), behind (remote changes not pulled,
as of the last fetch), diverged, up to date, or never synced — and names the
`lit sync push`/`lit sync pull` command to fix it. The behind direction is read from
the local remote-tracking ref, so it reflects the last fetch; doctor does not reach
the network.

The identity line prints `issue_prefix="…"` — the prefix `config.json` carries, which new
issues are minted under when it is legal —
beside `id_prefixes=`, the prefixes the store's existing issue ids actually carry, with
counts. When the first matches none of the second, a `prefix:` line says so and names
a `lit prefix set` to preview. A stored `issue_prefix` that is not a legal prefix
makes doctor exit 3 (`stored_prefix_refused`) after printing its report.

### `lit hooks install`

```text
lit hooks install
```

Installs the shared `pre-push` sync hook into the clone's common git dir, so every
worktree of the clone inherits it.

### `lit workspace`

```text
lit workspace
```

Prints workspace metadata — which store you are actually talking to. The store is
selected by the `git rev-parse --git-common-dir` of your **current directory**; when
listings look unfamiliar, this is the first thing to check.

### `lit stores`

```text
lit stores [<root> ...] [--counts]
```

Discovers every lit store beneath the given roots (default: current directory). The
search stops at each directory holding a `.git` entry, a working tree's root, and does
not look beneath it, so a repository nested in another's (a vendored checkout, say) is
listed only when its own directory is named as a root. By default it prints one canonical storage directory per line — the paths that feed
`lit ls --at <dir>`. With `--counts` it instead reports each discovered store's
ready / in-flight / blocked counts as a cross-project rollup (an aligned table with a
`TOTAL` row and clearly marked error rows for stores that could not be read) — the
folded-in former `lit overview`; an old `lit overview` invocation returns a pointer
here.

Every store opens strictly read-only, never contending with a project's own writer.
Readiness under `--counts` runs on each store's own project config in force,
`required_fields` included, as that project's own `lit backlog` does. A `focus`
label is what can still make the two differ: it narrows that project's `lit
backlog` but never these counts (see `lit label add`).

### `lit prefix set`

```text
lit prefix set <new-prefix> [--apply]
```

Renames the cosmetic issue-ID prefix. Preview-first: without `--apply` it prints what
would change. Every run also prints `issue ids in this store use: <prefix>:<count>,…`,
so you can tell setting the prefix back to the one the backlog already uses from moving
new issues onto a new one. It is also the repair for a stored prefix that is not legal
(`stored_prefix_refused`): that state refuses only commands that create issues, so
`lit prefix set` still runs in it, including before `lit init` has created the store.

### `lit upgrade`

```text
lit upgrade [--to <vX.Y.Z>]
lit upgrade --remote <name>
```

Atomically installs a `lit` binary, checksum-verified against the release manifest.
Bare `lit upgrade` resolves its own target — the latest published release — so every
upgrade suggestion lit prints runs exactly as printed; `--to` pins any specific
schema-compatible release tag (`vX.Y.Z`) instead, not necessarily a newer one (at the
running version it doubles as a reinstall of a damaged binary). A bare invocation
already at or ahead of the latest release is a no-op that names the version it kept —
the feed names the most recently created release, so a backport tag can be "latest"
while the installed binary is newer, and the default path never moves backward. A
target whose schema support ends below the workspace's applied version is refused
before anything is installed, with both schema ranges named. Upgrade never touches
the workspace schema: the installed binary migrates the workspace forward on its
next run if it trails.

`lit upgrade --remote <name>` installs nothing: it lifts the schema hold a
`lit downgrade --schema <v>` left on this backlog (and its contract hold), in one commit, and
pushes that head to the remote. The pushed head is at the hold's schema, so the push
is no raise; the remote rises when a lit at a higher schema opens this backlog and a
release's `lit sync push` sends it. The remote is resolved before the hold is lifted,
so a remote with nothing to push to leaves the backlog held. A backlog with no hold
lifts nothing and still pushes, so a lift whose push failed is run again as it was,
as long as no migrating command has raised the backlog in between; once one has, the
push is refused by the remote's hold, and its remedy names the remote downgrade that
holds the backlog there again before the lift. `--remote` and `--to` do not combine.

### `lit downgrade`

```text
lit downgrade --to <vX.Y.Z>
lit downgrade --schema <v> [--remote <name>]
```

Reverses schema migrations and atomically installs the prior `lit` binary for the given
release tag (`vX.Y.Z`) — the rollback path for a bad upgrade. Unlike `lit upgrade`, the
target is always explicit: a backward move stays deliberate, so there is no "latest"
to resolve. Both forms open the backlog without migrating it, so `--to` runs on a
backlog held below this lit's schema, which is the remedy a hold's refusal names.
`--to` keeps every schema contract whose expand the release carries, and steps
back the rest first.

When the remote's fetched head, or the backlog, holds schema contracts above
`v`, `lit downgrade --schema <v> [--remote <name>]` steps back only those,
holds them off (`meta.contract_hold = v`), and pushes: the backlog's schema is untouched, so every lit that wrote to
the remote before still writes. Otherwise it lowers a shared remote (the sync
remote when `--remote` is left out) to schema `v` and
makes it stay lowered: it steps this backlog down to `v`, writes the schema hold
(`meta.schema_hold = v`) in the same commit as the last reversed migration, and pushes
that head to the remote. Every lit that reads the hold migrates no store past `v`,
lifts no fetched head past it, and pushes no head above it, until
`lit upgrade --remote <name>` lifts it. It installs nothing; the binary that works a
held backlog is the release at the hold, which `--to` installs. The form opens the
backlog without migrating it, so it runs again on a backlog already held at `v` — a
re-run after a failed push commits nothing and pushes. `--remote` goes with
`--schema`, and neither combines with `--to`. A push that would lower a remote with a
head that holds no schema hold is refused: a remote is lowered only this way.

### `lit version`

```text
lit version
```

Prints binary version, build metadata, and the supported schema version range. The
schema range is what determines whether this binary can open a given workspace. A
build stamped with a commit and date (every `just build` and `scripts/install.sh`
source build) also reports how long ago it was built, and warns when that's past
`internal/version.StaleBuildThreshold` — a nudge to rebuild before a landed fix goes
unnoticed.

---

## Guidance and tooling

### `lit quickstart`

```text
lit quickstart [work|new|update|done|doctor|review] [--refresh] [--eject[=LIST]] [--force]
```

Bare `lit quickstart` prints the router: the authoritative, always-current entry point
for the loop documented in [Agent setup](agent-setup.md), listing the topic subcommands
and the `lit next` → `lit start <id>` fastpath. Each topic prints task-specific
guidance at the moment of need: `work` (finding and starting work), `new` (creating
tickets), `update` (managing existing tickets), `done` (finishing work), `doctor`
(troubleshooting). `--eject` copies the embedded default templates to the global
override path so you can customize them (`LIST` is comma-separated short names, e.g.
`quickstart,quickstart-work,hook`; `--force` overwrites existing
overrides). The `hook` template is written into a marker-delimited
region of a file you own, so an override of it must be plain content carrying no
`LIT INTEGRATION` markers — lit wraps it — or exactly one whole marked block with
nothing outside it; any other shape is refused by name at exit 3 rather than written.
`--refresh` re-syncs managed repo assets and reports override drift without touching
overrides. Topics take no flags.

Mutation commands point back here at the moment of need: the text success output of
`new`/`followup` ends with a one-line breadcrumb at `lit quickstart new`, `start` at
`lit quickstart work`, `done`/`close` at `lit quickstart done`, and
`update`/`rank`/`label`/`parent`/`dep` at `lit quickstart update`.

### `lit workflows`

```text
lit workflows [show <id> | edit <id-or-point> | dry-run [--event <name>] [--label <name>]... [--enter <state>]... [--exit <state>]... [--issue <id>] | register <dir>]
```

See [Workflows](workflows.md) for what the feature is, and run `lit workflows --help`
for the definition format, the activation rules, and the event catalog.
Bare `lit workflows` prints the lifecycle spine (every dispatched event, the
workspace's statuses in their set's order with enter/exit, and any bound
labels) annotated with the definitions
active at each point and their source layer; `show <id>` resolves one definition
fully. `edit <id-or-point>` scaffolds a project-layer override (an existing
definition's id) or a fresh definition (an event name, a state name optionally
suffixed `:enter`/`:exit`, or — falling through — a label), always prints its path,
and additionally opens it in `$EDITOR` when stdin and stdout are both terminals and `$EDITOR` is set.
`dry-run` explains a hypothetical occasion built from flags: which definitions would
fire, why, and the body each would inject — without anything actually firing.
`--enter` and `--exit` repeat, so an occasion can name several states, each a
status the workspace defines; any other is refused (exit 3). A transition exits
the status the ticket was in and enters the one it moved to: `lit start` from
open exits `open` and enters `plan`. A definition bound to a state the
workspace does not define never fires there, and bare `lit workflows` lists it
under Warnings.
`register <dir>` is for a Claude Code plugin's SessionStart hook: it appends a line to
`$CLAUDE_ENV_FILE` that adds `<dir>` to `LIT_WORKFLOW_PATH` for the rest of the session,
so the definitions under `<dir>` load as the `path` layer, below project and global and
above embedded. It needs no workspace, prints nothing on success, and refuses (exit 3)
when `CLAUDE_ENV_FILE` is unset or `<dir>` is not an absolute path to a directory.

### `lit completion`

```text
lit completion <bash|zsh|fish>
```

Writes a shell completion script to stdout. See
[Installation](introduction/installation.md) for where to put it.
