# Behavioral inventory — claims / assignment subsystem

All paths relative to `/Users/bmf/code/links-issue-tracker`. Every claim below carries a `file:line` citation. Derived from Go source only.

---

## 1. What a claim IS

### 1.1 Nothing is stored

A claim is a *read-time derivation* over records the database already holds. `internal/claims/evidence.go` states the package "derives, at read time, which checkout is working which lane. Nothing here is stored." The package imports only `cmp`, `fmt`, `slices`, `time`, `strings`, and `internal/model` (`internal/claims/evidence.go`, `internal/claims/derive.go`); it reads no clock, no store, no filesystem — the clock reading arrives as data (`internal/claims/derive.go`).

There is no claims table, no claim row, no claim file. The only persisted footprint is `model.Attribution` stamped on each `model.IssueEvent` (`internal/model/model.go`).

### 1.2 The persisted primitive: `model.Attribution`

```go
type Attribution struct {
	stream    string
	workspace string
}
```
`internal/model/model.go`.

- Both halves unexported; `NewAttribution` is the only constructor (`internal/model/model.go`).
- `NewAttribution(stream, workspace)` returns the zero value if **either** half is empty — "complete pair or nothing" (`internal/model/model.go`). The collapse is silent by design (`internal/model/model.go`).
- Accessors: `Stream()`, `Workspace()` (`internal/model/model.go`); `IsZero()` = `a == Attribution{}` (`internal/model/model.go`); `Present()` = `!IsZero()` (`internal/model/model.go`).
- Wire form is a separate struct ``attributionWire{Stream string `json:"stream,omitempty"`; Workspace string `json:"workspace,omitempty"`}`` (`internal/model/model.go`), marshalled at `internal/model/model.go`.
- `UnmarshalJSON` routes through `NewAttribution`, so `{"stream":"x"}` with no workspace decodes to the absent pair (`internal/model/model.go`).
- Absence is a permanent legal state: attribution is never backfilled onto events that predate the feature (`internal/model/model.go`).
- Field on the event: `` Attribution Attribution `json:"attribution,omitzero"` `` (`internal/model/model.go`) — `omitzero` consults `IsZero`, so an unattributed event writes no attribution object at all (`internal/model/model.go`).

### 1.3 The derived value: `Standing`

Sealed sum with two variants, discriminated by unexported marker `isStanding()` (`internal/claims/standing.go`):

- `Unclaimed struct{}` — no holder: never started, finished, or the claim's evidence has aged out (`internal/claims/standing.go`).
- `Held struct { Tenure }` (`internal/claims/standing.go`).

There is no variant for an expired claim: an expired claim is not a claim, and the type has nowhere to record that one existed.

`Tenure`:
```go
type Tenure struct {
	By           model.Attribution
	Since        time.Time
	LastActivity Activity
}

type Activity struct {
	Action  model.ActionName
	IssueID model.ID
	At      time.Time
}
```
`internal/claims/standing.go`. `Since` = timestamp of the establishing event that put the holder there; `LastActivity` = the newest act of the holder checkout's unbroken run of work in the lane (§6, `establishedRun.lastWork`), and freshness is measured against `LastActivity.At`, not `Since` (`internal/claims/standing.go`). `Activity` is what a claim's evidence names: the event's `Action` as a `model.ActionName` (a verb §3.3 counts as work, never an edit's empty one), its `IssueID`, and its `CreatedAt` as `At`, built by `activityOf(event)` (`internal/claims/standing.go`).

`Standings map[model.LaneID]Standing` with total read `Of(lane)`: a missing key returns `Unclaimed{}` rather than a nil interface (`internal/claims/standing.go`).

### 1.4 The unit a claim is held over: `model.LaneID`

```go
type LaneID struct { epic string; key string; solo bool }
```
`internal/model/model.go`. Fields unexported; `LaneOf` is the only constructor (`internal/model/model.go`).

`LaneOf(issue, parent)` (`internal/model/model.go`):
- `parent == nil` **or** `!parent.IsContainer()` → `LaneID{key: issue.ID, solo: true}` (a "lane of one" — a top-level epic under containment; a leaf reaches this arm only from restored data).
- otherwise → `LaneID{epic: parent.ID, key: issue.Lane}`. An epic that declares no lanes is exactly one lane keyed by `""` (`internal/model/model.go`).

`Epic()` / `Key()` accessors at `internal/model/model.go`. `String()`: solo → bare key; otherwise `epic + "#" + key`, so an epic's unnamed default lane renders `"E#"` (`internal/model/model.go`).

Test coverage of the three shapes: epic-major lanes `TestLaneGranularity` (`internal/claims/claims_test.go`), cross-epic `TestCrossEpicDependencyClaimsOnlyItsOwnLane` (`internal/claims/claims_test.go`), solo `TestParentlessTicketIsItsOwnLane` (`internal/claims/claims_test.go`).

---

## 2. Identity derivation

There are **two distinct identity systems**, and they do not share a value:

| system | value | where it lives | who reads it |
|---|---|---|---|
| checkout identity (claims) | `workspace.StreamID` + workspace id | `<private git dir>/lit-stream` (local only) | claim derivation |
| acting identity (assignee/actor strings) | `claude_<session>` / flag value | flags + `CLAUDE_CODE_SESSION_ID` | `Issue.Assignee`, `IssueEvent.Actor`, `CreatedBy` |

### 2.1 Checkout identity — `StreamID`

- `type StreamID struct{ value string }`, unexported field so no arbitrary string can become one (`internal/workspace/stream.go`). `Value()`, `Present()` = `value != ""`.
- Zero value means "this checkout has never minted a token" and is a legitimate state, not an error (`internal/workspace/stream.go`).
- Storage file name: `lit-stream` (`internal/workspace/stream.go`), stored in the checkout's **private** git dir (`--git-dir`), never the common dir — so every worktree of a repo shares one backlog but carries a distinct token, and `git worktree remove` deletes the token with the directory (`internal/workspace/stream.go`).
- Entropy: 8 bytes from `crypto/rand` (`internal/workspace/stream.go`), unpadded base32 (`internal/workspace/stream.go`), lowercased → alphabet `[a-z2-7]`, length `(8*8+4)/5 = 13` characters (`internal/workspace/stream.go`).
- File content is the token plus a trailing newline (`internal/workspace/stream.go`); file mode set explicitly to `0644` (`internal/workspace/stream.go`).

**`ReadStream(privateGitDir)`** (`internal/workspace/stream.go`):
- Missing file → zero `StreamID`, nil error.
- Any other read error → wrapped error `read stream id %q: %w`.
- Present file → `parseStreamToken`.

**`parseStreamToken`** (`internal/workspace/stream.go`): trims whitespace; rejects anything not exactly 13 chars ("expected %d characters, found %d") and any character outside `a-z`/`2-7` ("character %q is outside the token alphabet"). Error text always appends the remedy: `delete the file to mint a fresh identity for this checkout (work already recorded under the old identity keeps it, and any lane this checkout held is released)` (`internal/workspace/stream.go`). Never self-heals (`internal/workspace/stream.go`).

**`EnsureStream(privateGitDir)`** (`internal/workspace/stream.go`): read-first fast path; if absent, `publishStreamToken`, then re-read; if still absent after publishing → error `stream id %q vanished immediately after it was written`. The FILE, never the freshly-minted candidate, decides identity (`internal/workspace/stream.go`).

**`publishStreamToken`** (`internal/workspace/stream.go`): mints token → `os.CreateTemp` in the same directory → write + `Chmod(0644)` + `Sync` + `Close` → `os.Link(temp, final)`. `os.ErrExist` from the link is a **success** (a racing caller already published) (`internal/workspace/stream.go`). Any other link failure produces an error naming the hard-link requirement explicitly (`internal/workspace/stream.go`). Temp file removed via `defer` on all paths (`internal/workspace/stream.go`). The directory entry is deliberately not fsynced (`internal/workspace/stream.go`).

### 2.2 Which commands mint

`app.AccessMode` is `"read"` or `"write"` (`internal/app/app.go`). The mapping table:

```go
var accessContracts = map[AccessMode]accessContract{
	AccessRead:  {mode: engine.ReadOnly, resolveStream: workspace.ReadStream},
	AccessWrite: {mode: engine.ReadWrite, resolveStream: workspace.EnsureStream},
}
```
`internal/app/app.go`. Store access mode and identity minting are paired in one value so they cannot disagree (`internal/app/app.go`).

Behavioral consequences pinned by test: a write-mode open mints; a read-mode open in a never-mutated checkout mints nothing, and a *second* read still finds nothing (`internal/app/app_test.go`); a read-mode open after a write sees exactly the minted token (`internal/app/app_test.go`); two worktrees never share an identity (`internal/app/app_test.go`).

### 2.3 The pair reaching the database

`app.Open` calls `st.AttributeTo(stream.Value())` unconditionally for both modes (`internal/app/app.go`). `Store.AttributeTo` pairs the raw token with the store's own workspace id: `s.attribution = model.NewAttribution(streamToken, s.workspaceID)` (`internal/store/store.go`). An empty token leaves the store unattributed rather than half-attributed (`internal/store/store.go`). Stamping happens at `newEvent`, which mints every event the store writes (`internal/store/store.go`). The callers of `AttributeTo` are `app.Open` and `lit sync reconcile resolve`, which attributes the sync engine with `workspace.EnsureStream`'s token before it lands the agent's merged text (`internal/cli/sync_reconcile_cmd.go`); the other sync verbs, `RebuildCandidate`, adopt, upgrade, and `OpenLocationForRead` do not stamp — they read, or replay dumps through the events declaration's encode (`model.Events()`), which writes the attribution the event carries and so preserves the producer's (`internal/store/store.go`; `internal/model/record_collections.go`). The interface is `storage.Attributor` (`internal/storage/contract.go`).

Workspace id source: `Info.WorkspaceID` (`internal/workspace/workspace.go`), read from config (`internal/workspace/workspace.go`), generated as a UUID at init (`internal/workspace/workspace.go`).

Cross-clone proof: attribution survives a real git-remote round trip and a second clone sees the producer's exact pair, never re-stamped (`internal/cli/claims_attribution_test.go`).

### 2.4 Acting identity — `resolveIdentity` (assignee and event actor)

```go
func resolveIdentity(env environ.Env, explicit string) string {
	if sessionID := strings.TrimSpace(env.Get("CLAUDE_CODE_SESSION_ID")); sessionID != "" {
		return "claude_" + sessionID
	}
	return strings.TrimSpace(explicit)
}
```
`internal/cli/cli.go`.

Precedence, exactly: **`CLAUDE_CODE_SESSION_ID` (trimmed, non-empty) always wins** and yields `"claude_" + sessionID` regardless of any flag; otherwise the caller's explicit value, trimmed; otherwise `""` (`internal/cli/cli.go`).

- Assignee on `start`: the action is built as `model.Start{Assignee: actor}`, where `actor` is the identity `transitionLeaf` resolves once from `--by` and hands to the builder `registerFlags` returned (`internal/cli/cli.go`).
- Actor flag: `--by`, empty default, help string `byUsage`, registered by `registerActor` which never exposes the raw pointer — every read passes through `resolveIdentity` (`internal/cli/cli.go`). `os.Getenv("USER")` was deliberately removed as a privacy violation; the fallback is `""`, normalized by the store to the opaque `"unknown"` (`internal/cli/cli.go`).
- Applied in `transitionLeaf`: the same `actor` goes to `Store.Apply(ctx, issueID, storage.Change{Action: action, Actor: actor, Reason: *reason})` (`internal/cli/cli.go`).
- Every relation/label/bulk verb resolves through the same rule; tests pin `label add`, `parent set`, `dep add`, `bulk label add`, `bulk close` to `"claude_" + sessionID` and assert raw `$USER` never lands in `CreatedBy`/`Actor` (`internal/cli/attribution_test.go`, helpers).
- `Start` is the only lifecycle action that rewrites the assignee: `type Start struct{ Assignee string; Reclaim bool }` (`internal/model/lifecycle/action.go`), `Target(set) (Category, error)` = `Active` (`internal/model/lifecycle/action.go`). `Issue.Assignee` is orthogonal to the status machine (`internal/model/model.go`).

Note the interaction pinned by test: because the env var overrides `--by`, an e2e test must clear `CLAUDE_CODE_SESSION_ID` or both checkouts flatten to one assignee and a same-state `start` becomes a documented no-op in `store.Apply`, so the claim never transfers (`internal/cli/claims_takeover_e2e_test.go`).

---

## 3. Evidence assembly

### 3.1 `Evidence`

```go
type Evidence struct {
	members map[model.LaneID][]model.Issue
	events  map[model.LaneID][]model.IssueEvent
}
```
`internal/claims/evidence.go`.

**`NewEvidence(issues, parents, events)`** (`internal/claims/evidence.go`):
1. For each issue: `lane := model.LaneOf(issue, parents[issue.ID])`; record `lanes[issue.ID] = lane`; append to `members[lane]`. An issue absent from `parents`, or mapped to nil, is parentless.
2. For each event: look up `lanes[event.IssueID]`. If unknown → **error**, verbatim: `claims: event %s belongs to issue %s, which was not among the %d issues supplied: claim derivation needs every issue the events touch, closed ones included` (`internal/claims/evidence.go`). Rationale: a `done` on a now-closed ticket can be the sole establishing act. Pinned by `TestEvidenceRefusesAPartialRead` (`internal/claims/claims_test.go`).
3. Sort each lane's events by `cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))` — timestamp first, id as the tiebreak; total and stable (`internal/claims/evidence.go`). Order-independence of the input pinned by `TestDeriveIsOrderIndependent` (`internal/claims/claims_test.go`).

`Lanes()` returns every lane in the members map, unordered (`internal/claims/evidence.go`).

### 3.2 `LaneProgress`

```go
type Progress struct{ Done, Total int }
type LaneProgress struct { Progress; Active *model.Issue }
```
`internal/claims/evidence.go`.

`Evidence.LaneProgress(lane)` (`internal/claims/evidence.go`): iterate `members[lane]`; `Total++` for every member; `Done++` when `issue.Category() == model.CategoryFinished`; `Active` set to a copy of the member whose category is `model.CategoryActive` (last such member wins, since it is assigned unconditionally in the loop). A lane the evidence never saw returns the zero value (`Total 0`), matching `Standings.Of`'s totality convention (`internal/claims/evidence.go`).

`Evidence.ScopeProgress(inScope)` (`internal/claims/evidence.go`): the same count over the members of every lane `inScope` admits, as one set, returning only the `Progress` — no `Active`, since a scope can hold an active member in each lane. `lit next` reads it for the scope an exhaustion names (`routeNext`, `internal/cli/next_route.go`).

Pinned: finished+active+not-started lane → `{Done:1, Total:3, Active:T2}` (`internal/claims/evidence_progress_test.go`); no active member → `Active == nil`; unseen lane → zero.

### 3.3 What an act does to a claim

```go
type role int

const (
	none role = iota
	refreshes
	establishes
)

var roles = map[model.ActionName]role{
	model.ActionStart: establishes,
	model.ActionDone:  establishes,
	model.ActionMove:  refreshes,

	model.ActionClose:     none,
	model.ActionReopen:    none,
	model.ActionArchive:   none,
	model.ActionUnarchive: none,
	model.ActionDelete:    none,
	model.ActionRestore:   none,
}
```
`internal/claims/establish.go`.

- **Two verbs establish**: `start` and `done` (`internal/claims/establish.go`). `start` is the act of taking work; `done` is the neutral success close, so a checkout that just completed a ticket mid-lane still holds the lane (`internal/claims/establish.go`).
- **One more verb is work**: `move`, a ticket advancing through the statuses of its category. It refreshes a claim of its checkout and takes nothing (`internal/claims/establish.go`).
- `close` (which carries an Outcome: duplicate/superseded/obsolete/wontfix), `reopen`, and the four retention verbs are `none`: they neither take a lane nor keep a claim alive (`internal/claims/establish.go`).
- The roles nest: an establishing verb is work too, so no verb takes a lane without counting as work on the claim it takes (`internal/claims/establish.go`).
- `roleOf(event)` looks up `roles[model.ActionName(event.Action)]`; an empty `Action` (plain field update), `created`, `settle`, and an unrecognized verb all read `none` through the same lookup (`internal/claims/establish.go`). Pinned by `TestAVerbOutsideTheSetIsNoPartOfAClaim` (`internal/claims/establish_internal_test.go`).
- `Establishes(name)` is `roles[name] == establishes`; the hold gate reads it to say whether `--take` takes the lane over (`crossingOf`, `internal/cli/claims_takeover.go`).
- A map rather than a switch so `TestRolesCoverEveryAction` can assert every verb in `model.Actions()` is classified and that the map names no retired verb (`internal/claims/establish_internal_test.go`). `TestTheRoleOfEachVerb` pins the exact classification.
- Actions vocabulary: `ActionStart = "start"` etc. (`internal/model/lifecycle/lifecycle.go`), sealed list at `internal/model/lifecycle/lifecycle.go`.

---

## 4. Freshness and the clock

```go
type Freshness struct { Now time.Time; Window time.Duration }
func (f Freshness) Covers(t time.Time) bool { return f.Spans(t, f.Now) }
func (f Freshness) Spans(earlier, later time.Time) bool { return !earlier.Before(later.Add(-f.Window)) }
```
`internal/claims/derive.go`.

- Both the clock reading and the window travel as data; the derivation reads no clock (`internal/claims/derive.go`).
- **Boundary rule: evidence exactly on the boundary is covered** — `!t.Before(Now-Window)`, i.e. `t >= Now-Window` (`internal/claims/derive.go`).
- `Spans` is the one comparison of the window against a timestamp: `Covers` is `Spans` with `Now` as the later end, and a run's gap is `Spans` between two of its acts (`internal/claims/derive.go`).
- `Covers` is the single place a timestamp is compared against the window (`internal/claims/derive.go`).

**Configuration**: `claims.freshness_window`, default `"6h"` (`internal/config/config.go`). Field `ClaimsConfig.FreshnessWindow time.Duration` with `mapstructure:"-"` — deliberately NOT struct-tag decoded (`internal/config/config.go`). Parsed once by `parseFreshnessWindow` (`internal/config/config.go`):
- `time.ParseDuration(raw)` failure → `config: claims.freshness_window must be a duration with a unit, like "72h" or "90m" (got %q): %w` (`internal/config/config.go`).
- `window <= 0` → `config: claims.freshness_window must be positive, got %s` (`internal/config/config.go`).
- The reason for string parsing: viper weak-decoding a bare `72` would land as 72 **nanoseconds**, positive and passing validation, expiring every claim instantly (`internal/config/config.go`).

**Where `Now` comes from at runtime**: `claims.Freshness{Now: time.Now(), Window: cfg.Claims.FreshnessWindow}` in `gatherCheckouts` (`internal/cli/claims_context.go`).

E2E manipulation of the window: a test commits and applies a `.lit/config.toml` containing `[claims]\nfreshness_window = "1ms"\n` (`writeCheckoutProject`) and sleeps 50 ms (`internal/cli/claims_takeover_e2e_test.go`).

---

## 5. Local liveness

### 5.1 `claims.LocalCheckouts`

```go
type LocalCheckouts struct { workspace string; live map[string]struct{} }
```
`internal/claims/local.go`. Constructed by `NewLocalCheckouts(workspaceID string, liveStreams []string)`, which records each live checkout by the stream token it holds (`internal/claims/local.go`).

**Zero value = "this machine has enumerated nothing and therefore proves nothing"**; it voids nothing, which is the "where uncheckable, assume live and let freshness govern" default (`internal/claims/local.go`). Callers that cannot enumerate must pass the zero value, never a guess (`internal/claims/local.go`).

**`Void(at model.Attribution) bool`** (`internal/claims/local.go`):
```go
return at.Present() && at.Workspace() == l.workspace && !l.live[at.Stream().Raw()]
```
So an event is void iff: attribution present **and** its workspace equals this machine's workspace **and** its stream token is not in the live set. An unattributed event can never be void, which also keeps the zero `LocalCheckouts` inert (its empty workspace would otherwise match an absent pair's empty workspace) (`internal/claims/local.go`).

Asymmetry, stated at `internal/claims/local.go`: worktree deletion is a local fact; a claim from a deleted checkout dies here at once, everywhere else waits out the freshness window; a different clone on the same machine carries a different workspace id and is never pruned.

Pinned by `TestLocalCheckoutsScopesTokensToThisWorkspace`: a token of *this* workspace belonging to no live checkout is void; the same token under another workspace id is not; the current checkout's own pair is not (`internal/app/claims_test.go`).

### 5.2 Enumeration — `workspace.LiveCheckouts`

```go
type Checkout struct { Stream StreamID; Path string; Branch string }
```
`internal/workspace/checkouts.go`. `Branch` empty for detached HEAD (`internal/workspace/checkouts.go`). Nothing is stored; the value is re-derived per enumeration (`internal/workspace/checkouts.go`).

`LiveCheckouts(ws)` (`internal/workspace/checkouts.go`), run in `ws.RootDir`:
1. Runs `git worktree list --porcelain -z` with `context.Background()`. On failure the error names the git ≥ 2.36 requirement on **every** failure and is deliberately not routed through `classifyGitError`.
2. `parseWorktreeList`, then `slices.DeleteFunc(records, worktreeRecord.uninhabited)`.
3. For each remaining record: `record.gitDir(ws.GitCommonDir, privateGitDirs)`, read with no git subprocess — the main worktree (git lists it first) is the common dir, because git lists it at the git dir itself in a submodule or `--separate-git-dir` clone, where no `.git` entry exists; a linked worktree's is its private git dir under `<common-dir>/worktrees/`, from an index of every private git dir keyed by the path git lists for it, computed from its `gitdir` file (`indexPrivateGitDirs`; an entry whose `gitdir` git cannot list from is left out when unlocked, as git prunes it, and is an error when locked, as git keeps it; a listed record no private git dir names, or two name, is an error) — then `ReadStream(privateGitDir)`; any failure aborts the **whole** enumeration rather than dropping the checkout, because dropping it would silently assert the checkout is deleted (rationale).

`worktreeRecord{path, main, branch, prunable, bare}` (`internal/workspace/checkouts.go`); `uninhabited() = prunable || bare`. A worktree deleted with `rm -rf` leaves its private git dir behind, so filesystem listing would report it alive — git reports it `prunable`; a *locked* worktree is not prunable even with a missing directory (removable media), and this inherits git's judgment; its identity is read from its private git dir, so it is enumerated live (`internal/workspace/checkouts.go`).

`parseWorktreeList` (`internal/workspace/checkouts.go`): splits on `\x00`; `strings.Cut(field, " ")` on the FIRST space only; `worktree <path>` opens a record, the first one marked `main`; empty field skipped; an attribute field before any `worktree` field → error `git worktree list --porcelain -z opened with %q, which is not a 'worktree <path>' field`. Recognized attributes: `branch` (with `refs/heads/` prefix trimmed), `prunable`, `bare`; `HEAD`, `locked`, and unknown keys ignored (documented). `locked` needs no reading: git already withholds `prunable` from a locked record. Zero records → error `git worktree list --porcelain -z named no worktrees at all`, because git always lists the current worktree and reporting zero would void every claim.

### 5.3 `app.App.LocalCheckouts` (the boundary)

`internal/app/claims.go`:
```go
checkouts, err := workspace.LiveCheckouts(a.Workspace.RootDir)
if err != nil { return claims.LocalCheckouts{}, err }
return claims.NewLocalCheckouts(a.Workspace.WorkspaceID, LiveCheckoutsOf(checkouts)), nil
```
On error it returns the zero value **and** the error — it reports what it proved or that it proved nothing (`internal/app/claims.go`).

`LiveCheckoutsOf(checkouts)` drops any checkout whose `Stream` is not `Present()` and projects each remaining one onto its stream token, `checkout.Stream.Value()`, returning `[]string` (`internal/app/claims.go`); a never-mutated checkout carries no token, holds no claim, and voids nothing (`internal/app/claims.go`). Pinned by `TestLiveCheckoutsOfCountsOnlyMintedIdentities` (`internal/app/claims_test.go`).

---

## 6. Derivation — the four-legged predicate

`Derive(evidence, fresh, local) Standings` iterates every lane in `evidence.members` and calls `standingOf(members, events[lane], fresh, local)` (`internal/claims/derive.go`). It writes nothing.

`standingOf` (`internal/claims/derive.go`) runs the legs in dependency order **1, 4, 2, 3** (`internal/claims/derive.go`):

**Leg 1 — the lane is unfinished.** `if !slices.ContainsFunc(members, model.Issue.InPlay) { return Unclaimed{} }` (`internal/claims/derive.go`). `Issue.InPlay()` = `!lifecycle.Frozen(i.Retention()) && i.Category() != model.CategoryFinished` (`internal/model/model.go`) — so archived and deleted issues are out of play as well as finished ones. Pinned by `TestPredicateGrid`'s "leg 1 dropped" cases: an all-closed lane and a lane whose sole open ticket is archived both read `Unclaimed` (`internal/claims/claims_test.go`).

**Leg 4 — the holder is live as far as this machine can tell.** Applied as a *filter* over events, before leg 2:
```go
admissible := slices.DeleteFunc(slices.Clone(events), func(event model.IssueEvent) bool {
	return local.Void(event.Attribution)
})
```
`internal/claims/derive.go`. The `slices.Clone` is load-bearing: `DeleteFunc` compacts in place, so without it one derivation would strip events out of the shared `Evidence` and a second derivation over the same reading would silently differ (`internal/claims/derive.go`). Pinned by `TestDeriveDoesNotConsumeItsEvidence`: one `Evidence`, derived twice — once with a pruning `LocalCheckouts` (→ Unclaimed) and once with the zero value (→ Held) (`internal/claims/claims_test.go`).

Ordering rationale: leg 4 must run before leg 2 asks which establishing event is *latest*, or a lane would read unclaimed where it should revert to whoever else has standing (`internal/claims/derive.go`). Pinned by `TestVoidEvidenceFallsThroughToTheNextEstablisher`: A's newer `start` is void, so the lane reverts to B's older one (`internal/claims/claims_test.go`).

**Leg 2 — the holder produced the latest establishing event.**
```go
run, found := latestRun(admissible)
if !found { return Unclaimed{} }
establisher := run.establisher()
```
`internal/claims/derive.go`. `latestRun` slices the events from the index `latestEstablisherAt` finds into an `establishedRun` — never empty, opening on the establisher; only `latestRun` makes one. `latestEstablisherAt` lives in `internal/claims/establish.go`, not `derive.go` — it scans the whole slice for the index of the newest event by `model.EventOrdering` (in `internal/model/record_collections.go`, shared with the events declaration) whose role is `establishes`, **regardless of attribution**. The exported `LatestEstablisher(events)` returns that event, for the write side's `ClaimantOf` (`internal/claims/establish.go`).

**The derivation stops at the latest establisher, attributed or not; it never scans back to an older ancestor** (`internal/claims/derive.go`). An establishing event with no attribution belongs to the public checkout — `model.Attribution`'s zero value — and holds the lane exactly like any other holder: an older attributed event is positively known to be superseded, so scanning past the newest establisher would hand the lane to a checkout that has demonstrably moved on. Pinned by `TestUnattributedLatestStopsRatherThanScanning` (`internal/claims/claims_test.go`): A starts then completes T1, then the public checkout starts T2 later — the lane reads `Held{By: public}`, **not** `Held{By: A}`. Contrast with a *void* event, which is disproven rather than merely superseded and therefore falls through at leg 4, before leg 2 ever runs (`internal/claims/local.go`).

`establishedRun.lastWork(fresh Freshness) Activity` returns the newest act of the establisher's checkout's unbroken run of work in the lane (`internal/claims/derive.go`). The run is the lane's events from the establisher on, oldest first. It reads `r[1:]` forward from the establisher: an event whose `Attribution` differs from the establisher's, or whose role is `none` (§3.3), is skipped; any other event, whichever actor recorded it, continues the run when `fresh.Spans(last.CreatedAt, event.CreatedAt)`, and the first gap the window does not span ends the run (`break`). A lapsed claim therefore stays lapsed: later work by the same checkout does not revive it, and only a new establishing event takes the lane again. Edits, creations, settles, closes, reopens and retention verbs neither continue nor break a run.

`tenure := Tenure{By: establisher.Attribution, Since: establisher.CreatedAt, LastActivity: run.lastWork(fresh)}` (`internal/claims/derive.go`).

**Leg 3 — the claim is fresh.**
```go
if !fresh.Covers(tenure.LastActivity.At) { return Unclaimed{} }
return Held{Tenure: tenure}
```
`internal/claims/derive.go`. Freshness is measured from the end of the holder's **unbroken run of work in the lane**, not from the establishing event, so the moves of a session working one ticket carry its claim through a long stretch as long as no gap in the run exceeds the window (`internal/claims/derive.go`). Pinned by `TestWorkRefreshes`: `start` 80 h ago, then moves 60 h, 40 h, 20 h and 30 min ago → Held with `Since = -80h`, `LastActivity` = the move at −30m under a 24 h window. Pinned by `TestOnlyWorkKeepsAClaimAlive`: `start` at −30 h, then one act by the same checkout at −7 h — a move holds the lane; a field edit, `created`, `settle`, `close`, `reopen`, `archive`, `unarchive`, `delete` or `restore` leaves it `Unclaimed{}`. Pinned by `TestAnActThatIsNotWorkMovesNoEvidence`: an edit and a settle after a move leave `LastActivity` at the move. Pinned by `TestALapsedClaimStaysLapsed`: `start` 47 days ago plus a move by the same checkout now → `Unclaimed{}`; a `start` now on top of them → `Held` with `Since` and `LastActivity.At` both now (`internal/claims/claims_test.go`).

Expired example: `start` at −72 h plus a move at −48 h under a 24 h window → `Unclaimed{}` (`TestPredicateGrid`'s "leg 3 dropped" case). `TestExpiredClaimPresenceGrid`: B starts at −30 h and moves at −20 h, −10 h and −1 h; A starts at −25 h and does nothing more. With A's worktree absent the lane reverts to B, `Held{B, Since:-30h}` with the move at −1 h; with it present or unenumerable → `Unclaimed{}`.

**Cold start.** A repository whose whole history predates attribution derives every lane `Held` by the public checkout, subject to freshness. Real pre-attribution history is almost always older than the freshness window, so in practice those claims have expired and the lanes read `Unclaimed`. Pinned by `TestColdStartDerivesThePublicCheckout`: recent all-public-checkout history reads `Held{public}`; the same shape 89-90 days old under a 24 h window reads `Unclaimed`.

**Foreign workspaces never pruned**: an event from `ws-elsewhere` remains Held even when this machine enumerates zero live streams for `ws-local` (`TestForeignWorkspaceIsNeverPruned`, `internal/claims/claims_test.go`).

**Grid summary** (all under a 24 h window; `TestPredicateGrid`, `internal/claims/claims_test.go`):

| dropped leg | fixture | result |
|---|---|---|
| none | `start` by A at −2 h, both streams live | `Held{A, Since:-2h, LastActivity.At:-2h}` |
| 1 (closed) | both tickets closed | `Unclaimed` |
| 1 (archived) | sole open ticket archived | `Unclaimed` |
| 2 (no establishing verb) | `reopen`, `archive`, `close`, bare edit | `Unclaimed` |
| 3 (expired) | start −72 h, move −48 h | `Unclaimed` |
| 4 (checkout gone) | start by A, live set = {B} | `Unclaimed` |

An unattributed latest establisher is no longer a fifth "dropped leg" row in this grid: it drops no leg at all. `TestUnattributedLatestStopsRatherThanScanning` above derives `Held{public}`, and `TestColdStartDerivesThePublicCheckout` shows the all-unattributed case reads `Held` by the public checkout while fresh — the public checkout is a real holder, never a way of spelling "nobody".

---

## 7. The `internal/app` service layer — complete surface

`internal/app` contains exactly two non-test files: `app.go` (133 lines) and `claims.go` (62 lines).

### 7.1 `type App`

```go
type App struct {
	Workspace workspace.Info
	Store     storage.Store
	Stream    workspace.StreamID
}
```
`internal/app/app.go`. `Stream` documented as: always present under `AccessWrite` (minted on the checkout's first mutating command); present under `AccessRead` only if an earlier mutating command minted it, and its absence is the honest report that this checkout has produced no work evidence and therefore holds no claim (`internal/app/app.go`).

### 7.2 `AccessMode` / `accessContract` / `accessContracts`

Covered in §2.2. Type declarations at `internal/app/app.go`.

### 7.3 `Open(ctx, cwd, mode) (*App, error)`

`internal/app/app.go`. Ordered orchestration:
1. `contract, known := accessContracts[mode]`; unknown (including the zero value `""`) → `fmt.Errorf("invalid access mode %q", string(mode))`. The map lookup is both the validity check and the dispatch.
2. `workspace.Resolve(cwd)` → error returned as-is.
3. `engine.Open(ctx, contract.mode, ws.DatabasePath, ws.WorkspaceID)` → error returned as-is.
4. `contract.resolveStream(ws.PrivateGitDir)` — resolved **after** the store opens, so a command that cannot reach its store mints nothing.
5. On identity failure: `return nil, errors.Join(err, storage.OpenMigration(st).PruneErr, st.Close())` — the store must be closed because `Store.Close` also releases the workspace lock; joined so a stranded lock is visible too, and so is a failed migration-snapshot prune, which no App is returned to report.
6. `st.AttributeTo(stream.Value())` — called unconditionally for both modes; only the value varies.
7. `return &App{Workspace: ws, Store: st, Stream: stream}, nil`.

Validation/behavior pinned by test:
- `AccessWrite` bootstraps a missing database; `AccessRead` fails with an error containing `"not initialized"` (`internal/app/app_test.go`).
- Read mode accepts the database write mode bootstrapped (`internal/app/app_test.go`).
- `""` and `"admin"` both fail with `"invalid access mode"` (`internal/app/app_test.go`).
- A damaged token file makes `Open` fail with a `"malformed"` diagnosis and the store must be released — proven by a repaired second open succeeding (`internal/app/app_test.go`).

No events are emitted by `app`; the package publishes no event/observer surface.

### 7.4 `OpenLocationForRead(ctx, loc) (storage.Store, error)`

`internal/app/app.go`. Opens a store at an already-derived `workspace.Location`, bypassing cwd git resolution entirely — the cross-project open primitive used by aggregation over many stores. Reads the foreign store's `workspace_id` from its own `config.json` via `workspace.ReadConfig(loc.ConfigPath)` — a pure read that never writes the foreign store, then `engine.Open(ctx, engine.ReadOnly, loc.DatabasePath, cfg.WorkspaceID)`. Always `ReadOnly`, so a foreign store gets the shared lock and never a second read-write engine the embedded Dolt driver would reject as "database is read only". **It mints no identity and calls no `AttributeTo`.**

### 7.5 `(*App).Close() error`

`internal/app/app.go`: `return a.Store.Close()`.

### 7.6 `(*App).LocalCheckouts() (claims.LocalCheckouts, error)`

`internal/app/claims.go`. Covered in §5.3. Placement rationale (effects at the boundary, `internal/claims` importing only `internal/model`) at `internal/app/claims.go`; workspace-id scoping as both a correctness and a privacy property.

### 7.7 `LiveCheckoutsOf(checkouts []workspace.Checkout) []string`

`internal/app/claims.go`. Covered in §5.3. Exported because the CLI enumerates checkouts itself (it needs the addresses off the same listing) and projects them through this function rather than a copy of it (`internal/cli/claims_context.go`).

That is the entire `internal/app` surface: `App` (3 fields), `AccessMode` + 2 constants, `accessContract`, `accessContracts`, `Open`, `New`, `OpenLocationForRead`, `Close`, `LocalCheckouts`, `LiveCheckoutsOf`.

---

## 8. Gathering the claim context in the CLI

`type claimContext struct { standings claims.Standings; evidence claims.Evidence; self model.Attribution; addresses map[model.Attribution]workspace.Checkout }` (`internal/cli/claims_context.go`). `addresses` never reaches the shared database and lives only for the process's lifetime (`internal/cli/claims_context.go`).

`gatherClaimContext(ctx, env, stdout, ap, graph storage.IssueGraph)` (`internal/cli/claims_context.go`), in order; `graph` is the `ReadIssueGraph` read the caller's queue was drawn from:
1. `readEvidence(ctx, ap, graph)`: `ap.Store.ListAllEvents(ctx)`, then `claims.NewEvidence(graph.Issues(), graph.ParentByChild(), events)`. `graph.Issues()` is every issue, archived and deleted included, because a lane's establishing event can sit on a deleted or archived issue.
2. `gatherCheckouts(ctx, env, stdout, ap)`, the half a read of one lane shares:
   - `readFreshness`: `readConfig(ctx, env, ap.Store).run()`, then `claims.Freshness{Now: time.Now(), Window: cfg.Claims.FreshnessWindow}`.
   - `enumerateCheckouts`: `workspace.LiveCheckouts(env, ap.Workspace)`.
     - **On error**: prints to stdout, verbatim, `warning: could not enumerate local checkouts (%v) — claim liveness check and local addresses skipped, freshness alone governs\n`, and leaves `local` as the zero `claims.LocalCheckouts` and `addresses` nil. A failure to print the warning aborts the whole gather.
     - **On success**: `local = claims.NewLocalCheckouts(ap.Workspace.WorkspaceID, app.LiveCheckoutsOf(checkouts))` and `addresses = addressesByAttribution(ap.Workspace.WorkspaceID, checkouts)`.
3. `standings := claims.Derive(evidence, fresh, local)`.
4. `self := ownAttribution(ap)`, `model.NewAttribution(ap.Stream.Value(), ap.Workspace.WorkspaceID)` — a never-minted stream collapses to the zero Attribution, which is exactly "no live claims", with no branch needed.

The token projection is `app.LiveCheckoutsOf`, the same function `(*App).LocalCheckouts` uses (`internal/cli/claims_context.go`). `addressesByAttribution` indexes live checkouts by `model.NewAttribution(checkout.Stream.Value(), workspaceID)`, skipping tokenless checkouts (`internal/cli/claims_context.go`).

Callers: `next` (`internal/cli/next.go`), `workable`/`backlog` runner (`internal/cli/workable.go`). `authorizeStart` shares only its tail, `gatherCheckouts`, because a start reads one lane.

---

## 9. Gates: which operations consult claims, and what happens on conflict

### 9.1 `lit start`, `lit move`, `lit done` — the hold gate (the only write gate)

`transitionSpec.authorize` is an optional hook that runs after the action is built and **before** `Store.Apply`, and may abort the transition by returning an error; `start`, `move` and `done` supply one, and the other transitions use `noAuthorize` (`internal/cli/cli.go`). All three are built through `withHoldGate` (`internal/cli/claims_takeover.go`), which registers the one `--take` flag and runs `authorizeHold` ahead of the verb's own hook (`authorizeStart`, `authorizeMove`, `authorizeDone`). The flag: `--take`, help string `"Confirm acting on a ticket whose lane another checkout holds right now (required for non-interactive callers; without it an interactive terminal is prompted instead)"` (`internal/cli/claims_takeover.go`).

**`relationOf(standing, self) laneRelation`** — pure, no I/O (`internal/cli/claims_takeover.go`). It is the one place a `Standing` is read against an identity, and both the gate and routing consume its value, so they cannot disagree about whose lane it is. `self` is this checkout's attribution (`ownAttribution`, `internal/cli/claims_context.go`), and a lane's holder is the `Attribution` of its latest establishing event, whichever actor recorded it.

| standing | condition | relation |
|---|---|---|
| `Held` | `self.Present() && held.By == self` | `laneOurs` |
| `Held` | otherwise | `laneHeldForeign` |
| anything else (`Unclaimed`, nil) | — | `laneUnclaimed` |

The `self.Present()` half is load-bearing: a zero checkout compared against the public checkout would otherwise prove ownership of a lane nobody identifiable holds, so a public-checkout hold is always `laneHeldForeign`. Every session in this checkout reads its holds as `laneOurs`; a worktree of it, or another clone, is a different holder and reads `laneHeldForeign`.

There is no row for an expired claim. The derivation returns `Unclaimed` the moment the window closes, so `relationOf` never learns a claim existed. The `laneRelation` constants are at `internal/cli/claims_takeover.go`. Pinned by `TestRelationOf` (`internal/cli/claims_takeover_test.go`).

**`authorizeHold(ctx, inv, ap, issueID, prior, action, take)`** (`internal/cli/claims_takeover.go`):
1. `landable(prior, action, self, set, at)` — `claims.PlanStatus` (`internal/claims/claimant.go`) under the status set in force (`storage.StatusesInForce`), at the gate's instant `at`, the plan both engines run inside `Apply` — so a transition that cannot land (a frozen issue, a container, a move to an undefined status or across categories) is refused before any lane is gated. A transition whose plan records nothing (`StatusPlan.Records`) is not gated, except a `start`.
2. `ap.Store.LaneFamily(ctx, issueID)`, whose size `<verb>.lane_family_issues` records, parsed by `claims.NewLane(issueID, family)` into the `claims.Lane` the ticket is in. `NewLane` shares `partition` with `NewEvidence`, refusals included.
3. `gatherCheckouts`.
4. `relationOf(standing, ownAttribution(ap))` over `standing := lane.Standing(checkouts.fresh, checkouts.local)`; `<verb>.lane_held` is set on the invocation's event to whether the relation is anything but `laneUnclaimed`, then `laneHeldForeign` → `confirmFreshTakeover` runs and its error aborts the transition.
5. `withHoldGate` prints the takeover line `confirmFreshTakeover` returned (empty unless `--take` crossed a foreign hold) ahead of whatever the verb's own `afterApply` owes. `authorizeStart`'s is `transferNotice(standing, handover)`, and it sets `start.handover` and `start.transfer_announced` (whether the transfer notice is non-empty) on the event. `lit move`'s hook (`authorizeMove`) sets `move.from`, `move.to` and `move.changed` and returns the `status: <from> → <to>` (or `status: <to> (unchanged)`) line; `lit done`'s (`authorizeDone`) and every other transition's (`noAuthorize`) returns `""`. An unclaimed lane, this checkout's own lane when nothing changed hands, and a lane whose claim has expired all pass with no output.

**`confirmFreshTakeover(stdin, stdout, line, how, take)`** (`internal/cli/claims_takeover.go`). `authorizeHold` reads `time.Now()` once, plans `landable` at it, and renders `line` with `heldByLine(issueID, standing.(claims.Held), checkouts.addresses, now)` at the same instant — `"%s is held by %s (%s)"`: the ticket, the holding checkout named by `checkoutAddress` (`<path> (<branch>)` when this machine enumerated it, else the stream label), and `claimEvidence(held, now)`, the work that verifies the claim (`verified: <verb> <issue-id> <age> ago`, §10.1), e.g. `<id> is held by <checkout> (verified: start <id> under a minute ago)` — since it reaches here only for a `Held` standing.
- `take == true`, at a terminal or not → returns `"<line> — taking over (--take)\n"` and proceeds; the transition prints it as part of its notice after `Apply`, so one that fails at `Apply` prints none. It is read before the terminal is.
- **Non-interactive** (`!isTerminal(stdout)`, the same signal `openOrPrintWorkflowFile` uses) and no `--take` → **refusal**: `takeoverUnconfirmedError{Message: line + " — pass --take to take it over"}`.
- **Interactive** and no `--take`: calls `askYesNo(stdin, stdout, line+"\ntake it over?")` with the invocation's stdin, which prints `"%s [y/N] "` — so `"<line>\ntake it over? [y/N] "` — and reads a line from that stdin one byte at a time, up to `\n` or EOF, so a later prompt in the same run reads the next line. A read error other than `io.EOF` → `fmt.Errorf("read confirmation: %w", err)`. The answer is accepted iff `strings.HasPrefix(strings.ToLower(strings.TrimSpace(answer)), "y")`; otherwise → `takeoverUnconfirmedError{Message: "takeover declined"}`. `askYesNo` is shared with the `lit purge` confirmation (`internal/cli/purge.go`).
- Both refusals are `takeoverUnconfirmedError`, which exits 3 with reason `takeover_unconfirmed`, whose remediation names `--take` (`error_output.go`).

**`transferNotice(standing, handover)`** (`internal/cli/claims_context.go`) returns `"claim transferred: %s -> %s\n"`, naming `handover.From.Checkout` and `handover.To.Checkout` with `checkoutAddress(..., addresses)`, when `Apply` reported a handover between two checkouts and `handover.Live(standing)` — the standing is `Held` and `held.By == handover.From.Checkout`, the public checkout matching like any holder (`internal/claims/claimant.go`); otherwise the empty string. `Apply` reports one through `Claimant.HandoverTo` (`internal/claims/claimant.go`) — the record named a holder (`Held`) and the start changed it — from the same pair the engine compares to decide its write, and the conformance case `a_reported_handover_is_the_one_recorded` holds it to the recorded start events on both engines. A start on a lane nobody holds, or one a later start elsewhere in the lane took from the record's establisher, announces no transfer whatever the row's history records: an expired claim transfers nothing, though `start.handover` on the event still says the write handed the record over. Pinned by `TestHandoverLive` (`internal/claims/claimant_test.go`), `TestTransferNoticeNamesAPredecessorThatMintedNoToken` (`internal/cli/claims_render_test.go`), `TestStartAnnouncesNoTransferFromAPredecessorTheLaneNoLongerNames` (`internal/cli/claims_takeover_test.go`) and, for the expired lane, `TestStartOnAnExpiredForeignClaimIsSilent`.

E2E, over two real clones and a real git remote (`internal/cli/claims_takeover_e2e_test.go`): alpha starts and pushes; bravo's `start` without `--take` fails with an error containing both `--take` and `claimed`; the same command with `--take` prints `"taking over"` and the transfer line naming both assignees and both streams; and starting the now-bravo-held lane again produces neither `"claimed"` nor `"--take"` in the output. Expired path (`TestStartOnAnExpiredForeignClaimIsSilent`): with `freshness_window = "1ms"` and a 50 ms sleep, bravo's plain `start` succeeds and prints none of `claimed`, `stale`, `check for unmerged`, `take`, or `claim transferred`.

### 9.2 `lit next` — claim-aware routing (a read gate)

Registered `app.AccessRead`; it performs no writes (`internal/cli/register.go`). Flags (`internal/cli/next.go`): `--assignee`, `--type`, `--status` (the `lit ls` grammar, refusing a finished criterion: `storage.CheckUnfinishedCriteria`), `--labels`, and `--all`, help string `"Ignore the focus scope and route over the whole queue"`. No `--limit`, no `--columns`. `--continue` is retired: `--continue` and `--continue=<x>` are wrapped at the parse boundary as an `UnsupportedError` carrying ``--continue is retired; claim routing already serves your checkout's lanes first in `lit next` — run `lit next` with no flag`` (`internal/cli/next.go`).

The leaf gathers rows, relation details and the focus scope, then the claim context, then routes: `routeNext(rows, details, cc.standings, cc.self, focus.scopeFor(*all))` (`internal/cli/next.go`). `focusScope.scopeFor(all)` returns the zero `focusScope` — the whole queue — when `--all` is set, so the flag picks a value and every stage after it stays unconditional (`internal/cli/ready_state.go`).

**`NextOutcome`** is a sealed sum (`internal/cli/next_route.go`, markers) — **eight** cases:
- `ServedFromClaim{Row}` — a ready ticket in a lane this checkout already holds. Routing step 1; no new claim is established, so nothing is announced.
- `ResumedOwnWork{Row}` — a ticket already in flight in a lane this checkout holds, handed back to its holder. Routing step 1 for work that is started rather than startable; nothing is claimed and nothing is begun, so it reports a state rather than an act.
- `ServedFromEpicLane{Row, Lane model.LaneID}` — a pick from a different lane of the same epic this checkout already holds a lane in. Routing step 2. Two fields exactly: the epic is `Lane.Epic()`, and carrying it beside the lane would be two clocks for one fact.
- `ServedFromNewLane{poolPick}` — a ready ticket in a lane this checkout does **not** hold. **One** step produces it: the global pool (step 4). Step 1b once shared it and now has its own `ServedFromDependency`, because sharing this type left the renderer unable to tell the two picks apart (`links-next-output-4hor`). `Lane` is the `model.LaneID`, not its `String()`: stringifying here would throw away the discriminator the renderer needs to tell a lane worth naming from one that would only repeat the ticket. `poolPick{Row, Lane model.LaneID, Scope focusScope}` is what `fromPool` returns and what the three outcomes the pool builds embed: `Scope` is the scope the pool was partitioned by, the zero scope when no `focus` label is set or under `--all`.
- `ServedFromDependency{Row, Lane model.LaneID, Gates string}` — a ready ticket outside the lanes this checkout holds that gates one of this checkout's blocked rows. **Two** steps produce it: routing step 1b, for a row in a lane this checkout holds, and step 2b, for a row anywhere in its epic. Starting it would establish a claim on a lane this checkout does not hold, as with `ServedFromNewLane`, which is why `Lane` is carried. `Gates` is the id of the blocked row the pick unblocks — open, in a lane this checkout holds (1b) or in its epic (2b) — and is always set by construction: a dependency is only yielded because some in-scope row depends on it.
- `ServedPastExhaustion{poolPick, Exhaustion Exhausted}` — the checkout's own claimed epic(s) have open work with none of it reachable, and the global pool has a ready ticket outside them. Routing step 3. It carries the whole exhaustion because the announcement names why the epic stopped and, when something blocks it, the route that stays in it (links-next-5sxz).
- `ServedPastNarrowing{poolPick, Narrowing Narrowed}` — steps 1–2b serve nothing the run's filter selects, the same steps over the whole queue would serve `Narrowing.Hidden`, and the global pool has a ready ticket the filter selects. Routing step 3. The announcement is `Narrowing.Error()`, then `"\nor take the top ready ticket the filter selects, outside the work you hold: " + o.advice(place)`.
- `Exhausted{Epics []string, Progress claims.Progress, Blocked []blockerReach, Held []rowReach, OffPath []string, Narrowing *Narrowed}` — the same, with nothing the filter selects ready in the global pool either. Routing step 3. `Held` is `heldByThemselves` over the rows whose lane `own.covers` admits: in rank order, the rows `reachOf` classifies `reachHeldByItself` or `reachAwaitingOutside` that `IssueReadiness.HeldByItself()` reports held by a reason about the row itself (a reserved label, a missing field) rather than by a dependency or an earlier sibling. `OffPath` is the rows outside the scope that a focus label withheld from the pool, empty with no focus active and on `ServedPastExhaustion`. `Narrowing` is set when the pool over the whole queue has a pick: that row as `Narrowed{Hidden, Scope}` with the pool's scope, and `OffPath` is then empty.
- `Narrowed{Hidden annotation.AnnotatedIssue, Scope focusScope}` — no step serves a row the filter selects, and the same steps over the whole queue serve `Hidden`. `Scope` is the focus scope `Hidden` was drawn under: the pool's when the pool offered it, and the zero scope when steps 1–2b served it. Routing step 3, when steps 1–2b over the whole queue serve `Hidden` and the global pool has no pick the filter selects; routing step 4, when the pool over the whole queue picks `Hidden`. `Error()`: ``"`lit next` without --type, --status, --labels or --assignee hands you <Hidden.ID><Scope.pickClause()>, which this run's filter leaves out"``.
- `NoWork{Unreachable []rowReach, OffPath []string}` — the global pool handed back nothing. `OffPath` is the rows a focus label kept out of the pool.

`Exhausted`, `Narrowed` and `NoWork` are themselves `error` implementations and travel outward **as themselves** rather than being rendered into a generic error, which is what keeps the exit-code and reason sinks reading the routing verdict instead of a copy that could drift (`internal/cli/next.go`).

**`capacityFor(row, standing, self) capacity`** — the admission rule; pure, total, no I/O (`internal/cli/next_route.go`). Three capacities: `routeAround` (not this checkout's to take right now), `serveWork`, `resumeWork` (`internal/cli/next_route.go`). It reads `relation := relationOf(standing, self)` and `started := row.Category() == model.CategoryActive`, and `readiness := ClassifyReadiness(row.Annotations)`. Evaluated top-down:

| # | condition | capacity |
|---|---|---|
| 1 | `relation == laneHeldForeign`, or `readiness.AwaitsOutside()` in any state | `routeAround` |
| 2 | `!started` and ready | `serveWork` |
| 3 | `!started`, otherwise | `routeAround` |
| 4 | `started` and `relation == laneOurs` | `resumeWork` |
| 5 | `started`, otherwise (`laneUnclaimed`) | `serveWork` |

Row 5 is where abandonment lives: an in-flight row in a lane nobody holds is abandoned by definition, because whoever started it no longer holds a claim there, and it is served on that fact alone. The orphan annotation — the row's own quiet clock — does not enter routing; `lit backlog` and `lit orphaned` still read it as a description of the row. `laneHeldForeign` — a lane another checkout holds — is the one relation routed around on ownership alone.

**`ownScope(standings, self) ownWork`** (`internal/cli/next_route.go`): `ownWork.lanes` is every lane whose `relationOf(standing, self)` is `laneOurs`, and `ownWork.epics` each such lane's non-empty `Epic()`. `holds(lane)` is `lanes[lane]`; `covers(lane)` is `holds(lane) || epics[lane.Epic()]`; `holdsAny()` is `len(lanes) > 0`. `routeNext` and `lit backlog` both read this checkout's own work from it, and both put it in the focus scope with `focusScope.owning`. It reads the **standings**, not the gathered rows — a lane is held whether or not any of its tickets is workable, and one whose tickets are all closed gathers no rows, so deriving ownership from the rows would drop the whole self-aware branch.

**`routeNext(rows, details, epics, standings, self, scope focusScope, asked storage.IssueCriteria) NextOutcome`** — seven parameters (`internal/cli/next_route.go`). `rows` is the whole workable queue and `asked` the run's `--type/--status/--labels/--assignee` filter: the filter decides which rows may be served, and every walk reads every row. `epics` is the relations of the epics above the rows, keyed by epic id, and is read only when the checkout holds a lane, where steps 1b and 3 use `workToward := workTowardEach(rows, details, epics)`. Closures: `laneOf`, `verdict` (= `capacityFor`), `reachFor` (= `reachOf`), `selected` (= `asked.Selects`), and `pickFrom(from, serves, inScope, accept ...capacity)`, which keeps the first row of `from`, in the gather's rank order, that `serves` admits, sits in an admitted lane and carries one of the accepted verdicts. `accept` is a **set**, never a preference order: rank order is the only tiebreak routing applies, and ranking capacities against each other would pass over the backlog's #1 row, abandoned in flight, for a lower-ranked leaf that was merely ready.

Precedence, with `own := ownScope(standings, self)` and `scope = scope.owning(own)` before the pool is partitioned. If `own.holdsAny()`, both dependency walks — `gatingDependencies(rows, laneOf, own.holds, …)` for step 1b and `gating := gatingDependencies(rows, laneOf, own.covers, …)` for step 2b — run once over every row, and steps 1–2b are one closure, `ownSteps(serves)`, run first with `selected`:
1. **Step 1** — our own lanes, accepting `{serveWork, resumeWork}`, whichever the backlog ranks first. `resumeWork` → `ResumedOwnWork{Row}`; `serveWork` → `ServedFromClaim{Row}`.
2. **Step 1b** — `onPathDependency(<step 1b walk>, serves, reachFor, workToward, laneOf)`, the work toward a dependency outside our lanes that gates one of them → `ServedFromDependency{Row: work, Lane: laneOf(work), Gates: dep.Gates, Via: dep.Via, Blocker: dep.ID}`, where `work` is the first row of `workToward[dep.ID]`, in rank order, that `serves` admits and `reachFor` reads `reachTakeable`, over the dependencies whose kind is `reachTakeable`. `Row` is the dependency itself when it is a leaf, or a ticket under it when it is an epic. It establishes a claim on a lane we do not hold, so it is announced as one; `Gates` carries the blocked row it unblocks and `Blocker` the dependency, so the line can say what the pick is for .
3. **Step 2** — the rest of our epic, in lanes we do not already hold: predicate `own.covers(lane) && !own.holds(lane)`, accepting `serveWork` → `ServedFromEpicLane{Row, Lane}`.
4. **Step 2b** — over `gating`, whose scope is `own.covers`; `onPathDependency(gating, serves, reachFor, workToward, laneOf)` → `ServedFromDependency`, as in step 1b. A dependency that directly gates any of our epic outranks every ticket the pool could offer.
5. **Step 3** — if `ownSteps(<every row>)` serves a row, that row is `Hidden`: `ServedPastNarrowing{poolPick: pick, Narrowing: Narrowed{Hidden}}` when `fromPool(selected)` (below) finds a pick, else `Narrowed{Hidden}`. Otherwise `exhausted := Exhausted{Epics: slices.Sorted(maps.Keys(own.epics)), Blocked: blockersOf(gating, workToward), Held: heldByThemselves(rows, <own.covers of the row's lane>, reachFor)}` — the same walk step 2b declined. If `fromPool(selected)` finds a pick → `ServedPastExhaustion{poolPick: pick, Exhaustion: exhausted}`; otherwise, if `fromPool(<every row>)` finds one, `exhausted.Narrowing` is set to `&Narrowed{Hidden: pick.Row, Scope: pick.Scope}` and `exhausted` is returned; otherwise `exhausted.OffPath` is set to `withheldByScope(<offPath rows selected admits>)`, which holds no row of ours because the scope owns our work and `exhausted` is returned. The pick is outside our epic by construction: steps 1 and 2 took every `serveWork` row the filter selects in our lanes and our epic, and `fromPool(selected)` serves only rows the filter selects.

**Step 4** is reached directly by a checkout holding no lanes: `pool, offPath := scope.partition(rows, details)` and `fromPool(serves)`, which is `pickFrom(pool, serves, <every lane>, serveWork)` returned as `poolPick{Row, Lane: laneOf(row), Scope: scope}` — the pick step 3 falls through to. `fromPool(selected)` → `ServedFromNewLane{pick}`; else `fromPool(<every row>)` → `Narrowed{Hidden: pick.Row, Scope: pick.Scope}`; else `NoWork{Unreachable: passedOver(<pool rows selected admits>, reachFor), OffPath: withheldByScope(<offPath rows selected admits>)}`. The scope-withheld rows travel into the diagnostic rather than vanishing, because "nothing is startable" and "nothing on your focus path is startable" are different answers . `withheldByScope` returns their ids without asking `capacityFor` about them; `passedOver` classifies every row the pool walk went through, all `routeAround` by construction .

Steps 1-3 walk every gathered row; step 4 walks the focus-scoped pool. The row set is passed to `pickFrom` explicitly at each call so that difference stays visible. The focus scope narrows step 4 and nothing else.

**`reachKind`** (`internal/cli/next_route.go`) is what one row is to this checkout right now, declared from least to most this checkout can do: `reachAwaitingOutside`, `reachNotReady`, `reachHeldByItself`, `reachHeldFresh`, `reachTakeable`. `reachTakeable` is also the length of `reachNotes` and of `reachKindNames`, so neither has a slot for it: words or an event name for a takeable row are an out-of-range index, a compile error. A bool here read "takeable or not", so a row outside the run's filtered view, or one not startable itself, rendered as the one reason the message named: claimed by another checkout. `rowReach{ID string; reading}`, embedding `reading{Row annotation.AnnotatedIssue; Kind reachKind}`.

**`reachOf(row, standing, self)`**: `capacityFor(...) != routeAround` → `reachTakeable`; `ClassifyReadiness(row.Annotations).AwaitsOutside()` → `reachAwaitingOutside`; `relationOf(...) == laneHeldForeign` → `reachHeldFresh`; `ClassifyReadiness(row.Annotations).HeldByItself()` → `reachHeldByItself`; otherwise `reachNotReady`. Exhaustion asks it of the dependencies gating our scope; an empty global pool asks it of every row the walk went past.

**`workTowardEach(rows, epics)`**: the gathered rows, in rank order, indexed by every dependency finishing them is work toward — each row under its own id, and under every epic `epics.of(row.ID)` names for it (`epicChains`, `internal/cli/ready_state.go`). **`gatingDependencies`**: the distinct open dependency ids, in rank order, gating the open rows whose lane `inScope` admits, each with the id of the in-scope row it gates — the yielded `gatedDep` embeds `depReach{ID string; Best *reading}` and adds `Gates` and `Via`; `depReach.read()` is the `rowReach{ID, *Best}` a diagnostic names it by, false when `Best` is nil. A dependency's `Best` carries the highest `reachKind` among `workToward[id]` and the first row in rank order with that kind; with no row there `Best` is nil, and the dependency is out of view. **`onPathDependency(deps, serves, reachFor, workToward, laneOf) (ServedFromDependency, bool)`** returns, over the dependencies in walk order, the first row of `workToward[dep.ID]` that `serves` admits and `reachFor` answers `reachTakeable`. A same-lane gate never reaches here: it shares the blocked row's lane, so step 1 or 2 already served it.

**`describeReach(rows, lead, notes)`** renders `"<lead><names> (<note>)"` for each kind that has rows, joined by `"; "`, from the highest `reachKind` down, through `clause(lead, ids, note)`, which renders nothing for no ids, and `joinClauses`, which joins the non-empty clauses with `"; "`. An entry's name (`rowReach.name`) is its `ID`, or `"<Row.ID> under <ID>"` when it carries a `Row` whose id differs — a dependency read through a ticket under it. `nameCapped(items, sep)` names at most `maxNamedPerKind = 12` items, joined by `sep`, and states how many it left out. `reachNotes` is `[reachTakeable]string`, indexed by the kind itself.

`showsTheHolder` (`internal/cli/next_route.go`) is ``" — `lit show` it names the holder and the work that verifies the claim"``, the end of a held row's note in both diagnostics.

`exhaustedNotes`, exact strings (no `reachTakeable`: exhaustion reports the very walk step 2b declined, so it never holds one):
- `reachHeldFresh`: ``on your path but claimed by another checkout right now`` + `showsTheHolder`
- `reachNotReady`: ``on your path but not startable right now — `lit show` it``
- `reachAwaitingOutside`: ``on your path but waiting on an event outside this repository — `lit show` it names the event``

`poolNotes`, exact strings:
- `reachHeldFresh`: ``in progress or claimed in a lane another checkout holds right now`` + `showsTheHolder`
- `reachNotReady`: ``not startable right now — `lit show` it names what blocks it``
- `reachAwaitingOutside`: ``waiting on an event outside this repository — `lit show` it names the event``

The two lists that are not kinds carry one note each: `outOfViewNote` = ``on your path but outside this view — `lit show` it`` for a `Blocked` entry with no `Best`, and `offFocusPathNote` = ``off the focus path this run answered over — `lit next --all` to route over the whole queue`` for `OffPath`.

**`Exhausted.scope()`**: `fmt.Sprintf("epic(s) %s", strings.Join(o.Epics, ", "))` when `Epics` is non-empty, else `"your claimed lane(s)"`.

**`Exhausted.home()`**: ``"with `lit new --top`"`` when `Epics` is empty; otherwise `"under the epic with "` + one ``fmt.Sprintf("`lit new --parent %s --top`", epic)`` per epic, joined by `" or "`.

**`blockersOf(gating, workToward)`** is `Exhausted.Blocked`: one `blockerReach` per gating dependency, in walk order, its `depReach` plus `Clearable`, true when none of the dependency's `workToward` rows has `AwaitsOutside()`, or is open with a non-empty `Prerequisites()` — so always true for one out of view.

**`Exhausted.stay()`** is `nil` when no `Blocked` entry is `Clearable`; otherwise the one route ``"to stay, file the ticket that clears a blocker " + home() + ", then make that blocker blocked by it with "`` + one ``fmt.Sprintf("`lit dep add %s --blocked-by <new>`", id)`` per `Clearable` entry's `ID`, through `nameCapped(edges, " or ")`.

**`Exhausted.why()`**:
- `no ready work in %s (%s) — %s`: `scope()`, then `formatProgress(o.Progress)`, then `joinClauses` of `describeReach(<the Best of each Blocked entry that has one>, "blocked by ", exhaustedNotes)`, `clause("blocked by ", <the ID of each Blocked entry without one>, outOfViewNote)` and `describeReach(o.Held, "held here: ", exhaustedNotes)` (`readingsOf` splits `Blocked`, each half in walk order).
- with all three empty, the clause is `unstopped(o.Progress)`: `nothing in it is left to do` when `Done == Total`, else `nothing else is queued behind what's already in progress`.

**`Exhausted.outside()`**:
- `o.Narrowing != nil`: `o.Narrowing.Error()`
- otherwise, `len(o.OffPath) == 0`: ``"`lit next` has nothing ready outside it either"``
- otherwise: `"nothing on the focus path outside it is ready either: "` + `clause("", o.OffPath, offFocusPathNote)`.

**`Exhausted.Error()`**: `why() + "; " + outside()`, then each `stay()` route, joined by `" — "`.

**`NoWork.Error()`**:
- the rows clause is `joinClauses(describeReach(o.Unreachable, "", poolNotes), clause("", o.OffPath, offFocusPathNote))`.
- an empty rows clause → `no ready work`.
- `len(o.OffPath) > 0` → `no ready work on the focus path — the backlog is not empty, and each row below says why this run did not serve it: %s`.
- otherwise → `no ready work — the backlog is not empty, but nothing in it is startable here: %s`.

The `%s` in both non-empty arms is the rows clause.

**Exit code and reason.** `ExitNoWork = 6` (`internal/cli/exit.go`). **All three** of `Exhausted`, `Narrowed` and `NoWork` map to it (`internal/cli/error_output.go`): distinct from `ExitGeneric` because a caller looping `lit next` has to tell "stop, there is nothing for you" from "lit is broken", and under one code its only way to do that was to parse the English; not `ExitOK`, because for `lit next` 0 means "a ticket is on stdout", and exiting 0 with no row would hand the caller a success-shaped void (`internal/cli/exit.go`). Reasons: `scope_exhausted` for `Exhausted`, `scope_narrowed` for `Narrowed`, `no_ready_work` for `NoWork` (`internal/cli/error_output.go`).

**`startAdvice(row, lane, place)`** (`internal/cli/next.go`) — the line every pick that would establish a claim prints above its row: what running `lit start` would lock, never what this command did. `lit next` claims nothing and starts nothing. `object, named := lane.Describe()`, with `object = "it"` when the lane is not named; the advice is ``%srun `lit start %s` to claim %s`` (`place.where()`, Row.ID, object), `place.where()` naming the worktree to run it from for a pick that leaves this checkout and empty otherwise (`next_place.go`), and an active row (`model.CategoryActive`) prefixes it with ``%s is in progress and nobody holds it — `` (Row.ID). Routing serves an active row from a lane this checkout does not hold only when nobody holds that lane, so the prefix states exactly what the standing proves and nothing about who left the row or when — an expired claim is not a claim, and the row's history is `lit show`'s to tell.

**`poolPick.advice(place)`** (`internal/cli/next.go`) — `startAdvice(p.Row, p.Lane, place) + p.Scope.pickClause()`, the advice for every pick the global pool served. `focusScope.pickClause()` is the empty string for the zero scope and otherwise ``" (focused on %s: picked from the focus path alone — `lit next --all` to route over the whole queue)"`` on `describe()`, the goals joined by `", "`.

**`LaneID.Describe() (string, bool)`** (`internal/model/model.go`) — three cases:
- solo lane → `("", false)`. A solo lane is the ticket that names it, so any phrase for it only repeats what the surrounding sentence already said.
- empty key → `(fmt.Sprintf("the default lane of epic %s", l.epic), true)`.
- otherwise → `(fmt.Sprintf("lane %s of epic %s", l.key, l.epic), true)`.

**`renderNextOutcome(w, outcome, details, cc, primaryClone)`** (`internal/cli/next.go`):
- `ServedFromClaim` → no announcement at all.
- `ResumedOwnWork` → `resumeAdvice(o.Row, cc)` + `"\n"`: `"%s is already in progress in a lane you hold — continue where you left off"` (Row.ID) when the row's latest start is this checkout's or the row has none, and `"%s is already in progress in a lane you hold, started by %s — read its history before you continue it"` (Row.ID, the starting checkout) when another checkout started it, a sibling inherited by taking the lane.
- `ServedFromEpicLane` → `startAdvice(o.Row, o.Lane, place)` + `" (a second lane of an epic you already hold a lane in)\n"`.
- `ServedFromNewLane` → `o.advice(place)` + `"\n"`.
- `ServedFromDependency` → `startAdvice(o.Row, o.Lane, place)` + `dependencyReason(o)` + `"\n"`: `" (gates %s, which is on your path)"` on `Gates` when `Blocker == Row.ID`, else `" (it is in epic %s, which gates %s on your path)"` on `Blocker`, `Gates`.
- `ServedPastExhaustion` → `o.Exhaustion.why()` + `"\n"`, then the routes `o.Exhaustion.stay()` followed by `"move on to the top ready ticket outside it: " + o.advice(place)`, joined by `"\nor "`, then `"\n"`.
- `ServedPastNarrowing` → `o.Narrowing.Error()` + `"\nor take the top ready ticket the filter selects, outside the work you hold: "` + `o.advice(place)` + `"\n"`.
- `Exhausted`, `Narrowed`, `NoWork` → returned as themselves; nothing printed.
- default → `panic(fmt.Sprintf("renderNextOutcome: unhandled NextOutcome %T", outcome))`.

For the five served cases the announcement is written only when non-empty, then `lane := model.LaneOf(row.Issue, details[row.ID].Parent)` and `printNextSummary(w, row, cc, lane)` (`internal/cli/ready_state.go`); finally `nextPulledOccasion(row.Issue)` is returned and dispatched to workflows (`internal/cli/next.go`).

### 9.3 Surfaces that render but do not gate

- `lit backlog` — `layoutBacklog` puts the claim line in a row's context block, after the `<status>: <age>` line an active row carries and before `unblocks:` (`internal/cli/backlog.go`). `backlogView` is the only `workableView` preset (`internal/cli/workable.go`), and its render function is `printBacklogOutput(w, viewInput)` (`internal/cli/backlog.go`).
- `printInlineDeps` — the shared epic/blocked-by/claim/unblocks block used by `lit next`'s summary, printing the claim line between `blocked by` and `unblocks` (`internal/cli/ready_state.go`). `printNextSummary` calls it after the issue's column line (`internal/cli/ready_state.go`).
- `lit show` — `showLeaf` (`internal/cli/cli.go`) reads `laneClaimLines(ctx, env, stdout, ap, issueID)` (`internal/cli/claims_context.go`): `ap.Store.LaneFamily`, `claims.NewLane`, `gatherCheckouts`, then `lane.Standing(checkouts.fresh, checkouts.local)`; a `Held` standing yields the one line `claimLineOf(held, lane, checkouts.addresses, checkouts.fresh.Now)`, anything else none. `printIssueDetail(w, detail, claim []string)` prints the lines after the status/assignee (or container progress) block and before `unblocks:` (`internal/cli/output.go`). The lines are read before the body is written, so a failure to read them prints no body.

No other command consults `claims.Standings`: the only readers of `cc.standings` / `cc.self` outside `internal/cli/claims_*.go` are `next.go` (routing) — everything else consumes `cc` only for rendering (`internal/cli/workable.go`, `internal/cli/backlog.go`, `internal/cli/ready_state.go`).

---

## 10. Rendering

### 10.1 `formatClaimLine(cc, lane, now) (string, bool)`

`internal/cli/claims_render.go`. Returns `("", false)` for anything that is not `Held` — an Unclaimed lane renders **no line at all**, not an empty or placeholder one; and a lane whose claim has expired is Unclaimed, so nothing is printed about it even when its holder's worktree is still on this machine and resolvable through `cc.addresses` (pinned `TestFormatClaimLineUnclaimedLaneRendersNothing`, `TestFormatClaimLineExpiredClaimRendersNothingEvenWithAnAddress`, `internal/cli/claims_render_test.go`).

- `Held` → `claimLineOf(held, cc.self, cc.evidence.Lane(lane), cc.addresses, now)`: `parts := []string{claimPrefix(held, self, addresses), claimEvidence(held, now)}`; if `formatLaneProgress(lane.Progress())` is non-empty, append it; join with `" · "`.
- `claimEvidence(held, now)` = `fmt.Sprintf("verified: %s %s %s ago", string(last.Action), last.IssueID, humanizeCoarseDuration(now.Sub(last.At)))` with `last = held.LastActivity` — the work that verifies the claim, its verb as `lit history` records it: `start`, `done` or `move`. Printed as recorded, not through `ActionName.Verb`, which panics on a name outside the lifecycle set. `heldByLine` prints the same text.

**Two tiers**: the dossier (holder badge, freshness, lane progress) comes entirely from `cc.evidence` and `cc.standings` — the shared, synced data — so it renders identically on any clone; the address renders only when `cc.addresses` resolves the holder to a live worktree **this machine** enumerated (`internal/cli/claims_render.go`).

### 10.2 `claimPrefix(held, self, addresses)`

`claimPrefix` (`internal/cli/claims_render.go`) names whose checkout holds the lane, as seen from the reading checkout `self`. `holderOf` judges the holder, one of the closed `claimHolder` set, first match wins, and `holderBadges`, an array sized by that set, renders the judged holder's badge from `nameCheckout(held.By)` and `checkoutAddress(held.By, addresses)`:
- `relationOf(held, self) == laneOurs` (`internal/cli/claims_takeover.go`; `self.Present() && held.By == self`): returns `"claimed by this checkout"`. The hold gate asks the same function, so the line and the gate cannot disagree about whose lane it is.
- Otherwise, if `addresses[held.By]` resolves: returns `"claimed by another checkout on this machine: " + checkoutAddress(held.By, addresses)`. `checkoutAddress` is the one function that formats `<path> (<branch>)` (branch `"detached HEAD"` when empty) for a checkout this machine enumerated and the opaque `nameCheckout(by)` otherwise, so a claim line and a hold-gate refusal name one checkout the same way.
- Otherwise, if `held.By.Present()`: returns `"claimed elsewhere: " + nameCheckout(held.By)`.
- Otherwise (the public checkout, the zero Attribution): returns `"claimed: " + nameCheckout(model.Attribution{}) + " (unaddressed)"`, i.e. `"claimed: the public checkout (unaddressed)"`.
- The prefix carries no freshness tag: an expired claim derives `Unclaimed` and renders nothing.
- **The public checkout never renders as this checkout, whoever is asking.** `relationOf` requires `self.Present()`, so a zero `self` equal to the zero holder proves nothing. Pinned by `TestFormatClaimLinePublicCheckoutIsNeverHere` (`internal/cli/claims_render_test.go`): `"claimed: the public checkout (unaddressed)"` in every row regardless of `cc.self`.

### 10.3 `formatLaneProgress(progress)`

`internal/cli/claims_render.go`:
- `Total == 0` → `""`.
- `Active != nil` → `fmt.Sprintf("%s in progress, %s", progress.Active.ID, formatProgress(progress.Progress))`.
- else → `formatProgress(progress.Progress)`, which is `fmt.Sprintf("%d/%d done", progress.Done, progress.Total)`.

### 10.4 `nameCheckout`

`internal/cli/claims_render.go`: an identified checkout is named `"stream " + <token, truncated to 8 chars>` (`labelLen = 8`) — a display nicety, not a privacy measure, since the full token is already opaque. The zero Attribution — the public checkout — is named the literal `"the public checkout"` instead of being routed through the token label: reading its empty stream through that path produced `"stream "` with nothing after it, an answer-shaped void.

### 10.5 `humanizeCoarseDuration`

`internal/cli/output.go`, buckets:
- `>= 48h` → `"%d days"` (`int(d/(24*time.Hour))`)
- `>= 2h` → `"%d hours"` (`int(d/time.Hour)`)
- `>= 2m` → `"%d minutes"` (`int(d/time.Minute)`)
- else → `"under a minute"`

### 10.6 Rendering behavior pinned by test

- Unclaimed renders no line at all (`TestFormatClaimLineUnclaimedLaneRendersNothing`).
- Dossier without any local address: line says `"elsewhere"`, carries `"1/2 done"`, names `"active-ticket in progress"`, and reads `"2 hours ago"` (`TestFormatClaimLineDossierNeedsNoLocalAddress`).
- With an address entry and another checkout reading: `"claimed by another checkout on this machine: ../links-wt-pgct (topic-branch)"`; the same standing rendered without addresses must not carry the path and must say `"elsewhere"` (`TestFormatClaimLineAddressOnlyOnClaimantsOwnMachine`).
- Three holders read three ways, with this checkout's address also enumerated: this checkout `"claimed by this checkout · "` with no path; another local checkout `"claimed by another checkout on this machine: ../other (theirs) · "`; a remote one `"claimed elsewhere: stream eeeeeeee · "` (`TestClaimLineNamesWhoseCheckoutHoldsIt`).
- An expired claim whose holder's worktree is still resolvable renders nothing at all (`TestFormatClaimLineExpiredClaimRendersNothingEvenWithAnAddress`).
- The public checkout, whatever `cc.self` is asking: `"claimed: the public checkout (unaddressed)"`, never `"this checkout"` (`TestFormatClaimLinePublicCheckoutIsNeverHere`).

---

## 11. Privacy invariants stated in code

- Both halves of `Attribution` are opaque by mandate; nothing user-, host-, or path-shaped may travel there, because the database syncs to shared remotes; resolving a token to a physical checkout happens only on the machine that owns it (`internal/model/model.go`).
- `StreamID` is deliberately meaningless — no directory name, hostname, or username material (`internal/workspace/stream.go`).
- `--by`'s old `os.Getenv("USER")` default was removed as a documented-invariant violation; the fallback is `""` → the opaque `"unknown"` (`internal/cli/cli.go`).
- `Checkout.Path` / `Checkout.Branch` stay on the local machine (`internal/workspace/checkouts.go`); `claimContext.addresses` never reaches the shared database and lives only for the process (`internal/cli/claims_context.go`).
- A different clone of the same repository on the same machine carries a different workspace id, so this machine's enumeration never speaks to its claims (`internal/app/claims.go`).

---

## 12. End-to-end acceptance already proven in tests

`TestDeletedCheckoutReleasesItsClaimHereAndAgesOutElsewhere` (`internal/app/claims_test.go`), driven against real git worktrees and the real store:
1. A linked worktree opens `AccessWrite` (minting its token), creates an issue, and applies `model.Start{Assignee: "worker"}`; `lane = model.LaneOf(issue, nil)`.
2. The primary reads: `Derive(evidence, {Now: time.Now(), Window: 24h}, local).Of(lane)` is `Held` with `held.By.Stream() == workerToken`.
3. `git worktree remove --force`.
4. The primary's **very next** derivation over a freshly re-read evidence set reports `Unclaimed` — no waiting, no window lapse, no cleanup step.
5. A second clone (`workspaceID + "-a-different-clone"`, unrelated live tokens) derives the **same** evidence and still reports `Held` by the worker — it must age the claim out like any remote.

`fresh()` in that suite is `claims.Freshness{Now: time.Now(), Window: 24 * time.Hour}` (`internal/app/claims_test.go`); the read path used is `ListIssues{IncludeArchived:true, IncludeDeleted:true}` + `GetRelationsByIDs` + `ListAllEvents` + `NewEvidence` (`internal/app/claims_test.go`).
