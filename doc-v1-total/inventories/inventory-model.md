# Raw behavioral inventory — model / lifecycle / issueid / rank / precedence / annotation / lawtokens / pathspec / query / trace / interrupt

Derived exclusively from Go source and `_test.go` files. All paths are relative to
`/Users/bmf/code/links-issue-tracker`. Every claim carries a `file:line` citation.

---

# 1. `internal/model/lifecycle`

Package doc: `internal/model/lifecycle/lifecycle.go`. Declares that callers
outside `internal/model` must not import this package, and that container
`Progress` aggregation is leaf-primitive based: `AllOf.Progress` folds over
`Progresses(a)`, which walks *through* `Container`s and collects every
non-`Container` descendant's `Progress`. A wrapper primitive that does not
implement `Container` contributes only its own `Progress`.

## 1.1 `Category` and `StatusName` (activity axis)

`type Category string` — `status_set.go`. What a status means to lit: start, done, claims, the ready queue and epic progress read only the category.

Complete value set (`status_set.go`), in the order work moves through them:

| Constant | Token |
|---|---|
| `NotStarted` | `"not_started"` |
| `Active` | `"active"` |
| `Finished` | `"finished"` |

- `Categories() []Category` — `status_set.go`: a fresh slice per call in that
  order.
- `ParseCategory(value string) (Category, error)` — `status_set.go`: exact
  match against `Categories()`; error text
  `unknown status category %q (valid: not_started, active, finished)`.
- `(Category).Display() string` — `status_set.go`: the token with `_`
  replaced by a space (`not started`, `active`, `finished`). Pinned by
  `TestCategoryDisplay`, `lifecycle_test.go`.

`type StatusName string` — `status_set.go`. `ParseStatusName` never returns
the zero value.

### `ParseStatusName(value string) (StatusName, error)` — `status_set.go`
- No normalization: the value must match `^[a-z][a-z0-9_-]*$`, else
  ``status name %q must be lowercase letters, digits, `_` or `-`, starting with a letter``.
- At most 32 characters (`maxStatusNameLen`, the width of the column a status
  is stored in), else `status name %q is longer than %d characters`.
- Never a category token, else
  `status name %q is a category; a status may not share a category's name`.

### `StatusSet` — `status_set.go`
The statuses a workspace defines, in order within each category, and the
renames its config declares (new name → old names). Unexported fields; only
`NewStatusSet` mints one.

- `NewStatusSet(notStarted, active, finished []string, renamedFrom map[string][]string) (StatusSet, error)`
  names every fault at once (`errors.Join`): a category with no status
  (`statuses: %s holds no status; every category needs at least one`), a name
  `ParseStatusName` refuses (`statuses.<category>: …`), a name declared twice
  (`statuses: %q is declared twice (in %s and %s)`), a rename target the set
  does not define (`statuses.renamed_from: %q is not a status this config defines`),
  an old name the set still defines
  (`statuses.renamed_from.%s: %q is still a status this config defines, so nothing is renamed from it`),
  and an old name renamed to two targets
  (`statuses.renamed_from: %q is renamed to both %q and %q`). Pinned by
  `TestNewStatusSetNamesEveryFault`, `status_set_test.go`.
- `DefaultStatuses()` — not started `open`; active `plan`, `impl`, `review`,
  `merge`; finished `closed`; no renames. Panics if malformed. Pinned by
  `TestDefaultStatusesNeverChange`, `status_set_test.go`.
- `Names()` — every status, not-started first, then active, then finished,
  each category in declared order (a clone). `In(c)` — one category's statuses
  in order. `First(c)` — the status a verb moving a ticket into `c` enters.
  `Defines(name)`.
- `CategoryOf(name) (Category, bool)` — the category `name` holds and whether
  the set defines `name`; an undefined name has no category. `Defines(name)`
  reads it.
- `Order(name)` — `slices.Index(names, name) + 1`, so an undefined name sorts
  first. Pinned by `TestStatusSetFirstAndCategory`.
- `Carry(name, c)` — where a ticket in status `name`, category `c`, stands
  once this set replaces the one it was written under; the category is kept:
  a name this set holds in `c` is kept, a name declared renamed to a status in
  `c` moves to it, any other name enters `First(c)`. Pinned by
  `TestCarryKeepsTheCategory`.
- `CarryBack(name, c, older)` — `Carry`'s inverse toward `older`, keeping
  `c`: a name `older` holds in `c` is kept, a name this set renamed from one
  `older` holds in `c` moves back to it, any other enters `older.First(c)`.
  Pinned by `TestCarryBackUndoesARename`.
- `CheckRenamesOver(prior)` — every rename whose old name `prior` puts in
  another category than its target, joined:
  ``statuses.renamed_from.%s: %q is %s and %q is %s; a rename keeps a ticket's category, and only a verb (start, done, close, open) moves a ticket across one``.
  Pinned by `TestCheckRenamesOverRefusesARenameAcrossCategories`.
- `RenamedTo(old) (StatusName, bool)` — the status this set declares renamed
  from `old`, if any.

## 1.2 `Progress` — `lifecycle.go`

Struct with four `int` fields and JSON tags:
`NotStarted` (`json:"not_started"`), `Active` (`json:"active"`), `Finished`
(`json:"finished"`), `Total` (`json:"total"`). `progressOf(c)` is one leaf's
progress: `Total 1` and a one in `c`'s bucket (`lifecycle.go`).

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
| `ActionMove` | `"move"` | status (within a category) |

### `(ActionName).Verb() string` — `lifecycle.go`
`ActionName` is documented as the persisted event verb — the encoding written
into the events table. `Verb()` returns a different name for the same action:
the word a caller types to invoke it.

`var actionVerbs = map[ActionName]string` — `lifecycle.go` — has an entry
for every one of the nine actions, including the eight whose two names are
identical: `start`, `done`, `close`, `archive`, `unarchive`, `delete`,
`restore`, `move`. `ActionReopen` is the only action whose two names differ:
persisted as `"reopen"`, invoked as `"open"` (the command is `lit open`; there
is no `lit reopen`).

On an `ActionName` that has no entry, `Verb()` panics; it does not fall back to
the persisted encoding. Pinned by `TestEveryActionHasAnInvocationVerb`,
`TestReopenIsInvokedAsOpenAndPersistedAsReopen`,
`TestOnlyReopenDivergesFromItsPersistedName`,
`TestVerbRefusesAnActionOutsideTheSealedSet` (`lifecycle_test.go`).

### `Actions() []ActionName` — `lifecycle.go`
Returns a **fresh slice each call** in canonical order: the four status verbs,
the four retention verbs, then the move — `start, done, close, reopen,
archive, unarchive, delete, restore, move`.

### `ParseAction(value string) (ActionName, error)` — `lifecycle.go`
- Normalizes `TrimSpace` + `ToLower` (`lifecycle.go`).
- Membership tested against `Actions()` (`lifecycle.go`).
- Error text on miss: `unsupported lifecycle action %q` with the original input
  (`lifecycle.go`). Pinned by `TestParseActionValid`
  (`lifecycle_test.go`), `TestParseActionRoundTrips`,
  `TestParseActionRejectsUnknown`.

## 1.4 Core interfaces

- `Lifecycle` — `lifecycle.go`: `Category() Category`, `Progress() Progress`.
- `Container` — `lifecycle.go`: `Lifecycle` + `Children() []Lifecycle`.
- `Actionable` — `lifecycle.go`: `Lifecycle` +
  `Apply(action StatusAction, set StatusSet, at time.Time) (Lifecycle, error)`,
  under the status set in force, which names the status each category's verb
  enters, at the instant the write lands, which a close stamps.
- `StatusPrimitive` — `status_states.go`: `Actionable` + `Name() StatusName`,
  `ClosedAt() *time.Time`,
  `Resolution() *Resolution`, `RedirectTarget() *string`,
  `CarriedBy(carry StatusCarrier) StatusName` (the status the ticket stands in
  once `carry` carries it: `carry(name, category)`). `AllOf` is deliberately
  not a `StatusPrimitive` (`status_states.go`). Pinned by
  `TestCarriedByCarriesAnUndefinedStatusInItsRowsCategory`.

### `Walk(l Lifecycle, visit func(Lifecycle) bool)` — `lifecycle.go`
Depth-first. Returns immediately if `l == nil` **or** `visit(l)` returns false
(`lifecycle.go`). If `l` implements `Container`, recurses into every
`Children()` element (`lifecycle.go`). Pinned by
`TestWalkVisitsAllPrimitives`, `lifecycle_test.go`.

### `Progresses(l Lifecycle) []Progress` — `lifecycle.go`
Walks `l`; skips appending for any node implementing `Container` (but keeps
descending, since it returns `true`), appends `current.Progress()` for every
non-container node (`lifecycle.go`). Returns a non-nil empty slice when
nothing matches (initialized `out := []Progress{}`, `lifecycle.go`).

## 1.5 Sealed action sum — `action.go`

- `Action` interface — `action.go`: `Name() ActionName` plus unexported
  `isAction()`, sealing implementations to this package.
- `StatusAction` — `action.go`: `Action` + `Target(set StatusSet) (Category, error)`,
  the category the action moves a ticket into, or why `set` gives it none.
- `RetentionAction` — `action.go`: `Action` + unexported
  `isRetentionAction()`.
- Retention actions are deliberately NOT `StatusAction`s, so applying one to the
  status machine is unrepresentable (`action.go`).

Complete variant set:

| Variant | Fields | `Name()` | `Target(set)` | Subset |
|---|---|---|---|---|
| `Start` (`action.go`) | `Assignee string`, `Reclaim bool` | `start` | `Active` | StatusAction |
| `Done` (`action.go`) | none | `done` | `Finished` | StatusAction |
| `Close` (`action.go`) | `Outcome Outcome` | `close` | `Finished` | StatusAction |
| `Reopen` (`action.go`) | none | `reopen` | `NotStarted` | StatusAction |
| `Move` (`action.go`) | `To StatusName` | `move` | the category `set.CategoryOf(To)` gives; `UnknownStatusError{Name, Set}` for a name `set` does not define | StatusAction |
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
- `cloneResolution(*Resolution) *Resolution` — `resolution.go`: nil in →
  nil out; otherwise a fresh pointer to a copy.

## 1.8 Leaf status primitives — `status_states.go`

Four unexported variants, one per category and one for a status the set in
force does not define, each carrying the status name it is in; all
`StatusPrimitive`:

| Variant | `Category()` | `Progress()` | `ClosedAt()` | `Resolution()` | `RedirectTarget()` |
|---|---|---|---|---|---|
| `notStartedState{name}` | `NotStarted` | `{NotStarted:1, Total:1}` | nil | nil | nil |
| `activeState{name}` | `Active` | `{Active:1, Total:1}` | nil | nil | nil |
| `finishedState{name, …}` | `Finished` | `{Finished:1, Total:1}` | clone of `closedAt` | clone of `resolution` | clone of `redirectTarget` |

`finishedState` embeds `closeFields`, all pointers (`status_states.go`): finished **may** carry a close time, a resolution, and (for a redirecting resolution) a
target — none is mandatory at the type level (rationale `status_states.go`).

### `NewStatus(name StatusName, set StatusSet, closedAt *time.Time, resolution *Resolution, redirectTarget *string) StatusPrimitive` — `status_states.go`
- Dispatches on `rowCategory(name, set, fields)`: `set.CategoryOf(name)` for
  a name `set` defines; for one it does not, `Finished` if the row records a
  `closedAt` or a `resolution`, else `NotStarted`. The leaf keeps `name`
  either way.
- `Finished`: `closeFieldsOf` — if `resolution == nil` **or**
  `!resolution.RedirectsToCanonical()`, `redirectTarget` is forced to nil; the
  leaf stores cloned `closedAt`, cloned `resolution`, and
  `normalizeRedirectTarget(redirectTarget)`.
- `Active` / `NotStarted`: the name alone — `closedAt`, `resolution`,
  `redirectTarget` are discarded.
- Pinned by `TestNewStatusVariantFollowsTheSet` (`lifecycle_test.go`),
  `TestNewStatusClosedAtBelongsOnlyToFinished`,
  `TestNewStatusResolutionBelongsOnlyToFinished`,
  `TestNewStatusRedirectTargetRequiresRedirectingResolution`.

### `applyStatusAction(current StatusPrimitive, action StatusAction, set StatusSet, at time.Time) (Lifecycle, error)` — `status_states.go`
The shared transition for the three leaf variants (each `Apply` delegates).
- `target, err := action.Target(set)`; an error (a `Move` to a name `set` does
  not define) is returned.
- A `Move` goes to `applyMove` (below) with `target`.
- Otherwise, if `current.Category() == target`,
  returns the receiver **unchanged** — a start on active work reclaims it in
  the status it reached, a re-close keeps its resolution and closedAt (pinned by
  `TestApplySameCategoryReturnsReceiverUnchanged`, `lifecycle_test.go`).
- Else the ticket enters `set.First(target)`. Target `Finished` stamps
  `closedAt = at.UTC()`, the instant the caller passes (pinned by
  `TestCloseStampsTheInstantItIsGiven`), and attaches `closeResolution(action)` and
  `closeRedirectTarget(action)`; `Active` and `NotStarted` carry none of them,
  so a reopen clears closedAt, resolution and redirect target (pinned by
  `TestApplyReopenClearsResolution`).
- Verb matrix pinned by `TestApplyVerbMatrix` and close bookkeeping by
  `TestApplyClosedAtBookkeeping`.

### `applyMove(current StatusPrimitive, move Move, to Category) (Lifecycle, error)` — `status_states.go`
- `to` is `move.To`'s category, from `Move.Target`, which refuses a name the
  set does not define with `UnknownStatusError{Name, Set}`:
  `%q is not a status of this workspace (statuses: %s)` (the set's names,
  comma-joined).
- `move.To` in another category → `CategoryMoveError{From, To, FromCategory, ToCategory}`:
  ``%s is %s and %s is %s; `move` stays inside a category, and %s moves a ticket to %s``,
  the categories rendered by `Display()`, and
  the crossing verb from `crossingVerb`: `` `lit start` `` into active,
  `` `lit done` (or `lit close`) `` into finished, `` `lit open` `` into not
  started.
- Otherwise only the name changes; a finished ticket keeps its close fields.
  The same name is the no-op. Pinned by `TestApplyMoveStaysInsideTheCategory`
  and, from a status the set does not define,
  `TestApplyMoveFromAnUndefinedStatusStaysInItsCategory`.

### `closeResolution(action StatusAction) *Resolution` — `status_states.go`
- If the action is a `Close`: `c.Outcome == nil` **panics** with
  `lifecycle: Close action requires an Outcome; use Done for the neutral success close`
  (`status_states.go`); otherwise returns a pointer to
  `c.Outcome.Resolution()`.
- Any other action (including `Done`) → nil, i.e. `done` is the neutral success
  close that records no resolution (`status_states.go`).

### `closeRedirectTarget(action StatusAction) *string` — `status_states.go`
Non-`Close` → nil. `Duplicate` → its `Of`; `Superseded` → its `By`; any other
outcome → nil. Result passes through `normalizeRedirectTarget`.

### `normalizeRedirectTarget(target *string) *string` — `status_states.go`
nil → nil; `strings.TrimSpace`; empty after trim → nil; otherwise a **fresh**
pointer to the trimmed string (never an alias of the input). Pinned by
`TestApplyCloseNormalizesBlankRedirectTarget`, `lifecycle_test.go`, and the
outcome pass-through by `TestApplyCloseCarriesOutcomeThroughMachine`.

Helpers: `cloneTime` (`status_states.go`), `cloneString`
(`status_states.go`) — nil-preserving deep copies.

## 1.9 `AllOf` (container primitive) — `all_of.go`

- `type AllOf struct { Members []Lifecycle }` — `all_of.go`.
- `Children() []Lifecycle` — `all_of.go`: returns a copy of `Members`.
- `Category() Category` — `all_of.go`, computed from its own `Progress()`:
  - `Total > 0 && Finished == Total` → `Finished`
  - else `Active > 0 || Finished > 0` → `Active`
  - else → `NotStarted` (so an **empty** container is not started).
  Pinned by `TestAllOfCategory`, `lifecycle_test.go`.
- `Progress() Progress` — `all_of.go`: field-wise sum over
  `Progresses(a)` (i.e. over every non-container descendant). Pinned by
  `TestAllOfProgressCountsLeavesByCategory` (`lifecycle_test.go`) and
  `TestAllOfProgressIncludesNonStatusLeafPrimitives`.
- `AllOf` does not implement `Actionable` — no `Apply` method exists
  (`all_of.go`; pinned by `TestAllOfIsNotActionable`, `lifecycle_test.go`).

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

### `Retain(cur Retention, action RetentionAction, at time.Time) (Retention, error)` — `retention.go`
Pure (no clock, no store); caller supplies `at`. Complete transition table:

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

---

# 2. `internal/model`

## 2.1 Re-exported lifecycle surface — `model.go`

Type aliases (`model.go`): `Progress`, `ActionName`,
`Resolution`, `Retention`, `Live`, `Archived`, `Deleted`, `Action`,
`StatusAction`, `RetentionAction`, `Start`, `Done`, `Close`, `Reopen`, `Move`,
`UnknownStatusError`, `CategoryMoveError`, `Archive`, `Unarchive`, `Delete`, `Restore`, `Outcome`, `Duplicate`,
`Superseded`, `Obsolete`, `Wontfix`.

Constant re-exports (`model.go`): `ActionStart/Done/Close/Reopen/Move`;
`ActionArchive/Unarchive/Delete/Restore`;
`ResolutionDuplicate/Superseded/Obsolete/Wontfix`.

Function re-exports (`model.go`): `ParseAction`, `Actions`,
`ParseResolution`, `RetentionFromTimestamps`, `RetentionTimestamps`, `Retain`,
`Frozen`, `RetentionName`.

Status re-exports (`statuses.go`): types `Category`, `StatusName`,
`StatusSet`, `StatusCarrier`; constants `CategoryNotStarted`, `CategoryActive`,
`CategoryFinished`; functions `Categories`, `ParseCategory`,
`ParseStatusName`, `NewStatusSet`, `DefaultStatuses`.

### `StatusesOf(content []byte) (StatusSet, error)` — `statuses.go`
The one judge of a project config's `[statuses]` section. Content that is not
TOML → `statuses: the config is not TOML: %w`. No `[statuses]` →
`DefaultStatuses()`. A present section replaces the default set whole: a
non-table → `statuses must be a table, got %T`; a key outside `not_started`,
`active`, `finished`, `renamed_from` →
`statuses.%s is not a key lit reads (valid: not_started, active, finished, renamed_from)`;
a category value that is not an array of strings →
`statuses.%s: must be an array of status names, got %T` (or `holds %#v` for a
non-string member); `renamed_from` not a table →
`statuses.renamed_from must be a table of new name = [old names], got %T`.
Faults are joined, then the lists go to `NewStatusSet`, which refuses an
absent category as empty. Pinned by
`TestStatusesOfAConfigWithNoSectionIsTheDefaultSet`,
`TestStatusesOfReplacesTheDefaultSetWhole`, `TestStatusesOfNamesEveryFault`
(`statuses_test.go`). `ConfigInForce.Statuses()` (`config_apply.go`) is
`DefaultStatuses()` for `ConfigDefaults` and `ConfigPredatesApplies`, and
`StatusesOf(apply.Content)` for `ConfigApplied`; pinned by
`TestConfigInForceStatuses`.

### `Settle` — `status_path.go`
`Settle{Before, After Issue}` is one leaf carried onto the statuses in force,
by an apply or by a sync: the leaf as it stood and as it lands. `Record()` is
`StatusSettle{IssueID: After.ID, From: Before.StatusName(), To: After.StatusName()}`
(JSON `issue_id`, `from`, `to`); `SettleRecords(settles)` is each settle's
`Record()` in order, the empty list for none.

### `CarryBetween(applies []ConfigApply, from, to ConfigInForce) (StatusCarrier, error)` — `status_path.go`
`StatusCarrier` (`lifecycle/status_set.go`) is
`func(name StatusName, c Category) StatusName`; every step
keeps `c`. The graph's nodes are the defaults (key `""`) and every apply, each
with the status set its content defines; an apply's parents are its `Over` ids,
or the defaults when it has none. A parent the store does not hold →
`carry statuses: config apply %s was decided over apply %s, which the store does not hold`
(pinned by `TestCarryBetweenRefusesAnApplyOverOneTheStoreLacks`). An apply
whose rename crosses categories against any parent →
`carry statuses: config apply %s: <CheckRenamesOver error>` (pinned by
`TestCarryBetweenRefusesARenameAcrossCategories`). A config not among the
applies → `carry statuses: config %s is not among the store's applies`. The
path runs up the graph from `from` to the nearest config both descend from,
then down to `to`: each upward walk (`ancestry`) is breadth-first, visiting
parents in `configOrder` (the defaults first, then `ConfigApplyOrdering`), and
the meeting config is the shared ancestor with the fewest total steps, a tie
broken by `configOrder`. The defaults are the root, so two configs always
share one. Each step up is `CarryBack` onto the parent's set; each step down
is the child's `Carry`. Pinned by `TestCarryBetweenForwardTakesTheRename`,
`TestCarryBetweenBackwardUndoesTheRename`,
`TestCarryBetweenConcurrentHeadsJoinThroughTheirCommonAncestor`,
`TestCarryBetweenSiblingsJoinThroughTheirAncestorNotADescendant`,
`TestCarryBetweenRefusesAConfigTheStoreDoesNotHold` (`status_path_test.go`).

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
- `ParseIssueTypes(inputs ...string) ([]IssueType, error)` — `issue_type.go`:
  splits every input on `,` and runs each fragment through `ParseIssueType`,
  skipping none, so a blank fragment is an error; the error names the failing
  fragment (`invalid issue type %q: %w`, wrapping `errInvalidIssueType`). No
  inputs → nil. The one type-set parser, shared by `lit ls --type` and the
  `type:` query term.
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
  - `Value StatusName` (`json:"value"`)
  - `ClosedAt *time.Time` (`json:"closed_at,omitempty"`)
  - `Resolution *lifecycle.Resolution` (`json:"resolution,omitempty"`)
  - `RedirectTarget *string` (`json:"redirect_target,omitempty"`)
  - Assignee is explicitly **not** part of the status capability
    (`capabilities.go`).
- `capabilitiesFrom(l lifecycle.Lifecycle) Capabilities` — `capabilities.go`:
  root-only, no recursion. If `l` is a `lifecycle.StatusPrimitive`, returns a
  populated `StatusView` from `Name()/ClosedAt()/Resolution()/RedirectTarget()`;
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
- `Category() Category` — `model.go`: `mustLifecycle().Category()`.
- `StatusName() StatusName` — `model.go`: the status capability's value;
  `""` for an epic, which holds none.
- `Progress() Progress` — `model.go`: `mustLifecycle().Progress()`.
  Both fail loud on an unhydrated issue rather than returning a zero value
  (`model.go`).
- `InPlay() bool` — `model.go`: `InPlay(Retention(), Category())`.
  `InPlay(retention Retention, category Category) bool` — `model.go`:
  `!lifecycle.Frozen(retention) && category != CategoryFinished` — the single
  definition of "unfinished", for a reader holding an issue or only its
  retention and category. Pinned by `TestInPlayIsTheOneUnfinishedRule`,
  `lane_test.go`.
- `Capabilities() Capabilities` — `model.go`: a container returns the
  empty `Capabilities{}` **without** requiring hydration; a leaf routes through
  `mustLifecycle()` and therefore panics if unhydrated. Pinned by
  `TestContainerCapabilitiesAreEmptyWithoutHydration` (`model_test.go`) and
  `TestNilLifecycleLeafCapabilitiesPanic`.
- `StatusValue() string` — `model.go`: `""` when no status capability;
  otherwise the status name.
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
`Action ActionName`, `Target Category`, `Category Category`, `Progress Progress`.
`Target` is the category the action asked for; `Category` is the one the
children establish.
- `Unfinished() int` — `model.go`: `Progress.Total - Progress.Finished`.
- `Satisfied() bool` — `model.go`:
  `Target == Category && Progress.Total > 0 && Unfinished() == 0`. The one predicate
  separating a request the children already meet from a refusal; the CLI's
  reason and exit-code mappings read it rather than re-deriving it from counts.
  The target match alone is not sufficient: `AllOf.Category` returns `Active`
  whenever a child is active or finished short of all, so `start` on a part-done
  epic matches its own target with work left, and it returns `NotStarted` for a
  childless epic as a fallback, so `open` matches there too. The two count
  conjuncts admit only the all-children-finished case without naming `Finished`.
- `Error() string` — `model.go`, two exact wordings (the word rendered inside the backticks in both is the action's invocation verb, `ActionName.Verb()`, not its persisted event encoding; the category is substituted as `Category.Display()`, so `not_started` renders `not started`):
  - `Satisfied()` → ``epic %s is already %s, so `%s` has nothing to do: an epic's state derives from its children (%d of %d done)``
  - else → ``cannot `%s` epic %s: it is %s, and an epic's state derives from its children rather than from this command (%s)``, where the final clause is `childClause()`.
- `childClause() string` — `model.go`, three exact wordings:
  - `Progress.Total == 0` → `it has no children`
  - `Unfinished() == 0` → `all %d are done`
  - else → `%d of %d are not done`

`(Issue).Apply(action lifecycle.StatusAction, set StatusSet) (Issue, error)` — `model.go`:
1. `lifecycleOrError()`; on error returns `(Issue{}, err)`.
2. `target, err := action.Target(set)`; an error (a `Move` to a name `set`
   does not define) is returned, for an epic as for a ticket.
3. If the root lifecycle is a `lifecycle.Container` → returns
   `ContainerActionError{ID, action.Name(), target, root.Category(), root.Progress()}`
. Every status action on a container is refused, including one
   whose target the children already establish — the refusal is what keeps a
   `start` that changes nothing from reaching the engines' no-op rule, which
   compares `StatusValue` (vacuously `""` for a container) and would decide on
   the claimant alone. Pinned by `TestApplyRefusesContainerForEveryAction`,
   `model_test.go`.
4. If `lifecycle.Thaw(Retention())` reports frozen → returns
   `FrozenIssueError{ID, Retention(), thaw}`. After the container check, so a
   frozen container still refuses as a container. Pinned by
   `TestApplyRefusesFrozenLeafNamingTheThaw` and
   `TestApplyOnFrozenContainerRefusesAsContainer` (`model_test.go`).
5. A `Start` whose assignee `NormalizeAssignee` refuses → error
   `a start assigns the issue to whoever starts it: %w`. Pinned by
   `TestApplyRefusesAStartWhoseAssigneeNoFilterCanSelect`.
6. If the root is not `lifecycle.Actionable` → error
   `no %s action available on this issue`.
7. Otherwise replaces the lifecycle with `actionable.Apply(action, set, at)`,
   propagating its error (`CategoryMoveError`), and
   returns the modified copy. Root-only; multi-leaf `AllOf` composition is
   intentionally unsupported (`model.go`). Pinned by
   `TestApplyOnLeafLandsInTheVerbsCategory`,
   `TestApplyMoveOnLeafStaysInItsCategory` (`model_test.go`) and
   `TestApplyCloseOutcomeSurfacesThroughResolutionValue`.

### Hydration
- `HydrateStatus(issue Issue, view StatusView, set StatusSet) (Issue, error)` — `model.go`:
  replaces the lifecycle with `leafLifecycle(view, set)`,
  `lifecycle.NewStatus(view.Value, set, view.ClosedAt, view.Resolution, view.RedirectTarget)`.
  Never returns a non-nil error.
- `HydrateRow(issue Issue, view StatusView, children []State, set StatusSet) (Issue, error)` —
  `model.go`: replaces the lifecycle with
  `rowLifecycle(issue.IssueType, view, children, set)`; its error →
  `issue <id>: <error>` and `Issue{}`.
- `rowLifecycle(issueType, view, children, set) (lifecycle.Lifecycle, error)` —
  `model.go`: the one container-or-leaf dispatch: `issueType.IsContainer()` →
  `allOf(children)`, else `leafLifecycle(view, set)` with a nil error.
- `State struct{ lifecycle lifecycle.Lifecycle }` — `model.go`: an issue's
  lifecycle state and nothing else of it; what a container composes from each
  child. `StateOf(issueType IssueType, view StatusView, children []State, set StatusSet) (State, error)`
  is `rowLifecycle(issueType, view, children, set)` as a `State`, or `State{}`
  with that error unwrapped; `(State).Category() Category` is its lifecycle's
  `Category()`.
- `StatesOf(issues ...Issue) ([]State, error)` — `model.go`: each issue's own
  lifecycle via `issue.lifecycleOrError()`, propagating the first error.
- `IssueRow` — `model.go`: one ticket of an export as a reader read it,
  before the export's config applies decide its status's category; unexported
  fields. `EpicRow(epic Issue) IssueRow` is an epic, its lifecycle attached or
  awaiting store hydration; `LeafRow(leaf Issue, status StatusView) IssueRow`
  is a leaf and the status its row holds. Only `Export.SetIssues` makes an
  `Issue` of a row.
- `(Issue).Carried(carry StatusCarrier, set StatusSet) (Issue, error)` —
  `model.go`: an epic is returned as it is; a leaf's status name moves where
  `carry` puts it (`StatusPrimitive.CarriedBy`) and is rehydrated under `set`,
  so its close fields stay only if the status it lands in is finished; no
  close time is stamped.
- `HydrateAllOf(issue Issue, children []State) (Issue, error)` — `model.go`:
  replaces the lifecycle with `allOf(children)`; its error →
  `issue <id>: <error>` and `Issue{}`.
- `allOf(children []State) (lifecycle.AllOf, error)` — `model.go`: each child's
  lifecycle as `lifecycle.AllOf{Members: members}`; a zero `State` (nil
  lifecycle) is refused with the error
  `a State was composed that StateOf did not build: it carries no lifecycle`.

### JSON encoding
Wire struct `issueJSON` — `model.go`. Keys in declaration order:
`id`, `title`, `description`, `prompt` (omitempty), `plan` (omitempty),
`status` (`*StatusName`, omitempty), `category` (`*Category`, omitempty),
`priority`, `issue_type`, `topic`, `assignee`
(omitempty), `rank`, `lane`, `labels`, `inherited_labels` (`[]Inheritance`,
omitempty, tagged `inheritanceOf:"labels"`), `follows_up` (omitempty), `created_at`,
`updated_at`, `closed_at` (omitempty),
`resolution` (omitempty), `redirect_target` (omitempty), `archived_at`
(omitempty), `deleted_at` (omitempty). Notably: no `progress` key (pinned by
`TestIssueJSONOmitsProgress`, `model_test.go`).

`IssueWireFields() []string` — `model.go`: reflects over `issueJSON`,
naming each field by `wireName`, which cuts the `json` tag at the first comma,
skips fields tagged `-`, and falls back to the Go field name when the tag name
is empty. Pinned by `TestIssueWireFieldsCoverMarshalOutput`, `model_test.go`.

`RequirableWireFields() map[string][]string` — `model.go`: each wire field not
tagged `inheritanceOf` maps to itself; each field tagged
`inheritanceOf:"<field>"` is appended to that field's list. So `labels` maps to
`labels` and `inherited_labels`, and `inherited_labels` is no key.

`(Issue).MarshalJSON()` — `model.go`:
- `pendingHydration` → error `issue %s requires store hydration`.
- `lifecycle == nil` → error `issue %s has no hydrated lifecycle`.
  Pinned by `TestNilLifecycleIssueMarshalJSONErrors`, `model_test.go`.
- `category` is always emitted: the root lifecycle's `Category()`, derived for
  an epic.
- Status fields (`status`, `closed_at`, `resolution`, `redirect_target`) are
  emitted only when the root exposes a status capability — so a
  hydrated epic emits none of them, and a leaf emits all four keys it holds.
- `archived_at`/`deleted_at` come from `lifecycle.RetentionTimestamps(i.Retention())`
.

`(*Issue).UnmarshalJSON(data)` — `model.go`: always refuses with
`an issue decodes only inside an export, whose config applies decide its status's category`.
Pinned by `TestIssueJSONDecodesOnlyInsideAnExport` (`model_test.go`).

`(issueJSON).row() (IssueRow, error)` — `model.go`, the row
`Export.UnmarshalJSON` reads for each issue:
- Copies the plain fields and sets `retention` from
  `RetentionFromTimestamps(payload.ArchivedAt, payload.DeletedAt)`.
- If `IssueType.IsContainer()` → `EpicRow` with `pendingHydration = true`,
  `lifecycle = nil` (JSON may never synthesize container lifecycle).
  Pinned by `TestIssueJSONRoundTripEpicRequiresStoreHydration`,
  `model_test.go`.
- A leaf with no `status` → `issue %s: a leaf without a status field`; a
  `status` `ParseStatusName` refuses → `issue %s: <parse error>`. Pinned by
  `TestIssueJSONRejectsLeafWithoutAStatusName` (`model_test.go`).
- Else → `LeafRow` with the parsed status and cloned
  closed_at/resolution/redirect_target. Pinned by
  `TestIssueJSONRoundTripLeafPreservesStatusFields` (`model_test.go`) and
  `TestIssueJSONRoundTripPreservesPrompt`.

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
  `Decided()` is false for a `settle` event (`ActionSettle`) and true for
  every other: a settle is nobody's choice, so readers that weigh events as
  decisions skip it.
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
  (`config_applies`).
  `ExportVersion = 7` — `model.go`: the version every store writes; version 7
  names each ticket's status in the workspace's status set, with no phase in
  history; version 6 is the first to carry config applies, version 5 plan
  reviews, version 4 purge records.
- `Purge` — `purge.go`: `IssueID` (`issue_id`), `IssueCreatedAt time.Time`
  (`issue_created_at`), `PurgedAt time.Time` (`purged_at`), `PurgedBy`
  (`purged_by`). The record of a permanently removed issue: the ticket, named
  by its id and its `created_at`, and the act, no content.
- `(Purge).Names(issue Issue) bool` — `purge.go`: `p.IssueID == issue.ID &&
  p.IssueCreatedAt.Equal(issue.CreatedAt)` — the same id, born at the same
  instant (`Equal`, so one instant in two offsets matches).
- The purge declaration's key (`Purges()`, `record_collections.go`) is
  `IssueID` and `IssueCreatedAt` in UTC RFC3339Nano — a record's identity, the
  birth spelled once per instant, and what the store's primary key holds; one instant
  in two offsets is one key. Pinned by `TestPurgeKeyIsOneSpellingPerInstant`
  (`purge_test.go`), which also holds the union of the two spellings to one
  record.
- `purgeOrder(a, b Purge) int` — `purge.go`: the purge declaration's tie
  (`Earliest(purgeOrder)`), which settles two records of one ticket: earlier
  `PurgedAt` (`time.Time.Compare`), then lesser `PurgedBy`
  (`strings.Compare`). A union is sorted by `IssueID` ascending, then
  `IssueCreatedAt` ascending. Pinned by
  `TestPurgeUnionKeepsTheEarliestRecordOfEachTicket` (`purge_test.go`), which
  also holds two records of one id with different births as two records,
  ordered by birth.
- `(Registry).ApplyPurges(e Export, purges []Purge) Export` — `purge.go`:
  returns a copy with `Purges = purges` and with every row of a purged issue
  filtered out. An
  issue of the export is purged when some record with its id `Names` it; an
  issue under a purged id with a different `CreatedAt` is kept. Filtered:
  issues by `ID`, relations whose `SrcID` or `DstID` is purged, labels by
  `IssueID`, and every owned record collection's rows — comments, events and
  plan reviews — by the issue they belong to (`Registry.Cut`, `records.go`).
  Filtering is over clones (`keepRows`, and the owned collections' `cut`), so
  the receiver's slices are untouched and a nil collection stays nil. Rows of other issues are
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

## 2.10 Export decoding of older versions — `model.go`, `status_upgrade.go`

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
  `blocks` edge decodes as `blocked-by` (`model.go`). `purges` and `plan_reviews` are
  read at every version; a pre-v4 file has no purges and a pre-v5 file no plan
  reviews (`model.go`). The decoded value's
  `Version` is `ExportVersion` (7) whatever version was read, since it is in
  the current format (`model.go`). A file newer than `ExportVersion` →
  `export format version %d is newer than this lit reads (%d): upgrade lit to read it`.
  Each issue is read as a row (`issueJSON.row`), and the rows go to
  `SetIssues(rows, raw.Version < 7)` (`model.go`). Pinned by `TestExportDecodeRenamesLegacyBlocksEdges`,
  `relation_type_test.go`, and `TestExportResolvesLeavesUnderItsOwnConfig`
  (`model_test.go`).
- `(*Export).SetIssues(rows []IssueRow, legacy bool) error` — `model.go`: if
  `legacy`, runs `upgradeNamedStatuses(rows)` first; then hydrates each leaf
  row (`HydrateStatus`) under the status set `InForce(e.ConfigApplies)` puts in
  force, and keeps each epic row as read; a nil row list leaves `Issues` nil.
  Every reader that assembles an export from rows (a JSON decode, a dump)
  mints its issues here.
- `(*Export).upgradeNamedStatuses(rows []IssueRow)` — `status_upgrade.go`:
  carries the rows and history of an export
  written before statuses were named onto them, as migration 00013 carries a
  store. The phase in force at an event is set by the newest earlier event (by
  `EventOrdering`) that set one: a status change to the legacy `in_progress`
  entered `plan`; a `phase` event's `phase` change entered the phase it names,
  one outside `plan`, `impl`, `review`, `merge` reading as `plan`; with none,
  `plan`. A ticket in `in_progress` takes the phase in force at the end of its
  history. In history, a `phase` event's `phase` change becomes a `status`
  change and its action `move`; a `status` change from `in_progress` takes the
  phase in force before that event as its `from` (and `plan` as its `to` if
  that is also `in_progress`); a `status` change to `in_progress` gets `to`
  `plan`. Pinned by
  `TestUpgradeNamedStatusesPlacesInProgressByTheNewestPhaseSetter`,
  `TestUpgradeNamedStatusesOrdersSettersByInstantThenID`,
  `TestUpgradeNamedStatusesRewritesHistory`,
  `TestDecodingAVersion6ExportNamesItsStatuses` (`status_upgrade_test.go`).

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
| `RankInversion` | `rank_inversion` | `RoleRankInversion` | dependency is ranked below the dependent |
| `Orphaned` | `orphaned` | `RoleOrphaned` | active with no update past the orphaned threshold |
| `NeedsDesign` | `needs_design` | `RoleBlocking` | carries the needs-design label |
| `External` | `external` | `RoleBlocking` | carries the external label: the issue waits on an event outside this repo |
| `EarlierSiblingPending` | `earlier_sibling_pending` | `RoleBlocking` | an earlier same-lane sibling under the parent epic is still open |
| `FocusPath` | `focus_path` | `RoleNone` | a focused goal or a derived prerequisite of one; an ordering signal |

A reason an epic above the issue holds for itself, passed down to the issue,
is an annotation of the same kind whose `Annotation.Via` names the epic; a
fact about the issue itself leaves `Via` empty. `PassedPhrase` and
`PassedClears` (`blocker.go`) word a reason from its kind's `Blocker`, its
message and its `Via`: a passed-down reason reads ` (via epic <epic>)` after
its phrase, and clears as it clears on the epic, or when the issue moves out
from under the epic.

Aliases (`annotation.go`): `init()` maps the registry key `"blocked_by"` to
the **same** `OpenDependency` kind — a deserialization alias for data written
before the rename. It is not minted as its own kind.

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

# 9. `internal/query`

The query grammar produces a `storage.ListIssuesFilter`
(`internal/storage/issues.go`) whose fields are: `Statuses
[]StatusCriterion`, `Resolutions []model.Resolution`, `IssueTypes
[]model.IssueType`, `ExcludeIssueTypes []model.IssueType`, `Assignees
[]string`, `SearchTerms []string`, `IDs []string`, `HasComments *bool`,
`LabelsAll []string`, `UpdatedAfter *time.Time`, `UpdatedBefore *time.Time`,
`IncludeArchived bool`, `IncludeDeleted bool`, `SortBy []SortSpec`, `Limit int`.
A listing that says nothing about retention sees only live issues
(`internal/storage/issues.go`).

## 9.1 `ParseResult` and `Parse`
- `type ParseResult struct { Filter storage.ListIssuesFilter }` — `query.go`.
- `Parse(input string) (ParseResult, error)` — `query.go`: trims the input,
  tokenizes, then applies each term to a fresh zero filter; the first term error
  aborts with an empty `ParseResult`. `Parse` does **not** run `validateFilter`.
  Pinned by `TestParseBuildsFilterFromQueryExpression`, `query_test.go`.

## 9.2 Tokenizer — `query.go`
- Empty input → `(nil, nil)`.
- Whitespace separators: space, `\n`, `\t`.
- Quoting: both `"` and `'` open a quoted run; the quote characters are dropped
  from the token; a run continues until the *same* quote character
. Quoted content may contain separators.
- Unterminated quote → error `unterminated quote in query`.
- No escape sequences exist.

## 9.3 Term grammar — `applyTerm`, `query.go`

| Term prefix | Behavior | Cites |
|---|---|---|
| `status:<v>[,<v>...]` | `storage.ParseStatusCriteria` (comma-split, each fragment trimmed, then a category token or else a status name through `model.ParseStatusName`); appended to `Statuses`; parse error propagates. Whether a name is a status of the workspace is checked at the read (`CheckStatusCriteria`, `internal/storage/status_criteria.go`) | |
| `resolution:<v>` | `model.ParseResolution` (trim only); appended to `Resolutions` | |
| `type:<v>[,<v>...]` | `model.ParseIssueTypes`; appended to `IssueTypes`; a typo or blank member is an error, never an empty result | |
| `assignee:<v>[,<v>...]` | `storage.ParseNames`, as `id:`; appended to `Assignees` (ORed) | |
| `id:<v>[,<v>...]` | `storage.ParseNames`: comma-split, fragments trimmed; appended to `IDs`; any blank slot → `model.ValidationError` | |
| `parent:<v>[,<v>...]` | `storage.ParseNames`, as `id:`; appended to `ParentIDs` | |
| `label:<v>[,<v>...]` | `storage.ParseNames`, as `id:`; appended to `LabelsAll` (AND semantics) | |
| `has:comments` | sets `HasComments` to `true` via `mergeBoolPointer("has-comments", …)` | |
| `has:<other>` | error `unsupported has: filter %q` (quoting the **whole** term) | |
| `sort:<expr>` | `storage.ParseSortSpecs`; specs appended to `SortBy` | |
| `limit:<n>` | `strconv.Atoi`; non-integer → `limit must be an integer, got %q`; then `ParseLimit` (see 9.5), so negative → `limit must be non-negative, got %d`; **0 is legal** and means uncapped | |
| `archived` (exact) | sets `IncludeArchived = true` | |
| `deleted` (exact) | sets `IncludeDeleted = true` | |
| `updated<expr>` | delegates to `applyTimeTerm` with the remainder after `"updated"` | |
| anything else | appended verbatim to `SearchTerms` (free-text) | |

Prefix matching is `strings.HasPrefix` and the branches are evaluated in the
order listed, so e.g. `updatedfoo` routes to the time branch.

Pinned by: `TestQueryTokenSupersetOfDiscreteFlags` (`query_test.go`),
`TestQueryMultiTokenAppliesAllFourNewTokens`,
`TestQueryLimitRejectsNonInteger`, `TestQuerySortRejectsBadDirection`
, `TestQueryLimitRejectsNegative`,
`TestQueryLimitZeroIsUncappedNotRejected`,
`TestParseRejectsInvalidType`.

### `updated` sub-grammar
`applyTimeTerm(filter, expr)` — `query.go`:
- `splitComparator(expr)` — `query.go`: recognized comparator prefixes,
  tried in this order: `>=`, `<=`, `>`, `<`, `:`. Missing comparator → error
  `missing comparator`; empty payload after the comparator → `missing value`;
  both are wrapped as `parse updated term "updated<expr>": <err>`.
- Timestamp read by `ParseTimestamp` (see 9.5); its refusal is returned as is.
- `>=` and `>` both set `UpdatedAfter`; `<=` and `<` both set `UpdatedBefore`
  (inclusive/exclusive is not distinguished).
- The `:` comparator parses but then falls to the default arm and errors
  `updated supports only >=, >, <=, <`.

## 9.4 `Merge(base, incoming storage.ListIssuesFilter) (storage.ListIssuesFilter, error)` — `query.go`
- `Statuses`: dedup-merged, no re-validation — both sides are already
  `[]storage.StatusCriterion`, minted by `storage.ParseStatusCriteria` at the
  flag and grammar boundaries.
- `Resolutions`: plain append, no dedup (duplicates are absorbed downstream by
  the store's allow-map).
- `IssueTypes`, `Assignees`: dedup-merged.
- `SearchTerms`, `IDs`, `LabelsAll`: plain append.
- `HasComments`: `mergeBoolPointer("has-comments", …)` — conflicting non-equal
  values error `conflicting has-comments filters`.
- `UpdatedAfter`/`UpdatedBefore`: `mergeTimePointer` — non-equal values error
  `conflicting updated-after filters <RFC3339> and <RFC3339>` (same shape for
  `updated-before`); the stored value is converted to UTC.
- `Limit`: `incoming.Limit` wins only when `> 0`.
- `SortBy`: dedup-merged, flag-supplied (base) keys first, then query keys;
  distinct keys (including same field, different direction) stay in order,
  forming one multi-key ordering (pinned by
  `TestMergeSortByDedupsExactDuplicates`, `query_test.go`).
- `IncludeArchived`/`IncludeDeleted`: plain boolean OR — visibility is monotonic,
  no conflict detection.
- Returns `validateFilter(filter)` as the error.
- `ExcludeIssueTypes` is **not** merged at all (absent from `Merge`).
- Pinned by `TestMergeMultipleStatusesCombines`, `query_test.go`.

## 9.5 Helpers
- Statuses merge through `mergeSlice` like every other filter slice. Both sides
  are already `[]storage.StatusCriterion`, which `storage.ParseStatusCriteria`
  mints at the flag and grammar boundaries, so `Merge` re-parses nothing; nil survives as nil
  because `mergeSlice` returns `base` untouched when `incoming` is empty.
- `mergeSlice[T comparable](base, incoming []T) []T` — `query.go`: if
  `incoming` is empty, returns `base` unchanged (nil stays nil); otherwise
  returns a new slice = base plus incoming values not already present in base.
- `ParseTimestamp(value string) (time.Time, error)` — `query.go`: trims the
  value and parses it as `time.RFC3339` (fractional seconds included); failure →
  `model.ValidationError{"timestamp must be RFC3339, got %q"}` quoting the
  trimmed value. The `updated` term and `lit ls --updated-after`/`--updated-before`
  all read through it.
- `ParseLimit(limit int) (int, error)` — `query.go`: negative →
  `model.ValidationError{"limit must be non-negative, got %d"}`; zero and
  positive values pass through. The `limit:` term, `lit ls --limit` and
  `lit backlog --limit` all read through it where the value enters, so a bad
  flag value is refused before `Merge` can replace it.
- `validateFilter(filter)` — `query.go`: `Merge` ends with it. Both bounds set
  with `UpdatedAfter.After(*UpdatedBefore)` →
  `updated-after cannot be greater than updated-before`.

## 9.6 Sort expression grammar (`storage.ParseSortSpecs`, consumed by `sort:`)
`internal/storage/sort.go`: comma-separated; each part trimmed; empty parts
skipped; a bare field defaults to ascending; `field:asc` / `field:desc`
(direction lowercased and trimmed); any other direction →
`ValidationError{Message: "unsupported sort direction \"<d>\""}`. Splitting is
`SplitN(spec, ":", 2)`. If nothing was produced, returns `(nil, nil)`. Field
names are not validated here.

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
   (`issue_type.go`), `lifecycle.Actions()` (`lifecycle.go`),
   `annotation.Kinds()` (`annotation.go`).
2. Parsers differ in normalization: `ParseIssueType` and `ParseAction`
   lowercase + trim (`issue_type.go`, `lifecycle.go`); `ParseResolution` and
   `ParseRelationType` trim only (`resolution.go`, `relation_type.go`);
   `ParseStatusName` and `ParseCategory` normalize nothing (`status_set.go`).
3. Illegal sealed-interface values (raw nil / typed-nil pointer variants) panic
   rather than default: `Issue.SetRetention` (`model.go`),
   `lifecycle.Frozen` (`retention.go`), `lifecycle.Retain`
   (`retention.go`), `lifecycle.RetentionTimestamps`
   (`retention.go`), `closeResolution` on a `Close` with no outcome
   (`status_states.go`).
4. Unhydrated lifecycle reads panic on the accessor path
   (`model.go`) but become errors at the JSON boundary
   (`model.go`) and at `Apply` (`model.go`).
5. Container-ness is decided by `IssueType` alone (`issue_type.go`,
   `model.go`), never by the lifecycle shape.
6. Two orthogonal axes: activity (a status name in a `Category`, driven by `StatusAction`) and
   retention (`Retention`, driven by `RetentionAction`); the two action subsets
   partition the sealed `Action` sum, so cross-axis application is
   unrepresentable (`action.go`).
