# Raw behavioral inventory — model / lifecycle / issueid / rank / precedence / annotation / lawtokens / pathspec / selector / trace / interrupt

Derived exclusively from Go source and `_test.go` files. All paths are relative to
`/Users/bmf/code/links-issue-tracker`. Every claim carries a `file:line` citation.

---

# 1. `internal/model/lifecycle`

Package doc: `internal/model/lifecycle/lifecycle.go`. Declares that callers
outside `internal/model` must not import this package.

## 1.1 `State` (activity axis)

`type State string` — `lifecycle.go`.

Complete value set (`lifecycle.go`):

| Constant | Wire/storage value |
|---|---|
| `Open` | `"open"` |
| `InProgress` | `"in_progress"` |
| `Closed` | `"closed"` |

`State.Display() string` — `lifecycle.go`. Returns `"in progress"` for
`InProgress`; for every other value returns `string(s)` unchanged (so an unknown
State stringifies as itself). Wire/storage keep the underscored form
(`lifecycle.go`).

### `ParseState(value string) (State, error)` — `lifecycle.go`
- Normalizes: `strings.TrimSpace` then `strings.ToLower` (`lifecycle.go`).
- Alias: the literal normalized string `"in-progress"` (hyphen) is rewritten to
  `"in_progress"` (`lifecycle.go`).
- Accepts exactly `open`, `in_progress`, `closed` (`lifecycle.go`).
- Otherwise error text: `invalid status %q (valid: %s)`
  where `%q` is the **original** (un-normalized) input and `%s` is `States()`
  joined by `, ` (`lifecycle.go`).
- Blank input is rejected (test `TestParseStateRejectsBlank`,
  `lifecycle_test.go`). Case/alias normalization pinned by
  `TestParseStateNormalizes`, `lifecycle_test.go`.

### `DefaultOpen(value string) State` — `lifecycle.go`
Parses via `ParseState`; on any error returns `Open`. Documented as the lenient
boundary (import, hydration, storage); strict boundaries use `ParseState`
(`lifecycle.go`). Pinned by `TestDefaultOpenReturnsOpenForInvalid`,
`lifecycle_test.go`.

### `States() []State` — `lifecycle.go`
A fresh slice per call, in work order `open, in_progress, closed`.
`ParseState`'s admissible set is membership in it (`lifecycle.go`).

## 1.2 `Progress` — `lifecycle.go`

Struct with four `int` fields and JSON tags:
`Open` (`json:"open"`), `InProgress` (`json:"in_progress"`), `Closed`
(`json:"closed"`), `Total` (`json:"total"`).

## 1.3 `ActionName` and the action vocabulary

`type ActionName string` — `lifecycle.go`.

Complete value set (`lifecycle.go`):

| Constant | Value | Axis |
|---|---|---|
| `ActionStart` | `"start"` | status |
| `ActionDone` | `"done"` | status |
| `ActionClose` | `"close"` | status |
| `ActionReopen` | `"reopen"` | status |
| `ActionArchive` | `"archive"` | retention |
| `ActionUnarchive` | `"unarchive"` | retention |
| `ActionDelete` | `"delete"` | retention |
| `ActionRestore` | `"restore"` | retention |
| `ActionPhase` | `"phase"` | phase (`phase.go`) |

### `(ActionName).Verb() string` — `lifecycle.go`
`ActionName` is documented as the persisted event verb — the encoding written
into the events table. `Verb()` returns a different name for the same action:
the word a caller types to invoke it.

`var actionVerbs = map[ActionName]string` — `lifecycle.go` — has an entry
for every one of the nine actions, including the eight whose two names are
identical: `start`, `done`, `close`, `phase`, `archive`, `unarchive`, `delete`,
`restore`. `ActionReopen` is the only action whose two names differ: persisted
as `"reopen"`, invoked as `"open"` (the command is `lit open`; there is no
`lit reopen`).

On an `ActionName` that has no entry, `Verb()` panics; it does not fall back to
the persisted encoding.

### `Actions() []ActionName` — `lifecycle.go`
Returns a **fresh slice each call** in canonical order: the four status verbs
then the four retention verbs — `start, done, close, reopen, archive,
unarchive, delete, restore`.

### `ParseAction(value string) (ActionName, error)` — `lifecycle.go`
- Normalizes `TrimSpace` + `ToLower` (`lifecycle.go`).
- Membership tested against `Actions()` (`lifecycle.go`).
- Error text on miss: `unsupported lifecycle action %q` with the original input
  (`lifecycle.go`). Pinned by `TestParseActionValid`
  (`lifecycle_test.go`), `TestParseActionRoundTrips`,
  `TestParseActionRejectsUnknown`.

## 1.4 Core interfaces

- `Lifecycle` — `lifecycle.go`: `State() State`, `Progress() Progress`.
- `StatusPrimitive` — `status_states.go`: `Lifecycle` +
  `ClosedAt() *time.Time`, `Resolution() *Resolution`, `RedirectTarget() *string`.
  It is the one kind of lifecycle `Apply` and `Moves` take, sealed by the
  unexported `isStatusPrimitive`; `Tally` is deliberately not a
  `StatusPrimitive` (`all_of.go`).

## 1.5 Sealed action sum — `action.go`

- `Action` interface — `action.go`: `Name() ActionName` plus unexported
  `isAction()`, sealing implementations to this package.
- `StatusAction` — `action.go`: `Action` + `Target() State`.
- `RetentionAction` — `action.go`: `Action` + unexported
  `isRetentionAction()`.
- Retention actions are deliberately NOT `StatusAction`s, so applying one to the
  status machine is unrepresentable (`action.go`).

Complete variant set:

| Variant | Fields | `Name()` | `Target()` | Subset |
|---|---|---|---|---|
| `Start` (`action.go`) | `Assignee string` | `start` | `InProgress` | StatusAction |
| `Done` (`action.go`) | none | `done` | `Closed` | StatusAction |
| `Close` (`action.go`) | `Outcome Outcome` | `close` | `Closed` | StatusAction |
| `Reopen` (`action.go`) | none | `reopen` | `Open` | StatusAction |
| `Archive` (`action.go`) | none | `archive` | — | RetentionAction |
| `Unarchive` (`action.go`) | none | `unarchive` | — | RetentionAction |
| `Delete` (`action.go`) | none | `delete` | — | RetentionAction |
| `Restore` (`action.go`) | none | `restore` | — | RetentionAction |

`Start` is the only variant carrying an assignee — it is described as the only
action that rewrites the assignee (`action.go`). Encoding pinned by
`TestActionSumEncodings`, `lifecycle_test.go`.

## 1.6 `Outcome` (close reason payload) — `action.go`

`Outcome` interface: `Resolution() Resolution` + unexported `isOutcome()`
(`action.go`).

| Variant | Payload field | `Resolution()` |
|---|---|---|
| `Duplicate` (`action.go`) | `Of string` — the canonical ticket | `ResolutionDuplicate` |
| `Superseded` (`action.go`) | `By string` — the replacing ticket | `ResolutionSuperseded` |
| `Obsolete` (`action.go`) | none | `ResolutionObsolete` |
| `Wontfix` (`action.go`) | none | `ResolutionWontfix` |

Terminal outcomes structurally cannot carry a redirect target (`action.go`).
Agreement between outcome encodings and the redirect predicate is pinned by
`TestOutcomeEncodingsAgreeWithRedirectPredicate`, `lifecycle_test.go`.

## 1.7 `Resolution` — `resolution.go`

`type Resolution string` — `resolution.go`.

Complete value set (`resolution.go`):

| Constant | Value | Meaning (per `resolution.go`) |
|---|---|---|
| `ResolutionDuplicate` | `"duplicate"` | redirects to a canonical ticket |
| `ResolutionSuperseded` | `"superseded"` | redirects to a canonical ticket |
| `ResolutionObsolete` | `"obsolete"` | the need is gone; terminal |
| `ResolutionWontfix` | `"wontfix"` | standing decision not to do the work; terminal |

- `(Resolution).RedirectsToCanonical() bool` — `resolution.go`: true for
  exactly `duplicate` and `superseded`. Pinned by `TestRedirectsToCanonical`,
  `lifecycle_test.go`.
- `ParseResolution(s string) (Resolution, error)` — `resolution.go`:
  trims surrounding whitespace only — **no lowercasing** (`resolution.go`);
  accepts the four constants; error text
  `resolution must be one of: duplicate, superseded, obsolete, wontfix`
  (`resolution.go`). Pinned by `TestParseResolutionRoundTrips`
  (`lifecycle_test.go`) and `TestParseResolutionRejectsInvalid`.
- `Resolutions() []Resolution` — `resolution.go`: a fresh slice per call,
  `duplicate, superseded, obsolete, wontfix`; `ParseResolution`'s admissible
  set is membership in it.
- `cloneResolution(*Resolution) *Resolution` — `resolution.go`: nil in →
  nil out; otherwise a fresh pointer to a copy.

## 1.8 Leaf status primitives — `status_states.go`

Three unexported variants, all `StatusPrimitive`:

| Variant | `State()` | `Progress()` | `ClosedAt()` | `Resolution()` | `RedirectTarget()` |
|---|---|---|---|---|---|
| `openState` | `Open` | `{Open:1, Total:1}` | nil | nil | nil |
| `inProgressState` | `InProgress` | `{InProgress:1, Total:1}` | nil | nil | nil |
| `closedState` | `Closed` | `{Closed:1, Total:1}` | clone of `closedAt` | clone of `resolution` | clone of `redirectTarget` |

`closedState` fields are all pointers (`status_states.go`): closed
**may** carry a close time, a resolution, and (for a redirecting resolution) a
target — none is mandatory at the type level (rationale `status_states.go`).

### `NewStatus(state State, closedAt *time.Time, resolution *Resolution, redirectTarget *string) StatusPrimitive` — `status_states.go`
- Dispatches on `DefaultOpen(string(state))`, so blank/unrecognized state →
  `openState` (`status_states.go`).
- For `Closed`: if `resolution == nil` **or**
  `!resolution.RedirectsToCanonical()`, `redirectTarget` is forced to nil
  (`status_states.go`); the closed leaf stores cloned `closedAt`,
  cloned `resolution`, and `normalizeRedirectTarget(redirectTarget)`
  (`status_states.go`).
- For `InProgress`: returns bare `inProgressState{}` — `closedAt`, `resolution`,
  `redirectTarget` are all discarded (`status_states.go`).
- Default (incl. `Open`): bare `openState{}` (`status_states.go`).
- Pinned by `TestNewStatusStateMirrorsValue` (`lifecycle_test.go`),
  `TestNewStatusClosedAtBelongsOnlyToClosed`,
  `TestNewStatusResolutionBelongsOnlyToClosed`,
  `TestNewStatusRedirectTargetRequiresRedirectingResolution`.

### `Apply(current StatusPrimitive, action StatusAction, at stamp.Instant) StatusPrimitive` — `status_states.go`
The one transition for all three leaf variants.
- `Moves(current, action)` — `current.State() != action.Target()` — is the
  same-state rule's one owner. When the action does not move, `Apply` returns
  the receiver **unchanged**. Consequence: re-closing a closed issue keeps the
  existing resolution/closedAt rather than rewriting it (pinned by
  `TestApplySameStateReturnsReceiverUnchanged`, `lifecycle_test.go`).
- Otherwise the result is `NewStatus(action.Target(), &closedAt, closeResolution(action), closeRedirectTarget(action))`
  with `closedAt = at.Time()`, so `NewStatus` decides what each target state
  keeps: a close records the stamp, its resolution and its target; a start or
  a reopen lands on a variant that carries none of them (pinned by
  `TestApplyReopenClearsResolution`, `lifecycle_test.go`).
- Cannot fail — no error channel.
- Target matrix pinned by `TestApplyTargetStateMatrix` (`lifecycle_test.go`)
  and close bookkeeping by `TestApplyClosedAtBookkeeping`.

### `stamp.Instant` and `stamp.Next(now, newest time.Time) Instant` — `internal/model/stamp/stamp.go`
The instant a write is stamped at, built by `Next`: `now` when it is past
`newest`, else `newest` plus one nanosecond put in UTC. `now` is a clock
reading, already UTC (`storage.Clock.Now`), and is taken as given. `Time()` reads
it where a write records it, and panics on an Instant `Next` did not build (the
zero value). `Ahead(t)` is how far it is past `t`. Every writer of a write's
instant takes one: `Apply`, `Retain`, `StatusChange.Write`, `Issue.Stamped`, and
both engines' event, label, field, phase, retention and create writes.
Pinned by `TestStampNext` (`phase_test.go`), across zones, and
`TestTimeRefusesAnInstantNextDidNotBuild` (`stamp_test.go`).

### `closeResolution(action StatusAction) *Resolution` — `status_states.go`
- If the action is a `Close`: `c.Outcome == nil` **panics** with
  `lifecycle: Close action requires an Outcome; use Done for the neutral success close`
  (`status_states.go`); otherwise returns a pointer to
  `c.Outcome.Resolution()`.
- Any other action (including `Done`) → nil, i.e. `done` is the neutral success
  close that records no resolution (`status_states.go`).

### `closeRedirectTarget(action StatusAction) *string` — `status_states.go`
Non-`Close` → nil. `Duplicate` → its `Of`; `Superseded` → its `By`; any other
outcome → nil. `NewStatus` normalizes the result through `normalizeRedirectTarget`.

### `normalizeRedirectTarget(target *string) *string` — `status_states.go`
nil → nil; `strings.TrimSpace`; empty after trim → nil; otherwise a **fresh**
pointer to the trimmed string (never an alias of the input). Pinned by
`TestApplyCloseNormalizesBlankRedirectTarget`, `lifecycle_test.go`, and the
outcome pass-through by `TestApplyCloseCarriesOutcomeThroughMachine`.

Helpers: `cloneTime` (`status_states.go`), `cloneString`
(`status_states.go`) — nil-preserving deep copies.

## 1.9 `Tally` (container primitive) — `all_of.go`

- `(Progress).State() State` — `all_of.go`: the container rule, whichever
  way the counts were reached:
  - `Total > 0 && Closed == Total` → `Closed`
  - else `InProgress > 0 || Closed > 0` → `InProgress`
  - else → `Open` (so a container with **no leaves** is `Open`).
- `type Tally struct { Leaves Progress }` — `all_of.go`: a container's
  lifecycle, the count of its leaves' states however an engine counted them.
  `State()` is `Leaves.State()`; `Progress()` is `Leaves`. Pinned by
  `TestTallyStateIsTheContainerRule`, `lifecycle_test.go`.
- `Tally` is not a `StatusPrimitive`, so `Apply` cannot be handed one
  (`all_of.go`; pinned by `TestTallyIsNotAStatusPrimitive`, `lifecycle_test.go`).

## 1.10 Retention axis — `retention.go`

`type Retention interface{ isRetention() }` — `retention.go`. Sealed to three
value variants (`retention.go`):

| Variant | Fields | Meaning |
|---|---|---|
| `Live` (`retention.go`) | none | in the flow; the meaning assigned to the axis's zero value (`retention.go`) |
| `Archived` (`retention.go`) | `At time.Time` | soft-hidden since `At`; out of default listings but **retained in rank space**; reversible via unarchive (`retention.go`) |
| `Deleted` (`retention.go`) | `At time.Time` | soft-removed since `At`; **excluded from rank space**; reversible via restore (`retention.go`) |

Archived-and-deleted simultaneously is unrepresentable (`retention.go`).

### `Frozen(r Retention) bool` — `retention.go`
`Live` → false; `Archived`/`Deleted` → true; anything else (raw nil, typed-nil
pointer variant) **panics** `illegal Retention value %T` (`retention.go`).
Pinned by `TestFrozen` (`retention_test.go`) and
`TestFrozenRefusesImpostors`.

### `Thaw(r Retention) (RetentionAction, bool)` — `retention.go`
`Live` → `(nil, false)`; `Archived` → `(Unarchive{}, true)`; `Deleted` →
`(Restore{}, true)`; anything else **panics** like `Frozen`. `Frozen` is
defined as Thaw's second result. Pinned by `TestThawIsTheActionRetainTakesToLive`
(`retention_test.go`), which derives the expected action from `Retain`'s table:
for each frozen variant, the one retention action `Retain` takes to `Live`.

### `Retain(cur Retention, action RetentionAction, at stamp.Instant) (Retention, error)` — `retention.go`
Pure (no clock, no store); the write supplies its stamp `at`, which an archive or delete records as its time. Complete transition table:

| current \ action | `Archive` | `Unarchive` | `Delete` | `Restore` |
|---|---|---|---|---|
| `Live` | → `Archived{At: at}` | err `issue is not archived` | → `Deleted{At: at}` | err `issue is not deleted` |
| `Archived` | err `issue is already archived` | → `Live{}` | → `Deleted{At: at}` | err `cannot restore archived issue; it is not deleted — unarchive it instead` |
| `Deleted` | err `cannot archive deleted issue` | err `cannot unarchive deleted issue` | err `issue is already deleted` | → `Live{}` |

- Every err cell is a `RetentionError` (`retention.go`). The three `cannot …` cells
  are refusals; every other err cell is `Satisfied()` — the state the action asks
  for already holds. Pinned per cell by `TestRetainTransitionTable`
  (`retention_test.go`).

- Deleting an `Archived` issue **drops the archive stamp**, so a later restore
  always lands on `Live` (`retention.go`; pinned by
  `TestRetainArchiveDeleteRestoreLandsLive`, `retention_test.go`).
- An impostor `RetentionAction` panics `illegal RetentionAction value %T`
  (`retention.go`); an impostor `Retention` panics
  `illegal Retention value %T` (`retention.go`). Pinned by
  `TestRetainRefusesImpostors` (`retention_test.go`) and
  `TestRetainRefusesImpostorActions`. Full table pinned by
  `TestRetainTransitionTable` (`retention_test.go`).

### `RetentionFromTimestamps(archivedAt, deletedAt *time.Time) Retention` — `retention.go`
Decodes the two-nullable-timestamp encoding. Precedence: `deletedAt != nil` →
`Deleted{*deletedAt}` (deletion dominates, and a legacy both-set row drops its
archive stamp); else `archivedAt != nil` → `Archived{*archivedAt}`; else `Live{}`.
Pinned by `TestRetentionFromTimestamps`, `retention_test.go`.

### `RetentionTimestamps(r Retention) (archivedAt, deletedAt *time.Time)` — `retention.go`
`Live` → `(nil, nil)`; `Archived` → `(&At, nil)`; `Deleted` → `(nil, &At)`;
anything else **panics** `illegal Retention value %T` (`retention.go`).
Round trip pinned by `TestRetentionTimestampsRoundTrip` (`retention_test.go`);
impostor refusal by `TestRetentionTimestampsRefusesImpostors`.

### `Retentions() []Retention` — `retention.go`
Every retention variant, in the order a ticket leaves the flow: `Live{}`, `Archived{}`,
`Deleted{}`. Every listing of the retentions derives from it, the state nodes among them (§1.11).

## 1.11 State nodes — `state_node.go`

`type StateNode struct{ name string }` — `state_node.go`. One state of a ticket's lifecycle, as a
statechart names its states: a status, a phase (nested inside `PhasedState`), or a retention (a
region of its own, beside the status). A ticket is in one node of each region at once, plus its
phase while it has one. The name is unexported, so a node is built only by these, and a parsed
node is always one of `StateNodes()`:

- `StatusNode(s State) StateNode` — the status's name.
- `PhaseNode(p Phase) StateNode` — the phase as given, so a phase read back from history under a
  name a newer lit wrote is that phase's node.
- `RetentionNode(r Retention) StateNode` — the retention's `RetentionName`.

`(StateNode).String()` is the node's name.

`PhasedState` (`phase.go`) is `InProgress`, the status the phases nest inside: a move into it
enters `plan`, and leaving it ends the phase.

### `StateNodes() []StateNode` — `state_node.go`
Every node, in the order the work passes through them: each of `States()`, with each of `Phases()`
after `PhasedState`, then each of `Retentions()` — `open`, `in_progress`, `plan`, `impl`, `review`,
`merge`, `closed`, `live`, `archived`, `deleted`. Each axis lists itself, so a state the lifecycle
adds is a node with no edit here. Pinned by `TestStateNodesNestThePhasesInsideThePhasedState`
(`state_node_test.go`).

### `ParseStateNode(value string) (StateNode, error)` — `state_node.go`
The only string-to-`StateNode` gate. Reads the name as `ParseState` does, through the shared
`stateName` (`lifecycle.go`): `strings.TrimSpace`, `strings.ToLower`, and `in-progress` read as
`in_progress`. A name that is one of `StateNodes()` is that node; otherwise the error
`unknown state %q: a ticket's states are %s`, where `%q` is the original input and `%s` every
node's name joined by `, `. Pinned by `TestParseStateNode` (`state_node_test.go`): every node reads
back from its own name upper-cased and space-padded, `in-progress` reads as `in_progress`, and a
blank, `in progress`, `reveiw` and `frozen` are refused naming every state.

---

# 2. `internal/model`

## 2.1 Re-exported lifecycle surface — `model.go`

Type aliases (`model.go`): `State`, `Progress`, `ActionName`,
`Resolution`, `Retention`, `Live`, `Archived`, `Deleted`, `Action`,
`StatusAction`, `RetentionAction`, `Start`, `Done`, `Close`, `Reopen`,
`Archive`, `Unarchive`, `Delete`, `Restore`, `Outcome`, `Duplicate`,
`Superseded`, `Obsolete`, `Wontfix`.

Constant re-exports (`model.go`): `StateOpen`, `StateInProgress`,
`StateClosed`; `ActionStart/Done/Close/Reopen`;
`ActionArchive/Unarchive/Delete/Restore`;
`ResolutionDuplicate/Superseded/Obsolete/Wontfix`.

Function re-exports (`model.go`): `ParseState`, `States`, `Resolutions`,
`ParseAction`, `Actions`, `DefaultOpen`, `ParseResolution`, `RetentionFromTimestamps`,
`RetentionTimestamps`, `Retain`, `Frozen`.

## 2.2 `IssueType` — `issue_type.go`

`type IssueType string` — `issue_type.go`.

Complete value set (`issue_type.go`): `TypeTask="task"`,
`TypeFeature="feature"`, `TypeBug="bug"`, `TypeChore="chore"`,
`TypeEpic="epic"`.

- `IssueTypes() []IssueType` — `issue_type.go`: fresh slice per call, in
  canonical order `task, feature, bug, chore, epic`.
- `ParseIssueType(s string) (IssueType, error)` — `issue_type.go`:
  `ToLower(TrimSpace(s))`, then exact membership in `IssueTypes()`. On miss
  returns the package-level `errInvalidIssueType` whose text is
  `issue type must be ` + `oxfordOr(IssueTypes())` =
  `"issue type must be task, feature, bug, chore, or epic"`
  (`issue_type.go`). Pinned by `TestParseIssueType`,
  `model_test.go`.
- `(IssueType).IsContainer() bool` — `issue_type.go`: true **only** for
  `TypeEpic`.
- `ContainerTypes() []IssueType` — `issue_type.go`: the subset of
  `IssueTypes()` for which `IsContainer()` holds (today: `[epic]`); returns nil
  if the subset is empty.
- `oxfordOr[T ~string](values []T) string` — `issue_type.go`: single element
  → that element; two → `a + " or " + b` (no comma); three or more →
  `strings.Join(all but last, ", ") + ", or " + last`. Generic over `~string` so
  one renderer serves every sealed vocabulary in the package — `IssueTypes()`
  passes its own named string type, `priorityTokens()` passes rendered `[]string`
  — instead of each domain reimplementing the phrasing.

## 2.3 `Priority` — `priority.go`

`type Priority int` — `priority.go`. Complete value set (`priority.go`):
`PriorityNormal = 0`, `PriorityUrgent = 1`.

- `priorityVocabulary` — `priority.go`: the one table the domain is spelled
  in, in canonical order, each entry pairing a `Priority` with its display word;
  its first entry is where out-of-domain ints coerce. Every other function in the
  file is a read of it in some direction, which is what makes the word a read
  surface prints the same word the write flag accepts.
- `priorityEntry(v int) (Priority, string)` — `priority.go`: the table's
  only scan-by-value, resolving any raw int onto its entry and coercing
  out-of-domain values onto the first. `CanonicalPriority` and `String` are each
  one line of it, so a priority's number and its word cannot resolve differently.
- `CanonicalPriority(v int) Priority` — `priority.go`: returns
  `PriorityUrgent` iff `v == 1`; **every other int** (including negatives and
  anything ≥2) maps to `PriorityNormal`. Idempotent — its fixed points are the
  legal priorities (pinned by `TestCanonicalPriorityIsIdempotent`,
  `priority_test.go`).
- `ParsePriority(v int) (Priority, error)` — `priority.go`: the int gate,
  for the import and bulk payloads; accepts only values already canonical
  (0 and 1), otherwise returns `0` and the shared `errInvalidPriority`. Pinned by
  `TestParsePriorityAcceptsExactlyCanonicalFixedPoints` (`priority_test.go`),
  `TestCanonicalizedPriorityAlwaysParses`,
  `TestCanonicalPriorityPreservesRestoreTolerance`.
- `ParsePriorityName(raw string) (Priority, error)` — `priority.go`: the
  string gate, and the only string-to-Priority conversion; backs the `--priority`
  flag on `new`/`followup`/`update`. Lowercases and trims, then accepts either
  spelling a read surface emits — the display word (`lit show`, the issue rows) or
  the decimal (`lit export`, the `lit import` payload) — and refuses every other
  token, so `--priority 7` cannot reach the store and `--priority 2` does not
  inherit `CanonicalPriority`'s salvage coercion. Added by links-cli-bvko, which
  fixed a `--priority` declared as an `fs.Int`: pflag's `strconv.ParseInt` refused
  the very word every read surface printed, and its bare error missed the
  `validation_refused` arm, drawing the default "Retry the command" remediation on
  a refusal no retry can change. Pinned by
  `TestPriorityWordRoundTripsThroughTheWriteGate` (`priority_test.go`),
  `TestPriorityDecimalRoundTripsThroughTheWriteGate`,
  `TestParsePriorityNameAgreesWithParsePriorityOnTheDecimalDomain`,
  `TestParsePriorityNameRejectsEverythingOutsideTheVocabulary`,
  `TestParsePriorityNameCanonicalizesCaseAndSpace`.
- `errInvalidPriority` — `priority.go`: the one refusal both gates return,
  built at init from `priorityTokens()` through `oxfordOr`, so it names every
  accepted token in both spellings (`priority must be normal (0) or urgent (1)`)
  rather than a fixed string that could drift from the domain. Pinned by
  `TestPriorityRefusalNamesEveryAcceptedToken` (`priority_test.go`).
- `Priorities() []Priority` — `priority.go`: the legal priorities in
  canonical order, for callers that render the vocabulary (flag help, usage
  strings) instead of spelling the set again.
- `(Priority).String() string` — `priority.go`: the word for the
  priority `priorityEntry` resolves the receiver to, so `"urgent"` for
  `PriorityUrgent` and `"normal"` for **everything else** — total over raw ints,
  which the salvage paths rely on. Pinned by `TestPriorityString`,
  `priority_test.go`, and — as the round trip against the write gate —
  `TestPriorityWordRoundTripsThroughTheWriteGate`.

## 2.4 `RelationType` — `relation_type.go`

`type RelationType string` — `relation_type.go`. Complete value set
(`relation_type.go`): `RelBlockedBy="blocked-by"`,
`RelParentChild="parent-child"`, `RelRelatedTo="related-to"`. Every type reads
as the sentence `<src> <type> <dst>` — `blocked-by` is stored
**dependent → dependency** ("<waiting ticket> blocked-by <blocker>"),
`parent-child` child → parent — and the store, the export, and every command
name an edge in that one order (`relation_type.go`).

- `ParseRelationType(s string) (RelationType, error)` — `relation_type.go`:
  `strings.TrimSpace` only — **no lowercasing**; accepts the three constants;
  error text `relation type must be blocked-by, parent-child, or related-to`
  (`relation_type.go`). Pinned by `TestParseRelationType`,
  `relation_type_test.go`.
- `RelationTypeFromStored(s string) RelationType` — `relation_type.go`:
  reads a relation type as a pre-v8 store or a version < 3 export wrote it —
  `"blocks"` (`legacyBlockedBySpelling`) maps to `RelBlockedBy`, the same
  orientation; every other spelling passes through unchanged, unvalidated.
  Pinned by `TestRelationTypeFromStored`, `relation_type_test.go`.
- `(RelationType).SingleValuedFromSrc() bool` — `relation_type.go`: true
  only for `parent-child` (a child has at most one parent); `blocked-by` and
  `related-to` are many-valued.
- `(RelationType).CanonicalEndpoints(src, dst string) (string, string)` —
  `relation_type.go`: for `related-to` (undirected) returns the pair
  sorted ascending — swaps iff `dst < src`; directed types pass through
  unchanged. Pinned by `TestRelationTypeCanonicalEndpoints`,
  `relation_type_test.go`.

## 2.5 Labels — `label.go`

`NormalizeLabel(label string) (string, error)` — `label.go`:
`strings.ToLower(strings.TrimSpace(label))`; empty after normalization →
error `label is required` (`label.go`); containing `,` → error
`label cannot contain commas` (commas are reserved as the list separator on
input surfaces) (`label.go`). Otherwise returns the normalized form.

## 2.6 `Capabilities` / `StatusView` — `capabilities.go`

- ``type Capabilities struct { Status *StatusView `json:"status,omitempty"` }`` —
  `capabilities.go`.
- `type StatusView struct` — `capabilities.go`:
  - `Value State` (`json:"value"`)
  - `ClosedAt *time.Time` (`json:"closed_at,omitempty"`)
  - `Resolution *lifecycle.Resolution` (`json:"resolution,omitempty"`)
  - `RedirectTarget *string` (`json:"redirect_target,omitempty"`)
  - Assignee is explicitly **not** part of the status capability
    (`capabilities.go`).
- `capabilitiesFrom(l lifecycle.Lifecycle) Capabilities` — `capabilities.go`:
  root-only, no recursion. If `l` is a `lifecycle.StatusPrimitive`, returns a
  populated `StatusView` from `State()/ClosedAt()/Resolution()/RedirectTarget()`;
  otherwise returns the empty `Capabilities{}`.
- `cloneTime` / `cloneResolution` / `cloneString` — `capabilities.go`:
  nil-preserving deep copies.

## 2.7 `Issue` — `model.go`

| Field | Type | JSON tag | Semantics |
|---|---|---|---|
| `ID` | string | `id` | issue identifier |
| `Title` | string | `title` | |
| `Description` | string | `description` | |
| `Prompt` | string | `prompt,omitempty` | |
| `Plan` | string | `plan,omitempty` | how the work will be done, written before it starts so a reviewer can judge it against the laws; every edit is a new version in the history, and a `PlanReview` names the version it judged |
| `Priority` | `Priority` | `priority` | |
| `IssueType` | `IssueType` | `issue_type` | |
| `Topic` | string | `topic` | |
| `Assignee` | string | `assignee,omitempty` | owner, orthogonal to the status machine and preserved across every transition; the lifecycle leaf carries no assignee |
| `Rank` | string | `rank` | |
| `Lane` | string | `lane` | partitions an epic's children into parallel rank-ordered sub-sequences: same lane → sequenced by rank; different lanes → parallel. Empty string is the shared default lane (fully sequential). Meaningful only within an epic |
| `Labels` | `[]string` | `labels` | |
| `CreatedAt` | `time.Time` | `created_at` | |
| `UpdatedAt` | `time.Time` | `updated_at` | |
| `FollowsUp` | string | `follows_up,omitempty` | |
| `retention` | `lifecycle.Retention` | unexported | sealed retention axis; wire/storage keep the legacy `archived_at`/`deleted_at` pair |
| `lifecycle` | `lifecycle.Lifecycle` | unexported | |
| `pendingHydration` | bool | unexported | |

### Accessors and mutators
- `Retention() lifecycle.Retention` — `model.go`: nil field normalizes to
  `lifecycle.Live{}`.
- `SetRetention(r lifecycle.Retention)` — `model.go`: accepts only
  `Live`, `Archived`, `Deleted` value variants; anything else **panics**
  `issue %q: illegal Retention value %T`. Pinned by
  `TestSetRetentionRefusesImpostors`, `model_test.go`.
- `State() State` — `model.go`: `mustLifecycle().State()`.
- `Progress() Progress` — `model.go`: `mustLifecycle().Progress()`.
  Both fail loud on an unhydrated issue rather than returning a zero value
  (`model.go`).
- `InPlay() bool` — `model.go`: `!lifecycle.Frozen(Retention()) &&
  Unfinished(State())` — the single definition of "unfinished". `Unfinished(s State)
  bool` (`model.go`) is every state but closed; `storage.Unfinished()` lists the
  states it admits, so the listing default and `InPlay` read one rule. Pinned by
  `TestInPlayIsTheOneUnfinishedRule`, `lane_test.go`.
- `Capabilities() Capabilities` — `model.go`: a container returns the
  empty `Capabilities{}` **without** requiring hydration; a leaf routes through
  `mustLifecycle()` and therefore panics if unhydrated. Pinned by
  `TestContainerCapabilitiesAreEmptyWithoutHydration` (`model_test.go`) and
  `TestNilLifecycleLeafCapabilitiesPanic`.
- `StatusValue() string` — `model.go`: `""` when no status capability;
  otherwise the state string.
- `AssigneeValue() string` — `model.go`: the `Assignee` field.
- `ClosedAtValue() *time.Time` — `model.go`: nil without a status
  capability; otherwise a clone.
- `ResolutionValue() *lifecycle.Resolution` — `model.go`: clone; nil
  unless closed with a recorded resolution.
- `RedirectTargetValue() *string` — `model.go`: clone; nil unless closed
  with a redirecting resolution carrying a target.
- `IsContainer() bool` — `model.go`: delegates to `IssueType.IsContainer()`
  — decided by type, never by the lifecycle shape. Pinned by
  `TestIsContainerUsesIssueTypeNotLifecycle`, `model_test.go`.
- `IsHydrated() bool` — `model.go`: false if `pendingHydration`; else
  `lifecycle != nil`.
- `mustLifecycle()` — `model.go`: panics
  `issue %q: lifecycle read on unhydrated issue: %v`.
- `lifecycleOrError()` — `model.go`: if `pendingHydration`, returns error
  `issue %s requires store hydration`; if `lifecycle == nil`, **panics**
  `issue %q has no lifecycle (constructed without HydrateStatus/HydrateAllOf)`.
  Pinned by `TestNilLifecycleIssueLifecycleMethodsPanic` (`model_test.go`)
  and `TestNeedsStoreHydrationChildDerivedReadsPanic`.
- `replaceLifecycle(next)` — `model.go`: sets `lifecycle` and clears
  `pendingHydration`; the single centralized mutation path.

### Lane identity
`type LaneID struct { epic, key string; solo bool }` — `model.go`. Fields
unexported so `LaneOf` is the only construction route (`model.go`).

`LaneOf(issue Issue, parent *Issue) LaneID` — `model.go`:
- `parent == nil` **or** `!parent.IsContainer()` → `LaneID{key: issue.ID, solo: true}`
  (a "lane of one"; a non-container parent scopes nothing, a shape only
  restored data holds under containment — `model.go`).
- otherwise → `LaneID{epic: parent.ID, key: issue.Lane}` — siblings sharing the
  same `Lane` spelling (including the empty spelling) are one lane.
- Reads no lifecycle, so it answers for an unhydrated issue (`model.go`).
- Pinned by `TestLaneOfGroupsSiblingsBySpelling` (`lane_test.go`),
  `TestLaneOfScopesToTheEpic`,
  `TestLaneOfWithoutAnEpicIsALaneOfOne`,
  `TestSoloLaneCannotCollideWithAnEpicLane`.

Accessors: `Epic()` (`model.go`), `Key()` (`model.go`).
`String()` — `model.go`: solo → the bare key (the issue id); otherwise
`epic + "#" + key`, so an epic's unnamed default lane renders `"epic#"` and is
never mistaken for the epic itself. Pinned by
`TestLaneStringDistinguishesTheEpicFromItsDefaultLane` (`lane_test.go`) and
`TestLaneAccessorsReportBothHalves`.

### Action dispatch
`FrozenIssueError` — `model.go`: fields `ID string`, `Retention
lifecycle.Retention`, `Thaw lifecycle.RetentionAction`. `Error()` →
``issue %s is %s, so its status cannot change: run `lit %s %s` first`` with the
id, `RetentionName(Retention)`, `Thaw.Name().Verb()`, and the id. Implements
`Refusal`.

`ContainerActionError` — `model.go`: fields `ID string`,
`Action ActionName`, `Target State`, `State State`, `Progress Progress`.
`Target` is the state the action asked for; `State` is the one the children
establish.
- `Unfinished() int` — `model.go`: `Progress.Total - Progress.Closed`.
- `Satisfied() bool` — `model.go`:
  `Target == State && Progress.Total > 0 && Unfinished() == 0`. The one predicate
  separating a request the children already meet from a refusal; the CLI's
  reason and exit-code mappings read it rather than re-deriving it from counts.
  The target match alone is not sufficient: the container rule
  (`Progress.State`, `all_of.go`) gives `InProgress` whenever a leaf is in
  progress or closed, so `start` on a part-done epic matches its own target
  with work left, and gives `Open` for an epic with no leaves, so `open`
  matches there too. The two count conjuncts admit
  only the all-children-closed case without naming `Closed`.
- `Error() string` — `model.go`, two exact wordings (the word rendered inside the backticks in both is the action's invocation verb, `ActionName.Verb()`, not its persisted event encoding; the state is substituted as `State.Display()`, so `in_progress` renders `in progress`):
  - `Satisfied()` → ``epic %s is already %s, so `%s` has nothing to do: an epic's state derives from its children (%d of %d done)``
  - else → ``cannot `%s` epic %s: it is %s, and an epic's state derives from its children rather than from this command (%s)``, where the final clause is `childClause()`.
- `childClause() string` — `model.go`, three exact wordings:
  - `Progress.Total == 0` → `it has no children`
  - `Unfinished() == 0` → `all %d are done`
  - else → `%d of %d are not done`

`(Issue).PlanStatus(action lifecycle.StatusAction) (StatusChange, error)` — `model.go`. It takes no instant: a caller that only asks whether a transition lands has none to invent.
1. `lifecycleOrError()`; on error returns the error.
2. If `i.IsContainer()` → returns
   `ContainerActionError{ID, action.Name(), State(action.Target()), State(root.State()), root.Progress()}`
. Every status action on a container is refused, including one
   whose target the children already establish — the refusal is what keeps a
   `start` that changes nothing from reaching the engines' no-op rule, which
   would decide on the claimant alone. Pinned by
   `TestPlanStatusRefusesContainerForEveryAction`, `model_test.go`.
3. If `lifecycle.Thaw(Retention())` reports frozen → returns
   `FrozenIssueError{ID, Retention(), thaw}`. After the container check, so a
   frozen container still refuses as a container. Pinned by
   `TestPlanStatusRefusesFrozenLeafNamingTheThaw` and
   `TestPlanStatusOnFrozenContainerRefusesAsContainer` (`model_test.go`).
4. A start's assignee is parsed by `NormalizeAssignee`, refused when no filter
   could select it, and carried in canonical form in the action. Pinned by
   `TestPlanStatusRefusesAStartWhoseAssigneeNoFilterCanSelect`.
5. If the root is not a `lifecycle.StatusPrimitive` → error
   `no %s action available on this issue`.
6. Otherwise returns the `StatusChange`. Root-only: the action is planned
   against the root lifecycle primitive (`model.go`).

`StatusChange` (`model.go`) — an accepted, unstamped action; only `PlanStatus`
builds one. It holds what `PlanStatus` proved: the leaf `StatusPrimitive` and,
for a start, the parsed `Take{Assignee Text, Reclaim bool}`.
- `Changed()` — the action moves the status (`lifecycle.Moves`).
- `Taking() (Take, bool)` — a start's `Take`; `Reclaims()` — its `Reclaim`.
- `Write(at stamp.Instant) (Issue, []FieldChange)` — the stamped post-state
  (`lifecycle.Apply` on the leaf, a start's assignee, `Stamped(at)`) and the
  change rows read off it: `status`, `closed_at`, `resolution`,
  `redirect_target`, `assignee`, each when it moved. Pinned by
  `TestPlanStatusTargetStateOnLeafProducesTargetState`,
  `TestPlanStatusCloseOutcomeSurfacesThroughResolutionValue`,
  `TestWriteRecordsTheStampOnce` and
  `TestWriteStartTakesTheTicketForTheCanonicalAssignee` (`model_test.go`).

`(Issue).Stamped(at stamp.Instant) Issue` (`model.go`) — the issue with `at` as
its `UpdatedAt`; every write that moves an existing row sets updated_at through
it, and a rank move sets none.

`RetentionChanges(before, after Retention) []FieldChange` (`model.go`) — the
`archived_at` / `deleted_at` rows a retention move records, built by
`TimestampChange` like every timestamp change row (`StampText`, `""` when
absent).

### Hydration
- `HydrateStatus(issue Issue, view StatusView) (Issue, error)` — `model.go`:
  replaces the lifecycle with
  `lifecycle.NewStatus(view.Value, view.ClosedAt, view.Resolution, view.RedirectTarget)`.
  Never returns a non-nil error today.
- `HydrateRow(issue Issue, view StatusView, leaves Progress) (Issue, error)` —
  `model.go`: dispatches on `issue.IssueType.IsContainer()` → sets
  `lifecycle.Tally{Leaves: leaves}` (the progress its leaves have made, which
  each engine reads as it can), else `HydrateStatus(issue, view)`.
- `ProgressOf(issues []Issue) (Progress, error)` — `model.go`: field-wise sum
  of each issue's `Progress()` — a leaf's own, a container's its leaves' —
  read through `lifecycleOrError()`, so the first error propagates with a zero
  `Progress`.
- `HydrateAllOf(issue Issue, children []Issue) (Issue, error)` — `model.go`:
  `HydrateRow(issue, StatusView{}, ProgressOf(children))`; a `ProgressOf` error
  returns `Issue{}`.

### JSON encoding
Wire struct `issueJSON` — `model.go`. Keys in declaration order:
`id`, `title`, `description`, `prompt` (omitempty), `plan` (omitempty),
`status` (`*State`, omitempty), `priority`, `issue_type`, `topic`, `assignee`
(omitempty), `rank`, `lane`, `labels`, `follows_up` (omitempty), `created_at`,
`updated_at`, `closed_at` (omitempty),
`resolution` (omitempty), `redirect_target` (omitempty), `archived_at`
(omitempty), `deleted_at` (omitempty). Notably: no `progress` key (pinned by
`TestIssueJSONOmitsProgress`, `model_test.go`).

`IssueWireFields() []string` — `model.go`: reflects over `issueJSON`,
cuts each `json` tag at the first comma; skips fields tagged `-`; falls back to
the Go field name when the tag name is empty. Pinned by
`TestIssueWireFieldsCoverMarshalOutput`, `model_test.go`.

`(Issue).MarshalJSON()` — `model.go`:
- `pendingHydration` → error `issue %s requires store hydration`.
- `lifecycle == nil` → error `issue %s has no hydrated lifecycle`.
  Pinned by `TestNilLifecycleIssueMarshalJSONErrors`, `model_test.go`.
- Status fields (`status`, `closed_at`, `resolution`, `redirect_target`) are
  emitted only when the root exposes a status capability — so a
  hydrated epic emits none of them.
- `archived_at`/`deleted_at` come from `lifecycle.RetentionTimestamps(i.Retention())`
.

`(*Issue).UnmarshalJSON(data)` — `model.go`:
- Copies the plain fields and sets `retention` from
  `RetentionFromTimestamps(payload.ArchivedAt, payload.DeletedAt)`.
- If `IssueType.IsContainer()` → sets `pendingHydration = true`,
  `lifecycle = nil` (JSON may never synthesize container lifecycle).
  Pinned by `TestIssueJSONRoundTripEpicRequiresStoreHydration`,
  `model_test.go`.
- Else if `status` is present → `HydrateStatus` with the decoded
  value/closed_at/resolution/redirect_target (cloned). Pinned by
  `TestIssueJSONRoundTripLeafPreservesStatusFields` (`model_test.go`) and
  `TestIssueJSONRoundTripPreservesPrompt`.
- Else → error
  `issue %s: cannot hydrate lifecycle from JSON (missing status field on non-epic)`
. Pinned by `TestIssueJSONRejectsLeafWithoutStatus`,
  `model_test.go`.

## 2.8 Other record types — `model.go`

- `Relation` — `model.go`: `SrcID` (`src_id`), `DstID` (`dst_id`),
  `Type RelationType` (`type`), `CreatedAt` (`created_at`), `CreatedBy`
  (`created_by`).
- `Comment` — `model.go`: `ID` (`id`), `IssueID` (`issue_id`), `Body`
  (`body`), `CreatedAt` (`created_at`), `CreatedBy` (`created_by`).
- `Label` — `model.go`: `IssueID` (`issue_id`), `Name` (`name`),
  `CreatedAt` (`created_at`), `CreatedBy` (`created_by`).
- `FieldChange` — `model.go`: `Field` (`field`), `From` (`from`), `To`
  (`to`) — all stringified so the schema is field-agnostic (`model.go`).
- `IssueEvent` — `model.go`: `ID` (`id`), `IssueID` (`issue_id`),
  `Action` (`action,omitempty` — optional intent metadata populated by named
  status transitions, empty for plain field updates, `model.go`),
  `Reason` (`reason`), `Actor` (`actor`), `CreatedAt` (`created_at`),
  `Attribution` (`attribution,omitzero`), `Changes []FieldChange` (`changes`).
- `IssueDetail` — `model.go`: `Issue` (`issue`), `Relations`
  (`relations`), `Comments` (`comments`), `Children` (`children`), `Siblings`
  (`siblings`), `BlockedBy` (`blocked_by`), `Related` (`related`), `Blocks`
  (`blocks`), `Parent *Issue` (`parent,omitempty`), `RedirectTarget *Issue`
  (`redirect_target,omitempty` — hydrated from the issue's own redirect target,
  never from the relations graph; `Related` carries only manual peer links,
  `model.go`), `FollowsUp *Issue` (`follows_up,omitempty`), `FollowUps`
  (`follow_ups`), `Events` (`events`), `PlanReviews []PlanReview`
  (`plan_reviews` — every law review recorded against any version of the
  issue's plan, oldest first).
- `Export` — `model.go`: `Version int` (`version`), `WorkspaceID`
  (`workspace_id`), `ExportedAt` (`exported_at`), `Issues`, `Relations`,
  `Comments`, `Labels`, `Events`, `Purges []Purge` (`purges`),
  `PlanReviews []PlanReview` (`plan_reviews`), `ConfigApplies []ConfigApply`
  (`config_applies` — every apply of the project config, oldest first).
  `ExportVersion = 6` — `model.go`: the version every store writes; version 6
  is the first to carry config applies, version 5 the first to carry plan
  reviews, version 4 the first to carry purge records.
- `Purge` — `purge.go`: `IssueID` (`issue_id`), `IssueCreatedAt time.Time`
  (`issue_created_at`), `PurgedAt time.Time` (`purged_at`), `PurgedBy`
  (`purged_by`). The record of a permanently removed issue: the ticket, named
  by its id and its `created_at`, and the act, no content.
- `(Purge).Names(issue Issue) bool` — `purge.go`: `p.IssueID == issue.ID &&
  p.IssueCreatedAt.Equal(issue.CreatedAt)` — the same id, born at the same
  instant (`Equal`, so one instant in two offsets matches).
- `PurgeKey` — `purge.go`: `IssueID, IssueCreatedAt string` — a record's
  identity, the birth spelled once per instant, and what the store's primary
  key holds.
- `(Purge).Key() PurgeKey` — `purge.go`: `IssueID` and
  `StampText(IssueCreatedAt)`, so one instant in two
  offsets is one key. Pinned by `TestPurgeKeyIsOneSpellingPerInstant`
  (`purge_test.go`), which also holds `UnionPurges` of the two spellings to one
  record.
- `UnionPurges(sets ...[]Purge) []Purge` — `purge.go`: one record per ticket,
  keyed by `Key()`, sorted by `IssueID`
  ascending, then `IssueCreatedAt` ascending. Between two records of one ticket
  the one ranked first by `purgeOrder` is kept: earlier `PurgedAt`
  (`time.Time.Compare`), then lesser `PurgedBy` (`strings.Compare`); on a full
  tie the record seen first is kept. Pinned by
  `TestUnionPurgesKeepsTheEarliestRecordOfEachTicket` (`purge_test.go`), which
  also holds two records of one id with different births as two records,
  ordered by birth.
- `(Export).ApplyPurges(purges []Purge) Export` — `purge.go`: returns a copy
  with `Purges = purges` and with every row of a purged issue filtered out. An
  issue of the export is purged when some record with its id `Names` it; an
  issue under a purged id with a different `CreatedAt` is kept. Filtered:
  issues by `ID`, relations whose `SrcID` or `DstID` is purged, comments, labels,
  events and plan reviews by `IssueID`. Filtering is over clones (`keepRows`), so the receiver's
  slices are untouched and a nil collection stays nil. Rows of other issues are
  kept unchanged, including a `FollowsUp`, redirect target, or text naming a
  purged id. Pinned by `TestApplyPurgesDropsEveryRowOfAPurgedIssueAndNothingElse`
  and `TestApplyPurgesLeavesAnotherTicketUnderAPurgedID` (`purge_test.go`).
- `PlanReview` — `plan_review.go`: `ID` (`id`), `IssueID` (`issue_id`),
  `PlanDigest PlanDigest` (`plan_digest`), `Verdict PlanVerdict` (`verdict`),
  `Laws []Law` (`laws` — the cited laws in canonical order: sorted, each once;
  a fail cites at least one), `CreatedAt time.Time` (`created_at`), `CreatedBy`
  (`created_by`). One law review of a ticket's plan: a reviewer's verdict on one
  version of the plan's text. The version is named by the digest of the text it
  judged, not by the number `lit history` shows it under, because a sync that
  merges in an older edit renumbers the versions after it; the digest names the
  same text on every store.
- `(PlanReview).Judges(plan string) bool` — `plan_review.go`:
  `r.PlanDigest == DigestPlan(plan)`.
- `PlanDigest` — `plan_review.go`: `string`, the hex SHA-256 of one plan text.
- `DigestPlan(text string) PlanDigest` — `plan_review.go`: `sha256.Sum256` of the
  text's bytes, hex-encoded — the one way a plan text becomes its digest.
- `ParsePlanDigest(raw string) (PlanDigest, error)` — `plan_review.go`: trims
  `raw` and admits it only when it matches `digestShape`, `^[0-9a-f]{64}$` (the
  lower-case hex `DigestPlan` spells, all 64 digits); anything else is
  ``ValidationError{"a plan is named by its digest, the 64 hex digits `lit show` prints beside its version, got %q"}``
  with the untrimmed `raw`.
- `PlanVerdict` — `plan_review.go`: `string`; constants `PlanPass = "pass"`,
  `PlanFail = "fail"`.
- `ParsePlanVerdict(raw string) (PlanVerdict, error)` — `plan_review.go`: trims
  `raw`; `pass` or `fail` is returned, anything else is
  `ValidationError{"verdict must be pass or fail, got %q"}` with the untrimmed
  `raw`.
- `Law` — `plan_review.go`: `string`, one law's token. lit holds no list of laws,
  so a token is checked for its shape, not looked up.
- `ParseLaw(raw string) (Law, error)` — `plan_review.go`: trims `raw` and admits
  it only when it matches `lawShape`, `^[a-z][a-z0-9]*(-[a-z0-9]+)*$`
  (lower-case words joined by hyphens, so no comma); anything else is
  `ValidationError{"a law is its token, lower-case words joined by hyphens (one-source-of-truth), got %q"}`
  with the untrimmed `raw`.
- `CanonicalLaws(laws []Law) []Law` — `plan_review.go`: a copy, `slices.Sort`ed
  then `slices.Compact`ed — sorted, each once; the input is untouched.
- `ConfigApply` — `config_apply.go`: `ID` (`id`), `Content string` (`content`
  — the whole bytes of the committed project config file), `CreatedAt
  time.Time` (`created_at`), `CreatedBy` (`created_by`). One apply of the
  project config; applies are never edited or removed, so the store's applies
  are a history and the newest is the config in force. It holds no separate
  name for its content: the digest is read off the bytes.
- `(ConfigApply).Digest() ConfigDigest` — `config_apply.go`:
  `DigestConfig(a.Content)`.
- `ConfigDigest` — `config_apply.go`: `string`, the hex SHA-256 of one config
  text.
- `DigestConfig(content string) ConfigDigest` — `config_apply.go`:
  `sha256.Sum256` of the content's bytes, hex-encoded.
- `(ConfigDigest).Short() string` — `config_apply.go`: the first twelve hex
  digits.
- `ConfigApplyOrdering(a, b ConfigApply) int` — `config_apply.go`: the
  `CreatedAt` instant (`time.Time.Compare`), then the id (`strings.Compare`) —
  oldest first.
- `ConfigInForce(applies []ConfigApply) (ConfigApply, bool)` —
  `config_apply.go`: the greatest apply by `ConfigApplyOrdering`
  (`slices.MaxFunc`), or false for none, when the store runs on lit's
  defaults; every store holding the same applies picks the same one, whatever
  order they arrived in.

## 2.9 `Attribution` — `model.go`

Struct with two unexported fields: `stream`, `workspace` (`model.go`).
Both are documented as opaque by mandate: nothing user-, host- or path-shaped
may be carried, because the database syncs to shared remotes
(`model.go`).

- `NewAttribution(stream, workspace string) Attribution` — `model.go`:
  if **either** is `""`, returns the zero `Attribution{}`; otherwise the complete
  pair. Half pairs collapse silently to "unattributed" (`model.go`).
  Pinned by `TestNewAttributionAdmitsOnlyCompleteOrAbsent`,
  `attribution_test.go`.
- `Stream()` / `Workspace()` — `model.go`.
- `IsZero() bool` — `model.go`: `a == Attribution{}`; consulted by
  `encoding/json` for `omitzero`.
- `Present() bool` — `model.go`: `!IsZero()`.
- `attributionWire` — `model.go`: JSON keys `stream,omitempty` and
  `workspace,omitempty`.
- `MarshalJSON` — `model.go`.
- `UnmarshalJSON` — `model.go`: decodes the wire pair then routes through
  `NewAttribution`, so `{"stream":"x"}` with no workspace decodes to the absent
  pair. Pinned by `TestAttributionDecodeCollapsesAHalfPair`
  (`attribution_test.go`), `TestAttributionSurvivesARoundTrip`,
  `TestUnattributedEventOmitsAttributionEntirely`.

## 2.10 Export v1/v2 decoding — `model.go`

- `v1ExportHistory` (legacy v1 "history" row) — `model.go`: `issue_id`,
  `action`, `from_status`, `to_status`, `reason`, `created_by`, `created_at`.
- `v1EventID(issueID, action, fromStatus, toStatus, createdBy, createdAt)` —
  `model.go`: joins the six values with `"|"` (timestamp formatted as
  `time.RFC3339Nano`), SHA-256s the key, and returns
  `"evt-v1-" + hex(first 8 bytes)` — a 16-hex-char suffix. Identical rows produce
  identical IDs (dedup-safe); any differing field produces a distinct ID.
- `(*Export).UnmarshalJSON` — `model.go`: decodes into a raw struct
  carrying both `events` and `history`. If `raw.Version < 2` **and**
  `len(raw.History) > 0`, each history row is appended to `Events` as an
  `IssueEvent` with `ID = v1EventID(...)`, `Actor = h.CreatedBy`, and exactly one
  `FieldChange{Field: "status", From: h.FromStatus, To: h.ToStatus}`
  (`model.go`). v2+ exports ignore any `history` array. If `raw.Version < 3`,
  every relation's `Type` is read through `RelationTypeFromStored`, so a
  `blocks` edge decodes as `blocked-by` (`model.go`). `purges`, `plan_reviews`, and
  `config_applies` are read at every version; a pre-v4 file has no purges, a
  pre-v5 file no plan reviews, and a pre-v6 file no config applies
  (`model.go`). The decoded value's
  `Version` is `ExportVersion` whatever version was read, since it is now in
  the current format (`model.go`). Pinned by
  `TestExportDecodeRenamesLegacyBlocksEdges`, `relation_type_test.go`.

## 2.11 `ValidationError` — `validation.go`

`ValidationError{Message string}`; `Error()` returns `Message` verbatim. The
one refusal type for a caller-supplied value that breaks a domain rule; the CLI
maps it to exit 3 and the `validation_refused` remediation. The rules raise it
where they are written: `ParseIssueType` / `ParsePriority` /
`ParsePriorityName` (through `errInvalidIssueType` / `errInvalidPriority`),
`ParseRelationType`, `NormalizeLabel`, and in `internal/issueid`
`NormalizeConfiguredPrefix` and `NormalizeTopicForCreate`.

`Refusal` (`validation.go`) is the interface the CLI actually matches: `error`
plus a marker method `RefusesCommand()`. `ValidationError` implements it, and so
does any refusal type that carries its own fields and declares the method beside
itself: `store.DowngradeTargetAheadError` and `store.DowngradeBelowBaselineError`
(`downgrade.go`), `cli.UpgradeTargetBehindError` (`upgrade.go`), and
`model.FrozenIssueError` (`model.go`), each with a compile-time
`var _ model.Refusal` assertion.

`RecordedError` (`validation.go`) is `error` plus `EventRecord() (facts
map[string]any, counts map[string]int)`: the facts and counts a failed command's
event carries for that error. `ErrorRecord` (`validation.go`) merges the
record of every error in the tree that implements it, depth-first in the order
`errors.As` visits them, and keeps the first value of a key two records share;
a tree with none records nothing. The CLI's invocation event
(`invocation_event.go`) takes a failed command's facts and counts from it.
Implementers: `store.SchemaConvergenceError` (`convergence.go`),
`store.MigrationStepError`, `store.CheckpointResetError`,
`store.CheckpointResetFailedError`, `store.QuarantineBlockError` and
`store.UnsupportedSchemaVersionError` (`migration_runner.go`), and
`store.RemoteSchemaAheadError` (`sync_schema_guard.go`), each with a
compile-time `var _ model.RecordedError` assertion.

`SchemaAhead` (`validation.go`) is `error` plus a marker method
`SchemaAheadOfBinary()`: an error raised because the workspace's schema is past
this binary's schema support. It is not a `Refusal`. The CLI maps it to exit 3
and reason `workspace_schema_ahead` (`error_output.go`).
Implementers: `store.UnsupportedSchemaVersionError` (`migration_runner.go`) and
`store.DowngradeSpanUnsupportedError` (`downgrade.go`), each with a
compile-time `var _ model.SchemaAhead` assertion.

## 2.12 State configuration — `phase.go`

Re-exports (`phase.go`): type `StateNode`; constant `PhasedState`; functions `StateNodes` and
`ParseStateNode` (§1.11).

`ConfigurationOf(issue Issue, events []IssueEvent) []StateNode` — `phase.go`. Every state node the
issue's row and history put it in, outermost first within each region: its status
(`StatusNode(issue.State())`), then the phase `PhaseOf` reads while it has one (`PhaseNode`), then
its retention (`RetentionNode(issue.Retention())`). A transition's crossings are the difference
between the configurations on either side of its write. Pinned by `TestConfigurationOf`
(`phase_test.go`): an open leaf is `open, live`; an in-progress leaf whose history moved it to
`review` is `in_progress, review, live`; a phase a newer lit named reads as recorded
(`in_progress, design, live`); an in-progress epic has no phase (`in_progress, live`); an archived
closed leaf is `closed, archived`.

---

# 3. `internal/issueid`

## 3.1 Constants — `generate.go`
`CollisionProbabilityThreshold = 0.25`; `MinHashLength = 3`;
`MaxHashLength = 8`; `NonceAttempts = 10`;
`Base36Alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"` (lowercase base-36).

Slug bounds — `slug.go`: `PrefixMinLength = 3`, `PrefixMaxLength = 12`,
`TopicMinLength = 3`, `TopicMaxLength = 30`.

## 3.2 ID format
`type Namespace string` — `generate.go`: the text every ID in one id-space
hangs under. Two constructors:
- `TopLevelNamespace(prefix, topic string) Namespace` → `prefix + "-" + topic + "-"`.
- `ChildNamespace(parentID string) Namespace` → `parentID + "."`, so a child ID
  is `<parentID>.<hash>` and grandchildren nest.
- Under one prefix, no two id-spaces render as one namespace, and a rendered
  suffix carries neither dot nor dash, so IDs of different spaces never
  collide (pinned by `TestNamespacesAreDisjoint`, `generate_test.go`, over the
  spaces of the one prefix `proj`). Across prefixes two top-level spaces can
  render as one: prefix and topic both carry dashes, so `pro` + `abc-def` and
  `pro-abc` + `def` both render `pro-abc-def-`. The store sizes every
  top-level space by the count of all dotless IDs, whatever their prefix, and
  probes occupancy store-wide (`internal/store/issue_ids.go`).

`type Content struct { Topic, Title, Description, Creator string; CreatedAt time.Time }`
— `generate.go`: the material an ID is hashed from.

`GenerateHashID(ns Namespace, c Content, length int, nonce int) string`
— `generate.go`.
- Content key: `fmt.Sprintf("%s|%s|%s|%s|%d|%d", c.Topic, c.Title,
  c.Description, c.Creator, c.CreatedAt.UnixNano(), nonce)` (`generate.go`) —
  the namespace, and so the prefix, is **not** part of the hashed content.
- `sha256.Sum256(content)`; the first `hashBytesForLength(length)` bytes are
  base-36 encoded to exactly `length` characters (`generate.go`).
- Result: `string(ns) + hash`, where `hash` is `length` characters from
  `Base36Alphabet` (`generate.go`). Deterministic for identical inputs; a
  different nonce, or a change to any one `Content` field, yields a different
  ID. `TestGenerateHashID` (`generate_test.go`) pins both, and requires an ID
  minted under `TopLevelNamespace("proj", "storage")` to start
  `proj-storage-` and one minted under `ChildNamespace("proj-storage-a7k9")`
  to start `proj-storage-a7k9.`, with exactly `length` characters after the
  namespace at lengths 3, 5 and 8.

`type TakenFunc func(candidate string) (bool, error)` — `generate.go`: the
occupancy probe; an error is never read as "free".

`Mint(ns Namespace, c Content, population int, taken TakenFunc) (string, error)`
— `generate.go`:
- Starting length `min(ComputeAdaptiveLength(population), MaxHashLength)`;
  for each length from there to `MaxHashLength`, nonces `0..NonceAttempts-1`;
  returns the first `GenerateHashID` candidate `taken` reports unoccupied.
- A probe error → `check issue id collision: <err>`; exhaustion →
  `generate unique issue id: exhausted lengths <start>-8`.
- Pinned by `TestMint`, `generate_test.go` (re-roll past an occupied ID, probe
  error, exhaustion).

`PrefixOf(id, topic string) (prefix string, ok bool)` — `generate.go`: reads
the prefix back out of a top-level ID given the topic it was minted with
(both may contain dashes, so the ID alone cannot say where the prefix ends).
`ok` is false for an ID with no dash, a child ID, a topic mismatch, an empty prefix, or a tail
that is not 3–8 base-36 characters (pinned by
`TestPrefixOfReadsTopLevelNamespaceBackwards`, `generate_test.go`).

`hashBytesForLength(length int) int` — `generate.go`: the fewest digest bytes
whose value space addresses all `36^length` renderable hashes, capped at
`sha256.Size` (32): `3→2`, `4→3`, `5→4`, `6→4`, `7→5`, `8→6`. Pinned by
`TestHashBytesForLength`, `generate_test.go`, which also requires 6 for
`MaxHashLength` and 32 for length 99.

`encodeBase36(data []byte, length int) string` — `generate.go`:
- Interprets `data` as a big-endian unsigned big.Int; repeatedly divmod by 36,
  emitting `Base36Alphabet[remainder]`, then reverses (`generate.go`).
  A zero value produces the empty string from the loop.
- If shorter than `length`: **left-padded** with `'0'` (`generate.go`) — so
  an all-zero hash yields all `'0'` characters.
- If longer than `length`: clamped by taking the **tail** (`value[len-length:]`)
  (`generate.go`).
- Pinned by `TestEncodeBase36`, `generate_test.go`: all-zero bytes →
  `"000000"` at length 6; `[]byte{1}` → `"000001"`; four `0xFF` bytes at
  length 3 equal the last 3 characters of their length-20 encoding.

## 3.3 Collision sizing
`CollisionProbability(numIssues, idLength int) float64` — `generate.go`:
birthday bound `1 - exp(-(numIssues²) / (2 · 36^idLength))`. Zero issues → 0
(pinned `generate_test.go`); monotone increasing in `numIssues` and
decreasing in `idLength`.

`ComputeAdaptiveLength(numIssues int) int` — `generate.go`: returns the
smallest `length` in `[MinHashLength=3, MaxHashLength=8]` whose
`CollisionProbability(numIssues, length) <= 0.25`; if none qualifies returns
`MaxHashLength = 8`. Pinned by `TestComputeAdaptiveLength`,
`generate_test.go` (bounds, minimum for small counts,
monotonic non-decreasing, clamp at max, and `163` → `MinHashLength` while
`164` → longer, so a child mints at length 3 until its parent already holds
more than 163 direct children).

## 3.4 Slug normalization — `slug.go`

`NormalizeSlug(input string) string` — `slug.go`:
- Lowercases and trims the whole input first (`slug.go`).
- Iterates runes: `a-z` and `0-9` pass through verbatim; **every other rune**
  (including Unicode) is collapsed into a single `-`, with consecutive
  non-alphanumerics producing exactly one dash (`slug.go`).
- Trims leading and trailing `-` from the result (`slug.go`).
- Pinned by `TestNormalizeSlug`, `slug_test.go`.

`NormalizeConfiguredPrefix(input string) (string, error)` — `slug.go`:
- Normalizes via `NormalizeSlug`.
- Empty → error `issue prefix is required` (`slug.go`).
- Longer than `PrefixMaxLength = 12` → **truncated** to 12 bytes, then
  re-trimmed of `-` (so truncation landing on a dash drops it)
  (`slug.go`).
- Shorter than `PrefixMinLength = 3` after that → error
  `issue prefix must be at least 3 characters after normalization`
  (`slug.go`).
- Pinned by `TestNormalizeConfiguredPrefix`, `slug_test.go` (subtests,
).

`NormalizeTopicForCreate(input string) (string, error)` — `slug.go`:
- Normalizes via `NormalizeSlug`.
- Empty → error `topic is required` (`slug.go`).
- `< TopicMinLength = 3` → error
  `topic must be at least 3 characters after normalization` (`slug.go`).
- `> TopicMaxLength = 30` → error (**rejected, not truncated** — unlike prefix)
  `topic must be at most 30 characters after normalization` (`slug.go`).
- Pinned by `TestNormalizeTopicForCreate`, `slug_test.go` (subtests,
).

---

# 4. `internal/rank`

Package purpose: lexicographic fractional indexing (`rank.go`). A key is at
most `MaxLength` chars, so distinct keys never tie on the index that streams
them; where a spot has no room left at that length, `Respace` makes some
(`rank.go`).

## 4.1 Alphabet and ordering
`alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"` —
`rank.go`; `base = 62` — `rank.go`. Ordinal position of each character IS
its index in that string, so **plain byte-wise string comparison matches rank
order** (digits < uppercase < lowercase, matching ASCII). `charIndex [256]int`
maps byte → ordinal, `-1` for non-members, built in `init()` (`rank.go`).

`Valid(s string) bool` — `rank.go`: false for `""` (empty means
"unranked", not a stored rank); otherwise true iff every byte is in the
alphabet. Explicitly NOT the input contract of `Between` and
`SpacedRanksBetween`, which accept an empty bound as a sentinel (`rank.go`).
Pinned by
`TestValid`, `rank_test.go`, with cases: `""`→false, `"V"`→true, `"0z"`→true,
`"aZ09"`→true, `"-"`→false, `"V!"`→false, `" "`→false, `"hello world"`→false
(`rank_test.go`).

`Anchor(s string) string` — `rank.go`: `""` when `s` is not `Valid`, anywhere
in it, and otherwise `Significant` of the first `MaxLength+1` chars, the prefix
`idx_issues_rank` holds. Two keys with the same `Anchor` leave no room or read
in the wrong order, so the rank repair keeps at most one of them where it stands
(`TestAnchor`, `rank_test.go`).

`Significant(s string) string` — `rank.go`: `strings.TrimRight(s, "0")`, the
part that decides where `s` sorts once padded. Two ranks with the same
significant part leave `SpacedRanksBetween` and `Between` no room between them
(`rank.go`). Pinned by `TestSignificant`, `rank_test.go`: `"V"`, `"V0"`
and `"V00"`→`"V"`, `"V0z"`→`"V0z"`, `"100"`→`"1"`, `"0"`→`""`, `""`→`""`.

## 4.2 `Between(a, b string, n int) ([]string, error)` — `rank.go`
Contract: returns `n` ascending keys strictly between `a` and `b`, at the
shortest length with room: a gap of 4 or more units at length L yields a key of
at most L chars, which is what lets a respaced window take the next placement
(`rank.go`). Either bound may be empty: empty `a` = "before everything", empty
`b` = "after everything"; both empty is the whole keyspace, whose midpoint is
`"V"`, the first key a workspace holds (`rank.go`). `n` of 0 is no keys.

Validation, in order:
- `a == b` with `a` non-empty → error `rank: a and b are equal`
  (`rank.go`). `Between("", "", 1)` passes this check.
- both non-empty and `a >= b` → error `rank: a must be less than b`
  (`rank.go`).

Dispatch (`rank.go`):
- `a` non-empty, `b` empty → `n` calls of `step` with `dir = 1`, each from the
  key before it, the first from `a`.
- `a` empty, `b` non-empty → the same from `b` with `dir = -1`, reversed so the
  keys ascend.
- Otherwise `spacedRanks(n, a, b, 1)`: `minGap = 1` (§4.4), which is where
  `Between("", "", 1)` returns `"V"`.

Past an open end keys step rather than bisect, so appends and prepends never
deepen a corner, and a set placed there repeatedly stays as short as a single key
would (`rank.go`).

`ErrNoRoom` — `errors.New("rank: no room between the bounds")`, `rank.go`: the
sentinel every primitive wraps where a key cannot be placed. `Between` wraps it
for a pair sharing a significant part (`spacedRanks`), a pair with no room
inside `MaxLength` (`spacedRanks`), and a step that no length admits (`step`). A
caller holding one reads it as "respace these ranks first", never as a bad
request (`rank.go`).

`step(s string, dir int64) (string, error)` — `rank.go`: moves `s` one unit in
direction `dir`, at the shortest power-of-two length from `stepLength` up at
which such a key exists.
- `dir < 0` and `Significant(s) == ""` → error wrapping `ErrNoRoom`:
  `%w: nothing sorts below %q but the empty string` (`rank.go`).
- For `length` in 4, 8, 16, 32, 64, 128 (doubling from `stepLength` while
  `length <= MaxLength`): `v = stringToInt(s, length) + dir`, so `s` is
  right-padded or truncated to `length`. The first `length` with
  `0 < v < 62^length` returns `encodeBase62(v, length)`, so a step is never all
  zeros (`rank.go`).
- No such length → error wrapping `ErrNoRoom`:
  `%w: no step from %q fits in %d chars` (`rank.go`).
- An out-of-alphabet byte within `length` → `rank: invalid character in bounds`
  (`stringToInt`).

Consequences pinned by tests (`rank_test.go`): adjacent characters force a
longer result (`TestMidpointAdjacentChars`); `Between("B", "A", 1)` and
`Between("A", "A", 1)` error (`TestMidpointErrors`); empty-bound behavior
(`TestMidpointEmptyBounds`); insertion at the bottom of one gap stays strictly
ordered and inside `MaxLength` until `ErrNoRoom`, which comes no earlier than
step 900 (`TestRepeatedMidpointInsertion`); multi-char strings
(`TestMidpointMultiCharStrings`); over every ordered pair of distinct
strings of up to four characters from `0`, `1`, `y`, `z`, the empty string
included as either open end, and over the pair of two empty strings,
`Between` returns `ErrNoRoom` exactly for the pairs sharing a significant part
and a valid rank strictly between the bounds for every other pair
(`TestMidpointStaysStrictlyBetweenItsBounds`); `Between("", "", 1)`
returns `"V"` (`TestMidpointOfTheWholeKeyspaceIsTheOpeningKey`);
`Between("", "0", 1)` and `Between("", "000", 1)` return `ErrNoRoom`
(`TestNothingSortsBelowAnAllZeroRank`); over 20,000 random pairs the result is
no longer than the shortest length at which the bounds sit 4 apart
(`TestMidpointIsNoLongerThanItsBoundsNeed`); `("aaa0","aaa4")` → `aaa2` and
`("aaa0","aaa3")` → `aaa1U` (`TestAGapOfFourKeepsItsLength`); `("V","")` →
`V001`, `("V001","")` → `V002`, `("V00123","")` → `V002`, `("","V")` → `Uzzz`,
`("zzzz","")` → `zzzz0001`, `("","0001")` → `0000zzzz`, and a step past `z` × 20
is 32 chars (`TestAPlacementPastAnOpenEndSteps`); 1000-step monotonicity past
each open end (`TestSequentialAppends`, `TestSequentialPrepends`); `Between`
and `SpacedRanksBetween` between two keys sharing `MaxLength` chars, a step past
`z` × `MaxLength`, and a step below `0` × `MaxLength` + `1` all return
`ErrNoRoom` (`TestNoPrimitiveWritesPastMaxLength`).

## 4.3 Length and smoothing constants
`MaxLength = 190` — `rank.go`: the longest key the package writes, one short of
`idx_issues_rank`'s 191-char prefix. Dolt streams `ORDER BY item_rank` from that
index without sorting, so two keys tied on the prefix read in the wrong order
with no error; a key shorter than the prefix cannot tie with any other
(`rank.go`).
`SmoothingThreshold = 8` — `rank.go`: the ceiling of a key in open keyspace, the
length past which its spot may be crowded; `Ceiling` derives every other spot's
from it.
`SmoothingWindow = 32` — `rank.go`: the width a respace starts from, half of it
a side.
`MaxRespace = 256` — `rank.go`: the most rows a window widens to for length
alone.
`spacingGap = 16` — `rank.go`, unexported: the units a spaced key keeps from its
neighbours.
`stepLength = 4` — `rank.go`, unexported: the shortest length a key past an open
end is stepped at.

## 4.4 Spaced-rank generation

`SpacedRanks(n int) []string` — `rank.go`: `spacedRanks(n, "", "", spacingGap)`
across the full keyspace; **panics** `rank: spaced ranks with empty bounds
failed: %v` on error (pinned for negative n by `TestSpacedRanksPanicsOnNegativeN`,
`rank_test.go`).

`SpacedRanksBetween(lower, upper string, n int) ([]string, error)` —
`rank.go`: both bounds non-empty with
`lower >= upper` → error `rank: lower must be less than upper`, whatever `n`
is; otherwise `spacedRanks(n, lower, upper, spacingGap)`. That guard is not the
whole precondition — it admits bounds that nothing can sort between, such as
`"10"` and `"100"` — and the rest is enforced in `spacedRanks` below. Pinned by
`TestSpacedRanksBetween` (`rank_test.go`), `TestSpacedRanksBetweenEdges`,
`TestSpacedRanksBetweenAllowsFurtherMidpoints`,
`TestSpacedRanksBetweenLongLowerBound`,
`TestSpacedRanksBetweenRejectsNegativeN`,
`TestSpacedRanksBetweenRejectsBoundsWithNoRoom`,
`TestSpacedRanksBetweenRejectsInvertedBoundsForAnyN`.

`spacedRanks(n int, lower, upper string, minGap int64) ([]string, error)` —
`rank.go`:
- `n < 0` → error `rank: n must be non-negative`; `n == 0` →
  `(nil, nil)`.
- `upper` non-empty and `Significant(lower) == Significant(upper)` → error
  wrapping `ErrNoRoom`: `%w: %q and %q pad to the same value, so no rank sorts
  between them` (`rank.go`). This covers `upper` being `lower` extended by zeros
  (`"10"`, `"100"`) and an empty `lower` with an all-zero `upper`. An empty
  `upper` never matches.
- `denominator = n+1`. Searches `length` from `sharedPrefix(lower, upper) + 1`
  through `MaxLength`, because no key fits inside the prefix the bounds share.
- For each candidate length: `lo = lowerBoundInt(lower, length)`,
  `hi = upperBoundInt(upper, length)`, `span = hi - lo`,
  `gap = span / (n+1)`; `gap < minGap` tries the next length, which is also what
  a negative span does.
- A candidate length can be shorter than a bound, so keys forget the bounds'
  length and a respace shortens them (`TestSpacingTakesTheShortestLengthThatFits`,
  `rank_test.go`: 100 keys over the whole keyspace are 2 chars; 3 keys between a
  61-char key and `"C"` are at most 3).
- Emits `out[i] = encodeBase62(lo + gap*(i+1), length)` for `i` in `[0, n)` —
  all outputs are the **same fixed width** (pinned by
  `TestSpacedRanksUniformLength`, `rank_test.go`) and strictly increasing
  (`TestSpacedRanksOrdering`), with room for further midpoint insertion
  (`TestSpacedRanksAllowMidpointInsertion`).
- No length through `MaxLength` has room → error wrapping `ErrNoRoom`:
  `%w: %d ranks between %q and %q would pass %d chars` (`rank.go`).

`sharedPrefix(a, b string) int` — `rank.go`: the count of leading bytes `a` and
`b` share.

`lowerBoundInt(s string, length int) (*big.Int, error)` — `rank.go`:
empty `s` → `0`; else `stringToInt(s, length)`, plus 1 when `len(s) >= length`
(padding already makes the value `> s` when shorter).

`upperBoundInt(s string, length int) (*big.Int, error)` — `rank.go`:
empty `s` → `pow62(length)` (absolute maximum); else `stringToInt(s, length) - 1`,
with no check of its own. `spacedRanks` refuses an all-zero upper bound before
reading this, on the significant-part check above, and `Between` and
`SpacedRanksBetween` refuse any lower bound above one.

`stringToInt(s string, length int) (*big.Int, error)` — `rank.go`:
base-62 accumulate over `length` positions, right-padding with index 0 (`'0'`)
and ignoring anything past `length`; an out-of-alphabet byte within `length` →
error `rank: invalid character in bounds`.

`pow62(n int) *big.Int` — `rank.go`.

`encodeBase62(value *big.Int, length int) (string, error)` — `rank.go`:
negative value → `rank: cannot encode negative value`; remainder outside
`[0, 62)` → `rank: base62 remainder out of range`; a value that does not fit the
fixed width (non-zero quotient after `length` digits) →
`rank: value does not fit fixed-width encoding`.

## 4.5 Ceiling, crowding and the respace loop

`Ceiling(key string) int` — `rank.go`: how long a key at `key`'s place may grow
before smoothing, `min(max(stepWidth(key, 1), stepWidth(key, -1)) +
SmoothingThreshold - stepLength, MaxLength)`: the length a step from it takes,
plus the headroom `SmoothingThreshold` allows a `stepLength` key. Pinned by
`TestCeilingIsDerivedFromTheStep`, `rank_test.go`: `"V"` → 8, `z` × 20 → 36,
`z` × 128 → `MaxLength`.

`stepWidth(key string, dir int64) int` — `rank.go`: `len` of `step(key, dir)`,
`MaxLength` when the step fails, so a place no step reaches has only `MaxLength`
above it.

`Crowded(key string, movable ...string) bool` — `rank.go`:
`len(key) >= Ceiling(key)` and `key` is longer than at least one of `movable`.
Such a key means its spot's gaps are spent: it reached its ceiling and bisection
went deeper than a neighbour a respace could move. An edge key never moves, so
the caller leaves it out of `movable`, and a spot with no such neighbour has
nothing to respace. Pinned by `TestCrowdedNeedsTheCeilingAndAMovableShorterNeighbour`,
`rank_test.go`.

`type Window struct { Lower, Upper string; Rows, Whole int }` — `rank.go`: the
rows a respace would move at one width: `Rows` of them between the keys `Lower`
and `Upper`, each side's bound staying outside. An empty bound is an open end.
`Whole` is every ranked row when neither side has a key left to widen to, and 0
until then.

`leavesStep(keys []string) bool` — `rank.go`: whether `keys` leave a placement
past each end of them: `step` must succeed up from the last key and down from
the first. No keys → true. A closed bound can be the row a move is vacating,
which opens that end for the next placement, so a window in a corner too deep to
step out of is spaced and still refuses it, and counts as no room
(`TestAMoveOutOfADeepCornerFindsRoom`, `rank_scale_test.go`).

`Respace(trigger string, read func(k int) (Window, error)) (keys []string, whole bool, err error)`
— `rank.go`: the keys the window around `trigger` takes, in order. `read`
returns the window of `k` keys a side, so the loop never sees where the rows
live. From `k = SmoothingWindow/2`, doubling each pass:
- `read(k)`; an error is returned as is.
- `SpacedRanksBetween(window.Lower, window.Upper, window.Rows)`; keys that fail
  `leavesStep` become an error wrapping `ErrNoRoom`:
  `%w: no step fits past %d spaced keys` (`rank.go`).
- `ErrNoRoom` with `window.Whole > 0` → `SpacedRanksBetween("", "", window.Whole)`
  with `whole = true`: the keys are for every ranked row.
- `ErrNoRoom` otherwise → next pass.
- Any other error → returned.
- No keys, keys shorter than `Ceiling(trigger)`, `2*k >= MaxRespace`, or
  `window.Whole > 0` → the keys, `whole = false`. Otherwise next pass.

So a window doubles while its keys come out at or past the trigger's ceiling, up
to `MaxRespace` rows, where key length absorbs the density, and past that only
while its bounds leave no room.

Pinned by `respace_test.go`, whose `keyspace` runs `Respace` over a sorted key
list with the store's rule for bounds, trigger and window:
`TestRealisticWorkloadsRespaceLittle` (skipped under `-short`) keeps the worst
respace to 64 rows across workloads seeded from `testdata/live_keys.txt`;
`TestSameSpotInsertsStayBounded` (skipped under `-short`) files 20,000 placements
at each of 13 spots and keeps the worst respace to `MaxRespace` rows, the longest
written key to 70 chars and the rewrites to 45 rows per insert;
`TestAWindowPassesTheCapOnlyWhereNoRoomIsInside` seeds 1000 keys sharing 186 chars
and requires a window past `MaxRespace`;
`TestARespaceInACornerLeavesRoomForTheNextPlacement` places past `z` × 128 and
before `0` × 128, at 40 and 2000 rows;
`TestACloneRacingARespaceIsDisplacedOnlyInsideTheWindow` merges two unsynced
clones: a row filed inside the window lands no further off than the window is
wide, and a row filed outside it lands where it was filed.

`PrefixTied(sorted []string) int` — `rank.go`: counts the adjacent keys in
`sorted` that are distinct and equal on their first `MaxLength+1` chars
(`indexPrefix`), the prefix `idx_issues_rank` holds. A key this package wrote
cannot be one. An unranked row is no key, and an equal pair is not a tie. Pinned
by `TestPrefixTiedCountsDistinctKeysOnTheIndexPrefix`, `rank_test.go`.

`indexPrefix(key string) string` — `rank.go`: `key` cut to `MaxLength+1` chars.

---

# 5. `internal/precedence`

Package doc — `precedence.go`: the one definition of "first non-empty
candidate in order"; deliberately has no trim mode (trimming is the value's own
property, enforced where produced — see `pathspec`).

`First(candidates ...string) string` — `precedence.go`: returns the first
candidate `!= ""`, or `""` if all are empty (or the list is empty). Pinned by
`TestFirstResolvesOrderedCandidates`, `precedence_test.go`.

---

# 6. `internal/pathspec`

Package doc — `pathspec.go`: the value is whitespace-trimmed and absence is
the zero value; trimming happens exactly once in `New`.

- `type PathSpec struct { value string }` — `pathspec.go`. Zero value is
  the absent path.
- `New(raw string) PathSpec` — `pathspec.go`: `strings.TrimSpace(raw)`;
  whitespace-only input yields the absent PathSpec. Pinned by `TestNewTrims`,
  `pathspec_test.go`.
- `String() string` — `pathspec.go`: the trimmed path, `""` when absent.
- `IsEmpty() bool` — `pathspec.go`. Pinned by `TestIsEmpty`,
  `pathspec_test.go`.
- `Or(fallback PathSpec) PathSpec` — `pathspec.go`: returns the receiver
  when present, otherwise `fallback`. Pinned by `TestOr`, `pathspec_test.go`.
- `Join(elem ...string) PathSpec` — `pathspec.go`: an absent path stays
  absent (returns the receiver untouched, never inventing a relative path);
  otherwise `filepath.Join(value, elem...)`. Pinned by
  `TestJoinPropagatesAbsence`, `pathspec_test.go`.

---

# 7. `internal/annotation`

## 7.1 `ReadinessRole` — `annotation.go`

`type ReadinessRole int`. Complete value set (iota order, `annotation.go`):

| Constant | Value | Meaning |
|---|---|---|
| `roleInvalid` (unexported) | 0 | zero value: never a valid classification |
| `RoleBlocking` | 1 | prevents pulling the issue now |
| `RoleOrphaned` | 2 | staleness signal, not a blocker |
| `RoleRankInversion` | 3 | rank-hygiene signal, not a blocker |
| `RoleNone` | 4 | ordering/advisory only, invisible to readiness |

## 7.2 `Kind` — `annotation.go`

`type Kind struct { def *kindDef }` where `kindDef{key string; role ReadinessRole}`
(`annotation.go`). The zero `Kind` is invalid; only the registry produces
valid kinds.

- `(Kind).ReadinessRole() ReadinessRole` — `annotation.go`: `roleInvalid`
  when `def == nil`.
- `(Kind).String() string` — `annotation.go`: the serialization key, `""`
  for the zero kind. Pinned by `TestKindStringReturnsKey`,
  `annotation_test.go`.
- `(Kind).MarshalJSON()` — `annotation.go`: encodes the key as a JSON
  string; the zero kind errors `marshal annotation kind: invalid kind`. Pinned by
  `TestKindMarshalJSONRejectsInvalidKind`, `annotation_test.go`.
- `(*Kind).UnmarshalJSON(data)` — `annotation.go`: decodes a JSON string,
  looks it up in the registry, and errors `unknown annotation kind %q` on a miss.
  Pinned by `TestKindJSONRoundTrip` (`annotation_test.go`) and
  `TestKindUnmarshalJSONRejectsUnknownKind`.

## 7.3 Registry — `annotation.go`

`kindRegistry map[string]Kind` and `registeredKinds []Kind` (`annotation.go`).

`register(key string, role ReadinessRole) Kind` — `annotation.go`:
**panics** `annotation: kind <key> registered without a readiness role` when
`role == roleInvalid`, and **panics**
`annotation: duplicate kind key <key>` on a repeated key. Otherwise
mints the kind, adds it to the registry and to the declaration-order list.

Complete registered kind set (`annotation.go`):

| Var | Key | Role | Meaning (per source comment) |
|---|---|---|---|
| `MissingField` | `missing_field` | `RoleBlocking` | a required field is empty or unset |
| `OpenDependency` | `open_dependency` | `RoleBlocking` | issue depends on an open ticket |
| `InheritedDependency` | `inherited_dependency` | `RoleBlocking` | an open ticket blocks an epic this issue sits under |
| `RankInversion` | `rank_inversion` | `RoleRankInversion` | dependency is ranked below the dependent |
| `Orphaned` | `orphaned` | `RoleOrphaned` | in_progress with no update past the orphaned threshold |
| `NeedsDesign` | `needs_design` | `RoleBlocking` | carries the needs-design label |
| `External` | `external` | `RoleBlocking` | carries the external label: the issue waits on an event outside this repo |
| `EarlierSiblingPending` | `earlier_sibling_pending` | `RoleBlocking` | an earlier same-lane sibling under the parent epic is still open |
| `FocusPath` | `focus_path` | `RoleNone` | a focused goal or a derived prerequisite of one; an ordering signal |

Alias (`annotation.go`): `init()` maps the registry key `"blocked_by"` to
the **same** `OpenDependency` kind — a deserialization alias for data written
before the rename. It is never minted as its own kind.

- `Kinds() []Kind` — `annotation.go`: a fresh copy of the canonical kinds
  in declaration order; aliases excluded. Pinned by `TestKindsExcludesAliases`
  (`annotation_test.go`) and `TestEveryRegisteredKindHasReadinessRole`.
- `parseKind(key string) (Kind, bool)` — `annotation.go`: registry lookup
  (so aliases resolve).

## 7.4 Data types

- `Annotation` — `annotation.go`: `Kind Kind` (`json:"kind"`),
  `Message string` (`json:"message"`).
- `ParentEpicRef` — `annotation.go`: `ID` (`json:"id"`), `Title`
  (`json:"title"`). Present only when the issue has a parent AND that parent is
  type=epic (`annotation.go`).
- `AnnotatedIssue` — `annotation.go`: embeds `model.Issue`, plus
  `Annotations []Annotation` (`json:"annotations"`) and
  `ParentEpic *ParentEpicRef` (`json:"parent_epic,omitempty"`).
  - `MarshalJSON` — `annotation.go`: marshals the embedded issue, decodes
    it into a `map[string]any`, then sets `annotations` and (only when non-nil)
    `parent_epic`, and re-marshals — so the output is the flat issue object plus
    those keys. Pinned by `TestAnnotatedIssueJSONShape`, `annotation_test.go`.
  - `UnmarshalJSON` — `annotation.go`: decodes the same bytes twice, once
    as `model.Issue` and once for the two extra keys.

## 7.5 Annotation pipeline

- `type Annotator func(ctx context.Context, issue model.Issue) ([]Annotation, error)`
  — `annotation.go`.
- `Annotate(ctx, issues []model.Issue, annotators ...Annotator) ([]AnnotatedIssue, error)`
  — `annotation.go`: every annotator runs against every issue
  unconditionally, in argument order; annotations are concatenated in that order;
  the first annotator error aborts and returns `(nil, err)`; when an
  issue accumulates no annotations, the field is set to a **non-nil empty slice**
  `[]Annotation{}`. `ParentEpic` is never populated here.
  Pinned by `TestAnnotateRunsAllAnnotators` (`annotation_test.go`),
  `TestAnnotateEmptyAnnotatorsProducesEmptySlice`,
  `TestAnnotateAnnotatorError`.
- `HasAny(annotations []Annotation, kinds ...Kind) bool` — `annotation.go`:
  true if any annotation's `Kind` equals any of the given kinds (struct equality
  on the `*kindDef` pointer, so registry-minted kinds compare identically, and an
  alias-decoded `blocked_by` equals `OpenDependency`). Pinned by
  `TestHasAnyMatchesKind` (`annotation_test.go`), `TestHasAnyNoMatch`,
  `TestHasAnyEmptyAnnotations`.

Note on consumers (outside this package's scope but determined by the roles
above): `ClassifyReadiness` lives in `internal/cli/ready_state.go` and routes each
annotation by its declared role; its per-kind contract is pinned by
`internal/cli/readiness_test.go` and its exhaustiveness over `Kinds()` by
`internal/cli/readiness_test.go`.

---

# 8. `internal/lawtokens`

## 8.1 `Canonical` token index — `tokens.go`, `canonical_gen.go`

`var Canonical = newMarkerSet(canonicalKeys...)` — a membership set keyed by the
**full** `"NAMESPACE:token"` string, so a right-token/wrong-namespace citation is
non-canonical by construction (`tokens.go`).

`canonicalKeys` is declared in the generated file `canonical_gen.go`, whose
header comment marks it as generated by `tools/lawtokens-sync` (DO NOT EDIT)
and names `tokenindex.UpstreamURL` as its source. Its keys, in upstream order,
2 FRAMING + 21 LAW:

FRAMING: `FRAMING:parts-and-seams`, `FRAMING:representation`.

LAW: `LAW:decomposition`, `LAW:types-are-the-program`, `LAW:composability`,
`LAW:carrying-cost`, `LAW:polishing-by-subtraction`,
`LAW:no-ambient-temporal-coupling`, `LAW:effects-at-boundaries`,
`LAW:one-source-of-truth`, `LAW:single-enforcer`, `LAW:comments-carry-meaning`,
`LAW:dataflow-not-control-flow`, `LAW:one-type-per-behavior`,
`LAW:no-mode-explosion`, `LAW:parse-dont-validate`,
`LAW:no-defensive-null-guards`, `LAW:locality-or-seam`, `LAW:one-way-deps`,
`LAW:no-shared-mutable-globals`, `LAW:verifiable-goals`,
`LAW:behavior-not-structure`, `LAW:no-silent-failure`.

- `type markerSet map[string]struct{}` — `tokens.go`;
  `newMarkerSet(keys ...string) markerSet` — `tokens.go`.
- `(markerSet).Has(key string) bool` — `tokens.go`: exact membership.
- `(markerSet).Sorted() []string` — `tokens.go`: keys sorted with
  `sort.Strings`, for diagnostics.

## 8.2 `Marker` and scanning — `markers.go`

`type Marker struct { Namespace string; Token string; Line int }` —
`markers.go`; `Line` is 1-based.
- `(Marker).Key() string` — `markers.go`: `Namespace + ":" + Token`.
- `(Marker).String() string` — `markers.go`: `"[" + Key() + "]"`.

`markerPattern` — `markers.go`: regexp `\[(FRAMING|LAW):([^\]\n]+)\]`, its
namespace alternation built by `namespaceAlternation` (`markers.go`) from
`tokenindex.Namespaces()` (8.3), in that table's order. The
token group is captured loosely (any run of non-`]`, non-newline characters) on
purpose, so a miscased/malformed token is still *recognized* as a marker and can
be reported as non-canonical rather than silently unmatched
(`markers.go`).

`ScanMarkers(content string) []Marker` — `markers.go`: splits `content` on
`"\n"`, finds all matches per line, and returns markers in order with their
1-based line numbers. Pure — no IO, no globals. Returns nil when there are no
matches. Pinned by `TestScanMarkersRecognizesShapeRegardlessOfCanonicity`,
`markers_test.go`.

`NonCanonical(markers []Marker) []Marker` — `markers.go`: the subset whose
`Key()` is absent from `Canonical`; nil when all are canonical. Pinned by
`TestNonCanonicalRejectsExactlyTheDrift` (`markers_test.go`),
`TestEveryCanonicalKeyIsAccepted`, and the repo-wide gate
`TestRepoMarkersAreCanonical`, which passes every file `git ls-files`
lists to `CheckFiles` (8.4) and fails with `Report`.

## 8.3 Upstream index parsing — `internal/lawtokens/tokenindex`

Package `tokenindex` imports no other package of this module; `lawtokens`
imports it, and `tools/lawtokens-sync` imports it but not `lawtokens`
(pinned by `TestToolDoesNotCompileTheFileItWrites`,
`tools/lawtokens-sync/main_test.go`).

`UpstreamURL` — `tokenindex.go`:
`https://raw.githubusercontent.com/promptctl/laws/master/plugins/laws/skills/code/SKILL.md`.

`namespaces` — `tokenindex.go`, returned by name through
`Namespaces() []string`: `FRAMING` under the paragraph header prefix
`Framings (`, `LAW` under `Laws (`.

`type Index struct { keys []string }` — `tokenindex.go`; `(Index).Keys()`
 returns a copy of the keys in upstream order.

`Parse(doc string) (Index, error)` — `tokenindex.go`. Reads the lines
after the single `## The token index` heading up to the next line starting with
`#` or equal to `---`, and splits them into blank-line-separated paragraphs. A
paragraph whose first line does not start with a known namespace header is
prose and is skipped, unless it contains a backtick. A namespace paragraph's
header line must end with `:`; its remaining lines may hold only backticked
spans and `·` separators, and each span is a bare token or `[NS:token]` in that
paragraph's namespace, with the token matching `^[a-z]+(-[a-z]+)*$`. Errors: no
heading; heading twice; a backtick in a non-namespace paragraph; text after a
header's colon; namespace listed twice; text outside spans; unclosed marker;
malformed token; a namespace with no tokens; a key listed twice. Keys are
returned FRAMING first, then LAW. Pinned by
`TestParseReadsBothNamespacesInUpstreamOrder` (`tokenindex_test.go`) and
`TestParseRefusesAnIndexItCannotReadWhole`.

`(Index).Render() []byte` — `tokenindex.go`: the Go source of
`canonical_gen.go`, one quoted key per line. Pinned by
`TestRenderListsKeysInOrderAsGoSource` (`tokenindex_test.go`).

`tools/lawtokens-sync` fetches `tokenindex.UpstreamURL`, parses and renders it, and
writes `internal/lawtokens/canonical_gen.go`; with `-check` it exits 1 when the
file differs from the rendered bytes, naming keys added upstream and keys no
longer upstream. A missing file, or one that does not parse as Go, is
rewritten like any other stale file. `.github/workflows/nightly.yml` runs the
`-check` form.

## 8.4 Checking files — `check.go`, `tools/lawtokens-check`

`type Violation struct { Path string; Marker Marker }` — `check.go`;
`(Violation).String()` renders `path:line: [NAMESPACE:token]`.

`CheckFiles(fsys fs.FS, paths []string) ([]Violation, error)` — `check.go`:
reads each path from `fsys` in the order given and returns the
`NonCanonical(ScanMarkers(content))` markers of each as violations. A path that
cannot be read returns an error naming it and no violations. Pinned by
`TestCheckFilesNamesEveryInventedTokenByFileAndLine` and
`TestCheckFilesRefusesAFileItCannotRead` (`check_test.go`).

`Report(violations []Violation) string` — `check.go`: the count, one
indented line per violation, then the remediation text naming
`tokenindex.UpstreamURL` and `just lawtokens-sync`.

`tools/lawtokens-check` takes file paths as arguments. `fsNames`
(`main.go`) resolves each against the working directory into a clean,
slash-separated name inside it and refuses a path outside it. The tool exits 0
when `CheckFiles` finds no violation, and 1 after printing `Report`, a read
error or the refused path to stderr. `.pre-commit-config.yaml`
declares it as the local hook `lawtokens` (`entry: go run
./tools/lawtokens-check`, `language: system`, `types: [text]`), which the
pre-commit framework runs with the staged text files.

---

# 9. `internal/selector`

Package doc — `selector.go`: the grammar a selection is written in. A selector
is a conjunction of atoms over a table of fields the caller hands in; the
package knows the kinds a field can have and the operators each kind admits,
and nothing about which fields exist. `Parse` refuses an unknown field, or an
operator its kind does not admit, before anything is read, so an engine is
only handed a selector it can answer. The issue and workspace tables are
`storage.IssueTable` and `storage.WorkspaceTable`
(`internal/storage/issue_fields.go`).

## 9.1 Kinds and operators — `selector.go`

`type Kind int`, eight values in declaration order: `Text`, `Enum`, `Stamp`,
`Search`, `Ref`, `Rows`, `Texts`, `Records`.

`type Op string`:

| Op | Written | Holds when |
|---|---|---|
| `Present` | `path` (`""`) | the path reads at least one value |
| `Absent` | `!path` (`"!"`) | the path reads no value |
| `Eq` | `=` | some value read equals some value listed |
| `Ne` | `!=` | exactly where `Eq` does not, so for a path that reads nothing |
| `Contains` | `~` | some value read contains some value listed, ignoring case |
| `Lt` `Le` `Gt` `Ge` | `<` `<=` `>` `>=` | the ordering holds; these take exactly one value (`orderings`) |

`comparisons` lists the value-taking ops longest spelling first —
`!= <= >= = ~ < >` — so a scanner reading them in that order never takes `<`
for the start of `<=` (`selector.go`).

`rules` (`selector.go`) is one row per kind, read by both the parser and
`Describe`:

| Kind | Name | Admits | `/count` | Says |
|---|---|---|---|---|
| `Text` | `text` | `path !path = != ~` | no | one text; an empty text is no value |
| `Enum` | `enum` | `path !path = !=` | no | one of the values its field lists |
| `Stamp` | `stamp` | `path !path = != < <= > >=` | no | one instant, compared as time |
| `Search` | `search` | `~` | no | several texts, holding when any of them contains the value |
| `Ref` | `ref` | `path !path = !=` | no | one row, compared by its key; /field reads its fields and (selector) keeps it only where the selector holds |
| `Rows` | `refs` | `path !path = !=` | yes | rows, compared by their keys; /field reads the fields of every row, (selector) keeps the rows it selects |
| `Texts` | `texts` | `path !path = != ~` | yes | texts |
| `Records` | `records` | `path !path` | yes | records with nothing to compare |

`Kind.List()` reads the `/count` column: a field of a kind that holds a list, which a path can count and which the SQL compiler reads through a join rather than off the row.

`countRule` (`selector.go`) is what a path ending in `/count` admits:
`= != < <= > >=` — a number has no presence and contains nothing. It compares
how many **distinct** values the path reads.

## 9.2 Fields, tables, schema — `selector.go`

- `Field` — unexported `name`, `kind`, `doc`, `parse`, `members`, `of`;
  accessors `Name()`, `Kind()`, `Of()` (the table a `Ref` or `Rows`
  field's rows belong to). Built only by its kind's constructor, so a row field
  always names its table and an enum always lists its members:
  `TextField(name, doc, parse)`, `EnumField(name, doc, members, parse)`,
  `StampField(name, doc)`, `SearchField(name, doc)`, `RefField(name, doc, of)`,
  `RowsField(name, doc, of)`, `TextsField(name, doc, parse)`,
  `RecordsField(name, doc)`. A nil `parse` compares the text as typed.
- `canonical(value)` — the form an `=` or `!=` value is compared in: a row
  field's value goes through its table's key field's `canonical`; otherwise
  through the field's `parse` when it has one; otherwise as typed.
- `Table` — `NewTable(name)` is a table with no fields yet, so a field can
  name its own table (an issue's parent is an issue); `Define(key, fields...)`
  gives it its key and fields, once. A second `Define` panics
  `selector: table %s is already defined`; a non-nil key not among the fields
  panics `selector: table %s's key %s is not one of its fields`; a field named
  `count`, the step that counts a list, or a second field of one name panics
  `selector: table %s cannot read a field named %s: the name is taken`.
  Accessor `Fields()`.
- `Schema{Root, Anchor *Table}` — the table a selector's atoms read, and the
  table a path written with a leading `/` reads instead.

## 9.3 Selector values — `selector.go`

- `Selector` — a conjunction over unexported `atoms`; it holds for a row when
  every atom does, so the zero `Selector` holds for every row. `Atoms()`.
- `And(parts ...Selector) Selector` — every part's atoms, concatenated, so
  adding a part can only narrow what is selected.
- `(Selector).Reads(f)` — some step of some atom's path reads `f`, or the
  filter on some step `Reads` it, recursively. Pinned by
  `TestReadsSeesAFieldWhereverAPathReadsIt`, `selector_test.go`.
- `Atom` — `Path()`, `Test()`.
- `Path` — `Anchored()`, `Steps()`, `Last()` (the field whose
  values the atom tests).
- `Step` — `Field()`, `Where()`; a step whose values are rows keeps only the
  rows `Where` selects, and the zero `Where` keeps every row.
- `Test` — sealed by the unexported `test()`: `Presence{Op}`,
  `Match{Op, Values []string}` — each value already in the canonical form its
  field compares in, a stamp as its stamp text, which orders as its instant
  does — and `Count{Op, Values []int}`. An ordering op carries exactly one
  value.

## 9.4 `Parse(schema Schema, text string, now time.Time) (Selector, error)` — `parse.go`

```
selector = atom atom ...
atom     = path | !path | path OP value[,value...]
path     = [/] segment/segment/...
segment  = name | name(selector)
```

- Atoms are separated by `unicode.IsSpace` runs; space before the first and
  after the last is skipped. An atom ends at the end of the text, at a space,
  or at a `)` (`boundary`). A field name is a run of `_`, `a`–`z`, `0`–`9`.
- `now` is the instant a stamp written from `now` is read against, read here
  once, so a `Selector` holds only instants (`parse.go`).
- Every refusal is a `model.ValidationError{"selector %q: <reason>"}` quoting
  the whole text (`parse.go`). Pinned by `TestParseReadsEveryAtomForm`,
  `TestParseReadsFiltersAndConjunctions` and `TestParseRefusesWhatItCannotRead`
  (`selector_test.go`).

Paths (`path`, `parse.go`):
- A leading `/` starts at `schema.Anchor`; a schema with none →
  `a leading / starts nowhere here: there is no workspace to read`.
- No name where one belongs → `a path ends where a field name should be` at the
  end of the text, else `expected a field name at %q`.
- A name the table lacks → `unknown field %q; the fields of %s are %s`, listing
  the table's fields in order (pinned by
  `TestUnknownFieldNamesTheFieldsThatExist`).
- `name(selector)` filters the step: the inner selector is read against the
  field's own table and must close (`a ( is never closed`). On a field whose
  values are not rows →
  `%s(...): only a field whose values are rows takes a selector, and %s is %s`.
  A `)` outside any filter → `a ) closes nothing`.
- `/` after a step reads on into the step's table; after a field that has none
  → `%s/%s: %s has no fields to read`.
- `count` after at least one step makes the path a count. On a kind that is not
  a list → `%s/count: count counts a list, and %s is one %s`; anything after it
  but a boundary or an operator → `%s/count: count ends a path`.

Atoms (`atom`, `parse.go`):
- `!path` followed by anything but a boundary →
  `!%s takes no operator: it holds where %s reads no value`.
- A path at a boundary is `Present`.
- Anything else after a path must be an operator, else
  `unexpected %q after %s; an atom is path, !path or path OP value, with OP one of != <= >= = ~ < >`.

Values (`values`, `value`, `parse.go`):
- Comma-separated. An unquoted value runs up to whitespace or one of `,` `(`
  `)` `"`; after the last value the atom must be at a boundary, else
  `unexpected %q in a value; quote a value that holds spaces, commas, parentheses or quotes`.
- `"..."` holds spaces, commas, parentheses and quotes; the only escapes are
  `\"` and `\\`. Unclosed → `a quoted value is never closed`; a lone `\` at
  the end → `a quoted value ends in a lone \`; any other escape →
  `\%c is not an escape; a quoted value escapes only \" and \\`.

### `finish` — the op and values an atom may have — `parse.go`
- An op the kind (or `countRule`, after `/count`) does not admit →
  `%s is %s, which takes %s`: the path, the kind's name, its forms
  (`color is enum, which takes path !path = !=`).
- `Present` or `Absent` given values → `path takes no values` /
  `!path takes no values`; a value-taking op given none → `%s%s needs a value`.
- An ordering op given more than one value → `%s%s takes one value, not %d`.
- An empty value (`color=`, `color=red,`, `color=""`) →
  `%s%s has an empty value; !%s is the path that reads nothing`.
- A count value must be a whole number, zero or more, else
  `%s%s%s: a count is a whole number`.
- Every other value is put in the form its field compares in, a refusal
  reading `%s%s%s: <reason>`: a `~` fragment is lowercased and otherwise kept
  as typed, being no member of anything; a `Stamp` field's value is read as an
  instant and kept as its `model.StampText`; every other value goes through the
  field's `canonical` (9.2).

Stamps (`instant`, `parse.go`): `now`; `now-N` or `now+N`, `N` a whole
number of `m`, `h`, `d` (24 hours) or `w` (7 days), offset from the `now`
`Parse` was handed; or an RFC 3339 instant read by `model.ParseStamp`. A value
not starting `now` that `ParseStamp` refuses →
`a stamp is now, now-6h, now+2d (m h d w) or an instant like 2026-01-02T15:04:05Z`;
a bad sign, count or unit after `now` →
`a stamp from now is now-N or now+N with a unit of m, h, d or w, like now-6h`.

## 9.5 `ParseAtom` and `Is` — `parse.go`

- `ParseAtom(schema, now, path string, op Op, values ...string) (Selector, error)`
  — one atom given as its parts: `path` read by the path grammar of 9.4, with
  trailing text refused as `unexpected %q after %s`
  (`model.ValidationError{"selector path %q: <reason>"}`), then `op` and
  `values` through `finish`
  (`model.ValidationError{"selector <path><op><values joined by ,>: <reason>"}`).
  Each value is taken whole, needing no quotes, and is refused and
  canonicalized exactly as the same value written in a selector's text. Pinned
  by `TestParseAtomReadsAsTheSameAtomInText`, `selector_test.go`.
- `Is(f *Field, values ...string) Selector` — the atom `f=values` as
  `ParseAtom` reads it, through the same `finish`, for a program building a
  selector from values it states. A refusal is the program's mistake and
  panics `selector: <field>=<values joined by ,>: <reason>`, so no value, an
  empty value, or one the field's parser refuses never builds an atom. A stamp
  field panics `selector: <field> is a stamp, read against the command's now
  through ParseAtom`. Pinned by `TestIsReadsAsTheSameAtomInText`,
  `selector_test.go`.

## 9.6 `Describe(schema Schema, examples []Example) string` — `describe.go`

The whole reference a reader learns selectors from, every row read from the
tables, so a field added to a table is described with no other edit:
1. A fixed paragraph: the three atom forms, the operators, `!=` holding where
   `=` does not, `~` as case-blind contains, paths, `(selector)`, `/count`,
   the leading `/`, quoting, and stamps (`now, now-6h, now+2d (units m h d w),
   read once when the command starts`).
2. `Kinds:` — one row per kind in declaration order, then the count row: name,
   its forms (` /count` appended for a list kind), its `says` text.
3. `Fields of ` + the root table's name with its article (`Fields of an
   issue:`): one row per field — name, kind name, doc, an enum's doc followed
   by `One of <members joined by ", ">.`
4. When the schema has an anchor, `Fields of the <anchor>, after a leading /:`
   in the same form.
5. When there are examples, `Examples:` — each `Example{Text, Says}` with its
   text padded to the widest.

Pinned by `TestDescribeListsWhatTheTableHolds`, `selector_test.go`, which also
holds that a field added to the table is listed and parsed.

---

# 10. `internal/trace`

Package doc — `trace.go`: owns only filename/collision mechanics (directory
layout, unique id minting, atomic create-exclusive write, retry on collision) —
never the record shape.

- `Dir(storageDir, kind string) string` — `trace.go`:
  `filepath.Join(storageDir, "traces", kind)`.
- `Write(storageDir, kind, slug string, build func(id string, recordedAt time.Time) ([]byte, error)) (id, path string, err error)`
  — `trace.go`:
  - `os.MkdirAll(dir, 0o755)`; on failure error `create %s trace dir: %w`
.
  - Up to **5** attempts. Each attempt takes a fresh
    `time.Now().UTC()` and forms the candidate id
    `<timestamp>-<slug>` with the timestamp layout
    `20060102T150405.000000000Z` (i.e. `YYYYMMDDThhmmss.nnnnnnnnnZ`); on
    attempts after the first, `-<attempt>` (1..4) is appended.
  - `build(candidate, timestamp)` runs **each attempt**, so the record's stamped
    id/timestamp always matches the file it lands in; a build error
    aborts with `marshal %s trace: %w`.
  - File path is `<dir>/<candidate>.json`, opened
    `O_WRONLY|O_CREATE|O_EXCL` with mode `0o644`.
  - `os.IsExist` → retry the loop; any other open error →
    `create %s trace: %w`.
  - Write error → `write %s trace: %w` (after closing); close error →
    `close %s trace: %w`.
  - Success returns `(candidate, targetPath, nil)`.
  - Exhausting 5 attempts → error `create %s trace: too many id collisions`
.
  - Pinned by `TestWriteWritesUnderKindDirAndStampsIDIntoBuild`
    (`trace_test.go`) and `TestWriteRetriesOnFilenameCollision`.
- `Slug(input string) string` — `trace.go`: lowercase + trim, then replace
  every run matching `[^a-z0-9]+` (`trace.go`) with a single `-`, then trim
  leading/trailing `-`; an empty result becomes the literal `"trace"`. Pinned by
  `TestSlugCanonicalizesAndFallsBackOnEmpty`, `trace_test.go`.

---

# 11. `internal/interrupt`

Package doc — `interrupt.go`: turns SIGINT/SIGTERM into context
cancellation AND guarantees process termination even when in-flight work ignores
cancellation.

- `DefaultGrace = gitcmd.CancelBound + time.Second` (7s) — `interrupt.go`: bounds
  how long the clean cancellation path may run before hard exit; gives a
  cancelled git `gitcmd.CancelBound` to reach the event; chosen shorter than the inline
  receive's fetch budget and shorter than Docker's 10s / Kubernetes' 30s SIGKILL
  deadlines (`interrupt.go`).
- `interruptSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM}` —
  `interrupt.go`. SIGKILL is deliberately absent (`interrupt.go`).

`Guard(parent context.Context, grace time.Duration) (context.Context, func())` —
`interrupt.go`:
- Creates a buffered (cap 1) signal channel, `signal.Notify` for the two
  signals, derives a cancellable context from `parent`, and creates a `done`
  channel.
- Spawns `watch` with `restoreDefault = signal.Stop(sigs)` and
  `escalate = os.Exit(exitCode(sig))`.
- Returns the derived context plus a `stop` func that is idempotent via a
  captured `stopped` bool: on first call it does `signal.Stop`, `cancel()`, and
  `close(done)`; subsequent calls are no-ops. `stop()` must be called
  on the normal exit path.

`watch(sigs, done, cancel, restoreDefault, grace, escalate)` —
`interrupt.go`:
- First `select`: `done` → return immediately, nothing to escalate;
  `sigs` → capture the signal and continue.
- On interrupt: `cancel()`, then `restoreDefault()` so a **second**
  interrupt terminates the process at once via the OS default disposition
.
- Arms `time.NewTimer(grace)` (deferred `Stop`) and a second `select`
: `done` → clean path completed within grace, `main()` exits with
  its own code; `timer.C` → `escalate(sig)`.
- The clean-vs-hard decision is one atomic select in this goroutine, so there is
  no check-then-act window (`interrupt.go`).
- Pinned by `TestWatchFirstInterruptCancels` (`interrupt_test.go`),
  `TestWatchGraceEscalates`, `TestWatchNoEscalateWhenDoneRacesGrace`
, `TestWatchRestoresDefaultDisposition`,
  `TestWatchNormalExitDoesNotEscalate`.

`exitCode(sig os.Signal) int` — `interrupt.go`: `128 + int(signum)` for a
`syscall.Signal` (SIGINT→130, SIGTERM→143); `1` for anything else. Pinned by
`TestExitCode`, `interrupt_test.go`.

---

# 12. Cross-cutting invariants observed

1. Every sealed vocabulary exposes its enumeration as a **fresh slice per call**
   rather than an exported slice variable: `model.IssueTypes()`
   (`issue_type.go`), `lifecycle.Actions()` and `lifecycle.States()`
   (`lifecycle.go`), `lifecycle.Resolutions()` (`resolution.go`),
   `annotation.Kinds()` (`annotation.go`).
2. Parsers differ in normalization: `ParseState` and `ParseIssueType` and
   `ParseAction` lowercase + trim (`lifecycle.go`, `issue_type.go`,
   `lifecycle.go`); `ParseResolution` and `ParseRelationType` trim only
   (`resolution.go`, `relation_type.go`).
3. Illegal sealed-interface values (raw nil / typed-nil pointer variants) panic
   rather than default: `Issue.SetRetention` (`model.go`),
   `lifecycle.Frozen` (`retention.go`), `lifecycle.Retain`
   (`retention.go`), `lifecycle.RetentionTimestamps`
   (`retention.go`), `closeResolution` on a `Close` with no outcome
   (`status_states.go`).
4. Unhydrated lifecycle reads panic on the accessor path
   (`model.go`) but become errors at the JSON boundary
   (`model.go`) and at `PlanStatus` (`model.go`).
5. Container-ness is decided by `IssueType` alone (`issue_type.go`,
   `model.go`), never by the lifecycle shape.
6. Two orthogonal axes: activity (`State`, driven by `StatusAction`) and
   retention (`Retention`, driven by `RetentionAction`); the two action subsets
   partition the sealed `Action` sum, so cross-axis application is
   unrepresentable (`action.go`).
