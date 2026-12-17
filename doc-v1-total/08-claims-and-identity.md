# Claims and identity

lit tracks who is working on what without a stored assignment table. A **claim** — "this checkout is working that lane" — is derived at read time from history events the database already holds; there is no claims table, row, or file (`internal/claims/evidence.go`). The only persisted footprint is an opaque **attribution** stamp on each history event. Alongside claims, and separate from them, lit keeps a conventional **assignee** string on each issue. These are two distinct identity systems that never share a value:

| System | Value | Where it lives | Who reads it |
|---|---|---|---|
| Checkout identity (claims) | stream token + workspace id | `<private git dir>/lit-stream`, local only | claim derivation |
| Acting identity (assignee/actor) | `claude_<session>` or flag value | flags + `CLAUDE_CODE_SESSION_ID` env var | `Issue.Assignee`, `IssueEvent.Actor`, `CreatedBy` |

This document covers both systems, the derivation rules, and every command surface that consults claims.

## Checkout identity: the stream token

Every git checkout (worktree) that mutates a lit store carries a **stream token**: 8 bytes from `crypto/rand`, unpadded lowercase base32 — exactly 13 characters over the alphabet `[a-z2-7]` (`internal/workspace/stream.go`). The token lives in a file named `lit-stream` inside the checkout's *private* git dir (`--git-dir`), never the common dir — so every worktree of one repo shares one backlog but carries a distinct token, and `git worktree remove` deletes the token with the directory (`stream.go`). File content is the token plus a trailing newline, mode `0644` (`stream.go`).

Minting is write-once and race-safe: a temp file is written, synced, and hard-linked to the final name; `os.ErrExist` from the link means a racing caller already published and is treated as success — the file, never the freshly-minted candidate, decides identity (`stream.go`). Reading a missing file yields the zero `StreamID` (a legitimate "never minted" state, not an error); a malformed file — wrong length or a character outside the alphabet — is an error that never self-heals, and the message tells the user to delete the file to mint a fresh identity, noting that recorded work keeps the old identity and any held lane is released (`stream.go`).

**Which commands mint.** Store access mode and identity minting are paired in one table (`internal/app/app.go`): a write-mode open runs `EnsureStream` (mints if absent); a read-mode open runs `ReadStream` (never mints). So a read-only command in a never-mutated checkout finds no token and creates none; a read after a write sees exactly the minted token; two worktrees never share an identity (`internal/app/app_test.go`).

## Acting identity: assignee and actor strings

Every command that records an actor or assignee resolves it through one rule (`internal/cli/cli.go`):

1. If the `CLAUDE_CODE_SESSION_ID` environment variable is set (trimmed, non-empty), the identity is `"claude_" + sessionID` — **the env var always beats any flag**.
2. Otherwise the explicit flag value (`--by`), trimmed.
3. Otherwise `""`, which the store normalizes to the opaque `"unknown"` and displays as `(unassigned)` (`cli.go`).

`os.Getenv("USER")` was deliberately removed as a privacy violation; raw `$USER` never lands in `CreatedBy`/`Actor` (`cli.go`, `internal/cli/attribution_test.go`). `start` is the only lifecycle action that rewrites the assignee (`internal/model/lifecycle/action.go`); relation, label, and bulk verbs all resolve their `created_by`/actor through the same rule. One consequence: when the env var is set, two different checkouts flatten to one assignee, and a same-state `start` is a store-level no-op, so the claim does not transfer (`internal/cli/claims_takeover_e2e_test.go`).

## Attribution: the persisted primitive

`model.Attribution` is the pair `(stream, workspace)` — the checkout's stream token plus the store's workspace id (a UUID generated at init, `internal/workspace/workspace.go`). Its rules (detailed in `01-data-model.md`): complete-or-absent (either half empty collapses the pair to zero, silently, at every boundary including JSON decode), opaque by mandate (nothing user-, host-, or path-shaped, because the database syncs to shared remotes), written once at event creation and never backfilled (`internal/model/model.go`).

The pair reaches the database through `Store.AttributeTo(streamToken)`: `app.Open` calls it unconditionally for both access modes, and `lit sync reconcile resolve` calls it on the sync engine after `workspace.EnsureStream` (`internal/app/app.go`, `internal/cli/sync_reconcile_cmd.go`). The store pairs the token with its own workspace id and stamps the pair at `newEvent`, which mints every event the store writes (`internal/store/store.go`). An empty token leaves the store unattributed rather than half-attributed. The other sync verbs, `RebuildCandidate`, adopt, upgrade, and `OpenLocationForRead` do not stamp — they read, or replay dumps preserving the producer's attribution (`store.go`). Attribution survives a git-remote round trip: a second clone sees the producer's exact pair, never re-stamped (`internal/cli/claims_attribution_test.go`).

## The claim unit and the derived value

A checkout claims a **lane** (`model.LaneID`, see `01-data-model.md`). Siblings with the same key share a lane, including the empty key in ordinary epics. Under an epic with topic `unfiled`, a child without a key has its own lane. Its siblings still get preference in `lit next` while remaining available to other checkouts. A standalone ticket has no epic and shares its lane with nobody.

Derivation produces a **Standing** per lane, a sealed two-variant sum (`internal/claims/standing.go`):

| Standing | Meaning | Carries |
|---|---|---|
| `Unclaimed` | no holder — never started, finished, or the claim's evidence has aged out | nothing |
| `Held` | a checkout holds the lane right now | `Tenure` |

There is no standing for a claim whose evidence has aged out. The lane derives `Unclaimed`, the same value a lane nobody ever started derives, and the type has nowhere to record that a claim existed (`standing.go`). A third variant, `Stale`, once carried the lapsed holder's tenure and worktree state and was read by every consumer as a grade of hold; it was removed under links-claims-y6yz.

`Tenure` is `{By Attribution; Since time.Time; LastActivity Activity}`: `Since` is the timestamp of the establishing event; `LastActivity` is the newest act of the holder checkout's unbroken run of work in the lane — the establishing event, then each later event of the same attribution whose verb is work on a claim (`start`, `done` or `move`) and that comes within the freshness window of the one before (`establishedRun.lastWork`, `derive.go`) — and freshness is measured against `LastActivity`, not `Since` (`standing.go`). `Activity` is `{Action model.ActionName; IssueID model.ID; At time.Time}`: the event's verb, its ticket, and its timestamp, built by `activityOf` (`standing.go`). `Standings` is a map keyed by lane whose read is total: a missing key returns `Unclaimed`, never a nil (`standing.go`).

## Evidence assembly

`claims.Evidence` groups issues and events by lane (`internal/claims/evidence.go`). `NewEvidence(issues, parents, events)`:

- Maps each issue to its lane via `LaneOf` (an issue absent from the parents map is parentless) and records lane membership (`evidence.go`).
- **Refuses a partial read**: an event whose issue is not among the supplied issues is an error — "claim derivation needs every issue the events touch, closed ones included", because a `done` on a now-closed ticket can be the sole establishing act (`evidence.go`).
- Sorts each lane's events by `(created_at, id)` — total and stable, so derivation is independent of input order (`evidence.go`).

`LaneProgress(lane)` counts a lane's members: `Total` = members neither archived nor deleted, `Done` = those in the `finished` category, `Active` = the member in the `active` category (last such member wins if several). An unseen lane returns the zero value (`evidence.go`). `ScopeProgress(inScope)` is the same `Done`/`Total` count over every lane a predicate admits — the figure `lit next`'s exhaustion message prints for the stopped scope (`evidence.go`).

**Establishing acts and work.** Each of the nine lifecycle verbs has one role in a claim, from the map `roles` (`internal/claims/establish.go`): `establishes` for `start` (taking work) and `done` (the neutral success close — a checkout that just completed a ticket mid-lane still holds the lane); `refreshes` for `move`, work on a ticket already started that takes nothing; and `none` for `close` (with any outcome), `reopen` and the four retention verbs. A verb outside the set — a plain field update (empty action), `created`, `settle`, or an unrecognized verb — reads `none` through the same lookup. An establishing verb is work too, so every verb that takes a lane keeps a claim on it alive. The map covers every verb so an action added to the vocabulary fails a coverage test rather than silently defaulting (`internal/claims/establish_internal_test.go`).

## Freshness

`Freshness{Now, Window}` travels as data — the derivation reads no clock. The single comparison is `Spans(earlier, later) = !earlier.Before(later-Window)`, and `Covers(t)` is `Spans(t, Now)`, i.e. `t >= Now-Window`: **evidence exactly on the boundary is covered** (`internal/claims/derive.go`).

The window comes from config key `claims.freshness_window`, default `"6h"` (`internal/config/config.go`). It is parsed as a duration *string*, deliberately not struct-tag decoded: a bare `72` would weak-decode to 72 nanoseconds, positive and passing validation, expiring every claim instantly. A non-duration value or a non-positive duration is a config error with a message naming the required form (`config.go`). At runtime `Now` is `time.Now()` taken in `gatherCheckouts` (`internal/cli/claims_context.go`).

## Local liveness

A machine can positively prove one thing remotes cannot: that a checkout of *its own workspace* no longer exists. `claims.LocalCheckouts` carries this proof: a workspace id plus the set of live stream tokens (`internal/claims/local.go`). An event is **void** iff its attribution is present *and* its workspace equals this machine's workspace *and* its stream token is not in the live set (`local.go`). An unattributed event can never be void — which also keeps the zero value (empty workspace, empty set) inert. The zero value means "this machine enumerated nothing and proves nothing"; callers that cannot enumerate must pass it, never a guess (`local.go`).

The asymmetry (`local.go`): worktree deletion is a local fact — a claim from a deleted checkout dies here at once; everywhere else (other machines, other clones) it waits out the freshness window. A different clone on the same machine carries a different workspace id and is never pruned. This is proven end to end: after `git worktree remove --force`, the primary's very next derivation reports `Unclaimed` with no waiting and no cleanup step, while a second clone deriving the same evidence still reports `Held` (`internal/app/claims_test.go`).

**Enumeration** runs `git worktree list --porcelain -z` (requires git ≥ 2.36, named in every failure message) and parses NUL-separated fields: `worktree <path>` opens a record; recognized attributes are `branch` (with `refs/heads/` trimmed; empty for detached HEAD), `prunable`, and `bare`; `HEAD`, `locked`, and unknown keys are ignored (`internal/workspace/checkouts.go`). `locked` needs no reading: git already withholds `prunable` from a locked record (`checkouts.go`). Records that are `prunable` or `bare` are dropped as uninhabited — git's judgment, which correctly handles both an `rm -rf`'d worktree (prunable despite its leftover git dir) and a locked worktree on removable media (not prunable despite a missing directory) (`checkouts.go`). A linked worktree's identity is read from its private git dir under the common dir, found by computing from its `gitdir` file the path git lists it at, so the locked worktree whose directory is gone is enumerated live with the token it minted (`checkouts.go`). Zero records is an error (git always lists the current worktree; reporting zero would void every claim), and any per-checkout read failure aborts the whole enumeration rather than silently asserting a checkout is deleted (`checkouts.go`). Checkouts without a minted token are then dropped: a never-mutated checkout carries no token, holds no claim, and voids nothing (`internal/app/claims.go`).

## Derivation: the four-legged predicate

`Derive(evidence, fresh, local)` computes a standing per lane; it writes nothing (`internal/claims/derive.go`). Per lane, `standingOf` runs four legs in dependency order **1, 4, 2, 3** (`derive.go`):

**Leg 1 — the lane is unfinished.** If no member is in play (`InPlay` = not archived/deleted and not finished; see `01-data-model.md`), the lane is `Unclaimed` — a claim on finished work does not exist (`derive.go`). An all-closed lane and a lane whose sole ticket is archived both derive `Unclaimed`.

**Leg 4 — the holder is live as far as this machine can tell.** Events void under `LocalCheckouts` are filtered out *before* asking who established latest — over a clone of the event slice, so one derivation cannot strip events from shared evidence and change a second derivation's answer (`derive.go`). The ordering matters: filtering first means a voided newer `start` falls through to whoever else has standing (the lane reverts to an older establisher's claim) rather than reading unclaimed (`derive.go`). Events from foreign workspaces are never pruned by local liveness, so a foreign holder stays `Held` even when this machine enumerates zero live streams.

**Leg 2 — the holder produced the latest establishing event.** `latestRun` takes the admissible events from the newest one that takes or transfers the lane — found by `latestEstablisherAt`, regardless of attribution (`establish.go`) — as an `establishedRun` (`derive.go`); with none at all, the lane is `Unclaimed` (`derive.go`). An establishing event with no attribution belongs to the public checkout — `model.Attribution`'s zero value — and holds the lane exactly like any other holder: derivation stops at the latest establisher rather than scanning back to an older one, because that older event is positively known to be superseded (`derive.go`). (Contrast: a *void* event is disproven rather than superseded, and is filtered out at leg 4 before leg 2 ever runs.) A repository whose whole history predates attribution derives every lane `Held` by the public checkout, subject to freshness — the public checkout is a real holder, not a way of reading "nobody claimed it." Tenure is assembled from the establisher's timestamp and the newest act of the holder's unbroken run of work in the lane, as an `Activity` (`derive.go`; `establishedRun.lastWork` in the same file, `activityOf` in `standing.go`).

**Leg 3 — the claim is fresh.** If the freshness window does not cover `LastActivity.At`, the standing is `Unclaimed`; otherwise `Held` (`derive.go`). `establishedRun.lastWork` reads the run forward from the establisher and skips those of another attribution and those whose role is `none`; each remaining event extends the run when `Freshness.Spans` reaches from the run's newest act so far to that event, and the first gap longer than the window ends the run (`derive.go`). The moves of a session working one ticket therefore carry its claim through a long stretch as long as no gap exceeds the window: a `start` 80 hours ago followed by moves 60 hours, 40 hours, 20 hours and 30 minutes ago is `Held` under a 24-hour window (`TestWorkRefreshes`). A field edit, a creation, a settle, a close, a reopen or a retention verb by the holder's own checkout continues no run: after a `start` 30 hours ago, any of them 7 hours ago leaves the lane `Unclaimed`, where a move 7 hours ago holds it (`TestOnlyWorkKeepsAClaimAlive`). A claim that lapsed stays lapsed: later work by the same checkout does not revive it, and only a new establishing event takes the lane again — a `start` 47 days ago plus a move now is `Unclaimed`, and a `start` now on top of them is `Held` (`TestALapsedClaimStaysLapsed`, `internal/claims/claims_test.go`). Leg 3 reads nothing about the holder's worktree: an expired claim whose holder's tree is still on disk is `Unclaimed` like any other (`TestExpiredClaimPresenceGrid`).

Summary of the legs (all under a 24 h window; from the pinned test grid):

| Dropped leg | Fixture | Result |
|---|---|---|
| none | `start` by A at −2 h, both streams live | `Held{A}` |
| 1 | all tickets closed, or sole open ticket archived | `Unclaimed` |
| 2 | only `reopen`/`archive`/`close`/bare edits | `Unclaimed` |
| none | A's `start`/`done` at −3 h/−2 h, unattributed `start` at −1 h | `Held{public}` |
| 3 | `start` −72 h, edit −48 h | `Unclaimed` |
| 4 | `start` by A, A's checkout no longer live | `Unclaimed` |

## Gathering the claim context in the CLI

`gatherClaimContext` assembles everything a command needs (`internal/cli/claims_context.go`): it builds evidence from the issue graph the queue was read from — every issue, archived and deleted included (an establishing event can sit on a deleted or archived issue, and evidence assembly refuses partial reads), and each issue's parent — and from every event (`ListAllEvents`); load config; enumerate live checkouts — on enumeration failure it prints `warning: could not enumerate local checkouts (…) — claim liveness check and local addresses skipped, freshness alone governs` and proceeds with the zero `LocalCheckouts`; derive standings with `Now = time.Now()`; and compute `self` as `NewAttribution(stream, workspaceID)` — a never-minted stream collapses to the zero attribution, which reads as "no live claims" with no special branch (`claims_context.go`). It also builds an `addresses` map from attribution to live local checkout (path + branch) that never reaches the shared database and lives only for the process (`claims_context.go`).

Callers: `lit next` and the backlog/workable runner.

## Gates: where claims change behavior

### `lit start` — the takeover gate (the only write gate)

`start` is the only transition with an authorization hook; it runs after the action is built and before the store apply, can abort the transition, and returns the line the start owes after the apply — the transfer notice, or nothing — decided on the lane standing it just read, so the notice needs no second gather (`internal/cli/cli.go`). The issue's lane standing and the caller's own attribution decide the requirement through `relationOf` (`internal/cli/claims_takeover.go`), the one place a standing is read against an identity:

| Standing | Condition | Relation | Requirement |
|---|---|---|---|
| `Held` | held by self (`self.Present() && By == self`) | `laneOurs` | none |
| `Held` | held by another, including the public checkout | `laneHeldForeign` | fresh-confirm |
| `Unclaimed` | — never started, finished, or the claim expired | `laneUnclaimed` | none |

"Self" is this checkout, and "held by self" means the lane's holder is this checkout, whichever session acts in it. A worktree of it, or another clone, reads "held by another." A checkout with no minted token never reads "held by self," even for a hold it recorded itself — the held-by-another row applies instead (`relationOf`, `claims_takeover.go`). The gate runs for `start`, `move` and `done` alike, through `withHoldGate`, which registers the one `--take` flag on all three. There is no row for an expired claim because there is no standing for one: a lane whose claim has aged out is `Unclaimed` to the gate exactly as it is to routing, and `lit start` on it prints nothing about the claim that used to be there. The "stale-informed" requirement that once occupied that row — proceed, but print the lapsed holder's claim line and an advisory to check for unmerged work — is gone with it.

- **None**: proceed; the happy path costs one read of the lane's family and nothing else (`authorizeHold`, `claims_takeover.go`). A transition that would record nothing — a move to the status the ticket is in, a `done` on a ticket already finished — is not gated at all, since it crosses no hold. One invocation enumerates this machine's checkouts once, however many tickets it gates (`withHoldGate`).
- **Fresh-confirm**: with `--take`, at a terminal or not, proceeds and prints `<id> is held by <checkout> (verified: <verb> <issue-id> <age> ago) — taking over (--take)` once the transition has landed. A move does not establish, so its `--take` leaves the hold where it was and says so: `— acting on it without taking it over (--take)`, refusing with `— pass --take to act on it without taking it over` and asking `act on it without taking it over?` (`crossingOf`, `claims_takeover.go`). Without it, a non-interactive stdout refuses (`<id> is held by <checkout> (verified: <verb> <issue-id> <age> ago) — pass --take to take it over`), and an interactive terminal is shown that line and asked `take it over?` with a ` [y/N] ` suffix (`askYesNo`), reading stdin; any answer whose trimmed lowercase form starts with `y` proceeds, anything else fails with `takeover declined` (`confirmFreshTakeover`, `claims_takeover.go`). `<checkout>` is `<path> (<branch>)` for a checkout this machine enumerated, else the stream label (`checkoutAddress`, `claims_render.go`), and the parenthesis is the claim's evidence as the claim line prints it (`claimEvidence`, used by `heldByLine` in `claims_takeover.go`). The `--take` flag's help: "Confirm acting on a ticket whose lane another checkout holds right now (required for non-interactive callers; without it an interactive terminal is prompted instead)" (`claims_takeover.go`).

The transfer notice — `claim transferred: <old> -> <new>`, each side a checkout (`checkoutAddress`, `claims_render.go`) — prints after the apply only when `Apply` reports a handover to another checkout and the lane's standing when `start` looked names the handover's predecessor as its holder: the storage engine returns the `claims.Handover` it recorded (`storage.Applied`, `internal/storage/issues.go`), set by `Claimant.HandoverTo` when the record named a holder and the start changed it (`internal/claims/claimant.go`), and `transferNotice` renders it only when `Handover.Live` finds that holder in the standing (`internal/cli/claims_takeover.go`, `internal/cli/claims_context.go`). The ticket's record keeps naming whoever last started it after that claim is over, so a start announces no transfer when nobody holds the lane (the claim expired, or the lane is finished) or when a later start elsewhere in the lane put another checkout there. A start that changes only the assignee in the holder's own checkout moves no hold and announces nothing. An expired claim transfers nothing.

Proven over two real clones and a git remote: the second clone's plain `start` fails naming `--take` and `claimed`; with `--take` it succeeds printing "taking over"; a subsequent `start` on the now-transferred lane prompts nothing (`internal/cli/claims_takeover_e2e_test.go`). With the freshness window forced to 1 ms so the first clone's claim has expired, the second clone's plain `start` succeeds and prints none of `claimed`, `stale`, `check for unmerged`, `take`, or `claim transferred` (`TestStartOnAnExpiredForeignClaimIsSilent`).

### `lit next` — claim-aware routing (a read gate)

`next` routes over rows in rank order to one of seven sealed outcomes (`internal/cli/next_route.go`). It is registered `app.AccessRead` (`internal/cli/register.go`) and writes nothing: it claims no lane and starts no ticket, so every line it prints either reports a state that already holds or is advice about a command the reader has yet to run (`internal/cli/next.go`).

| Outcome | Carries | Meaning |
|---|---|---|
| `ServedFromClaim` | `Row` | a startable ticket in a lane this checkout already holds |
| `ResumedOwnWork` | `Row` | a ticket already in flight in a lane this checkout holds, handed back — announced in one of two sentences, below |
| `ServedFromEpicLane` | `Row`, `Lane model.LaneID` | a pick from a different lane of an epic this checkout already holds a lane in |
| `ServedFromNewLane` | `poolPick` (`Row`, `Lane model.LaneID`, `Scope focusScope`) | a pick in a lane this checkout does not hold — from the global pool (step 4); `Scope` is the focus scope the pool was narrowed by |
| `ServedFromDependency` | `Row`, `Lane model.LaneID`, `Gates string` | an on-path dependency (step 1b): a pick outside our lanes that unblocks one of our own rows, `Gates` naming the row it unblocks |
| `Exhausted` | `Epics`, `Blocked`, `Held` | the checkout's own epic(s) have open work, none of it reachable; returned as an error |
| `NoWork` | `Unreachable` | the global pool produced nothing; returned as an error |

`ServedFromEpicLane` carries exactly `Row` and `Lane`; there is no `Epic` field, because the epic is `Lane.Epic()` and storing it beside the lane was two clocks for one fact. `ServedFromNewLane` likewise carries a `model.LaneID`, not a pre-rendered string.

**Precedence** (`routeNext`, `next_route.go`). `ownScope` (`next_route.go`) derives the checkout's own lanes and epics from the **standings**, not from the gathered rows: a lane is held whether or not any of its tickets is workable, and one whose tickets are all closed gathers no rows, so deriving ownership from the rows would drop the whole self-aware branch. `routeNext` receives the whole workable queue and the run's filter as `asked` (`storage.IssueCriteria`); the filter decides which rows may be served and nothing else, so every walk reads every row. A checkout holding at least one lane tries, in order: **step 1**, its own lanes, accepting `{serveWork, resumeWork}` and yielding `ResumedOwnWork` or `ServedFromClaim`; **step 1b**, the work toward an on-path dependency outside our lanes that gates one of them — the dependency itself, or a ticket under it when it is an epic (`onPathDependency`, `next_route.go`) — yielding `ServedFromDependency`, since starting it would establish a claim on a lane we do not hold, and `Gates` carries the blocked row it unblocks and `Blocker` the dependency so the pick can say what it is for; **step 2**, the rest of our epic in lanes we do not already hold, accepting `serveWork` and yielding `ServedFromEpicLane`; **step 2b**, `onPathDependency` again over our lanes and our whole epic, yielding `ServedFromDependency`; **step 3**, `Narrowed` when steps 1–2b over the whole queue would serve a row the filter leaves out — `Hidden` is that row — carried with the pool's pick as `ServedPastNarrowing`; otherwise `Exhausted`, carried with the focus-scoped global pool's pick as `ServedPastExhaustion`; each returned alone only when the pool has no pick the filter selects, and `Exhausted` then carries as `Narrowing` the pool's pick over the whole queue, if any. The pool's pick is outside our epic by construction: steps 1 and 2 took every `serveWork` row the filter selects in our lanes and our epic, and the pool's pick serves only rows the filter selects. A checkout holding no lanes starts instead at **step 4**, the focus-scoped global pool (`--all` routes over the whole queue), which accepts `serveWork` and yields `ServedFromNewLane`, otherwise `Narrowed` when the pool over the whole queue has a pick, otherwise `NoWork` — whose `Unreachable` carries both the rows the walk passed over and the rows the scope withheld, because "nothing is startable" and "nothing on your focus path is startable" are different answers.

**Admission** is `capacityFor` (`next_route.go`), reading the row's category (`active` or not), the lane's relation to this checkout (`relationOf`, `internal/cli/claims_takeover.go`), and its readiness classification, and returning one of three capacities (`next_route.go`): `routeAround`, `serveWork`, `resumeWork`. `relationOf` matches a lane's holder to `self` only when `self.Present()` — a checkout with no minted token is never `laneOurs`, even for a lane the public checkout itself holds, because a zero `self` equal to a zero holder proves nothing about whose lane it is. The table: `laneHeldForeign` is `routeAround` whatever the row, and so is a row the `external` label holds, in any state, because the label says no work in this repository moves it; a row not in progress is `serveWork` when ready and `routeAround` otherwise, in any lane the checkout may act in; an in-progress row is `resumeWork` in a lane this checkout holds and `serveWork` in a lane nobody holds, because an in-flight row in an unheld lane is abandoned by definition — whoever started it no longer holds a claim there. The orphan annotation (the row's own quiet clock) does not enter routing; `lit backlog` and `lit orphaned` still read it as a description of the row. `accept` is a set and never a preference order: rank order is the only tiebreak routing applies, and ranking capacities against each other would reintroduce the symptom the set fixed — the backlog's #1 row, abandoned in flight, passed over for a lower-ranked leaf that was merely ready.

Servability does not require the `not_started` category. Step 1 accepts `resumeWork`, so an active row in the checkout's own lane is handed back to resume, and an active row in a lane nobody holds is served, which surfaces every orphan and the ticket the checkout is working (`capacityFor`, `next_route.go`).

`Exhausted`, `Narrowed` and `NoWork` implement `error` and travel outward as themselves rather than being rendered into a generic error, which is what keeps the exit-code and reason sinks reading the routing verdict instead of a copy that could drift. All three exit **6** (`ExitNoWork`, `internal/cli/exit.go`), with reasons `scope_exhausted`, `scope_narrowed` and `no_ready_work` (`internal/cli/error_output.go`). Six rather than `ExitGeneric`, because a caller looping `lit next` has to tell "stop, there is nothing for you" from "lit is broken" without parsing the English; not `ExitOK`, because for `lit next` 0 means a ticket is on stdout, and exiting 0 with no row would hand the caller a success-shaped void.

The `Exhausted` and `NoWork` diagnostics are written in `reachKind`, which says what one row is to this checkout right now: `reachAwaitingOutside`, `reachNotReady`, `reachHeldByItself`, `reachHeldFresh`, and `reachTakeable`. Neither diagnostic reports `reachTakeable`, which steps 1b and 2b serve, and it bounds `reachNotes`, so neither has words for it. A dependency with no work in view is the exhaustion diagnostic's alone and a row a focus label withheld the pool's; each is a list of its own, not a kind. A bool here read "takeable or not", so a row outside the run's filtered view, or one not startable itself, rendered as the one reason the message named: claimed by another checkout. Exhaustion asks `reachKind` of the dependencies gating our scope; an empty global pool asks it of every row the walk went past. Each clause names at most twelve ids and says how many it left out (`maxNamedPerKind`, `next_route.go`); the per-kind wordings and both error formats are in inventory-claims.md §9.2.

After routing, `next` prints the advice line above any pick that would establish a claim — naming what running `lit start` would lock rather than what `next` did, since reporting an act is the one thing a read-only command must not do — then the ticket summary with its claim line, and dispatches the pulled-ticket workflow occasion (`next.go`, `startAdvice` at `next.go`). A pick the global pool served closes the advice line on the focus it was drawn under when a `focus` label narrowed the pool (`poolPick.advice`, `next.go`).

`ResumedOwnWork` is the one outcome whose announcement is not `startAdvice`'s: it reports a state rather than advising a command, and it is written by `resumeAdvice` (`next.go`): `<id> is already in progress in a lane you hold — continue where you left off`, or, when another checkout started the row (a sibling inherited by taking the lane), `<id> is already in progress in a lane you hold, started by <checkout> — read its history before you continue it`. The row's assignee is not read.

A lane has one holder: the checkout of its latest establishing event. Every session running in one checkout holds that checkout's lanes, so a fresh session inherits its predecessor's work with no re-briefing and no `--take`. Nothing here adjudicates whether the named holder is still running: claims carry a freshness window with no liveness probe by design (see "Finding a claimant" above), and the row's assignee is not read.

`next` reads no identity: the row's starter is compared against this checkout, and its own `--assignee` narrows the view and is never read as an identity.

### Render-only surfaces

`lit backlog` prints the claim line (indented, between an active row's `<status>: <age>` line and the `unblocks:` line), and `lit next`'s summary block prints it between `blocked by` and `unblocks` (`internal/cli/backlog.go`, `internal/cli/ready_state.go`). `lit show` prints its ticket's lane claim line, when the lane is held, after the status/assignee (or container progress) block: `laneClaimLines` (`internal/cli/claims_context.go`) reads the lane's family (`LaneFamily`, `claims.NewLane`) and this machine's checkouts (`gatherCheckouts`), takes `Lane.Standing`, and renders a `Held` one through `claimLineOf`; `printIssueDetail` prints the lines (`internal/cli/output.go`). No other command consults standings; every other consumer of the claim context uses it only for rendering.

## Rendering the claim line

`formatClaimLine` renders `Held` only — an `Unclaimed` lane renders no line at all, and a lane whose claim has expired is `Unclaimed`, so nothing is printed about the claim that used to be there even when its holder's worktree is still on this machine and resolvable (`internal/cli/claims_render.go`; pinned by `TestFormatClaimLineExpiredClaimRendersNothingEvenWithAnAddress`). The line (`claimLineOf`) joins with ` · `: the holder badge, the claim's evidence, and lane progress when the lane has members.

- **Holder badge** (`claimPrefix`, `claims_render.go`): whose checkout holds the lane, as seen from the reading checkout. The reader's own (`relationOf` in `claims_takeover.go` says `laneOurs`, the same judge the hold gate asks): `claimed by this checkout`. Another checkout that resolves to a live local worktree: `claimed by another checkout on this machine: <path> (<branch>)` — branch shown as `detached HEAD` when empty. Another identified holder: `claimed elsewhere: <name>`, where `nameCheckout` (`claims_render.go`) gives the stream's short token. The public checkout: `claimed: the public checkout (unaddressed)`; it never reads as this checkout, because `relationOf` requires the reader to be identified. There is no `(stale)` or `(locked)` tag.
- **Evidence** (`claimEvidence`, `claims_render.go`): `verified: <verb> <issue-id> <age> ago`, from `LastActivity` — `<verb>` is `string(Action)`, the event's verb as `lit history` records it: `start`, `done` or `move`; `<age>` is the coarse duration since `LastActivity.At`. The hold gate's `heldByLine` prints the same text.
- **Lane progress** (`claims_render.go`): `""` for an empty lane; `<active-id> in progress, <done>/<total> done` when a member is active; else `<done>/<total> done`.
- **Short streams**: tokens truncated to the first 8 characters for display — a nicety, not a privacy measure, since the full token is already opaque (`nameCheckout`, `claims_render.go`).
- **Coarse durations** (`internal/cli/output.go`): ≥ 48 h → `N days`; ≥ 2 h → `N hours`; ≥ 2 m → `N minutes`; else `under a minute`.

The two tiers are deliberate: the dossier (holder, freshness, progress) comes entirely from shared synced data and renders identically on any clone; the local path/branch renders only on the machine that enumerated the holder's worktree (`claims_render.go`).

## The `internal/app` service layer

`internal/app` is the seam between the CLI and the store: two files, and this complete surface (`internal/app/app.go`, `internal/app/claims.go`).

- **`App`** — `{Workspace workspace.Info; Store storage.Store; Stream workspace.StreamID}`. `Stream` is always present under write access (minted on the checkout's first mutating command); present under read access only if an earlier mutation minted it — absence is the honest report that the checkout holds no claim (`app.go`).
- **`Open(ctx, cwd, mode)`** — in order: validate the mode by table lookup (unknown, including `""`, → `invalid access mode`); resolve the workspace from cwd; open the store engine (write mode bootstraps a missing database; read mode fails with "not initialized"); resolve the stream identity *after* the store opens, so a command that cannot reach its store mints nothing; on identity failure close the store (which also releases the workspace lock) and join both errors; call `AttributeTo` unconditionally (`app.go`). A malformed token file fails the open with a "malformed" diagnosis and releases the store — proven by a repaired second open succeeding.
- **`OpenLocationForRead(ctx, loc)`** — opens a store at an already-derived location, bypassing cwd git resolution; the cross-project primitive for aggregating over many stores. Reads the foreign store's `workspace_id` from its own `config.json` (a pure read), always opens read-only (so the foreign store gets the shared lock, never a second read-write engine the embedded driver would reject), mints no identity, and stamps nothing (`app.go`).
- **`Close()`** — `Store.Close()` (`app.go`).
- **`LocalCheckouts()`** — enumerates live checkouts and scopes them to this workspace id; on error returns the zero value *and* the error — it reports what it proved or that it proved nothing (`claims.go`).

The package emits no events and publishes no observer surface.

## Privacy invariants

- Both halves of an attribution are opaque by mandate; nothing user-, host-, or path-shaped travels there, because the database syncs to shared remotes. Resolving a token to a physical checkout happens only on the machine that owns it (`internal/model/model.go`).
- The stream token is deliberately meaningless — no directory, hostname, or username material (`internal/workspace/stream.go`).
- The `--by` fallback is `""` (normalized to `"unknown"`), the old `$USER` default having been removed as an invariant violation (`internal/cli/cli.go`).
- Checkout paths and branches stay on the local machine; the address map lives only for the process (`internal/workspace/checkouts.go`, `internal/cli/claims_context.go`).
- A different clone on the same machine has a different workspace id, so this machine's enumeration never speaks to its claims (`internal/app/claims.go`).
