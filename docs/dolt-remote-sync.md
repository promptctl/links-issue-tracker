# Dolt Remote Sync

`links` sync is Dolt-native and uses Dolt git-remote support directly.
Git remotes are the canonical remote configuration.

## Local data location

The Links Dolt database is shared across all worktrees in the same clone:

```txt
$(git rev-parse --git-common-dir)/links/dolt
```

`lit sync` commands run in the current repo/worktree root and operate on that database.

## First clone (bootstrap)

On a fresh clone of a repo that already uses `lit`, run `lit init`: it detects that
the remote carries existing ticket data and adopts that history wholesale, so the
clone starts with the real backlog. This is the first-receive path — not `lit sync
pull`. A fresh store has its own unrelated root commit, so a pull against the remote
fails with `no common ancestor`; adoption resets the local branch to the remote head
instead. Once the clone has adopted, its history is shared with the remote and the
ordinary `lit sync pull` / `lit sync push` flow applies.

## Typical setup

```sh
lit hooks install
git remote add origin https://github.com/<org>/<repo>.git
lit sync remote ls
lit sync fetch
lit sync pull
```

## Daily workflow

```sh
lit sync status
lit sync pull
# ...work with lit commands...
lit sync push
```

## Commands

- `lit sync status`
- `lit sync remote ls`
- `lit sync fetch [--remote <name>] [--verbose]`
- `lit sync pull [--remote <name>] [--verbose]`
- `lit sync push [--remote <name>] [--set-upstream] [--force] [--verbose]` — `--force` replaces only the remote head this checkout last fetched: it pushes under a lease on that head, so a remote that moved since refuses the force, and a branch never fetched here is refused before anything is sent. Fetch, then force again.
- `lit sync reconcile` — merge a diverged clone into linear history; surfaces a concurrent free-text rewrite for the calling agent to merge
- `lit sync reconcile resolve --resolve FINGERPRINT=TEXT …` — finalize the reconcile with the agent's merged text (one `--resolve` per pending field; the fingerprint, copied from that field's heading in the guidance, names the issue and field and pins the merge to the exact conflict)
- `lit sync reconcile abort` — leave the clone diverged for now

Sync branch selection:

- default: repository default branch from the configured remote
- debug override: set `LINKS_DEBUG_DOLT_SYNC_BRANCH=<branch>`

Sync remote selection for pull/push when `--remote` is omitted:

- branch upstream remote (when configured)
- otherwise, the single configured Git remote
- if no eligible remote exists, sync pull/push return `status=skipped` and do not run Dolt sync side effects
- a selected remote lit refuses (its name, or its URL, below) fails the command, naming the remote and the reason; it is never passed over for another

Text output behavior:

- default output is terse and hides remote-specific details
- use `--verbose` to include remote/branch details in text output

Before each `lit sync` command, `lit` reconciles Dolt remotes to exactly match `git remote -v` fetch URLs:

- remove Dolt remotes that no longer exist in Git, or whose name Dolt cannot hold (an older lit could adopt such a remote by clone); a removed remote's tracking refs and fork points go with it unless another remote owns them
- update changed remote URLs
- add missing Dolt remotes
- refuse a Git remote whose name Dolt cannot hold (one with a `/`, `.`, space or another character Dolt's remote names exclude), so it is never added and stops no sync with the others; naming it as the sync remote, or having it as the upstream or only remote, fails with the reason. Rename it (`git remote rename`) to sync with it.
- read a path URL as git reads it. A relative one (`../remote.git`, `sub/remote.git`, `remote.git`) is made absolute against the top of the checkout that read it, so Dolt is handed only absolute paths and non-path URLs. `remote.git` with no `./` names a local directory, pushed over `git+file`, not a host. Checkouts at different depths read one relative URL as different repositories, as git does. The shared store holds the URL from the most recent reconcile. Each `lit sync fetch` holds its write session from reconciliation through transfer, so a fetch from another checkout first reconciles that checkout's resolved URL before contacting its remote. An automatic receive also fetches when its advertised URL differs from the URL last recorded.
- refuse, the same way as a name, a URL no value handed to Dolt can mean as git means it: a path with a `..` after a directory name, relative or absolute (git resolves a symlink before the `..`, Dolt cleans the `..` first), a path starting with `~` (git reads it against a home directory), a Windows drive-relative path (`C:x.git`), and a URL that is empty or has whitespace at an end (git keeps it, Dolt trims it). A refused remote's Dolt remote is removed, with its tracking refs and fork points, until the URL is put right (`git remote set-url`).
- leave out a remote with no fetch URL (a `pushurl`-only remote, say): git cannot fetch it, and lit does not sync with it.

## Push automation

`lit hooks install` writes `$(git rev-parse --git-common-dir)/hooks/pre-push` and chains any existing user hook.
The hook auto-runs one canonical `lit sync push` per git push, never blocks the git push, and passes the failed push's own block (which names its remedy) through and adds a warning with the exit status, trigger, remote, and trace path if DB sync fails.
Successful and failed automatic runs both write trace files under the workspace `traces_dir` returned by `lit workspace`.

## Durable sync/init decision trace

Every decision `lit init`'s remote-adopt step or a `lit sync fetch/pull/push/reconcile`
reaches — including the on-change mirror and the automatic receive/reconcile below —
is recorded unconditionally as a JSON record under a `sync/` subdirectory
alongside the workspace's `automation/` trace directory (the one `lit workspace`
reports as `traces_dir`) — both live under one shared `traces/` parent, e.g.
`traces/automation/` and `traces/sync/` as siblings. It is recorded whether the
command ran directly or under automation (a git hook, the on-change mirror, the
automatic receive). This is separate from, and in addition to, the automation
trace `lit workspace`'s `traces_dir` names above: that one is written only when
`LNKS_AUTOMATION_TRIGGER` is set, so a directly-run interactive command left no
record there at all. A sync-trace record's `trigger` field is empty for an
interactive occasion and names the trigger for an automated one, so the two trace
kinds can never disagree about what fired a given occasion. It gives every
sync/init decision a durable history to inspect after the fact, whether or not
it happened under automation — before this, an interactive session's decisions
(including its automatic receive/reconcile, which usually runs with no
trigger set) left no record anywhere once the process exited.

Use `metadata.stage` to distinguish the work from session cleanup. A push
records `transfer` and a compaction backstop records `maintenance` when it
reports a pass. If the mirror clone or backstop session fails to close,
the operation records a separate `close` error. For example, a successful `transfer` followed
by a `close` error means the push succeeded. Only the transfer contributes
a push outcome for that attempt. Older traces may lack the stage field.

## Push cadence

The cadence — how often lit mirrors the store to the remote — is a single
config policy you own, not a per-command behavior. Set it under `[sync]` in
your global `~/.config/links-issue-tracker/config.toml`, or for every clone in
the committed `.lit/config.toml` put in force with `lit config apply`:

```toml
[sync]
cadence = "on-change"   # default
```

| value       | meaning                                                                 |
| ----------- | ----------------------------------------------------------------------- |
| `on-change` | mirror after mutating lit commands (`new`, `start`, `update`, `close`, `comment`, `rank`, …), in addition to the pre-push hook. Spawns coalesce through a `mirror-pending` marker in the workspace's storage dir: a mutation that finds the marker provably still answered for (the claiming command and the mirror it spawns hold overlapping kernel-flock beacon lifetimes on `.links-sync-mirror.lock` that together cover claim through push) simply rides along — that mirror's HEAD read is still ahead of the mutation's commit — and otherwise the mutation claims the marker and spawns the mirror itself, so a burst runs a handful of mirrors, not one per mutation, and the burst's **final** mutation either rides a provably-answering mirror or spawns its own; a covering process that fails before pushing surfaces as a recorded failure retried at the next occasion, never a silent timing bet. Every push attempt clears the marker as it starts; a mirror that finds the marker re-claimed after its push runs another cycle, so nothing waits for "the next command" to be swept out. The default: a mutation on a connected workspace reaches the remote without a separate push step, so "durable locally" and "durable on the remote" don't drift apart into a manual act someone has to remember. |
| `on-push`   | mirror only when the managed pre-push hook runs (one push per `git push`). Opt-in, for a workspace that deliberately wants to batch outgoing network traffic instead of pushing on every mutation. |

`on-change` runs the same `lit sync push` the pre-push hook runs, after the
command completes, as a non-blocking background mirror. It is best-effort: a
push failure is surfaced on stderr and recorded as an automation trace, but
never fails the command — the ticket change is already durable in the local
Dolt store. Whichever cadence is chosen, a push that stays pending is not
silent. Every push attempt — mirror or explicit, including a mirror that fails
before its push can even start (engine open failure, spawner never exiting) —
records how it ended in a `push-outcome.last` marker in the workspace's
storage dir, and two banners read it:

- `lit backlog`, `lit next`, and `lit show` print a `sync: N local change(s)
  not pushed …` line whenever the store reads ahead-of-remote, and lead with
  a `sync: automatic push … is FAILING` line when the last push attempt
  failed.
- **Every mutating command** (`new`, `start`, `update`, `close`, `comment`,
  `rank`, …) prints the same failure banner after its own output when the
  last push attempt failed — so a session that only chains mutations against
  a broken remote hears about it on its very next command, not only when it
  happens to run one of the three read commands. (The mutating-side banner
  keys on "the last attempt failed", not the ahead count: a mutating command
  is always momentarily ahead at its own end, because its mirror pushes only
  after the process exits.)

A push the remote refuses because another checkout pushed first is not a
failure when this checkout's config runs the automatic receive (`sync.receive`
on). When this checkout and the remote each hold commits the other lacks,
the attempt records `diverged`: no FAILING banner, no `push_failed`
notification. The automatic receive merges the remote's commits, and a receive
that leaves this checkout ahead of the remote is owed a push, as a write is:
under the `on-change` cadence it spawns the mirror, which pushes the merge with
no further write. With no automatic receive, nothing merges the refusal, so it
records `error`, with the FAILING banner and a `push_failed` notification whose
reason names `lit sync pull`, then `lit sync push`. `lit sync push` still exits with the refusal, so
whoever ran it sees it.

`lit doctor` additionally names the durable evidence when the last attempt
failed: the failure reason and the mirror worker's log
(`<storage-dir>/mirror.log`, with its last-write age). An unknown cadence
value is rejected at config load.

A recorded failure is dated, never replayed as a live one. The reason is a
sentence frozen when the attempt ran, so both the banner and `lit doctor` name
the lit version that recorded it whenever that differs from the version now
running — `(recorded by lit 0.7.0; you are now running 0.9.0, so the binary
has changed since this verdict)` — and doctor's line ends by pointing at
`lit sync push`, the only thing that turns a stored verdict back into a
current one. Nothing consults the marker to decide whether to attempt a push:
every attempt re-evaluates its own preconditions, so a condition that has since
cleared is discovered by the next push rather than re-asserted from the record.

## Receive automation

Push cadence governs getting *local* work onto the remote; receive governs
seeing *other machines'* work arrive. An established clone (one that already
adopted the remote on init) no longer needs a manual `lit sync pull` to observe
another machine's pushes — after a command runs, lit fetches the remote and
**fast-forwards** the local store when it is behind with nothing of its own to
merge, including across a re-root of the remote's history. It is enabled by
default and toggled independently of push cadence:

```toml
[sync]
receive = true   # default
```

The receive runs in a **detached worker**, a `lit __receive-bg` process the
command starts as it finishes, so no command waits on the remote: the remote
check, the fetch it may lead to and the reconcile behind that all run after the
command has returned. Embedded Dolt permits only one read-write engine on a path
at a time, so the worker waits for the command that started it to exit before it
opens the store, and then for any running on-change mirror to finish, so its
remote check sees what that command's push left on the remote. The worker writes
a start and an end line per receive, with its pid, to `receive.log` beside
`mirror.log`. It is the lossless half of arrival: it only fast-forwards a branch
with no local commits to lose, so it never creates a merge commit and never
touches divergent local work. It is best-effort and bounded — debounced so a
command burst starts at most one receive per interval, skipped when no remote is
configured, and time-boxed so an offline or slow remote cannot keep it running
for more than 15 seconds; failures are recorded as traces and never fail a
command. A receive that ends in a divergence it cannot settle leaves its
sync-failure block for the next command to finish on the checkout, which prints
it to stderr once, under a line saying how long ago the receive reached it. A
later receive that settles, or a `lit sync pull` or `lit sync reconcile` that
converges the divergence, retires a block no command has printed yet. A receive
that fetched and then could not land the fetch, open the store, or settle onto
the fetched head records where it stopped; one such stop is left to the next
receive, since its 15-second limit covers the fetch and the store waits alike.
When those stops keep coming, with a third at least 10 minutes after the first
and no settle in between, the receive leaves a block saying the checkout is not
receiving the shared backlog and naming `lit sync pull`, which fetches and
settles in the foreground and reports the error. A fetch that worked keeps the 24-hour staleness line quiet
either way.
Set `LIT_DISABLE_AUTO_SYNC=1` to disable all automatic sync (mirror and receive)
for a process — useful for CI and sandboxes.

The fetch does not hold the store while it waits on the network. The receive
copies the store (a copy-on-write clone where the filesystem offers one),
fetches into the copy, and then carries what it fetched back to the store in
one short hold. So another command's write that lands while a receive is
fetching goes straight through instead of waiting on the fetch. Only one
automatic receive runs at a time; a receive worker that starts while another
one is running leaves the fetch to it.

A clone that has made its *own* unpushed commits while the remote also moved is
*diverged*, not merely behind — a fast-forward cannot absorb it. The receive does
not fast-forward that case; instead it runs a **field-aware reconcile** in the
same worker, on the same engine, right after the fast-forward check. The reconcile reads the
three-way state (base = merge-base, ours = local head, theirs = remote head) and
resolves it field by field with deterministic, no-clock rules: a field only one
side moved is taken from that side; a field both sides moved to different values
is settled by its policy (e.g. priority takes the dominant value; status takes the
further category, then the side whose status move is newer). Each side's tickets
are first carried onto the statuses of the config in force after the merge, as
an apply carries them. The
merged result is replayed **forward on top of the remote head**, so the history
stays linear — no merge commit, no per-machine DAG — and the next push
fast-forwards. The replay preserves the folded side's per-commit provenance: each
local commit the spine lacked lands individually with its original message,
timestamp, and author (commits whose projection changes nothing are dropped —
for example schema/migration-only commits whose work the lift commit below
already carries), and a marker commit naming the reconcile settles the sequence — its diff
is whatever the merge policy itself decided beyond the folded side's content. When
the remote head is at an older schema, one machinery commit (`reconcile: lift
remote head to current schema`) precedes the provenance commits, carrying the
schema DDL and migration bookkeeping so no replayed commit's diff includes schema
work that was never its own; on a current-schema head no such commit lands. The
same granular replay serves the unrelated-history `combine` (each local commit
projected as its union with the remote backlog) and `take local` (whose marker
commit's diff is the owner-approved discard of the remote-only issues). The
reconcile is transparent for everything the rules can settle.

One case that requires an author is a concurrent **free-text rewrite** —
title, description, agent prompt, or plan changed to different text on both sides. Those
are the only fields a reader can genuinely *merge* (preserving both intents)
rather than pick, so the reconcile commits nothing, leaves the local branch
untouched (still diverged, still usable on local truth), and holds the conflict as
a **prose-pending** state recorded on an automation trace for the agent surface to
merge inline.

## Concurrent rank changes

Making room between ranks can rewrite many keys while keeping their order.
An offline placement among those keys can end up far from its intended
neighbors even if every merged key is unique.

Before advancing the branch, reconcile compares the proposed order with
each workspace's order among siblings. A peer that moved past an unchanged
neighbor in the other workspace has its own placement. Within a gap where
the keys all changed, Lit cannot always tell a move from a respace. If
combining them would reverse a placement, Lit reports `rank_conflict`
with the pair and the workspace whose order would be lost. The local
branch stays intact. Compare `lit ls --columns id,rank` in both
workspaces, agree on the placement and correct it before reconciling
again. Independent inserts at the same key can still share the gap.
Lit breaks the tie by ID and gives each issue a distinct key.

## Two tickets under one id

A child id used to be minted as `<parent>.<highest existing child number + 1>`,
counted over the rows in the local store. Two disconnected stores that each held
the same fifteen children of an epic did not *race* for `.16` — both computed
it, deterministically, every time. Disconnection was the only precondition, and
disconnection is the ordinary state of parallel checkouts between syncs, so it
was certain, not rare. New child ids no longer work that way (see *Child ids are
minted, not counted* below), but every child minted before that change still
carries its number, and an import or restore writes whatever ids its file names
— so the refusal described here is still what stands between those rows and a
silent fusion.

The two rows are two pieces of work wearing one name, not one ticket that
diverged. Field-merging them produces a well-formed, unexecutable row: one job's
title over another job's description, the loser gone with no trace. Before this
fix that is exactly what happened, and when the two tickets happened to carry
similar text there was no prose conflict to hold, so the fused row was committed
autonomously with no signal at all.

The reconcile now distinguishes "the same ticket, diverged" from "two tickets,
one id" and refuses to field-merge the second. It commits nothing, leaves the
local branch where it found it (still diverged, still usable on local truth),
and reports BOTH tickets whole — which side it came from, its creation
timestamp, title, and description. Nothing was merged in, so the report is the
only place the other side's ticket is visible; that is why it is printed in
full rather than summarized. The side is named local or remote, not by
workspace id: a reconcile stamps every export it reads with its own id, so a
workspace column would print the same name on both rows. The state is surfaced
through the same sync-failure block every other blocking sync condition uses,
and it notifies the owner like the other divergence kinds.

The two cases are told apart by ancestry first: a merge-base row for the id
proves both sides descend from one creation, so they are one ticket however far
their fields have drifted. With no merge-base — which is also the normal state
on the unrelated-history `combine` path, where the base is empty by construction
— the tie-breaker is the creation timestamp, which is fixed when a ticket is
minted and never edited afterwards. Two `lit new` calls on two machines are two
instants; a replica of one ticket is one instant twice.

The resolution policy is settled: lit does not auto-resolve a collision, and it
deliberately ships no "keep both and re-id one" command, because a re-id is
harder than it sounds in two independent ways. Inside the store, an id is
referenced by relations (source and destination), comments, issue events, and
labels, so a re-id is a multi-table rewrite that must also carry the losing
ticket's history intact. Outside the store it is worse: this project's
convention is one PR per ticket named for its id, so ids are cited in commit
messages, PR titles and bodies, changelog entries, branch names, and the prose
of other tickets. A re-id leaves every one of those pointing at an id that still
resolves — to the wrong ticket. That is not a dangling reference anyone would
notice; it is a silently wrong one nobody would. So resolution stays
human-directed: read both tickets in the report and re-file one of the two jobs
under a free id. Retiring the duplicate id is not yet a lit operation, and
closing or deleting the losing row does not free the id — both are soft states,
the row still exports, so it still collides.

## Child ids are minted, not counted

`<parent>.<max local child + 1>` was a map of every child that exists anywhere
drawn from only the local corner, so every id minted while disconnected was a
guess — and the guesses were *correlated* rather than random, which is why they
collided reliably instead of occasionally. Top-level ids never had the problem:
they hash the issue's content, creator, and creation instant, then check locally
for uniqueness, widening the hash as the population grows. Children were the
only minting path that did not.

Children now mint the same way. A new child id is `<parent>.<hash>` — the parent
id, a dot, and a base36 content hash — produced by the same one minting function
top-level ids go through, with the parent's id as the namespace instead of
`<prefix>-<topic>-`. There is one id-minting behavior where there were two.

What that buys, and what it does not:

- **Two disconnected stores are unlikely to mint the same id.** The hash carries
  the creation instant at nanosecond resolution, so an id is no longer a claim
  about what exists on other machines. This is exactly the guarantee top-level
  ids have always run on — no weaker, no stronger, and probabilistic: the hash
  is truncated, so `Mint` re-rolls against the local store and a birthday chance
  remains against ids no local probe can see.
- **A freed id is no longer handed to the next create.** The old counter ran
  over LIVE rows, and the import delta hard-deletes, so deleting the highest
  child freed its number for a brand new, unrelated ticket, which inherited the
  deleted ticket's ancestry as apparent evidence the two were one ticket
  diverged. That reuse was certain. Reoccupying a freed id now takes the same
  hash coincidence as any other collision — roughly one create in 46656 at the
  minimum hash length. A child normally mints at that minimum, and it is the
  right length rather than a shortfall: an id can only collide inside the space
  it renders under, a child's space is one parent's direct children, and the
  hash length is sized to exactly that population. Sizing a child by the whole
  workspace instead would lengthen every id a user reads and types, against a
  set those ids cannot reach. What the sizing cannot see is the freed ids
  themselves — the delete takes the row, so they leave the count while a fresh
  candidate can still land on them. That residual is accepted rather than
  designed out, on two grounds: it is bounded, since the minimum length holds
  until one parent's direct children number in the hundreds, and a reoccupation
  that matters is caught rather than absorbed, because the other store still
  holding the original presents `reconcile` with two tickets under one id,
  which it refuses on their differing creation instants instead of fusing.
  A purged id is the exception to all of this: `lit purge` leaves a record of
  the id, and the probe reads those records beside the live rows, so a purged
  id is never minted again.
- **Existing ids are untouched.** This changes how NEW children are minted and
  migrates nothing. Every `<epic>.7` still resolves, still ranks, still exports.
  An epic will commonly hold both shapes.
- **Parentage still rides the id.** A child id is still its parent's id plus a
  dot plus one segment, which is what the top-level population count keys on.
  Parentage itself is read from the `relations` table, not parsed out of the id;
  the prefix is a display convenience, not the record.

What is lost is legibility, not meaning: an epic's children are displayed in
rank order, never id order, so the ordinal conveyed nothing the tool relied on.

Detection and prevention are both needed, and neither replaces the other:
prevention does not fix a store that already holds a collided pair, and
detection does not stop the next one.

## History bound

The sync remote's history does not grow with every write. After each push that
lands, lit reads how many commits the remote's branch carries; at
`re_root_at` it re-roots the branch so it keeps only its newest `keep`
commits, collects the dropped history's storage on the remote, and moves the
local store onto the re-rooted history. Other clones follow the re-root on
their next fetch. The window is yours to set:

```toml
[sync.history_bound]
re_root_at = 2000  # default
keep = 1000        # default; at least 1 and fewer than re_root_at
```

Each checkout that pushes applies its window to the shared remote, so set it
in the committed `.lit/config.toml` and apply it with `lit config apply`: every
clone then runs on the same one once it syncs. A push reads the window from
the project config in force in the store it pushes, so a background push
reads no checkout, and finishes after the checkout that spawned it is removed.
A count that is not a whole number, or a window that keeps no commit or keeps
as many as it re-roots at, is a config error naming `sync.history_bound`.
Pushes still land, but each says `history bound not kept` with the error, and
history grows until the config is fixed.

## Owner notifications

The in-band surfaces above talk to whoever runs the next command — usually an
agent. The party who can actually *lose work* when sync degrades is the OWNER,
so lit also carries the event out of the terminal: when it detects a real
divergence (no common ancestor, a reconcile it could not converge, a held
prose conflict, an id naming two different tickets), when a schema refusal
stops the checkout from settling against the remote or writing to it (the
remote's schema is ahead of this lit, a schema hold refuses the reconcile's
lift, the ceiling refuses the push's commit, a raise comes from no release, a
lowering carries no hold), when the automatic receive has kept failing to
bring fetched history into the checkout for 10 minutes, or when a push attempt
fails for any other reason, it runs a shell command you configure — e.g. a
push to an [ntfy](https://ntfy.sh) topic — at detection time. A schema
refusal pages under its own kind whichever side detected it. The reconcile
replays onto a remote head at a newer schema this lit may write, leaving the
columns and tables that schema added as they stand; a head it may not write
(its minimum writer schema above this lit's support or unreadable, or its
shape lacking what this lit reads) is refused and pages as
`remote_schema_ahead`. A push of a head at the remote's own schema lands.

```toml
[sync]
owner_notify_cmd = 'curl -s -H "Title: lit sync degraded" -d "$LIT_NOTIFY_SUMMARY" https://ntfy.example/lit'
```

The command runs via `sh -c` in the repo root, time-boxed to 10s, with the
repo root being, for a background push or receive, the checkout whose command
spawned it; if that checkout has been removed, the hook cannot start, and its
failure is traced. It runs with the
event's facts in the environment:

| variable             | value                                                            |
| -------------------- | ---------------------------------------------------------------- |
| `LIT_NOTIFY_KIND`    | `unrelated_histories`, `prose_held`, `diverged_unresolved`, `id_collision`, `remote_schema_ahead`, `schema_ceiling_lift`, `schema_ceiling`, `schema_raise_requires_release`, `schema_lowering_requires_hold`, `receive_unsettled`, or `push_failed` |
| `LIT_NOTIFY_SUMMARY` | the one-sentence domain description of what degraded             |
| `LIT_NOTIFY_REMOTE`  | the sync remote concerned (may be empty for an unresolved push)  |
| `LIT_NOTIFY_BRANCH`  | the sync branch concerned                                        |
| `LIT_NOTIFY_REPO`    | the repository root, for owners who run several backlogs         |

Notifications are de-duplicated **per episode**: the first detection of a
condition fires immediately, re-detections of the same ongoing condition are
suppressed (re-pinging at most daily while it persists), and the episode ends
when the condition resolves, so the *next* occurrence notifies immediately
again. A landed push ends `push_failed` and every schema refusal the push
detects. A settle (a converged reconcile, a settle after an unsettled run or
after a lifted hold) ends the divergence kinds and `schema_ceiling_lift`.
`remote_schema_ahead` ends on the fact the reconcile's refusal judges: a
settle whose read of the remote head found one this lit may write, which the
automatic receive at the start of every command makes once the lit is
upgraded. A landed push does not end it, since a push at the remote's own
schema lands. Every settle reads the remote head's schema, whatever state it
ends in; a settle that lands or sits on a head this lit may not write leaves
that episode standing, so the next refused reconcile
is a repeat inside the cooldown rather than a new page. (A landing adopts the
head at any schema; what this lit may then do with the store is the open's
rule, and `lit upgrade` is the remedy either names.) The hook is read from
the config in force; when that cannot be read, or is an apply this lit cannot
run on, the page goes out on your global config alone, says so on stderr, and
its sync trace's `config` names what it ran on: the config in force's
`config.project` value, `global`, or `built-in` when the global config faults
too. A failed hook is loud on stderr,
recorded in the sync traces, and retried on the next detection. Empty (the
default) configures no channel and runs nothing; `LIT_DISABLE_AUTO_SYNC=1`
suppresses the hook along with all other automatic sync side effects.

## Destructive reconcile requires owner approval

Unrelated histories (independently-initialized stores sharing one remote) never
merge automatically — resolving them is a deliberate choice among:

- `lit sync reconcile combine` — the union: every issue kept but those a purge on either side names, shared ids
  field-merged, an on-both prose conflict held for inline resolution. This is
  the keep-everything default and stays **agent-runnable** with no approval. It
  stops wholesale on one condition: a shared id that names two different
  tickets, where it commits nothing and reports both sides — see "Two tickets
  under one id" above.
- `lit sync reconcile take local|remote` — one side survives **wholesale and
  the other side's unique issues are permanently discarded**. Purge records
  are kept from both sides: a ticket either side purged is gone afterward, and
  when local held records the remote lacked, `take remote` lands them in a
  commit on top of the remote head that the next push carries.

Because a take destroys one side's work, it refuses to run without the owner's
explicit approval. Run bare, it exits 5 with a refusal block naming exactly
which issues the take would discard (the other side's unique issues, and
every issue a purge on either side names) and a one-time approval token; only

```text
lit sync reconcile take <side> --owner-approved <token>
```

runs the destruction. The token is a digest of both heads *and* the chosen
side: any new commit on either side — or presenting a take-local token to
take-remote — voids it, and the refusal re-mints a fresh one for the fork as it
now stands. The gate is procedural, not cryptographic: an agent at the fork is
told, unmistakably, that this decision belongs to the human who owns the
backlog, and the audit trail (the sync traces record every `owner_approval_required`
refusal and every approved take) shows who claimed that authority and when.
