# Storage Contract — Raw Behavioral Inventory

Scope: `internal/storage`, `internal/storage/memory`, `internal/storage/conformance`.
Derived exclusively from Go source. Every claim carries `file:line`.

Path prefix for all citations: `/Users/bmf/code/links-issue-tracker/`

---

## PART 1 — `internal/storage` (the contract layer)

### 1.1 Package identity and dependency rule

- Package `storage` declares what lit needs from a storage engine; no engine type appears in any signature (`internal/storage/doc.go`).
- Vocabulary rule: every type crossing the `Store` boundary is a `model` type or a type declared in this package. `Store` and its constituent interfaces may name no SQL row, branch, commit, or schema version (`internal/storage/doc.go`).
- Dependency direction: engine → contract → model, never back (`internal/storage/doc.go`).
- Capability interfaces are deliberately exempt from the vocabulary rule; naming an engine artifact is what makes something a capability rather than storage (`internal/storage/doc.go`).
- The core names no engine artifact; the vocabulary rule is stated without exceptions (`internal/storage/doc.go`).
- The conformance suite, not the interface, is stated as the actual specification (`internal/storage/doc.go`).

---

### 1.2 `Store` — the composed contract

`Store` = `IssueReader` + `IssueWriter` + `CommentStore` + `PlanReviewStore` + `RelationStore` + `Ranker` + `BulkWriter` + `Exporter` + `Attributor` + `ChangeObserver` + `Close() error` (`internal/storage/contract.go`; `PlanReviewStore` is declared in `internal/storage/plan_review.go`).

- `Close() error` is in the contract so a caller can release an engine's resources without knowing what they are; for Dolt this includes the workspace lock, and discarding the error strands it (`internal/storage/contract.go`).
- Deliberately absent from `Store` (they are capabilities): sync, schema migration, checkpoints, repair, raw test access — named as `Syncer`, `Reconciler`, `Checkpointer`, `Repairer`, `SchemaMigrator`, `Importer`, `RawExecutor` (`internal/storage/contract.go`).

---

### 1.3 `IssueReader` (`internal/storage/contract.go`)

General contract: every method is a pure read from the caller's view; two identical reads with no intervening mutation describe the same state (`internal/storage/contract.go`).

**`GetIssue(ctx, id string) (model.Issue, error)`** — `internal/storage/contract.go`
- A missing id returns `NotFoundError`, never a zero `Issue` (`internal/storage/contract.go`).

**`GetIssueDetail(ctx, id string) (model.IssueDetail, error)`** — `internal/storage/contract.go`
- Returns the issue plus its comments, history, and structural edges — the full single-issue view (`internal/storage/contract.go`).
- Reads the issues table whole for `FollowUps`, about 2.3us a row, since no index holds `follows_up` (`internal/storage/contract.go`).
- Callers needing only edges for many issues use `GetRelationsByIDs` instead, and one needing the neighbours of one uses `GetIssueAdjacency` (`internal/storage/contract.go`).

**`GetIssueAdjacency(ctx, id string) (IssueAdjacency, error)`** — `internal/storage/contract.go`
- Returns what `GetIssueDetail` holds that the issue's own row and edges name, at the cost of that neighbourhood and not the store's size (`internal/storage/contract.go`).
- A missing id returns `NotFoundError` (`internal/storage/contract.go`).

**`ListIssues(ctx, filter ListIssuesFilter) ([]model.Issue, error)`** — `internal/storage/contract.go`
- Ordered by `SortBy`, then — always, as the final key — by id ascending (`internal/storage/contract.go`).
- With no `SortBy`: rank ascending, ties broken by id (`internal/storage/contract.go`).
- The trailing id key is contract, not engine convenience: without it, a sort on any duplicated field value leaves tied rows in engine-incidental order and two engines diverge (`internal/storage/contract.go`).
- `SortBy` may name only a key `sortKeys` holds (`internal/storage/contract.go`).

**`ListTopics(ctx) ([]string, error)`** — `internal/storage/contract.go`
- Distinct non-empty topics that *live* issues carry, ascending. Derived vocabulary, never stored (`internal/storage/contract.go`).

**`ListIssueIdentities(ctx) ([]IssueIdentity, error)`** — `internal/storage/contract.go`
- Every issue's `IssueIdentity{ID, Topic}` (`internal/storage/issues.go`), archived and deleted included, id ascending, and nothing else. Nothing is hydrated, so it never walks the hierarchy and answers in a store whose parent links loop, where `ListIssues` refuses a loop of epics with `ParentCycleError` (`internal/storage/parent_cycle.go`). Its reader is the CLI's prefix census, which `lit doctor` takes before anything has shown the hierarchy is sound (`internal/storage/contract.go`).

**`ListAllEvents(ctx) ([]model.IssueEvent, error)`** — `internal/storage/contract.go`
- Whole issue history, oldest first by creation time, ties broken by event id ascending (`internal/storage/contract.go`).
- Used by export and by claim derivation; claim derivation needs the whole history because the establishing event for a lane's holder can be arbitrarily old, so a recency cutoff would drop the claims it was meant to speed up (`internal/storage/contract.go`).
- The id tie-break is explicitly NOT a happens-before claim: event ids are random, so same-tick events come back in an order unrelated to recording order. Both engines are wrong about causality identically, on purpose (`internal/storage/contract.go`).

**`LocalIssueCount(ctx) (int64, error)`** — `internal/storage/contract.go`
- How many issues the store holds; the adopt-safety signal for `lit init` (`internal/storage/contract.go`).
- A never-written store reports 0 rather than erroring (`internal/storage/contract.go`).

---

### 1.4 `IssueWriter` (`internal/storage/contract.go`)

**`CreateIssue(ctx, in CreateIssueInput) (model.Issue, error)`** — `internal/storage/contract.go`
- Records a new issue and returns it as stored, with its id minted (`internal/storage/contract.go`).

**`Apply(ctx, id string, plan ChangePlan) (Applied, error)`** — `internal/storage/contract.go`
- The single execution path for issue-record changes; the `Change` the plan decides carries all variability, so there is no second mutation verb (`internal/storage/contract.go`).
- The plan is decided on the issue as the write finds it, under the write's own hold, so a change derived from the issue's current state is never planned against a state another writer has since moved (`internal/storage/contract.go`).
- A pure no-op records nothing in history (`internal/storage/contract.go`).
- An illegal transition is refused rather than silently ignored (`internal/storage/contract.go`).
- `Applied` carries the issue as the change left it and the `claims.Handover` the change recorded, nil for every change but a start taking a ticket somebody had already taken (`internal/storage/issues.go`).

**`Purge(ctx, in PurgeInput) (PurgeResult, error)`** — `internal/storage/contract.go`
- Permanently removes an issue — its row, comments, plan reviews, labels, history, and every edge to or from it — in one write, leaving a `model.Purge` record that names the ticket by its id and `created_at` and holds nothing of its content (`internal/storage/contract.go`; `internal/model/purge.go`).
- `Delete` is the reversible removal; `Purge` cannot be undone (`internal/storage/contract.go`).
- Other issues are not edited: a mention of the id in their text, `follows_up`, or redirect target stays (`internal/storage/contract.go`).
- The id is never minted again, and every merge drops it from both sides (`model.Registry.ApplyPurges`) (`internal/storage/contract.go`).
- A missing id is `NotFoundError`; an issue whose purge would leave a ticket it holds outside any epic is refused (`internal/storage/contract.go`) — `storage.RejectPurgeOfOccupiedContainer(issueID string, children []DetachedChild)` collects each child for which `leftOutsideAnyEpic(child.Type, child.ParentsLeft)` holds (not a container, and no parent edge left once the purged issue's edge is gone), the predicate `RejectDetachingALeaf` also uses; none → nil, otherwise `model.ValidationError` "cannot purge <id>: it would leave <ids> outside any epic; move them with lit parent set --child <id> --parent <epic-id>, or purge them first", `<ids>` the stranded children's ids sorted and joined with `", "`. A child epic is left top-level and does not refuse the purge (`internal/storage/containment.go`).
- `DetachedChild{ID string; Type model.IssueType; ParentsLeft int}` is a child filed under the issue being purged, with the count of parent-child edges it keeps once its edge to that issue is gone (`internal/storage/containment.go`).

---

### 1.5 `CommentStore` (`internal/storage/contract.go`)

**`AddComment(ctx, in AddCommentInput) (model.Comment, model.Issue, error)`** — `internal/storage/contract.go`
- Returns both the new comment and the issue as it stands after the write, so a caller rendering both does not re-read (`internal/storage/contract.go`).

**`DeleteComment(ctx, commentID string) (model.Comment, error)`** — `internal/storage/contract.go`
- Removes one comment and returns what was removed, so the deletion is reportable without a prior read (`internal/storage/contract.go`).

---

### 1.5a `PlanReviewStore` (`internal/storage/plan_review.go`)

Records law reviews of a ticket's plan. A review is never edited or removed through the contract: a reviewer who changes their mind records another (`internal/storage/plan_review.go`). A purge of the issue removes its reviews (§1.4).

**`AddPlanReview(ctx, in AddPlanReviewInput) (model.PlanReview, error)`** — `internal/storage/plan_review.go`
- Records a review of one version of an issue's plan, decided by `PlanReviewOf`, and returns it as stored.
- Both engines: read the issue (missing → `NotFoundError{Entity: "issue"}`) and its events, call `PlanReviewOf`, then stamp `ID = "rvw-" + uuid.NewString()` and `CreatedAt` = the engine clock's now (`internal/storage/memory/plan_review.go`; `internal/store/plan_review.go`). The memory engine files it under its issue in the engine's record set (`model.PlanReviews().Add`) under its mutex and returns a copy whose `Laws` slice is its own (`review.Clone()`); the Dolt engine reads the issue and events outside the mutation, then inserts one `plan_reviews` row through `insertRecord(ctx, tx, model.PlanReviews(), review)` (`internal/store/records_sql.go`) inside one `add plan review` mutation.

**`AddPlanReviewInput`** — `internal/storage/plan_review.go`

| Field | Type | Semantics |
|---|---|---|
| `IssueID` | `string` | |
| `Plan` | `string` | the digest of the plan text the review judged, as `lit show` prints it; names the text rather than its version number, because a sync that merges in an older edit renumbers the versions; named by the reviewer rather than taken to be the current text, so a plan revised while the review ran is not passed on the strength of the text before it |
| `Verdict` | `string` | as given; parsed by `PlanReviewOf` |
| `Laws` | `[]string` | as given, one token each; parsed by `PlanReviewOf` |
| `CreatedBy` | `string` | |

**`PlanReviewOf(issue model.Issue, events []model.IssueEvent, in AddPlanReviewInput) (model.PlanReview, error)`** — `internal/storage/plan_review.go`
- Pure: the same request yields the same review on every engine; the engine adds its own id and time.
- Parses, returning the first error, in this order:
  1. `verdict := model.ParsePlanVerdict(in.Verdict)` (error returned as is).
  2. Each `in.Laws[i]` through `model.ParseLaw` (the first error returned as is); `laws := model.CanonicalLaws(cited)`.
  3. `verdict == model.PlanFail && len(laws) == 0` → `model.ValidationError{Message: "a failing verdict cites at least one law the plan breaks"}`.
  4. `digest := model.ParsePlanDigest(in.Plan)` (error returned as is).
  5. `versions := TextVersions(issue, events, PlanField())`; no `text` in `versions` with `model.DigestPlan(text) == digest` → `PlanDigestNotFoundError{IssueID: issue.ID, Digest: digest}`.
- Reviewer: `Actor(in.CreatedBy)` (trimmed, `""` → `"unknown"`).
- Returns `model.PlanReview{IssueID: issue.ID, PlanDigest: digest, Verdict: verdict, Laws: laws, CreatedBy: reviewer}`.

**`PlanField() LongTextField`** — `internal/storage/plan_review.go`: the `plan` row of the editable-field table (`LongTextFields()`); panics `editable-field table has no long text row "plan"` if the static table lacks it.

**`TextVersions(issue model.Issue, events []model.IssueEvent, field LongTextField) []string`** — `internal/storage/plan_review.go`
- Every text the long text field is recorded holding, each once, numbered from 1 in the order the record first shows it: for each event in the given order, for each change to `field.Name`, its `From` then its `To`; then `field.Current(issue)`. The empty text is no version, and a text already listed is not listed again.
- A field never changed has one version, its current text (none when that is empty).
- The numbers follow the record's order, so a sync that merges in an edit older than ones already held renumbers the texts after it; a `model.PlanReview` therefore names its text by digest.

**`VersionNotFoundError{IssueID, Field string; Number, Held int}`** — `internal/storage/plan_review.go`
- A reference to version `Number` of a long text field past the `Held` versions the issue's record holds (`lit history --version <field>@<n>`, `printFieldVersion` in `internal/cli/output.go`).
- `Error()` renders ``fmt.Sprintf("%s has no %s@%d: its record holds %s of %s, numbered from 1; `lit show %s --field %s` prints the current text", e.IssueID, e.Field, e.Number, DescribeVersions(e.Held), e.Field, e.IssueID, e.Field)``.

**`PlanDigestNotFoundError{IssueID string; Digest model.PlanDigest}`** — `internal/storage/plan_review.go`
- A plan review naming a digest no text of the issue's plan history holds (`PlanReviewOf`).
- `Error()` renders ``fmt.Sprintf("%s has no plan text with digest %s; `lit show %s` prints the current plan beside its digest", e.IssueID, e.Digest, e.IssueID)``.
- The CLI maps it the way it maps `VersionNotFoundError`: exit 4 and reason `version_not_found` (`error_output.go`).
- Distinct from `NotFoundError`, whose remediation sends the caller to check the issue id: here the id resolved.

**`DescribeVersions(count int) string`** — `internal/storage/plan_review.go`: `"1 version"` when `count == 1`, else `fmt.Sprintf("%d versions", count)`.

---

### 1.6 Label plans (`internal/storage/issues.go`)

The label set is an issue field, written only through `Apply`; the contract has no label method (`internal/storage/issues.go`).

- `ChangePlan` — `PlanChange(current model.Issue) (Change, error)`; a `Change` is its own plan (`internal/storage/issues.go`).
- `AddLabel{Name, Actor}` — the issue's set with `Name` added, as a labels field edit by `Actor`; adding a held label restates the set, which records nothing (`internal/storage/issues.go`).
- `RemoveLabel{Name, Actor}` — the issue's set without `Name` (normalized first); a name the issue does not hold → `NotFoundError{Entity: "label", ID: "<issueID>/<name>"}` (`internal/storage/issues.go`).

---

### 1.7 `RelationStore` (`internal/storage/contract.go`)

Parentage gets its own two verbs rather than riding `AddRelation` because it is the one edge with an arity rule — at most one parent — and `SetParent` is where replacement happens as a single act (`internal/storage/contract.go`).

**`AddRelation(ctx, in AddRelationInput) (model.Relation, error)`** — `internal/storage/contract.go`

**`RemoveRelation(ctx, srcID, dstID string, relType model.RelationType) error`** — `internal/storage/contract.go`

**`ListRelationsForIssue(ctx, issueID string, types ...model.RelationType) ([]model.Relation, error)`** — `internal/storage/contract.go`
- Every edge incident to the issue in *either* direction, in `storage.RelationOrdering`, optionally narrowed to the named types (`internal/storage/contract.go`).

**`GetRelationsByIDs(ctx, ids []string) (map[string]IssueRelations, error)`** — `internal/storage/contract.go`
- The batch neighborhood read: one call for many issues, counterparts hydrated, avoiding `GetIssueDetail`'s per-issue comment and history cost (`internal/storage/contract.go`).

**`DependencyOrder(ctx) (DependencyOrder, error)`** — `internal/storage/contract.go`
- The blocked-by edges between live issues (listed in the `not_started` or `active` category, archived excluded) read in tree order: the one answer to which are rank inversions (`internal/storage/contract.go`).

**`ReadIssueGraph(ctx) (IssueGraph, error)`** — `internal/storage/contract.go`
- Reads the whole store once, every issue and every structural relation, as an `IssueGraph` (§1.7a) whose answers are the engine's own: `ListIssues` of everything, `GetRelationsByIDs`, `DependencyOrder` and `ParentByChild`. For a command that needs all of them over the whole queue (backlog, next, stores --counts) (`internal/storage/contract.go`).

**`ParentByChild(ctx) (map[model.ID]model.ID, error)`** — `internal/storage/contract.go`
- Maps every issue under a parent to that parent's id, archived and deleted issues included at either end; a parentless issue is absent. A child restored data gives two parents maps to the lower parent id, deleted or not (`internal/storage/contract.go`).

**`SetParent(ctx, in SetParentInput) (model.Relation, error)`** — `internal/storage/contract.go`
- Wires a child under a parent, replacing any existing parent in one act, returning the edge written. Both endpoints must exist and an issue may not be its own parent (`internal/storage/contract.go`).

**`ClearParent(ctx, childID string) error`** — `internal/storage/contract.go`
- Clearing a container that has no parent is `RelationAbsentError`, a `model.StateRequestError` whose `Satisfied()` is true, not a silent success (`internal/storage/errors.go`).
- Only a container can be detached: clearing a leaf is refused with `storage.RejectDetachingALeaf` (`internal/storage/containment.go`), the same rule `RemoveRelation` applies through `storage.RejectDetachingParentEdge` to a leaf's last parent-child edge; `AddRelation`/`SetParent` refuse a parent that is not a container with `storage.RejectParentThatIsNotAContainer`, and `CreateIssue` refuses a leaf with no parent with `storage.RejectLeafWithoutParent` (`internal/storage/containment.go`).

---

### 1.7a Issue graph (`internal/storage/issue_graph.go`)

- `StoredIssue{Issue model.Issue; Status model.StatusView}` — one issue as its engine stores it, no lifecycle and no inherited labels yet, beside the status its row records.
- `StructuralRelationTypes() []model.RelationType` — a fresh `[]model.RelationType{model.RelBlockedBy, model.RelParentChild}` on each call: the edges an issue's relations are read from; `related-to` is not among them. Read by the SQL engine's `relationsByEndpoint` and `ReadIssueGraph`, the memory engine's `bucketRelations`, and `NewIssueGraph`.
- `VisibleUnder(parent, child model.Retention) bool` — `model.Frozen(parent) || !model.Frozen(child)`: whether a child counts toward its container's derived state. A live container shows only live children; a container itself out of the flow keeps its whole child set. Applied by `ContainerStates`.
- `Frames(rel model.Relation, parent model.Retention) bool` — `rel.Type == model.RelParentChild` and the parent is not `model.Deleted`: whether the edge places its child in its parent's frame.
- `ParentsByChild(relations []model.Relation) map[model.ID]model.ID` — each `RelParentChild` child mapped to its parent, keeping the lower parent id when a child has two, whatever either parent's retention.
- `ParentsOf(parents map[model.ID]model.ID, typeOf func(model.ID) (model.IssueType, bool)) func(model.ID) (Parent, bool)` — the parent `EpicsAbove` (`internal/storage/inherited.go`) climbs to from a child: `parents[child]` as `Parent{ID, Container}`, `Container` when `typeOf` reports a stored container. A child with no parent, or a parent no issue is stored for, ends the climb. The SQL engine's `epicChains`, the memory engine's `climbParents` and `NewIssueGraph` climb through it.
- `StateRow{ID model.ID; IssueType model.IssueType; Status model.StatusView; Retention model.Retention}` — what a container's state reads of one child.
- `ContainerStates(rows []StateRow, childrenOf func(containers []model.ID) (map[model.ID][]StateRow, error), set model.StatusSet) (map[model.ID][]model.State, error)` — for each container among `rows`, the states its state derives from. It descends one level at a time (`statesBelow`), asking `childrenOf` for the children of every container on the level at once (a `childrenOf` error is returned). Per container, each child `VisibleUnder` it counts, in the order `childrenOf` gives; each container is reached with the chain of containers it was reached through (`descended{row, chain}`, `chain{id; up}`), and a child already on that chain returns `ParentCycleError{Cycle: chain.loopTo(child.ID)}` — the loop from the container nearest the child up to the child. A container child joins the next level once however many parents reach it. Each child's state is `model.StateOf(child.IssueType, child.Status, grandchildren, set)`, its error returned.
- `Hydrate(row StoredIssue, states []model.State, parentOf func(model.ID) (Parent, bool), labelsOf func(model.ID) []model.Text, set model.StatusSet) (model.Issue, error)` — `EpicsAbove(row.Issue.ID, parentOf)` (error returned), `row.Issue.Inherited = model.InheritedLabels(epics, labelsOf)`, then `model.HydrateRow(row.Issue, row.Status, states, set)`. The memory engine and the graph hydrate each issue through it.
- `BucketRelations(focalID model.ID, relations []model.Relation, issuesByID map[model.ID]model.Issue) IssueRelations` — the one edge → bucket mapping, for both engines and the graph. Each end of an edge is read on its own, so an edge from an issue to itself lands in both of its slices:

  | Condition | Bucket | Counterpart |
  |---|---|---|
  | `Type == RelBlockedBy && SrcID == focalID` | `BlockedBy` | `DstID` |
  | `Type == RelBlockedBy && DstID == focalID` | `Blocks` | `SrcID` |
  | `Type == RelParentChild && SrcID == focalID` | `Parent = ReadParent(Parent, counterpart)` — of two parent edges the lower parent id (`internal/storage/containment.go`) | `DstID` |
  | `Type == RelParentChild && DstID == focalID` | `Children` | `SrcID` |
  | any other type (e.g. `RelRelatedTo`) | skipped | — |

  A counterpart absent from `issuesByID` is not in the result. `Children`, `BlockedBy`, `Blocks` start as non-nil empty slices; `Children` is sorted by `SortSiblings`, and `BlockedBy`/`Blocks` are left for the caller to sort in tree order.
- `BlockedByEdges(relations []model.Relation) []DependencyEdge` — every `RelBlockedBy` relation as `DependencyEdge{Dependent: SrcID, Dependency: DstID}`, sorted by dependent then dependency.
- `LiveDependencies(edges []DependencyEdge, live map[model.ID]struct{}) []DependencyEdge` — the edges whose dependent and dependency are both in `live`, deduped, in input order. Every dependency order (both engines and the graph), the SQL engine's rank repair and doctor's rank checks keep their edges through it.
- `IssueGraph` — an interface (`Issues`, `IssueCount`, `Live`, `GetRelationsByIDs`, `DependencyOrder`, `ParentByChild`, and the unexported `read()` that seals it) implemented only by the unexported `*issueGraph` `NewIssueGraph` returns, so a graph exists only as a read of a store.
- `AncestryReport func(framingEdges int, shape AncestryShape)` — receives what building a graph's tree order read and met.
- `NewIssueGraph(rows []StoredIssue, relations []model.Relation, set model.StatusSet, report AncestryReport) (IssueGraph, error)`:
  1. Sorts `rows` by id, so which of two loops is refused is fixed.
  2. Keeps the relations whose type is in `StructuralRelationTypes()`, sorted by `RelationOrdering`.
  3. Per kept relation: indexed as incident to `SrcID` and (when different) `DstID`; a `RelParentChild` edge whose parent is a stored row contributes a `ParentLink{ChildID, ParentID, ParentRank: parent.Issue.Rank}` when `Frames` holds, and its child (when stored) to the parent's child list.
  4. `NewRankAncestry(links)`, then `report(len(links), ancestry.Shape())` — before any row is hydrated.
  5. Each child list sorted by `Rank`, then `ID`; one `ContainerStates` call over every row's `StateRow` with those lists as `childrenOf`.
  6. Each row hydrated by `Hydrate(row, states[id], ParentsOf(ParentsByChild(structural), typeOf), labelsOf, set)`, `labelsOf` the epic's own stored labels. Any error (`ParentCycleError` included) is returned.
  7. The issues sorted stably by `IssueOrdering(nil, ancestry, set)` (tree order); the live ids are the issues whose `issue.InPlay()` holds (`model.InPlay`: neither archived nor deleted, and not `finished`), in tree order; `dependencies` is `LiveDependencies(BlockedByEdges(structural), live)`.
- Methods of the graph:
  - `Issues() []model.Issue` — every issue, archived and deleted included, in tree order; a clone. `IssueCount() int` — how many.
  - `Live() []IssueRelations` — the live issues in tree order, each with its relations.
  - `GetRelationsByIDs(ctx, ids) (map[model.ID]IssueRelations, error)` — each held id's relations; an id the graph holds no issue for is absent; never errors.
  - Each id's relations are `BucketRelations(id, incident[id], byID)` with `.Issue` set, `BlockedBy` and `Blocks` sorted by `ancestry.Sort`.
  - `DependencyOrder(ctx) (DependencyOrder, error)` — `NewDependencyOrder(ancestry, dependencies)`; never errors.
  - `ParentByChild() map[model.ID]model.ID` — a clone of the parents map.
- Pinned by the conformance case `the_graph_answers_as_the_engine_does` (§3.3), and in `internal/storage/issue_graph_test.go` by `TestAContainerCountsOnlyTheChildrenVisibleUnderIt` (the four live/archived epic × child pairs: only a live epic with an archived child reads `not_started`) and `TestTheGraphRefusesAParentLoopByName` (a two-epic loop → `ParentCycleError` naming both, with the report heard first: 2 framing edges, both epics on a loop).

---

### 1.8 `Ranker` (`internal/storage/contract.go`)

- The vocabulary is relative intents only — never stored positions — because "above Y" survives everyone else reordering around it (`internal/storage/contract.go`).
- The two anchored verbs return `RankMove` because rank frames are nested: an intent naming two issues in different epics is honored against the containing ancestors that are comparable, and the substitution is returned so the caller can surface it (`internal/storage/contract.go`).

- `RankAbove(ctx, issueID, targetID string) (RankMove, error)` — `internal/storage/contract.go`
- `RankBelow(ctx, issueID, targetID string) (RankMove, error)` — `internal/storage/contract.go`
- `RankToTop(ctx, issueID string) error` — `internal/storage/contract.go`
- `RankToBottom(ctx, issueID string) error` — `internal/storage/contract.go`
- `RankSet(ctx, ids []string) ([]RankSetResolution, error)` — imposes a total order on the named issues at once, returning which representative each name resolved to (`internal/storage/contract.go`)

**`RankMove`** — `internal/storage/rank.go`
- `MovedID string` — the issue actually re-ranked after frame resolution.
- `AnchorID string` — the issue it was re-ranked relative to.
- For frame-mates these are the inputs unchanged; cross-frame, one or both are containing ancestors (`internal/storage/rank.go`).

**`ParentLink`** — `internal/storage/rank.go`
- `ChildID`, `ParentID`, `ParentRank string` — one parent-child edge whose parent is not deleted, with the key that parent holds.

**`RankAncestry`** — `struct{ places map[string][]rankPlace; conflicts []ParentConflict }`, `internal/storage/rank.go`
- For each issue a container frames, the place (`rankPlace{rank, id}`) of each of its containers, outermost first; an issue absent from `places` is top level.
- `NewRankAncestry(links []ParentLink) RankAncestry` — never fails and never refuses. A child named by more than one link is placed under the lowest `ParentID` and recorded as a `ParentConflict{ChildID, Parents}` (parents lowest id first); a chain that returns to an issue already walked ends where it would repeat.
- `Conflicts() []ParentConflict` — by child id; `Store.Doctor` appends each `Finding()`, `"%s has %d parents (%s); it lists under %s, the lowest id, until one remains — run 'lit parent set --child %s --parent <the epic it belongs under>', which replaces every parent it holds with that one"`, as an error.
- `Compare(x, y model.Issue) int` — walks each issue's path (its containers' places, then its own `{Rank, ID}`) step by step, comparing key then id at every step; the path that runs out first sorts first: tree order. A container's path is a prefix of its descendants', so it sorts before them and its subtree sorts together, even across a key two frame-mates share. Two distinct issues never compare equal. Both engines bind the `rank` sort key to it.
- `Sort(issues []model.Issue)` — `slices.SortFunc` by `Compare`; both engines' relation groups (`Children`, `BlockedBy`, `Blocks`, related) sort with it.
- `Representatives(x, y string) (xRep, yRep string, ok bool)` — `FrameRepresentatives` over the two issues' chains (each id, then its containers innermost first): each issue itself when they share a frame, else its container directly under the deepest container holding both, or its root. `ok` is false when `x == y` or `FrameRepresentatives` refuses (one issue contains the other).

**`FrameRepresentatives(chains [][]string) ([]string, Frame, error)`** — `internal/storage/rank.go`; both engines' rank verbs and `RankAncestry.Representatives` resolve through it.
- Each chain is an issue then its containers, root last.
- If any chain's head appears at depth > 0 in another chain, returns `FrameContainmentError{ContainerID: chain[0], ContainedID: chains[j][0]}`.
- Finds the lowest common ancestor as the first element of chain 0 present in all others (common ancestors form a shared suffix of every chain).
- With no common ancestor, each chain's representative is its **root**, and the frame is `TopLevel`.
- Otherwise the representative is the element **one level below** the LCA in that chain, and the frame is the LCA.

**`DependencyEdge`** — `struct{ Dependent, Dependency string }`, `internal/storage/dependency_order.go`: one blocked-by relation as a precedence constraint (`Dependent` = src, ranked below; `Dependency` = dst, ranked above).

**`DependencyOrder`** — `internal/storage/dependency_order.go`; tree order's reading of the blocked-by edges between live issues.
- `NewDependencyOrder(ancestry RankAncestry, edges []DependencyEdge) DependencyOrder` — lifts each edge onto `ancestry.Representatives(Dependent, Dependency)`, drops it when `ok` is false, and dedupes the lifted edges. The strongly connected sets of more than one node among the lifted edges (Tarjan) are the groups: frame-mates whose issues wait on one another both ways, which no order of them satisfies. A group is an **interleaved group** unless a raw edge whose two ends lie in one strongly connected set of the raw edges lifts inside it — a loop of the issues' own edges running through it.
- `Inverted(dependent, dependency model.Issue) bool` — the raw edge `{dependent.ID, dependency.ID}` is one of `edges`, `Representatives` is ok, the two representatives are not in one group, and `ancestry.Compare(dependency, dependent) > 0`. The queue's `RankInversion` annotation and `Store.Doctor`'s `rank_inversions` count (through `invertedEdges`) both read it.
- `Constraints() []DependencyEdge` — the lifted edges, deduped, in input order, less those inside a group; acyclic. `FixRankInversions` sorts by them.
- `Interleaved() [][]string` — each group's members sorted by id, groups by first member.

**`RankSetResolution`** — `internal/storage/rank.go`
- `NamedID string` (json `named_id`), `RankedID string` (json `ranked_id`). Equal for frame-mates; when they differ the caller must surface the substitution (`internal/storage/rank.go`).

---

### 1.9 `BulkWriter` (`internal/storage/contract.go`)

Interface-wide failure contract: **a batch lands whole or not at all**. A refusal at any write leaves the store as it found it — no create left behind as a deleted issue, no update, edge or rank key kept — and so does a process killed partway; a reader beside a batch sees none of it until all of it lands. A batch that did not land returns the zero result beside its error, and observers hear a batch's changes only once it has landed (`internal/storage/contract.go`).

- `BulkApply(ctx, prefix, actor string, specs []BulkIssueSpec) (BulkApplyResult, error)` — mixed create/update batch, resolving intra-batch references by `LocalID` (`internal/storage/contract.go`)
- `ImportTree(ctx, prefix string, specs []ImportTreeSpec) (ImportTreeResult, error)` — creates a whole issue tree, returning local-ID → real-ID mapping (`internal/storage/contract.go`)

---

### 1.10 `Exporter` (`internal/storage/contract.go`)

- `Export(ctx) (model.Export, error)` — serializes the store's entire contents as one value (`internal/storage/contract.go`).
- It is core rather than a capability because it is the differential oracle surface: the one full-state read two engines both serve (`internal/storage/contract.go`).

---

### 1.11 `Attributor` (`internal/storage/contract.go`)

- `AttributeTo(streamToken string)` — names the checkout whose work the engine is about to record (`internal/storage/contract.go`).
- Attribution is the store's, not each mutation's: an engine stamps it at its single event-insertion point (`internal/storage/contract.go`).
- An empty token leaves the engine **unattributed** rather than half-attributed — the contract for a read-mode open of a checkout that has never mutated, and why the method takes no presence flag (`internal/storage/contract.go`).

---

### 1.12 Error taxonomy (`internal/storage/errors.go`)

**`NotFoundError{Entity, ID string}`** — `internal/storage/errors.go`
- `Error()` renders `fmt.Sprintf("%s %q not found", e.Entity, e.ID)` (`internal/storage/errors.go`).
- Every engine returns it — wrapped or bare, matched with `errors.As` — for a read or mutation against an id that no issue, comment, or relation holds (`internal/storage/errors.go`).
- Callers dispatch on it; the CLI maps it to its own exit code (`internal/storage/errors.go`).

**`RelationExistsError{SrcID, DstID string; Type model.RelationType}`** — `internal/storage/errors.go`
- `Error()` renders `fmt.Sprintf("relation src=%s dst=%s type=%s already exists, so there is nothing to add", e.SrcID, e.DstID, e.Type)` (`internal/storage/errors.go`).
- Every engine returns it from `AddRelation` and `SetParent` for an edge of any type the graph already holds — for `parent-child`, as the child's only parent — naming the canonical endpoints, before any rule that judges a write; pinned by conformance cases `relations_roundtrip` and `blocks_never_orders_two_leaves_of_one_epic` (`internal/storage/conformance/conformance.go`).
- It is a `model.StateRequestError` whose `Satisfied()` is always true, so the CLI answers it with exit 6 and reason `state_already_holds`, never a retry (`internal/storage/errors.go`).

**`model.ValidationError{Message string}`** — `internal/model/validation.go`
- `Error()` returns `Message` verbatim (`internal/model/validation.go`).
- Returned when a domain constraint (field value, type, range) is violated. It lives in `internal/model`, below both the storage contract and the CLI, so the rules in `internal/model` and `internal/issueid` raise it directly (`internal/model/validation.go`).

**`UnsupportedError{Capability, Engine string}`** — `internal/storage/capabilities.go`
- `Error()` renders `fmt.Sprintf("%s engine does not offer the %s capability", e.Engine, e.Capability)` (`internal/storage/capabilities.go`).
- `Capability` is the capability's name as `Capability.Name()` reports it; `Engine` names the concrete engine asked (`internal/storage/capabilities.go`).

**`VersionNotFoundError{IssueID, Field string; Number, Held int}`** — `internal/storage/plan_review.go`: see §1.5a.

Other error surfaces in the contract package: `ParseSortSpecs` returns `ValidationError` for an unrecognized direction (`internal/storage/sort.go`); `ParseBulkSpecs` returns `fmt.Errorf("bulk: parse spec: %w", err)` (`internal/storage/bulk.go` → `internal/storage/specs.go`); `ParseImportTreeSpecs` returns `fmt.Errorf("import: parse spec: %w", err)` (`internal/storage/specs.go`) and `errors.New("import: unexpected trailing data after spec array")` (`internal/storage/specs.go`).

---

### 1.13 Input/option structs

#### `RankPlacement` (`internal/storage/issues.go`)
- `RankBottom RankPlacement = iota` — sorts after all existing items; **the zero value and the default** (`internal/storage/issues.go`).
- `RankTop` — sorts before every item in the frame it is filed into (`internal/storage/issues.go`).
- The zero value being bottom is the whole enforcement mechanism for "one default across every creation surface" (`internal/storage/issues.go`).
- Rationale that bottom-of-order is bottom-of-frame: a child's rank is only compared against siblings', tree order comparing the containers' keys first (`internal/storage/issues.go`).

#### `CreateIssueInput` (`internal/storage/issues.go`)
| Field | Type | Effect |
|---|---|---|
| `Title` | `string` | `internal/storage/issues.go` |
| `Description` | `string` | `internal/storage/issues.go` |
| `Prompt` | `string` | `internal/storage/issues.go` |
| `Plan` | `string` | `internal/storage/issues.go` |
| `IssueType` | `model.IssueType` | Already-parsed vocabulary, never a raw flag string; trust boundaries route through `model.ParseIssueType`. Zero value means "unspecified" and defaults to task (`internal/storage/issues.go`) |
| `Topic` | `string` | `internal/storage/issues.go` |
| `ParentID` | `string` | The epic the issue lives inside; required for every type but a container, and must name a container (`internal/storage/containment.go`) — `internal/storage/issues.go` |
| `Priority` | `model.Priority` | Already-parsed domain vocabulary; trust boundaries route through `model.ParsePriority` or `model.CanonicalPriority` (`internal/storage/issues.go`) |
| `Assignee` | `string` | `internal/storage/issues.go` |
| `Lane` | `string` | `internal/storage/issues.go` |
| `Labels` | `[]string` | `internal/storage/issues.go` |
| `Placement` | `RankPlacement` | Zero value (`RankBottom`) appends, so an authored batch keeps its order for free (`internal/storage/issues.go`) |
| `Prefix` | `string` | Workspace's cosmetic ID prefix (e.g. `"links"` → `links-foo-abc1`), sourced from workspace config at the call site; not persisted as derived state (`internal/storage/issues.go`) |

#### `UpdateIssueInput` (`internal/storage/issues.go`)
The field-axis patch. Only columns the field axis owns are representable, so a status write through the field path is unconstructible (`internal/storage/issues.go`).

| Field | Type | Semantics |
|---|---|---|
| `Title` | `*string` | nil = leave unchanged (`internal/storage/issues.go`) |
| `Description` | `*string` | `internal/storage/issues.go` |
| `Prompt` | `*string` | `internal/storage/issues.go` |
| `Plan` | `*string` | `internal/storage/issues.go` |
| `IssueType` | `*model.IssueType` | `internal/storage/issues.go` |
| `Priority` | `*model.Priority` | `internal/storage/issues.go` |
| `Assignee` | `*string` | `internal/storage/issues.go` |
| `Lane` | `*string` | `internal/storage/issues.go` |
| `Labels` | `*[]string` | `internal/storage/issues.go` |
| `Reason` | `string` | Optional free text recorded on the field-change event (`internal/storage/issues.go`) |

- `IsEmpty()` is true iff no row of `issueFields` states its field, i.e. every pointer field is nil; `Reason` is not a field and does not count (`internal/storage/fields.go`).

#### `Change` (`internal/storage/issues.go`)
| Field | Type | Semantics |
|---|---|---|
| `Action` | `model.Action` | nil = no transition. Which axis it drives (status machine vs retention) is the sum's own structure — the `StatusAction`/`RetentionAction` partition — never a caller-side mode (`internal/storage/issues.go`) |
| `Fields` | `UpdateIssueInput` | empty = no field mutations (`internal/storage/issues.go`) |
| `Actor` | `string` | THE actor for the whole change — one call, one author, recorded on both events it may produce (`internal/storage/issues.go`) |
| `Reason` | `string` | Belongs to the **transition** event; `Fields.Reason` belongs to the **field-change** event. A combined change records two events whose reasons are independently set (`internal/storage/issues.go`) |

- `IsEmpty()` is true iff `Action == nil && Fields.IsEmpty()` (`internal/storage/issues.go`).

#### `PurgeInput` / `PurgeResult` (`internal/storage/issues.go`)
- `PurgeInput{IssueID string; Actor string}` — the issue to purge and who is purging it.
- `PurgeResult{Purge model.Purge; Comments, PlanReviews, Labels, Relations, Events int}` — the record the purge left and how many of the issue's comments, plan reviews, labels, relations, and events went with it, so a caller can report what was removed without reading first.
- `(PurgeResult).EventRecord() map[string]int` — the purge as event counts: `purge.comments` = `Comments`, `purge.plan_reviews` = `PlanReviews`, `purge.labels` = `Labels`, `purge.edges` = `Relations`, `purge.events` = `Events`; `lit purge` records it through `telemetry.Record` (`internal/cli/purge.go`).

#### `SortSpec` (`internal/storage/issues.go`)
- `Field string`, `Desc bool`.

#### `sortKeys(ancestry RankAncestry, set model.StatusSet)` — the closed set (`internal/storage/ordering.go`)
Exactly ten keys, each with its comparison. One table in the contract package; both engines order through it by calling `IssueOrdering` with their rank ancestry and the status set in force, and neither orders a listing in SQL. Every comparison reads a hydrated `model.Issue` or the ancestry (`internal/storage/ordering.go`).
| Key | Comparison |
|---|---|
| `id` | `strings.Compare(a.ID, b.ID)` |
| `title` | `strings.Compare(a.Title, b.Title)` |
| `status` | `compareStatus(set, a, b)`: the **DERIVED** category in the order work moves through them (not started, active, finished), then `set.Order(StatusName())` — the set's declared order, an epic (no status) first within its category |
| `priority` | `cmp.Compare(a.Priority, b.Priority)` |
| `rank` | `ancestry.Compare` — tree order (`storage.RankAncestry.Compare`, `internal/storage/rank.go`) |
| `type` | `strings.Compare(string(a.IssueType), string(b.IssueType))` |
| `topic` | `strings.Compare(a.Topic, b.Topic)` |
| `assignee` | `strings.Compare(a.Assignee, b.Assignee)` |
| `created_at` | `a.CreatedAt.Compare(b.CreatedAt)` |
| `updated_at` | `a.UpdatedAt.Compare(b.UpdatedAt)` |
- `"status"` orders the DERIVED category — the reading a category criterion of the status FILTER takes — so one listing means one thing by the word. A container holds no stored status; it sorts among the leaves by the category its children give it. There is no stored-status comparator (`internal/storage/ordering.go`).

#### `ListIssuesFilter` (`internal/storage/issues.go`)
Rule for the whole struct: **every slice is an OR within itself and an AND against the other criteria**; every zero value means "do not constrain on this axis" (`internal/storage/issues.go`).

| Field | Type | Effect |
|---|---|---|
| `Statuses` | `[]StatusCriterion` | each a category or a status name (`internal/storage/status_criteria.go`) |
| `Resolutions` | `[]model.Resolution` | `internal/storage/issues.go` |
| `IssueTypes` | `[]model.IssueType` | include-list (`internal/storage/issues.go`) |
| `ExcludeIssueTypes` | `[]model.IssueType` | exclude-list (`internal/storage/issues.go`) |
| `Assignees` | `[]string` | `internal/storage/issues.go` |
| `SearchTerms` | `[]string` | `internal/storage/issues.go` |
| `IDs` | `[]string` | `internal/storage/issues.go` |
| `ParentIDs` | `[]string` | direct children of the named issues, read off the parent-child edge, never the id prefix; the one axis whose criteria must exist: an id naming no issue makes `ListIssues` return `NotFoundError` (`internal/storage/issues.go`) |
| `HasComments` | `*bool` | nil = unconstrained (`internal/storage/issues.go`) |
| `LabelsAll` | `[]string` | `internal/storage/issues.go` |
| `UpdatedAfter` | `*time.Time` | `internal/storage/issues.go` |
| `UpdatedBefore` | `*time.Time` | `internal/storage/issues.go` |
| `IncludeArchived` | `bool` | one of the two axes whose default is a filter rather than an absence (`internal/storage/issues.go`) |
| `IncludeDeleted` | `bool` | ditto (`internal/storage/issues.go`) |
| `SortBy` | `[]SortSpec` | `internal/storage/issues.go` |
| `Limit` | `int` | `internal/storage/issues.go` |

#### `StatusCriterion` (`internal/storage/status_criteria.go`)
One term of a status filter, a sealed value holding either a category or a status name.
- `CategoryCriterion(c)` / `CategoryCriteria(cs...)` — match every ticket **and epic** whose derived `Category()` is `c`.
- `ParseStatusCriteria(inputs ...string)` — the one splitter the `--status` flag and the query grammar's `status:` term share: each input comma-split, each term trimmed, then a category token (`model.ParseCategory`) or else a status name (`model.ParseStatusName`, whose refusal propagates — an empty term included). No inputs → no criteria.
- A name criterion matches a non-container whose `StatusName()` is that name; an epic holds no status, so a name never matches one.
- `String()` — the criterion as spelled.
- `CheckStatusCriteria(set, criteria)` — a name criterion `set` does not define → `model.UnknownStatusError{Name, Set}`; both engines run it at the top of a listing (`internal/storage/memory/list.go`, `internal/store/store.go`), so a filter on a status nothing can be in is a refusal, never an empty answer.
- `CheckUnfinishedCriteria(set, criteria)` — `CheckStatusCriteria`, then a criterion only a finished ticket meets under `set` (the finished category, or a status `set` puts there) → `%s matches only finished tickets, and this lists unfinished work: name not_started, active, or a status in one`; the backlog and next run it on their `--status`.
- `StatusesInForce(ctx, st ConfigStore)` (`internal/storage/config_apply.go`) — the status set `st`'s config in force puts in force, by `ConfigInForce.Statuses`, the one derivation; a reader holding no config reads them here, and an apply derives them from the config it holds (`PlanApply`).
- `PlanApply(held, heads, in, leavesUnder) (ApplyPlan, error)` (`internal/storage/config_apply.go`) — the apply `ConfigApplyOf(held, heads, in)` decides, then `SettleOnto` over the issues `leavesUnder(held.Statuses())` returns, sorted by id, from `held.Statuses()` to `model.StatusesOf(in.Content.Content())`; any refusal fails the plan. `ApplyPlan{Apply, Settles}`. Both engines plan an apply here.

#### `SettleOnto` (`internal/storage/settle.go`)
- `SettleOnto(leaves, prior, next) ([]model.Settle, error)` — a rename `next` declares across categories against `prior` is refused (`next.CheckRenamesOver(prior)`). For every non-container leaf, `leaf.Carried(next.Carry, next)`: the leaf keeps its category and close fields, and keeps its status if `next` holds it in that category, takes the status `next` renames it to, or enters `next`'s first status of its category. A leaf whose status `next` declares renamed to a status its carry does not reach — a rename into another category than the leaf's — is refused, one joined error naming each: ``statuses.renamed_from.%s: %s stands in %q, which reads %s, and %q is %s; a rename keeps a ticket's category, and only a verb (start, done, close, open) moves a ticket across one``; only a status `prior` does not define reaches it, since `CheckRenamesOver` refuses the rest. Pinned by `TestAnUndefinedStatusReadsInItsRowsCategoryUntilAnApplyCarriesIt` (`internal/store/statuses_test.go`). Each leaf whose status name moved is one `model.Settle{Before, After}` (`internal/model/status_path.go`); the order of `leaves` is kept. Each engine records a settle's changes as `StatusChanges(settle.Before, settle.After)` (`internal/storage/changes.go`) and reports it as `settle.Record()`, `model.StatusSettle{IssueID, From, To}`.
- `ConfigApplySettleReason(apply)` — `"config apply " + apply.Raw() + " carried the ticket onto the statuses it puts in force"`, the reason of the settle event an apply writes.

#### Edge inputs (`internal/storage/edges.go`)
- `AddCommentInput{IssueID, Body, CreatedBy string}` — `internal/storage/edges.go`
- `AddRelationInput{SrcID, DstID string; Type model.RelationType; CreatedBy string}` — `internal/storage/edges.go`
- `SetParentInput{ChildID, ParentID, CreatedBy string}` — `internal/storage/edges.go`

#### `IssueRelations` (`internal/storage/edges.go`)
- `Issue model.Issue`, `Parent *model.Issue`, `Children []model.Issue`, `BlockedBy []model.Issue`, `Blocks []model.Issue`.
- Lightweight per-issue shape WITHOUT the comment/event/related payload `GetIssueDetail` loads (`internal/storage/edges.go`).
- **Direction convention is contract**: a blocked-by edge reads "src blocked-by dst" (`src=dependent`, `dst=dependency`), so `BlockedBy` (the edges out) and `Blocks` (the edges in) are the two readings of one edge set. Two engines bucketing differently would disagree about which work is ready (`internal/storage/edges.go`).

---

### 1.14 Bulk / import spec types (`internal/storage/bulk.go`)

#### `BulkIssueSpec` (`internal/storage/bulk.go`)
`ID` is the selector: present → the doc is an **update patch** of only the fields it sets; absent → the doc **creates** an issue and behaves like `ImportTreeSpec`'s flat form (`internal/storage/bulk.go`). Pointer fields are exactly the update-patch fields: nil = leave unchanged, set = write this value (`internal/storage/bulk.go`). The struct tags are contract, not engine detail (`internal/storage/bulk.go`).

| Field | Type | YAML tag |
|---|---|---|
| `LocalID` | `string` | `local_id,omitempty` |
| `ID` | `string` | `id,omitempty` |
| `Title` | `*string` | `title,omitempty` |
| `Description` | `*string` | `description,omitempty` |
| `Prompt` | `*string` | `prompt,omitempty` |
| `Plan` | `*string` | `plan,omitempty` |
| `IssueType` | `*string` | `type,omitempty` |
| `Topic` | `*string` | `topic,omitempty` |
| `Priority` | `*int` | `priority,omitempty` |
| `Assignee` | `*string` | `assignee,omitempty` |
| `Labels` | `*[]string` | `labels,omitempty` |
| `Lane` | `*string` | `lane,omitempty` |
| `Parent` | `*string` | `parent,omitempty`; on an update, `""` clears the parent |
| `BlockedBy` | `*[]string` | `blocked_by,omitempty`; on an update, the issue's whole blocked-by set, and `[]` empties it |
| `Reason` | `string` | `reason,omitempty`; applies only to updates — there is no prior state to annotate a create against (`internal/storage/bulk.go`) |

#### `BulkApplyResult` (`internal/storage/bulk.go`)
- `Created []IDMapping` — each create document's own reference (its `LocalID` if set, otherwise its new real ID) paired with the real ID it was created under, in creation order, so every create is nameable even when the file gave no `LocalID` (`internal/storage/bulk.go`).
- `Reparented []string` — the update documents' issues whose parent the file changed, in file order (`internal/storage/bulk.go`).
- `ParentHeld []string` — the update documents' issues whose parent already was the one the file states, in file order (`internal/storage/bulk.go`).
- `BlockedBySet`, `BlockedByHeld []string` — the same two accounts of the update documents' `blocked_by` sets: changed, and already exactly as stated (`internal/storage/bulk.go`).
- `EdgesAdded`, `EdgesRemoved int` — every edge the file's edge step wrote, a create's `blocked_by` included (`internal/storage/bulk.go`).
- `RecordEdges(step EdgeStep)` fills the four edge-set fields and the two counts from the step, the update documents' sets only, by relation type (`internal/storage/bulk.go`).
- `Updated []string` — real IDs of every updated issue, in the order applied (`internal/storage/bulk.go`).
- `Ranked RankSetResult` — the `RankSet` the file's `rank: top` documents made, in file order; no resolutions when the file states no rank (`internal/storage/bulk.go`).

#### `ImportTreeSpec` (`internal/storage/bulk.go`)
JSON tags: `local_id`, `title`, `description,omitempty`, `prompt,omitempty`, `plan,omitempty`, `type`, `topic`, `priority`, `assignee,omitempty`, `labels,omitempty`, `parent,omitempty`, `blocked_by,omitempty`. `LocalID` is opaque — used inside the spec to wire `Parent` and `BlockedBy`, replaced with the generated lit issue ID at import time (`internal/storage/bulk.go`).

#### `ImportTreeResult` (`internal/storage/bulk.go`)
- `Created []IDMapping` — each record's `LocalID` paired with the real issue ID it was created under, in creation order.

---

### 1.15 Authored-file parsers (`internal/storage/specs.go`)

They live beside the specs rather than in an engine because the schema is the contract's; every engine reads the same authored file the same way (`internal/storage/specs.go`).

**`ParseBulkSpecs(data []byte) ([]BulkIssueSpec, error)`** — `internal/storage/specs.go`
- YAML decoder with `KnownFields(true)`: any field the schema does not name is rejected (`internal/storage/specs.go`).
- Loops decoding documents until `io.EOF`; **multi-document YAML** (`---`-separated) yields one spec per document (`internal/storage/specs.go`).
- Any non-EOF decode error → `fmt.Errorf("bulk: parse spec: %w", err)` (`internal/storage/specs.go`).
- Test: an unknown field `children` produces an error naming `"children"` (`internal/storage/specs_test.go`).
- Test: two `---`-separated documents produce 2 specs (`internal/storage/specs_test.go`).

**`ParseImportTreeSpecs(data []byte) ([]ImportTreeSpec, error)`** — `internal/storage/specs.go`
- JSON decoder with `DisallowUnknownFields()` (`internal/storage/specs.go`).
- Decodes exactly one array; decode error → `fmt.Errorf("import: parse spec: %w", err)` (`internal/storage/specs.go`).
- Trailing data after the array (`dec.More()`) → `errors.New("import: unexpected trailing data after spec array")` (`internal/storage/specs.go`).
- Test: a nested `children` array is rejected by name (`internal/storage/specs_test.go`).
- Test: two concatenated arrays produce a "trailing data" error (`internal/storage/specs_test.go`).

---

### 1.16 `ParseSortSpecs` (`internal/storage/sort.go`)

- Input: comma-separated sort expression, e.g. `"rank:asc,updated_at:desc"` (`internal/storage/sort.go`).
- Splits on `,`; each part is trimmed; empty parts are skipped (`internal/storage/sort.go`).
- A bare field (`"rank"`) defaults to ascending (`internal/storage/sort.go`).
- With a `:`, the value is split into at most 2 chunks; field is trimmed; direction is lowercased and trimmed (`internal/storage/sort.go`).
- `"asc"` → `Desc=false`; `"desc"` → `Desc=true`; anything else → `ValidationError{Message: fmt.Sprintf("unsupported sort direction %q", direction)}` (`internal/storage/sort.go`).
- Empty and whitespace-only expressions yield `nil, nil` (`internal/storage/sort.go`).
- It is THE parser from sort expression to `[]SortSpec`; both the `--sort` flag and the `--query sort:` token route through it (`internal/storage/sort.go`).
- Note: the field name is **not** validated against the sort keys here — that rejection happens in `IssueOrdering`, which each engine calls (`internal/storage/sort.go`; cf. `internal/storage/ordering.go`).

---

### 1.17 Capabilities system (`internal/storage/capabilities.go`)

**Granularity rule**: two operations share a capability only when no engine could plausibly offer one without the other (`internal/storage/capabilities.go`).
**Absence rule**: absence is answered, never guessed or faked — a caller asks with `Of`, which returns the interface or an `UnsupportedError` (`internal/storage/capabilities.go`).

#### `Capability` interface (`internal/storage/capabilities.go`)
- `Name() string` — stable identifier used in messages and listings (`internal/storage/capabilities.go`).
- `OfferedBy(engine Store) bool` — the enumeration question (`internal/storage/capabilities.go`).
- `unexported()` — seals the interface to this package (`internal/storage/capabilities.go`); type is closed so only this package can mint a capability (`internal/storage/capabilities.go`).

#### `capability[C any]{name string}` (`internal/storage/capabilities.go`)
- `Name()` returns `c.name` (`internal/storage/capabilities.go`).
- `OfferedBy(engine)` is derived from `Of` (`_, err := c.Of(engine); return err == nil`) so the two cannot disagree (`internal/storage/capabilities.go`).
- `Of(engine Store) (C, error)`: type-asserts `any(engine).(C)`; on failure returns the zero `C` and `UnsupportedError{Capability: c.name, Engine: fmt.Sprintf("%T", engine)}` (`internal/storage/capabilities.go`).

#### The seven capabilities (`internal/storage/capabilities.go`)
| Value | Name string | Interface |
|---|---|---|
| `Sync` | `"sync"` | `Syncer` |
| `Reconcile` | `"reconcile"` | `Reconciler` |
| `Checkpoints` | `"checkpoints"` | `Checkpointer` |
| `Repair` | `"repair"` | `Repairer` |
| `SchemaMigration` | `"schema-migration"` | `SchemaMigrator` |
| `Import` | `"import"` | `Importer` |
| `TestSupport` | `"test-support"` | `RawExecutor` |

- `all` is the enumeration every listing derives from (`internal/storage/capabilities.go`).
- `Capabilities() []Capability` returns `slices.Clone(all)` — the caller's own slice (`internal/storage/capabilities.go`).
- `Offered(engine Store) []Capability` returns the capabilities the engine implements, **in `Capabilities()` order** (`internal/storage/capabilities.go`).

#### `Syncer` (`internal/storage/capabilities.go`)
- `SyncAddRemote(ctx, name RemoteName, url string) error`
- `SyncRemoveRemote(ctx, name string) error` — takes any name the engine holds, as `SyncListRemotes` lists it, not only a `RemoteName`: an older lit wrote names a `RemoteName` refuses, and removing them is how the reconcile clears them. A name the engine no longer holds is already removed.
- `SyncSetRemoteURL(ctx, name RemoteName, url string) error` — re-points the remote; unlike a removal, it keeps the remote's fork points.
- `SyncListRemotes(ctx) ([]SyncRemote, error)`
- `SyncStatus(ctx) (SyncStatusReport, error)` — local side only: build, position, pending changes, peers; **contacts no network**
- `SyncFreshness(ctx, remote RemoteName, branch string) (SyncFreshness, error)` — local branch position against a peer as of the last fetch or push; reads local refs, never contacts the network, which is what lets a read-only command call it
- `SyncFetch(ctx, remote RemoteName) error`
- `PrunedRefs() []PrunedRef`
- `SyncPushFromClone(ctx, boundLifetime context.Context, remote RemoteName, branch string, window BoundWindow, setUpstream, force bool) (SyncPushResult, error)` — the push of a store that is a frozen clone of a live one (the on-change mirror's push): a push the remote rejects is re-checked, and a remote already carrying the store's HEAD yields a `Superseded` result rather than an error. A push that lands keeps the history bound, as `SyncCompactAndPush`'s does.
- `SyncRemoteMirrorHolds(ctx, remote RemoteName, commits []string) (bool, error)`: whether this store's local mirror of the remote's data holds every one of the given git commit ids; no network. After a push from this store that landed without being superseded, a held advertised commit is this store's own push, never a peer's later one.
- `SyncPull(ctx, remote RemoteName, branch string) (SyncPullResult, error)`
- `SyncReceive(ctx, remote RemoteName, branch string) (SyncReceiveResult, error)` — fetches and fast-forwards when and only when local is behind (along shared history, or across a re-root from a fork point no local commit is past); never merges; a divergence it meets is reported, never healed here
- `SyncSettleReceived(ctx, remote RemoteName, branch string) (SyncReceiveResult, error)` — `SyncReceive`'s second half alone: reads the tracking ref as it stands (a fetch that ran on a clone and was landed here) and fast-forwards on the same terms; no network
- `SyncCompact(ctx, mode GCMode) (CompactionOutcome, error)` — reclaims local storage at the requested depth with no remote involved
- `MaintainIfDue(ctx) (MaintenanceOutcome, error)` — does what the engine's own accounting says is owed: compacts when a pass is due, and holds the store under its size ceiling by retiring what the engine may reclaim; reports both and the footprint it left. The engine owns these judgments because what makes a pass due and what a store may shed are facts about how it stores data
- `SyncCompactAndPush(ctx, boundLifetime context.Context, remote RemoteName, branch string, window BoundWindow, setUpstream, force bool) (SyncPushResult, error)` — compacts and pushes under one commit-lock acquisition; a push that lands keeps the sync branch's history inside `window` before it returns, the push on `ctx` and the bound on a deadline taken from `boundLifetime`, and returns it as `Bound` with the bound's account joined to `Maintenance`; the bound fails nothing, and an unread window is in the account
- `SyncFollowReRoot(ctx, remote RemoteName, branch string, entry SyncEntry) error` — brings the local branch into the remote's history when another checkout re-rooted it, reading the tracking ref as the last fetch left it; no network. Every sync verb that settles or pushes follows on its own; this is for a caller that fetched and settles nothing.
- `FollowedReRoots() []FollowedReRoot` — every re-root the engine applied to its own branch since it opened, to follow a re-rooted remote; an engine whose history is never re-rooted returns none.
- `Collections() []Collection` — every collection below a re-root's cut the engine ran since it opened, oldest first; only a verb on a store that outlives the sync collects, so the mirror's clone records none.
- `CompactionPasses() ([]CompactionPass, bool)` — every compaction the engine attempted since it opened, oldest first, and whether it looked: a look that owed nothing returns none and true.
- `DeclinedReRoots() []DeclinedReRoot` — every re-root of the remote the engine recognized since it opened and did not follow, oldest first, with the cut and why no re-root at it reproduces the remote's history.
- `CutsNotFound() []CutNotFound` — every follow since the engine opened whose probe read the remote as unrelated and whose hold found no cut, oldest first, with what the hold read instead.
- `HistoryBounds() []HistoryBound` — what every push's history bound since the engine opened did to keep the sync branch's history under its bound, oldest first; an engine whose history has no bound to keep returns none.
- `ForkPointRecords() []ForkPointRecord` — what the engine did to each fork point since it opened, oldest first: every fetch before it moved the tracking ref, every follow of a re-root, and every removal of a remote.
- `ReconcileBases() []ReconcileBase` — the base every reconcile since the engine opened decided on, and where it came from, oldest first.
- Compaction sits inside `Syncer` because `SyncCompactAndPush` compacts and pushes under a single commit-lock acquisition — one atomic operation not assemblable from `SyncCompact` plus a push (`internal/storage/capabilities.go`).
- Nothing in `Syncer` resolves a divergence — that is `Reconciler` (`internal/storage/capabilities.go`).

#### `Reconciler` (`internal/storage/capabilities.go`)
- `SyncReconcile(ctx, remote RemoteName, branch string) (SyncReconcileResult, error)` — merges a divergence field-aware and replays it into linear history, or — when a free-text field moved on both sides — holds the conflict and commits nothing
- `SyncReconcileCombine(ctx, remote RemoteName, branch string) (SyncReconcileResult, error)` — settles an unrelated-history divergence by union, keeping every issue from both sides
- `SyncReconcileResolved(ctx, remote RemoteName, branch string, resolutions []merge.ProseResolution, actor string) (SyncReconcileResult, error)` — finishes a reconcile held for prose
- `SyncResolveUnrelated(ctx, remote RemoteName, branch string, choice UnrelatedResolution, ownerApproval string) (SyncReconcileResult, error)` — settles by taking one side wholesale; destroys the other side's unique issues, which is why it takes an owner approval bound to this exact fork rather than a bare confirmation flag
- `SyncResetToRemoteHead(ctx, remote RemoteName, branch string) error` — abandons local history for the peer's

#### `Checkpointer` (`internal/storage/capabilities.go`)
- `CreateCheckpoint(ctx, prefix string) (Checkpoint, error)`
- `ListCheckpoints(ctx, prefix string) ([]Checkpoint, error)`
- `PruneCheckpoints(ctx, prefix string, retain int) error` — keeps the newest `retain` checkpoints under prefix and drops the rest
- `ResetToCheckpoint(ctx, name string) error`

#### `Repairer` (`internal/storage/capabilities.go`)
- `Doctor(ctx) (HealthReport, error)` — examines and reports; changes nothing
- `FixIntegrity(ctx) (HealthReport, error)` — repairs dangling rows, self-referential edges, edges stored in the wrong order; reports the state it left behind. Takes **no** "actually repair" flag because the examine-only arm is `Doctor`
- `FixRankInversions(ctx) (int, error)` — repairs orderings that contradict themselves and reports how many it corrected; exists only because rank may be stored as a fractional position that concurrent writers can invert; keeps the existing order wherever the edges allow — an issue falls behind one that stood after it only while it waits on a dependency — and a second run over a repaired store writes nothing

#### `SchemaMigrator` (`internal/storage/capabilities.go`)
- `AppliedSchemaVersion(ctx) (int64, error)` — the shape version the store is currently at
- `Downgrade(ctx, targetSchemaVersion int64) (*Downgraded, error)` — moves the store back to an older shape so a binary that predates the current one can open it, and reports what it did on every return once it has read the applied version, a refusal or a failure part-way included; nil only when it failed before that read. `Downgraded{From int64, Reversed int, Snapshot *RecoverySnapshot, PruneErr error}` — the version it read under the lock and decided from, the down-migrations it applied, the recovery snapshot it took (nil when none), and why pruning older downgrade snapshots after the reverse failed (a field, not the returned error, because the reverse has committed); a step it stopped before is left zero. `Downgraded.EventRecord()` is facts `downgrade.workspace_schema`, `downgrade.snapshot` and `downgrade.snapshot_left_out` (`recoveryFacts`), `downgrade.snapshot_prune_error` (`telemetry.ErrorText(PruneErr)`: null when nil) and count `downgrade.reversed`
- `Migrated() Migrated` — what opening this handle did to the stored shape. `Migrated{Bootstrap Bootstrap, Snapshot *RecoverySnapshot, PruneErr error}` — what the open did to make the database exist (`Bootstrap`: zero value for none, else `BuiltDatabase(discardedDeadStaging bool, setAside string)`; `Built()`, `SetAside()`, `String()` `none` / `built` / `built_over_dead_build`; `EventRecord()` facts `bootstrap` and `bootstrap.set_aside`), the recovery snapshot the open took before migrating (nil when nothing was migrated; `RecoverySnapshot{Name string, LeftOut []string}`, its name and what its copy left out) and why pruning older migration snapshots or checkpoints failed after the work they trail committed (a field, not the open's error, because that work has committed). `Migrated.EventRecord()` is facts `bootstrap` (`Bootstrap.EventRecord()`) and `MigrationRecoveryFacts(Snapshot, PruneErr)`: `migration.snapshot` and `migration.snapshot_left_out` (`recoveryFacts`, the one encoding of a recovery snapshot: `""` and null when nil) and `migration.prune_error` (`telemetry.ErrorText(PruneErr)`), the keys a failed open's `SchemaConvergenceError` records too. `OpenMigration(st Store) Migrated` reads it through `SchemaMigration`, the zero value for an engine without the capability

#### `Importer` (`internal/storage/capabilities.go`)
- `ReplaceFromExport(ctx, export model.Export) (Replacement, error)` — replaces the store's entire contents with an export, and says what it removed, what it changed on the way in to land it under the store's rules, and which record collections it left as the store held them because the export predates them (`Replacement{Removed []Removed; Landing Landing; Kept []model.Collection}`, `Removed{IssueID, Title}`, `internal/storage/landing.go`). Only the import half is optional; `Export` is core.

#### `RawExecutor` (`internal/storage/capabilities.go`)
- `ExecRawForTest(ctx, query string, args ...any) error` — runs an engine-native statement so tests can plant states the contract cannot express (a corrupted row, a stale schema).

---

### 1.17a Homing what a whole-export write lands (`internal/storage/rehome.go`)

- `HomeStranded(export model.Export) (model.Export, []Rehomed)` — pure; returns the export with every ticket inside an epic and the moves, sorted by id. The rule, the climb and the minted unfiled epic are described in `01-data-model.md`. Called through `landExport` by `spineWriter.land` and `ReplaceFromExport` (`internal/store`), never by `rebuildFromExport`.
- `Rehomed{IssueID string; Epic string}` (json `issue_id`, `epic`) — a ticket moved and the epic it lives in now; `Epic` is empty only for an epic moved to the top level.
- `Landing{Unlooped []Unlooped; Rehomed []Rehomed; Rekeyed []Rekeyed}` (json `unlooped,omitempty`, `rehomed,omitempty`, `rekeyed,omitempty`; `internal/storage/landing.go`) — what a write that lands an export whole had to change on the way in: the parent edges it cut because they closed a loop, the tickets it moved into an epic and the tickets it gave a new rank key; all empty when the export kept the rules.
- `Rekeyed{IssueID string; From string; Rank string}` (json `issue_id`, `from`, `rank`; `internal/storage/landing.go`) — a ticket a landing gave a new rank key so that no two share one: the key it held (`From`) and the key it holds now (`Rank`); its place in every listing is unchanged.
- `UnfiledEpicID(prefix string) string`, `UnfiledTitle = "Unfiled tickets"`, `UnfiledTopic = "unfiled"` — the first id of the unfiled epic's chain and its identity, the values migration v7 writes; `HomeStranded` walks the rest of the chain (`01-data-model.md`).

### 1.17b Parent loops (`internal/storage/parent_cycle.go`)

- `ParentCycle(parentOf map[string][]string) []string` — `parentOf` maps each child to every parent edge it holds. Returns the members of one loop in walk order, each the child of the next and the last the child of the first, or nil for a forest. A depth-first search: start nodes are the map's keys sorted ascending; a parent still on the current path closes the loop, which is returned as the path from that parent to the end; a node whose parents are all followed is settled and never walked again. Callers: `Store.Doctor`, `rejectParentCycle` (`internal/store`), `BreakParentCycles`.
- `ParentCycleRepair` (const) — `"break it with 'lit parent set --child <one member> --parent <an epic outside the loop>', which replaces every parent that member holds, or with 'lit parent clear <member>' for a member that is an epic belonging at the top level"`. Named by the doctor finding, the write boundary's refusal of an edge onto a hierarchy already holding a loop, and the read refusal.
- `ParentCycleError{Cycle []string}` — a read's refusal of a hierarchy that loops; `Cycle` in walk order. `Error()` is `fmt.Sprintf("parent cycle: %s (a hierarchy has no root once it loops, so no epic in it has a state to derive — %s)", strings.Join(e.Cycle, " -> "), ParentCycleRepair)`. Returned by hydration when a child is already on its container's descent chain (`ContainerStates`, `internal/storage/issue_graph.go`, for both engines and `NewIssueGraph`) or a climb to the epics above an issue revisits one (`EpicsAbove`, `internal/storage/inherited.go`), and wrapped by both engines' `ancestorChain` when the walk up revisits a member; `Store.Doctor` appends the same text as its error line. The CLI maps it to exit 7 and reason `parent_cycle`.
- `Unlooped{IssueID string; Parent string; Cycle []string}` (json `issue_id`, `parent`, `cycle`) — one parent edge a landing cut: the child that held it, the parent it named, and the loop it closed, in walk order.
- `Unloop(parentOf map[string][]string) []Unlooped` — pure; works on a copy, leaving `parentOf` as given. Repeats `ParentCycle` until it returns nil; for each loop the cut edge is the one held by the member with the greatest id (`slices.Max`), onto the next member of the loop (wrapping to the first), and the cuts are returned in the order made. Nil for a forest. Called by `BreakParentCycles` and by the store's `cutParentLoops` (`inventory-store-sync.md`).
- `BreakParentCycles(export model.Export) (model.Export, []Unlooped)` — pure. Builds the child → parents map from the export's `parent-child` relations and cuts by `Unloop`. Each matching `parent-child` relation is removed from a clone of `Relations`; every other relation, a `blocked-by` edge between the same pair included, stays. An export with no loop is returned as given with nil. Called first by `landExport` (`internal/store`). Tests: `TestBreakParentCyclesCutsTheGreatestMembersEdgeInEachLoop` (two-member, three-member, tail-entered, self-parent, two-parent child, two separate loops), `TestBreakParentCyclesLeavesAForestAlone`, `TestALoopTwoClonesMergeIntoIsCutOnLanding` (`internal/storage/parent_cycle_test.go`).

### 1.18 Sync/reconcile vocabulary (`internal/storage/sync.go`)

These types live in the contract, not in an engine, because a capability interface can only name types every engine can name (`internal/storage/sync.go`).

- **`SyncRemote{Name, URL string}`** (json `name`, `url`) — `internal/storage/sync.go`.
- **`SyncStatusRow{TableName string; Staged bool; Status string}`** (json `table_name`, `staged`, `status`) — one unit of pending local change; what a "table" is belongs to the engine, and the contract carries the row through uninterpreted (`internal/storage/sync.go`).
- **`SyncStatusReport`** (`internal/storage/sync.go`) — `EngineVersion` (json `engine_version`; the build of whatever engine answered, singular because the whole report describes one engine), `Branch`, `HeadCommit`, `HeadMessage`, `Status []SyncStatusRow`, `Remotes []SyncRemote`.
- **`SyncFreshnessState`** string enum (`internal/storage/sync.go`): `never_synced`, `up_to_date`, `ahead`, `behind`, `diverged`.
- **`SyncFreshness`** (`internal/storage/sync.go`) — `Remote`, `Branch`, `Synced bool`, `Ahead int64`, `Behind int64`, `OldestDivergedUnix int64`.
  - Reports position relative to `remotes/<Remote>/<Branch>`, so `Behind` is "as of last fetch"; computing it never contacts the network (`internal/storage/sync.go`).
  - `Synced` is false when the ref does not exist; `Ahead`/`Behind` are zero in that state (`internal/storage/sync.go`).
  - `OldestDivergedUnix` is the Unix seconds of the OLDEST commit in the union of the two divergent ranges — when the fork first happened. Zero when nothing diverged (both counts 0) or never synced. Raw timestamp, not an age (`internal/storage/sync.go`).
  - **`State()`** derivation (`internal/storage/sync.go`): `!Synced` → `never_synced`; `Ahead==0 && Behind==0` → `up_to_date`; `Behind==0` → `ahead`; `Ahead==0` → `behind`; otherwise → `diverged`.
- **`SyncReceiveState`** enum (`internal/storage/sync.go`): `up_to_date` (local already at remote head, fetch found nothing); `fast_forwarded` (local behind — along shared history, or across a re-root from a fork point no local commit is past, which `Base` says — advanced with no merge commit; the only state that mutates local data); `ahead` (local has unpushed commits and remote has nothing new); `diverged` (both moved; fast-forward impossible; the background receive deliberately does NOT merge); `never_synced` (no remote-tracking ref even after a fetch).
- **`SyncReceiveResult{State SyncReceiveState; Ahead, Behind, OldestDivergedUnix int64; Base ReconcileBaseSource}`** — `OldestDivergedUnix` is zero unless diverged; `Base` is the freshness's base source (`internal/storage/sync.go`).
- **`SyncPullState`** enum (`internal/storage/sync.go`): `up_to_date`, `fast_forwarded`, `linearized`, `prose_pending` (every code-owned field settled but a free-text field diverged on both sides; nothing committed), `unrelated_histories` (no common ancestor; nothing committed), `ahead`, `never_synced`.
- **`SyncPullResult`** (`internal/storage/sync.go`) — `State` (json `state`), `Ahead`, `Behind`, `Base ReconcileBaseSource` (json `base`; the settle's base source, carried from the receive on every state, so a pull that landed across a fork point reads apart from a fast-forward along shared history), `Pending []merge.ProsePending` (json `pending,omitempty`), `OldestDivergedUnix` (zero unless the pull met a divergence), `Unrelated *UnrelatedInventory` (non-nil only for `SyncPullUnrelated`), `Collisions []merge.Collision` (json `collisions,omitempty`; non-empty only for `SyncPullIDCollision`), the embedded `Landing` (json `unlooped,omitempty`, `rehomed,omitempty` and `rekeyed,omitempty` at the top level; the landing of the reconcile the pull ran).
- **`GCMode`** (`internal/storage/sync.go`): `GCNewGen = iota` — collects recent history not yet archived; the cheap routine depth, cannot reclaim anything already archived. `GCFull` — additionally rewrites archived history; the only depth that reclaims what earlier passes left behind; costs proportionally to the whole store.
  - `Valid()` returns true only for `GCNewGen` and `GCFull`; it is the door guard a `Syncer` runs before collecting, so an out-of-range depth is rejected loudly rather than collapsing to the shallower default (`internal/storage/sync.go`).
  - `String()` → `"newgen"`, `"full"`, or `fmt.Sprintf("unknown(%d)", int(m))` (`internal/storage/sync.go`).
- **`CompactionOutcome`** (`internal/storage/sync.go`) — `Ran bool` (whether a pass was actually performed; a due-check that found nothing owing returns false, an ordinary outcome and not a failure); `Depth GCMode` (meaningful only when `Ran`); `Detail string` (the engine's own already-rendered account; an engine that could not measure its own reclaim says so here rather than blanking the field — empty belongs only to the outcome that did nothing).
- **`MaintenanceOutcome`** (`internal/storage/sync.go`) — what one maintenance probe did: `Compaction CompactionOutcome`; `SnapshotsPruned []string` (the recovery snapshots retired to hold the ceiling, empty when none had to go); `Footprint Footprint` (the store as the probe left it; the zero value exactly when the closing measurement failed). Each step's account is carried whatever became of the other.
- Footprint vocabulary (`internal/storage/footprint.go`):
  - **`Footprint{Components []FootprintComponent; Ceiling int64}`** (json `components`, `ceiling`) — a store's size on disk, part by part, beside the ceiling the engine holds it under. The engine names the parts; whether they exceed the ceiling is decided here, once, for every reader. `Measured()` is `Ceiling > 0`: an engine's ceiling is never zero, so the zero `Footprint` is the one no measurement produced. `GovernedBytes()` totals the governed parts. `Over() (Overage, bool)` reports the overage when the governed parts exceed the ceiling; a footprint exactly at its ceiling is within it.
  - **`FootprintComponent{Name string; Bytes int64; Governed bool}`** (json `name`, `bytes`, `governed`) — one part, at its apparent size (the sum of its files' lengths). A part outside the ceiling is still measured and reported.
  - **`Overage{Excess int64; Largest FootprintComponent}`** — how far over, and the governed part holding the most bytes.
  - **`FormatBytes(n int64) string`** — every size lit shows a person, in binary units: `"%d B"` below 1024, else `"%.1f %ciB"` over `"KMGTPE"`.
- **`SyncPushResult`** (`internal/storage/sync.go`) — `Status int64` (json `status`), `Message string` (json `message`, the engine's verbatim push output, rendered as `raw`), `Head string` (json `head`; the commit the push sent as HEAD, read under the lock the push ran under), `Superseded error` (json `-`; the refusal, set when the push was rejected and the re-check found the remote already carrying `Head`; nil for a push that landed itself), `Bound HistoryBound` (json `-`; the bound the push kept once it landed, zero when none ran; any `Publication` but `ReRootNotPushed` means its lease push and fetch went through the store's git mirror after the push), `Maintenance string` (json `maintenance,omitempty`; deliberately separate from `Message` so `raw` stays raw; empty when nothing worth reporting, and every state a reader would act on — work performed, work declined, an I/O failure — is non-empty).
- **`SyncReconcileState`** enum (`internal/storage/sync.go`): `not_diverged`, `linearized`, `prose_pending`, `unrelated_histories`, `took_local`, `took_remote`, `combined`. `took_local`/`took_remote` are produced only by `SyncResolveUnrelated`; the autonomous reconcile never picks a side. `combined` is produced only by the combine resolution, and only when every prose field settled — an on-both prose divergence lands `prose_pending` instead.
- **`SyncReconcileResult`** (`internal/storage/sync.go`) — `State`, `Ahead`, `Behind`, `LocalHead`, `RemoteHead`, `BaseCommit`, `Pending []merge.ProsePending` (empty unless `prose_pending`), `Unrelated *UnrelatedInventory` (non-nil for `unrelated_histories` and for `took_remote`, `took_local` and `combined`), `Replayed int` (counts the folded side's commits that landed individually; zero for every non-mutating outcome and for a fold whose every per-commit projection was already contained in the spine; read back off the spine after the replay), `Carried map[string]int` (the local records a take-remote carried onto the remote head, by store-wide collection name; a count above zero means local is ahead by the commit carrying them, which the next push delivers; nil for every other outcome), the embedded `Landing` (each parent edge the settling landing cut because it closed a loop, each ticket it moved into an epic and the epic it now lives in, and each ticket that shared a rank key and the key it holds now; all empty when the backlog kept every rule and for every non-mutating outcome), `ProseRecorded int` (the change rows a resolved finalize's merged text added to history; zero for every outcome the agent's text took no part in).
- **`UnrelatedInventory`** (`internal/storage/sync.go`) — `OnlyLocal`, `OnlyRemote`, `OnBoth`, `Purged []string` (json `only_local,omitempty`, `only_remote,omitempty`, `on_both,omitempty`, `purged,omitempty`). `Purged` is the ids a purge record on either side names, which every resolution drops; the other three partition the rest. The four slices are sorted and mutually disjoint by construction; every id present on either side lands in exactly one (`internal/storage/sync.go`).
- **`UnrelatedResolution`** string (`internal/storage/sync.go`): `TakeLocal = "local"` (keeps local backlog, discards remote-only issues), `TakeRemote = "remote"` (keeps remote backlog, discards local-only issues).
  - `Valid()` returns true only for those two; the door guard every `Reconciler` runs before touching the store (`internal/storage/sync.go`).
- **`ScratchCause`** string (`internal/storage/sync.go`): `orphan` (`ScratchOrphan`; a sweep found the branch, so the run that made it was killed before deleting it, since the sweep holds the commit lock no live run can hold), `finished` (`ScratchFinished`; the run that made it deleted it).
- **`ScratchDelete{Branch string; Cause ScratchCause; Err error}`** — one delete of a throwaway branch a batch, a reconcile or a history bound wrote on; `Err` is why the branch is still there, nil when it went. `EventValue()` is one value of the event's `scratch.deletes` list: `scratch.branch`, `scratch.cause`, `scratch.error` (`internal/storage/sync.go`).
- **`ScratchDeleteReporter`** — `ScratchDeletes() (deletes []ScratchDelete, looked bool)`: the scratch branches the engine deleted since it opened, oldest first, and whether anything looked for one; no deletes is "found none" only when it looked. `Store` embeds it; the memory engine has no branches, so it returns `(nil, false)` (`internal/storage/sync.go`, `internal/storage/contract.go`, `memory/engine.go`).

- Re-root vocabulary (`internal/storage/reroot.go`):
  - **`ReRooted`** — what a re-root did to a branch: `Cut`, `Root` (the parentless commit carrying the cut's root value and metadata), `Head`, `Height uint64` (`Head`'s height), `Rewritten map[string]string` (every kept commit, old hash to new), `Dropped int` (the cut's ancestors), `Elapsed time.Duration`. `Kept()` is `len(Rewritten)`. `EventRecord()` gives facts `reroot.cut`, `reroot.root`, `reroot.head`, `reroot.height`, `reroot.elapsed_ms` and counts `reroot.kept`, `reroot.dropped`.
  - **`SyncEntry`** string: `pull`, `receive` (the automatic receive, or the on-change mirror's receive of what it pushed), `reconcile`, `push` (a refused `lit sync push` or mirror push), `fetch`, `bound` (a push past the history bound, following the re-root it published).
  - **`FollowedReRoot{Entry SyncEntry; ReRooted}`** — a re-root a store applied to follow a re-rooted remote; `EventValue()` is one value of the event's `reroot.follows` list: the re-root's facts and counts under their own keys, plus `reroot.follow` = the entry.
  - **`DeclinedReRoot{Entry SyncEntry; Cut, Reason string}`** — a re-root of the remote a store recognized and did not follow: the local commit whose parentless re-commit is the remote's root, and why no re-root of the local history at it reproduces the remote's; the branch did not move. `EventValue()` is one value of the event's `reroot.declines` list: `reroot.decline` = the entry, `reroot.cut`, `reroot.decline_reason`.
  - **`CutNotFound{Entry SyncEntry; Reason CutNotFoundReason}`** — a follow whose probe read the histories as sharing no commit and whose hold, reading them again, found no cut; the branch did not move. `CutNotFoundReason` is `no_tracking_ref` (`CutNotFoundNoTrackingRef`), `not_one_remote_root` (`CutNotFoundNotOneRoot`), `shared_history` (`CutNotFoundSharedHistory`) or `not_one_rebuild` (`CutNotFoundNotOneRebuild`). `EventValue()` is one value of the event's `reroot.cuts_not_found` list: `reroot.cut_not_found` = the entry, `reroot.cut_not_found_reason`.
  - **`Collection{Entry SyncEntry; Ran bool; BytesBefore, BytesAfter int64; Sweep string; Err error}`** — the reclaim a store that outlives the sync runs once a follow left its branch across a cut: the entry point that ran it, whether the full GC ran, the store's size on disk around it, the line the GC's sweep of orphaned remote-cache refs rendered (empty when it had nothing to say), and where the pass or a reading around it failed. `EventValue()` is one value of the event's `collection.records` list: `collection.entry`, `.ran`, `.bytes_before`, `.bytes_after`, `.sweep`, and `.error` (`telemetry.ErrorText`).
- History-bound vocabulary (`internal/storage/history_bound.go`):
  - **`BoundWindow`** — the window a push keeps its history bound inside, as one read of the workspace's config left it, built from the read's pair by `BoundWindowRead(window, readErr)`; `Window()` returns the window, or the refusal in its place. A push given an unread window lands and keeps no bound.
  - **`HistoryBound{Remote, Branch, Head string; Height uint64; Window historywindow.Window; ReRooted ReRooted; Lease LeaseOutcome; Publication ReRootPublication; RemoteGC RemoteGC; Elapsed time.Duration; Err error}`** — what one push did to keep the sync branch's history under its bound: the remote head it left and that head's height, the window it was kept inside (`internal/historywindow`: `Window`, built by `New(reRootAt, keep)`, which refuses unless `1 <= keep < reRootAt`; its zero value is no window, and reading it panics), the re-root written to replace the head (zero until the bound fires, and when it was refused), the lease's outcome (`held`, `stale`, `unsettled` when the push was sent and came back with no verdict, empty when it never reached the remote), how far the re-root got toward the remote (`ReRootPublication`, an int enum whose `String()` is `not pushed` for its zero value `ReRootNotPushed`, then `not carried`, `possibly published`, `published`), the remote's GC that follows the force push whatever the lease said, the bound's work end to end, and where the bound stopped. `Fired()` is `Height >= Window.ReRootAt()`. `EventValue()` is one value of the event's `history_bound.records` list: `history_bound.remote`, `.branch`, `.head`, `.height`, `.reroot_at`, `.keep`, `.fired`, `.lease`, `.publication`, `.elapsed_ms`, `.error` (`telemetry.ErrorText`), the re-root's `EventRecord()` facts and counts under their own keys, and the remote GC's `EventRecord()` facts; its follow is on `reroot.follows` (`reroot.follow` = `bound`), and the bound collects nothing below the cut.
- Remote-GC vocabulary (`internal/storage/remote_gc.go`):
  - **`RemoteGC{Outcome RemoteGCOutcome; DroppedBranches []string; BytesBefore, CollectedBytes int64; LeftoverScratch bool}`** — the remote's GC a bound's re-root runs from this checkout: the outcome (empty when the GC stopped on an error before it learned whether the remote moved), the dataset ids of the branches other than the sync branch its root write dropped, the bytes of the table files the remote held when the GC read it, the bytes of the collected table files (zero until collected), and whether the GC found and removed the scratch store of one killed before it could. `EventRecord()` gives `remote_gc.outcome`, `.dropped_branches`, `.bytes_before`, `.collected_bytes`, `.leftover_scratch`.
  - **`RemoteGCOutcome`** string: `moved` (the remote's sync branch was not at the re-rooted head, or a write landed before the GC's root write: nothing the remote names changed, every branch stays), `dropped` (the remote's root names the sync branch alone and its table set stays whole: a write landed before the GC replaced it, or the replacement failed), `replaced` (the remote's root names the sync branch alone and its manifest names exactly the collected table files, under a new GC generation).
- Fork-point vocabulary (`internal/storage/fork_point.go`):
  - **`ForkPointRecord{Remote, Branch, Head string; Outcome ForkPointOutcome}`** — one tracking ref a fetch was about to move and what it did to that ref's fork point first: `recorded`, `unchanged`, `kept` (the local branch shares no history with `Head`) or `none` (nor was a fork point ever recorded); or a fork point deleted with its tracking ref, `dropped`. `EventValue()` is one value of the event's `fork_point.records` list.
  - **`RemoteRemovalRecord{Remote, Owner string; Held, OwnerHeld bool; TrackingRefsDropped int}`** — one `SyncRemoveRemote` attempt: whether the engine held the name, whether it holds another remote named the owner (so none of the owner's refs went), and how many of the owner's tracking refs it deleted. `EventValue()` is one value of the event's `remote.removals` list (`remote_removal.remote`, `.owner`, `.held`, `.owner_held`, `.tracking_refs_dropped`).
  - **`ReconcileBase{Source ReconcileBaseSource; Commit, ForkPoint string; UnaccountedTickets, UnaccountedEvents int}`** — a reconcile's base and its source: `merge_base`, `fork_point`, or `none`. `ForkPoint` is the fork point read when the heads share no history; `UnaccountedTickets` counts the base tickets the remote head holds neither a row nor a purge record for, and `UnaccountedEvents` the base ticket events it lacks whose ticket no purge record names. `Found()` is the commit and whether there is one. `EventValue()` is one value of the event's `reconcile.bases` list.

---

### 1.19 Checkpoint/repair vocabulary (`internal/storage/maintenance.go`)

- **`Checkpoint`** (`internal/storage/maintenance.go`) — `Name string` (format `"<prefix>-<unix-nano>"`), `Prefix string` (caller label, e.g. `"pre-migrate"`), `CreatedAt time.Time` (parsed from the unix-nano suffix in `Name`), `Anchor string` (opaque engine-side identity of the captured state; the contract requires only that handing it back names the same state, never that it is a hash or a commit).
  - The name encodes the prefix and timestamp so `ListCheckpoints` can reconstruct the set without external metadata storage (`internal/storage/maintenance.go`).
- **`HealthReport`** (`internal/storage/maintenance.go`) — json keys: `integrity_check` (string), `foreign_key_issues` (int), `invalid_related_rows` (int), `orphan_history_rows` (int), `rank_inversions` (int), `duplicate_ranks` (int), `dependency_cycle` ([]string), `interleaved` ([][]string), `parent_cycle` ([]string), `unchecked` ([]string), `footprint` (`Footprint`: the store's size on disk against its ceiling; a store over it is reported among the warnings, because it costs disk, never correctness), `errors` ([]string), `warnings` ([]string).
  - An engine reports **zeros** for checks it has no analogue for rather than omitting them (`internal/storage/maintenance.go`).

---

### 1.20 Contract-package tests (`internal/storage/capabilities_test.go`)

- Fakes satisfy interfaces by embedding a nil interface, so a fake declares what it offers in one line and panics only if a test calls a method it never claimed (`internal/storage/capabilities_test.go`).
- `TestEngineOffersOnlyWhatItImplements`: for each of the seven capabilities, an engine offering only that one reports exactly one capability from `Offered`, and every other capability's `OfferedBy` returns false (`internal/storage/capabilities_test.go`).
- `TestAbsentCapabilityAnswersWithTypedAbsence`: an engine implementing only `Store` reports zero offered capabilities; all seven `.Of()` calls return `UnsupportedError` with the correct `Capability` name and a non-empty `Engine` (`internal/storage/capabilities_test.go`).
- `TestSyncWithoutReconcileIsRepresentable`: an engine offering `Syncer` but not `Reconciler` is representable; `Of` hands back the engine itself, not a wrapper, and the `GCMode` depth survives the crossing (`internal/storage/capabilities_test.go`).
- `TestOfferedFollowsCapabilitiesOrder`: an engine offering everything reports the same order as `Capabilities()` (`internal/storage/capabilities_test.go`).
- `TestCapabilitiesIsTheCallersOwnSlice`: mutating a returned slice does not change the enumeration (`internal/storage/capabilities_test.go`).
- `TestCapabilityNamesAreDistinctAndSpoken`: no capability has an empty name; no two share a name (`internal/storage/capabilities_test.go`).
- `TestEveryCapabilityIsEnumerated`: parses the package's own AST for `capability[...]` composite literals and asserts the declared names equal `Capabilities()` (`internal/storage/capabilities_test.go`).
- `TestGCModeValidAcceptsOnlyTheContractsDepths`: `GCNewGen` and `GCFull` are valid; `GCMode(-1)`, `GCMode(2)`, `GCMode(99)` are not (`internal/storage/capabilities_test.go`).

---

## PART 2 — `internal/storage/memory` (the in-memory backend)

### 2.1 Persistence: how it persists (short answer — it does not)

- The package implements the contract with nothing but Go values: **no SQL, no disk, no schema, no engine artifact of any kind** (`internal/storage/memory/doc.go`).
- `Close()` releases what the engine holds, which is nothing: its state is Go memory the garbage collector owns (`internal/storage/memory/engine.go`).
- **There is no on-disk format.** All state lives in the `Engine` struct's fields (`internal/storage/memory/engine.go`). Nothing in the package opens, reads, or writes a file.

### 2.2 `Engine` state layout (`internal/storage/memory/engine.go`)

| Field | Type | Role |
|---|---|---|
| `mu` | `sync.Mutex` | Makes the engine safe to share |
| `workspaceID` | `string` | Scopes the attribution stamp; taken at construction because a stream token with no workspace is a half-fact `model.NewAttribution` refuses to carry |
| `attribution` | `model.Attribution` | Current attribution stamp |
| `issues` | `map[string]*record` | The issue table |
| `order` | `[]string` | **THE** total rank order, top first. `Issue.Rank` is rendered from a position in this slice at read time and stored nowhere, so a rank that contradicts the order is unrepresentable — which is why nothing here needs the inversion repair Dolt offers |
| `relations` | `[]model.Relation` | Edge table, kept in write order; every read sorts by `storage.RelationOrdering` (`relationsWhere`) |
| `labels` | `map[string][]model.Label` | Keyed by issue, kept **sorted by name** because the sorted set is what every label read returns |
| `rows` | `model.RecordSet` | Every declared record collection's rows: comments, events and plan reviews keyed by issue, each issue's run in insertion order, so one issue's history costs that issue's events rather than a scan of the store's; the purge records in one run. Reached through each declaration (`model.Comments().In`/`Of`/`All`, and the same on `model.Events()`, `model.PlanReviews()`, `model.Purges()`), whose reads sort by its order (`model.CommentOrdering`, `model.EventOrdering`, `model.PlanReviewOrdering`). A purged ticket holds no row anywhere in the state, and its id is never minted again |
| `records` | `model.Registry` | The registry `rows` is built (`NewSet`), cloned (`CloneSet`), cut (`CutSet`) and exported (`ExportSet`) by; `New` sets `model.Declared()` |

**`record`** (`internal/storage/memory/engine.go`): `id`, `title`, `description`, `prompt`, `plan`, `issueType model.IssueType`, `topic`, `assignee`, `lane`, `priority model.Priority`, `createdAt`, `updatedAt time.Time`, `status model.StatusView`, `retention model.Retention`.
- **Rank is deliberately absent** from `record`; position lives in `Engine.order`, and a rank string beside it would be a second representation of one fact (`internal/storage/memory/engine.go`).
- `status` is the leaf status view; a container's state derives from its children, so its view stays zero and hydration never reads it — the same place Dolt writes a NULL status column (`internal/storage/memory/engine.go`).

**`storage.Actor(name)`** (`internal/storage/issues.go`) — the author a write records: `name` trimmed, else `"unknown"`. A create's actor is `storage.Actor(in.Actor)`, carried by its parent edge, initial labels, created event and id hash (`internal/storage/memory/issues.go`).

**Export version** — the engine writes `model.ExportVersion` (`internal/model/model.go`), the constant the Dolt engine writes too, so two identical stores carry one version number (`internal/storage/memory/export.go`).

### 2.3 Construction and concurrency

**`New(workspaceID string, clock storage.Clock) (*Engine, error)`** (`internal/storage/memory/engine.go`)
- Trims `workspaceID`; empty (after trim) → `errors.New("workspace id is required")` (`internal/storage/memory/engine.go`).
- A nil `clock` → `errors.New("clock is required")`, refused at construction rather than surviving to the first write as a nil call (`internal/storage/memory/engine.go`).
- Sets `records` to `model.Declared()`, initializes the `issues` and `labels` maps and `rows` as `records.NewSet()`; `order` and `relations` start nil (`internal/storage/memory/engine.go`).
- The workspace id is required rather than defaulted because attribution is a complete pair or nothing (`internal/storage/memory/engine.go`).
- Tested: `New("")`, `New("   ")`, and a nil clock all error (`internal/storage/memory/capabilities_test.go`).

**Concurrency discipline** (`internal/storage/memory/engine.go`):
- Every exported method locks the mutex and immediately delegates to an unexported one; no unexported method ever locks. That is what lets `BulkApply` drive `CreateIssue` and `Apply` for a whole batch under one hold without deadlocking on itself.
- The mutex is a plain `sync.Mutex` (not RWMutex), so reads serialize with writes.
- `Export` reads history through `e.records.ExportSet` under the lock it already holds, never through `ListAllEvents`, which would deadlock on the non-reentrant mutex; `ExportSet` sorts by the events declaration's order, the order `ListAllEvents` reads in too (`internal/storage/memory/export.go`).
- `TestConcurrentUseIsSerialized` runs 8 goroutines × 6 iterations of create/apply/list, then asserts `LocalIssueCount == 48`, that the listing holds the same count, and that no two issues share a `Rank` (`internal/storage/memory/engine_test.go`).

**Ownership**: the engine owns every byte of its state and hands none out; each read composes a fresh model value, so a caller holding a previously-read issue cannot mutate the engine through it (`internal/storage/memory/engine.go`). The values that would have aliased are `model.IssueEvent.Changes` and `model.PlanReview.Laws`, which every read through a declaration copies one level deeper than the slice, through the row's `Clone` (`internal/model/record_collections.go`).

**`AttributeTo(streamToken string)`** (`internal/storage/memory/engine.go`) — locks, then sets `e.attribution = model.NewAttribution(streamToken, e.workspaceID)`. An empty token leaves it unattributed rather than half-attributed (`internal/storage/memory/engine.go`).

**`e.now()`** returns `time.Now().UTC()` — the engine's clock, read at the write boundary (`internal/storage/memory/engine.go`).

### 2.4 Internal derivations

- **`mustRecord(id)`** — the one place "you named an issue that isn't here" is decided; returns `storage.NotFoundError{Entity: "issue", ID: id}` (`internal/storage/memory/engine.go`).
- **`snapshot()`** — derives, on every read, an id→index map from `order` (`position`) and each child's parent (`parent`, `parentByChild`), rather than maintaining a cached index; one read builds it once and hands it to every hydration (`internal/storage/memory/engine.go`).
- **`rankAt(index int) string`** — renders a position as `fmt.Sprintf("%09d", index)`. Any encoding whose ascending string order matches the engine's order satisfies the contract; the width is fixed so the comparison stays lexicographic (`internal/storage/memory/engine.go`).
- **`hydrate(rec, snap, set)`** (`internal/storage/memory/engine.go`) — `storage.ContainerStates([]storage.StateRow{stateRowOf(rec)}, childrenOf, set)` with `childrenOf` = `childStates(containers, snap)` (error returned), then `storage.Hydrate(e.stored(rec, snap), states[rec.id], e.climbParents(snap.parent), labelsOf, set)`, `labelsOf` an epic's own `labelNames`, `set` the status set in force (`internal/storage/issue_graph.go`): the lifecycle, a container's from its children visible under it, and the labels inherited from the epics above, a parent loop on either path refused with `storage.ParentCycleError`.
- **`stored(rec, snap) storage.StoredIssue`** (`internal/storage/memory/engine.go`) — composes `model.Issue` from the record: `ID`, `Title`, `Description`, `Prompt`, `Priority`, `IssueType`, `Topic`, `Assignee`, `Rank: rankAt(snap.position[rec.id])`, `Lane`, `Labels: e.labelNames(rec.id)`, `CreatedAt`, `UpdatedAt`; then `SetRetention(rec.retention)`; returned beside `rec.status`, with no inherited labels. Read by `hydrate` and `ReadIssueGraph`.
- **`childStates(containers, snap) map[model.ID][]storage.StateRow`** (`internal/storage/memory/engine.go`) — for each container id, every child from `childRecords(id, snap)` through `stateRowOf`, in rank order: the level `storage.ContainerStates` asks for, which decides which of them count.
- **`climbParents(parents) func(model.ID) (storage.Parent, bool)`** (`internal/storage/memory/engine.go`) — `storage.ParentsOf(parents, typeOf)`, `typeOf` reading the record's `issueType`; a parent with no record ends the climb.
- **`stateRowOf(rec) storage.StateRow`** (`internal/storage/memory/engine.go`) — `{ID: rec.id, IssueType: rec.issueType, Status: rec.status, Retention: rec.retention}`.
- **`childRecords(parentID, snap)`** (`internal/storage/memory/engine.go`) — scans `relations` for `RelParentChild` edges with `DstID == parentID`, collects existing `SrcID` records, then `slices.SortStableFunc` by `snap.position[a.id] - snap.position[b.id]` (rank order).
- **`labelNames(issueID)`** (`internal/storage/memory/engine.go`) — returns the stored rows' names in stored (sorted-by-name) order.
- **`recordEvent(issueID, spec, now)`** (`internal/storage/memory/engine.go`) — the ONE place history is written. Sets `ID: "evt-" + uuid.NewString()`, `IssueID`, `Action: strings.TrimSpace(spec.action)`, `Reason: strings.TrimSpace(spec.reason)`, `Actor` (trimmed; empty → `"unknown"`), `CreatedAt: now`, `Attribution: e.attribution` (read off the engine here, not passed in), `Changes: spec.changes`.
- **`recordEvents`** writes every event a mutation owed, in order; a mutation that moved nothing owes none (`internal/storage/memory/engine.go`).

### 2.5 `CreateIssue` (`internal/storage/memory/issues.go`)

Order of checks is stated as contract: the parent must be resolved before the cosmetic prefix, so naming a missing parent reports the missing issue (`internal/storage/memory/issues.go`).

1. `in.Title.Text()` and `in.Lane.Text()` — the parsed `storage.Title` and `storage.Lane` (`internal/storage/title.go`); a zero `Title` → `model.ValidationError{Message: "title is required"}`, a `Lane` no parser made → an error.
2. `model.CanonicalizeLabels(in.Labels)` — normalize/dedupe/sort; error propagates.
3. `issueid.NormalizeTopicForCreate(in.Topic)` — error propagates.
4. `issueType`: if `in.IssueType == ""` → `model.TypeTask`.
5. `parentID = strings.TrimSpace(in.ParentID)`; `storage.RejectLeafWithoutParent(issueType, parentID)` → `ValidationError` for a leaf with none; if non-empty, `mustRecord(parentID)` → `NotFoundError` on miss, then `storage.RejectParentThatIsNotAContainer(parentID, parent.issueType)` → `ValidationError` for a parent that is not an epic.
6. `issueid.NormalizeConfiguredPrefix(in.Prefix)`; error → `fmt.Errorf("normalize issue prefix: %w", err)`.
7. `now := e.now()`; `mintID(...)`.
8. Builds the record with all string fields `strings.TrimSpace`'d (description, prompt, plan, assignee, lane), `status: model.StatusView{Value: set.First(model.CategoryNotStarted)}` (the status set in force's first not-started status), `retention: model.Live{}`.
9. `e.place(id, e.filingFrame(parentID), in.Placement)` — error propagates; then `e.issues[id] = rec`; `e.setLabels(id, labels, now, actor)`.
10. If `parentID != ""`, appends `model.Relation{SrcID: id, DstID: parentID, Type: model.RelParentChild, CreatedAt: now, CreatedBy: actor}`.
11. Records one `created` event, `reason: "issue created"`, `actor: actor`. Changes: a leaf records one `FieldChange{Field:"status", From:"", To:<first not-started status>}`; **a container records none**.
12. Returns `e.hydrate(rec, e.snapshot(), set)`.

**`place(id, f, placement)`** (`internal/storage/memory/issues.go`) — `RankTop` takes the first slot among the frame `f`'s members; `RankBottom` (the zero value) appends to the whole order; any other value → `fmt.Errorf("unknown rank placement: %d", p)` from `orderEdgeFor`. A population with no members takes neither end: `place` takes the slot from `e.slotInsideContainer(f)`, propagates its error, and otherwise inserts there, so the first member of a frame lands immediately after the issue that frames it — `slices.Index(e.order, string(f))` plus one. `storage.TopLevel` names no such issue and gives slot `0`; a frame absent from the order is refused with `fmt.Errorf("frame %s holds no position in the order; an issue cannot be filed inside one that is not there", f)`.

**`mintID`** (`internal/storage/memory/issues.go`)
- Builds an `issueid.Content` from topic, title, description, creator and `createdAt`, resolves the namespace and its population through `idSpace`, and returns `issueid.Mint(namespace, content, population, taken)`, where `taken` reports whether the candidate is already a key of `e.issues` or the `IssueID` of any record in the purge run (`model.Purges().In(e.rows)`) — a purged id is taken for good.
- `issueid.Mint` (`internal/issueid/generate.go`): `baseLength = min(ComputeAdaptiveLength(population), MaxHashLength)`; then for `length` from `baseLength` to `MaxHashLength`, for `nonce` in `[0, NonceAttempts)`, generates `GenerateHashID(namespace, content, length, nonce)` and returns the first candidate not taken.
- Exhaustion → `fmt.Errorf("generate unique issue id: exhausted lengths %d-%d", baseLength, issueid.MaxHashLength)`.

**`idSpace(prefix, topic, parentID)`** (`internal/storage/memory/issues.go`) — no parent → `issueid.TopLevelNamespace(prefix, topic)` with `topLevelCount()`; a parent → `issueid.ChildNamespace(parentID)` with `childCount(parentID)`. A child id is therefore `<parentID>.<hash>`, not a numbered suffix.

**`topLevelCount()`** counts ids not containing `"."` (`internal/storage/memory/issues.go`).

**`childCount(parentID)`** counts the `RelParentChild` relations whose `DstID` is the parent (`internal/storage/memory/issues.go`).

### 2.6 Reads

**`GetIssue`** (`internal/storage/memory/issues.go`) — `mustRecord` then `hydrate`.

**`GetIssueDetail`** (`internal/storage/memory/issues.go`) — returns `model.IssueDetail` with:
- `Issue` — from `getIssue`
- `Relations` — `incidentRelations(id)`, in `storage.RelationOrdering`
- `Comments` — `model.Comments().Of(e.rows, id)`, in `model.CommentOrdering`
- `Events` — `eventsFor(id)`, sorted (created_at, id)
- `PlanReviews` — `model.PlanReviews().Of(e.rows, id)`: each a copy with its own `Laws` slice, sorted by `model.PlanReviewOrdering` (`created_at` instant, then id) (`internal/storage/memory/issues.go`)
- `Children`, `BlockedBy`, `Blocks`, `Parent` — from the engine's `bucketRelations`
- `Siblings` — the parent's other children (the child set in position order, minus self); an only child yields the empty group
- `Related` — `relatedIssues`
- `RedirectTarget` — hydrated from the issue's own close payload (`issue.RedirectTargetValue()`), **never** from the relations graph; nil if the target record is absent

**`GetIssueAdjacency`** (`internal/storage/memory/issues.go`) — the same read without the comments, events, plan reviews and follow-ups, which `GetIssueDetail` adds to it through `IssueAdjacency.Detail` (`internal/storage/edges.go`).

**`ListTopics`** (`internal/storage/memory/issues.go`) — iterates `issues`; skips records whose retention is `model.Deleted` and records with an empty topic; dedupes; `slices.Sort`. **Deletion removes an issue's topic from the vocabulary; archival does not**.

**`ListIssueIdentities`** (`internal/storage/memory/issues.go`) — one `IssueIdentity{ID: rec.id, Topic: rec.topic}` per record in `issues`, retention ignored; `slices.SortFunc` by id.

**`ListAllEvents`** (`internal/storage/memory/issues.go`) — `allEvents()`: `model.Events().All(e.rows)`, every issue's run concatenated, copied and sorted by `model.EventOrdering`, so map iteration order does not reach the result. Each issue's run already holds true recording order, which is a better answer, and it is deliberately not the one given, because a same-tick tie is where two engines would part company.

**`model.EventOrdering`** (`internal/model/record_collections.go`) — `cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))`, the events declaration's order. Every read of history in this engine is sorted by it: through the declaration (`All`, `Of`), and in `LaneFamily`, which sorts the family's events by it directly (`internal/storage/memory/edges.go`).

**`LocalIssueCount`** (`internal/storage/memory/issues.go`) — `int64(len(e.issues))`; counts what would be lost, including archived and deleted.

**`eventsFor(issueID)`** (`internal/storage/memory/issues.go`) — `model.Events().Of(e.rows, issueID)`: a copy of the issue's run in `model.EventOrdering`.

### 2.7 `ListIssues` (`internal/storage/memory/list.go`)

Pipeline is fixed and every stage always runs: **hydrate → select → order → cap** (`internal/storage/memory/list.go`).

1. `e.rankAncestry(snap)` over `e.snapshot()` — for each edge in `e.relations` that `frames` (its parent record exists and `storage.Frames` holds: a `RelParentChild` edge to a parent that is not deleted — the rule `parentOf` applies), a `storage.ParentLink{ChildID: rel.SrcID, ParentID: rel.DstID, ParentRank: rankAt(pos[rel.DstID])}`, handed to `storage.NewRankAncestry` (`internal/storage/memory/list.go`).
2. `storage.CheckStatusCriteria(set, filter.Statuses)` under the status set in force (`e.statuses()`), then `storage.IssueOrdering(filter.SortBy, ancestry, set)` — parsed before selection, so an unknown sort field errors before any hydration (`internal/storage/memory/list.go`).
3. `storage.ParseIssueCriteria(filter)` — canonicalizes the label criteria the same way stored labels are normalized, and is the one step of selection that can fail; everything after it answers yes or no.
4. `e.mustRecord(id)` for each of `filter.ParentIDs`, in order — the first id with no record returns `NotFoundError`; a deleted record still exists.
5. Hydrates **all** issues in `e.order` sequence.
6. `e.selects(issue, filter, criteria)` per issue.
7. `slices.SortStableFunc(selected, order)` — the ordering is total (every comparison ends in a distinct id), so the result does not depend on arrival order.
8. `capLimit(selected, filter.Limit)`.

**`selects`** — the composition, and only the half no issue can answer alone (`internal/storage/memory/list.go`): `criteria.Selects(issue)` first, then `ParentIDs` and `HasComments`, which are readings of the engine's own edge and comment tables.

| Criterion | Semantics | Cite |
|---|---|---|
| `ParentIDs` | `matchesParents(issue.ID, ParentIDs)`: empty = pass; else some `RelParentChild` relation has `SrcID == issue.ID` and `DstID` in the list; the parent's retention is not consulted | |
| `HasComments` | reject if `*HasComments != (len(commentsFor(issue.ID)) > 0)` | |

**`storage.IssueCriteria`** (`internal/storage/selects.go`) — a `ListIssuesFilter` reduced to the criteria readable from an issue alone, with the label canonicalization already taken, so `Selects` is total. It is exported because a caller narrowing rows it already holds applies the **same** rule storage defines rather than a second one of its own (the memory engine narrows with it directly; the SQL store expresses the same selection in its own query) — the workable pipeline reads the whole queue and `keepRows` narrows it at the point of use (`internal/cli/queue_facts.go`).

**`Selects`** — every criterion ANDs; every slice ORs within itself; the zero value selects everything **live**, archived and deleted issues being excluded unless the filter asks for them (`internal/storage/selects.go`):
| Criterion | Semantics | Cite |
|---|---|---|
| Retention | `model.Archived` excluded unless `IncludeArchived`; `model.Deleted` excluded unless `IncludeDeleted`; anything else (Live) always passes | |
| `Statuses` | `matchesStatuses`: empty = pass; otherwise matches if any criterion matches — a category criterion compares the **DERIVED** `issue.Category()` (so it matches epics), a name criterion matches a non-container whose `StatusName()` is that name (`internal/storage/status_criteria.go`) | |
| `Resolutions` | `matchesResolutions`: empty = pass; a nil `ResolutionValue()` matches **no** non-empty criteria set; otherwise `slices.Contains(wanted, *resolution)` | |
| `IssueTypes` | `matchesAny(string(issue.IssueType)...)`: empty = pass; else exact string membership | |
| `ExcludeIssueTypes` | if non-empty AND the type is in the list → reject | |
| `Assignees` | `matchesAny(issue.Assignee...)`: exact match after the criteria are trimmed | |
| `IDs` | `matchesAny(issue.ID...)`: exact match | |
| `UpdatedAfter` | reject if `issue.UpdatedAt.Before(*UpdatedAfter)` (i.e. inclusive of equality) | |
| `UpdatedBefore` | reject if `issue.UpdatedAt.After(*UpdatedBefore)` (inclusive of equality) | |
| `LabelsAll` | **conjunctive**: every canonical label criterion must be in `issue.Labels` | |
| `SearchTerms` | **conjunctive across terms**: every term must match | |

**`TrimmedNonEmpty`** (`internal/storage/selects.go`) — drops the blanks a caller may have assembled a criteria slice from, so a filter of nothing but whitespace constrains nothing rather than selecting nothing.

**`matchesSearch`** (`internal/storage/selects.go`) — lowercases and trims the term; an empty needle matches everything; case-insensitive substring across exactly five fields: `Title`, `Description`, `Prompt`, `Plan`, `Topic`.

**`capLimit`** (`internal/storage/memory/list.go`) — `limit <= 0` or `len <= limit` → unchanged; else `issues[:limit]`. **A limit of zero is the absence of a limit, not a limit of zero**; truncation, never sampling.

**`storage.IssueOrdering`** (`internal/storage/ordering.go`), called with the memory engine's rank ancestry (`internal/storage/memory/list.go`)
- No specs → `[]SortSpec{{Field: "rank"}}` — the canonical ordering expressed as the spec list it stands for.
- Each spec's field is `strings.ToLower(strings.TrimSpace(...))` then looked up in `sortKeys(ancestry)`; a miss → `model.ValidationError{Message: fmt.Sprintf("unsupported sort field %q", spec.Field)}`.
- `Desc` negates the ascending comparator.
- **`strings.Compare(a.ID, b.ID)` ascending is appended as the final key always** — so descending reverses only the named keys, never the tie-break.
- The composed comparator returns the first non-zero result, else 0.

### 2.8 `Apply` (`internal/storage/memory/apply.go`)

**`apply(id, c)`** (`internal/storage/memory/apply.go`)
1. `mustRecord(id)` → `NotFoundError` on miss.
2. Hydrates `current`.
3. `actor = storage.Actor(c.Actor)` (trimmed; empty → `"unknown"`).
4. `now := e.now()`.
5. `planLifecycle(current, actor, strings.TrimSpace(c.Reason), c.Action, now)` → `(afterAction, actionEvents, handover, err)`.
6. `planFields(afterAction, c.Fields, actor, now)` — **the field write baselines on the POST-action issue**, so a start's new assignee is what the patch diffs against rather than producing a second assignee change row.
7. `writeIssue`, `writeLabels`, `recordEvents(actionEvents)`, `recordEvents(patch.events)` — in that order.
8. Returns `storage.Applied{Issue: hydrate(rec, e.snapshot(), set), Handover: handover}`.

**`planLifecycle`** (`internal/storage/memory/apply.go`) — a type switch on the sealed `model.Action` sum: `nil` → no transition (`current, nil, nil, nil`); `model.StatusAction` → `planStatus`; `model.RetentionAction` → `planRetention`, with a nil handover; `default` → **panics** with `fmt.Sprintf("illegal Action value %T", action)` (only an impostor `Action` reaches here).

**`planStatus`** (`internal/storage/memory/apply.go`)
- `claims.PlanStatus(current, e.eventsFor(current.ID), action, set, now, e.attribution)` (`internal/claims/claimant.go`) — runs `current.Apply(action, set, now)`, whose rejections propagate (among them `model.FrozenIssueError` for an archived or deleted issue, `UnknownStatusError` and `CategoryMoveError` for a move), then the claimant rule: `prior := claims.ClaimantOf(current, events)`, `post := prior.After(action, taker)`, and `updated.Assignee = post.Assignee`. Start is the one variant that moves the (assignee, checkout) pair.
- **No-op rule**: `!plan.Records()` — the status value, the claimant, and (for a `Start` carrying `Reclaim`) the lane's hold all unchanged → return `(current, nil, nil, nil)` with no event. A same-category start that moves the claimant — a new assignee, or a new checkout under the same identity — is the reclaim path and falls through, recording the ownership change.
- The no-op is decided BEFORE the redirect target is checked, because the check guards a write and there is no write here to guard.
- `validateRedirectTarget(updated)`.
- Sets `updated.UpdatedAt = now`; emits one event with `action: string(action.Name())`, the change's `reason`, the `actor`, and `transitionChanges(current, updated)`, and returns `plan.Handover()` as the handover.

**`planRetention`** (`internal/storage/memory/apply.go`)
- `model.Retain(current.Retention(), action, now)` — the legal moves and every rejection reason are the model's transition table.
- **There is no same-state success cell** — re-archiving an archived issue is a rejection, not a quiet no-op — so every planned retention move owes a write.
- Sets retention and `UpdatedAt = now`; emits one event with `retentionChanges(...)`.

**`validateRedirectTarget`** (`internal/storage/memory/apply.go`)
- Target nil and resolution non-nil and `resolution.RedirectsToCanonical()` → `fmt.Errorf("closing as %s requires a canonical target issue to redirect to", *resolution)`.
- Target nil and not redirect-requiring → nil.
- `*target == closing.ID` → `fmt.Errorf("cannot redirect %s to itself", closing.ID)`.
- Target not present → `mustRecord`'s `NotFoundError`.
- Target's retention is `model.Deleted` → `fmt.Errorf("cannot redirect %s to %s: the canonical issue is deleted"...)`.
- **Archived stays legal**, because "duplicate of something already done" is the most common real redirect.

**`planFields`** (`internal/storage/memory/apply.go`) — a pure function of (baseline, patch, actor, now); no clock beyond the stamp handed in, no store, no writes. It applies the patch through `storage.ApplyIssueFields` (`internal/storage/fields.go`), which carries the per-field rules below.
- `Title`, `Description`, `Prompt`, `Plan`, `Assignee`, `Lane` set → `strings.TrimSpace` (the projection inside `ApplyIssueFields`, which refuses no title or lane).
- A `title` or `lane` change row — projected text the issue does not already hold — is admitted by `storage.ParseTitle` / `storage.ParseLane`: `"title is required"`, `"title cannot hold a line break"`, `"lane cannot hold a line break"`. Restating the stored text makes no change row, so nothing parses it.
- `IssueType` set → **refused if it would cross the container/leaf line**: `model.ValidationError{Message: fmt.Sprintf("cannot change issue_type between container (%v) and leaf types: lifecycle capability would change", model.ContainerTypes())}`.
- `Priority` set → assigned as-is.
- `Labels` set → `model.CanonicalizeLabels(*in.Labels)`.
- `patch.statesLabels = (in.Labels != nil)` — **not** the same question as "did the labels change": a patch restating the existing set rewrites the label rows (authorship and timestamps included), while a patch never mentioning labels leaves them as an earlier writer left them.
- If `storage.ApplyIssueFields(baseline, in)` returns no change rows → returns the patch with **no event and no `UpdatedAt` bump**.
- Otherwise sets `patch.issue.UpdatedAt = now` and emits one event with `reason: in.Reason`, `actor`, and the changes. **The field-change event has an empty `action` string**.

**`storage.ApplyIssueFields`** (`internal/storage/fields.go`) — one row per field that actually moved, in the fixed order of `issueFields`: `title`, `description`, `prompt`, `plan`, `issue_type`, `priority`, `assignee`, `lane`, `labels`. `description`, `prompt` and `plan` are the rows declaring `LongText`; the rest declare `ShortText` (`internal/storage/fields.go`).
- `priority` is recorded as `strconv.Itoa(int(...))` — the numeric wire encoding, not the display name.
- `labels` is recorded as `strings.Join(labels, ",")`.
- `topic` is not a field of `UpdateIssueInput`, so no patch writes or records it.

**`storage.ApplyProseFields(provisional, texts merge.ProseTexts)`** (`internal/storage/fields.go`) — states each merged text on an `UpdateIssueInput` (`ProseTitle` → `Title`, `ProseDescription` → `Description`, `ProsePrompt` → `Prompt`, `ProsePlan` → `Plan`) and returns `ApplyIssueFields(provisional, in)`, so `agent_prompt` is recorded as `prompt`. Any other field → error `issue <id>: no editable field for merged prose field "<field>"`.

**`transitionChanges`** (`internal/storage/memory/apply.go`) — `storage.StatusChanges(before, after)` (`internal/storage/changes.go`): rows, in order, for `status` (when `StatusValue()` moved), `closed_at` (RFC3339Nano, `""` when absent), `resolution` (`""` when absent), `redirect_target` (`""` when absent), each only when it moved; then an `assignee` row when the assignee moved. Both engines record a transition and a settle through `StatusChanges`.

**`retentionChanges`** (`internal/storage/memory/apply.go`) — projects both retentions through `model.RetentionTimestamps` and emits `archived_at` and/or `deleted_at` rows (RFC3339Nano) for whichever moved — the same encoding an export carries.

**`writeIssue`** (`internal/storage/memory/apply.go`) — the one place a mutation becomes stored state; copies `title`, `description`, `prompt`, `plan`, `issueType`, `priority`, `assignee`, `lane`, `updatedAt`, `retention`, `status = statusViewOf(issue)`. **`topic`, `id`, and `createdAt` are never written here** — topic is immutable through `Apply`.

**`writeLabels`** (`internal/storage/memory/apply.go`) — replaces the label set when and only when `patch.statesLabels`.

**`statusViewOf`** (`internal/storage/memory/apply.go`) — a container projects to the **zero** `model.StatusView` (the same nothing Dolt stores as a NULL column); a leaf projects `{Value: issue.StatusName(), ClosedAt, Resolution, RedirectTarget}`.

**Optional-value helpers** (`internal/storage/memory/compare.go`) — shared contract: two absent values are equal, absence renders as the empty string, and absence is never conflated with a present zero.
- `timesEqual`, `resolutionsEqual`, `stringsEqual`.
- `formatTime` → `""` for nil, else `time.RFC3339Nano`; `formatResolution` → `""` for nil; `formatString` → `""` for nil.

### 2.9 Comments (`internal/storage/memory/edges.go`)

**`AddComment`**
- `in.Body.Text()` first: a `model.CommentBody` built by `model.ParseCommentBody` is trimmed and non-blank; the zero value, never parsed, → `ValidationError` "comment body is required" before the lock is taken.
- `getIssue(in.IssueID)` → missing issue is `NotFoundError`.
- Comment: `ID: "cmt-" + uuid.NewString()`, `IssueID`, `Body`, `CreatedAt: e.now()`, `CreatedBy: storage.Actor(in.CreatedBy)`.
- Appends and returns `(comment, issue, nil)` — the issue read is the caller's answer too, since a comment never changes the issue row.
- **`AddComment` records no history event.**

**`DeleteComment`**
- `id = strings.TrimSpace(commentID)`; empty → `model.ValidationError` `"comment id is required"`.
- Not found → `storage.NotFoundError{Entity: "comment", ID: id}`.
- Deletes and returns the removed comment.

**`model.Comments().Of(e.rows, issueID)`** — the issue's run of comments, copied, in `model.CommentOrdering`, a non-nil empty slice when there are none; every read of an issue's comments goes through it.

### 2.10 Labels (`internal/storage/memory/edges.go`)

The engine has no label method; the label verbs are `Apply` plans (§1.6), and `apply` moves the rows with `setLabels` on every apply.

**`setLabels`** — the one label write, shared by create and `apply`: a name the issue already holds keeps its row, `CreatedAt` and `CreatedBy` included; a new name gets a row authored by `storage.Actor(createdBy)` at the write's instant; a name the set leaves out loses its row.


### 2.11 Relations (`internal/storage/memory/edges.go`)

**`addRelation`**
1. `RelRelatedTo` with `SrcID == DstID` → `model.ValidationError{Message: "related-to cannot target itself"}`.
2. `in.Type.CanonicalEndpoints(in.SrcID, in.DstID)` normalizes endpoint order.
3. `mustRecord(srcID)` then `mustRecord(dstID)` → `NotFoundError`.
4. If `relationHeld(srcID, dstID, in.Type)` — the edges the write would replace (every edge of the type from src for a single-valued type, the identical edge otherwise) are exactly this one → `storage.RelationExistsError{SrcID, DstID, Type}` naming the canonical endpoints.
5. `storage.RejectNonContainerParentEdge(in.Type, dstID, dst.issueType)`, then `rejectCycle`: for `RelBlockedBy`, `storage.RejectBlocksWithinEpic(e.epicTree(), srcID, dstID)` then `rejectBlocksCycle(srcID, dstID)`; for `RelParentChild`, `rejectParentCycle(srcID, dstID)`.
6. Builds `model.Relation{SrcID, DstID, Type, CreatedAt: e.now(), CreatedBy: storage.Actor(in.CreatedBy)}`.
7. If `in.Type.SingleValuedFromSrc()`, drops every existing edge with the same `SrcID` and `Type` — cardinality is read off the type, not off which method the caller reached for.
8. Appends and returns.

**`rejectBlocksCycle(dependent, dependency)`**
- Self-edge → `model.ValidationError{Message: fmt.Sprintf("blocked-by: %s cannot be blocked by itself", dependent)}`.
- Builds `precedes` = dependency → dependents from all `RelBlockedBy` edges.
- DFS from `dependent`; if `dependency` is reachable → `model.ValidationError` with the long message: `"blocked-by: cannot add %s blocked by %s — %s is already blocked by %s (directly or transitively), so this edge would close a dependency cycle, which has no valid rank order"`.
- Rationale: a rank order is a total order and one honoring every blocked-by edge exists exactly when there is no cycle.

**`RemoveRelation`**
- Canonicalizes endpoints, drops matching edges; **removed == 0** → `storage.NotFoundError{Entity: "relation", ID: fmt.Sprintf("src=%s dst=%s type=%s", srcID, dstID, relType)}`.

**`ListRelationsForIssue`**
- `mustRecord(issueID)` → `NotFoundError`.
- Returns `incidentRelations(issueID)` (either direction, `storage.RelationOrdering`) filtered by the variadic types; **naming no type means every type, never no types**.

**`GetRelationsByIDs`**
- Under the engine lock, reads the status set in force, positions and the rank ancestry once.
- Deduplicates the input ids.
- An id with no record is **simply absent from the map**, not an error.
- For each present id: hydrates the issue, buckets its incident relations, sets `bucketed.Issue = issue`.
- `nil` input yields an empty (non-nil) map.

**`DependencyOrder`**
- Under the engine lock: `listIssues(storage.ListIssuesFilter{IncludeArchived: true, IncludeDeleted: true})`, keeping the issues whose `issue.InPlay()` holds as the live set; returns `storage.NewDependencyOrder(e.rankAncestry(e.snapshot()), storage.LiveDependencies(storage.BlockedByEdges(e.relations), live))` (`internal/storage/memory/edges.go`).

**`ReadIssueGraph`**
- Under one hold of the engine lock: `e.statuses()` (error returned), then `storage.NewIssueGraph` over `e.stored(rec, snap)` for every record and every relation in `e.relations`, with a report that does nothing: the engine has no rank observer (`internal/storage/memory/edges.go`).

**`SetParent`**
- Blank child or parent (after trim) → `model.ValidationError{Message: "child and parent ids are required"}`.
- `ChildID == ParentID` → `model.ValidationError{Message: "child and parent cannot be the same issue"}`.
- Delegates to `addRelation` with `Type: model.RelParentChild` — one validated caller of the single-valued write, so reparenting replaces in one act.

**`ClearParent`**
- `mustRecord(childID)` → `NotFoundError`.
- `clearParent`: `mustRecord(childID)`, `storage.RejectDetachingALeaf`, then `detachParents` drops every `RelParentChild` edge with `SrcID == childID`; **removed == 0** → `storage.RelationAbsentError{SrcID: childID, Type: model.RelParentChild}` (`Satisfied()` true).

**`incidentRelations`** — every edge touching the id in either direction, through `relationsWhere(keep)`: the one read of the edge table that returns edges (incident edges, bulk `Edges`, export) — filter, then sort by `storage.RelationOrdering`.

**`bucketRelations(focalID, relations, snap, set, ancestry)`** — for each relation of a type in `storage.StructuralRelationTypes()`, hydrates its counterpart (the end that is not `focalID`; for a self edge, the issue itself) when it has a record, once per id (a hydration error is returned), then buckets through `storage.BucketRelations(focalID, relations, ends)` (§1.7a): an edge whose counterpart record has vanished is not in the result, and `Children` come back in sibling order. `BlockedBy` and `Blocks` are then sorted by `ancestry.Sort` (tree order).

**`relatedIssues`** — `RelRelatedTo` counterparts only (the other end of the edge), hydrated, sorted by `ancestry.Sort`. It is `GetIssueAdjacency`'s concern alone; peer links stay out of the shared `IssueRelations` shape.


### 2.12 Rank (`internal/storage/memory/rank.go`)

Because the order is a slice, an intent is literally what it says: "above Y" removes the issue and puts it back immediately before Y. **No fractional key, no midpoint, no inversion to repair** (`internal/storage/memory/rank.go`).

**`side`** — `above side = 0`, `below side = 1`; a value the one relative-rank path takes rather than two paths.

**`rankRelative(issueID, targetID, at)`**
- `resolveRankPair`; `detach(move.MovedID)`; `anchor := slices.Index(e.order, move.AnchorID)`; `insertAt(anchor + int(at), move.MovedID)`; returns the move.

**`RankToTop` / `RankToBottom`** — `rankToEdge(issueID, storage.RankTop|RankBottom)` (`internal/storage/memory/rank.go`): `mustRankable` (a missing id is `NotFoundError`; a deleted one → `model.ValidationError` with message `"cannot rank deleted issue %s; restore it first"`), then `orderEdgeFor(placement)`. The ends are the issue's own frame's: the result carries `Frame: e.frameOf(issueID)`, and an issue with no frame-mates returns with `Moved` false. An issue already past the edge among its frame-mates returns with `Moved` false; otherwise it is `detach`ed and inserted at `edge.positionIn` of its frame-mates' positions.

**`RankSet(ids)`**
- `storage.ValidateRankSetIDs(ids)` (`internal/storage/rank.go`, shared with the Dolt store), each refusal a `model.ValidationError`: `len(ids) == 0` → `"rank set: need at least 1 ID to establish order"`; empty id → `"rank set: empty ID in input"`; duplicate id → `"rank set: duplicate ID %q in input"`.
- `mustRankable` per id, unwrapped.
- Builds an ancestor chain per id (missing id → `NotFoundError` from `ancestorChain`).
- `storage.FrameRepresentatives(chains)`; error wrapped as `fmt.Errorf("rank set: %w", err)`.
- `storage.RankSetResolutions(ids, reps)` (`internal/storage/rank.go`, shared with the Dolt store) pairs each id with its representative. **Two named ids collapsing onto one representative is refused** with a `model.ValidationError`: `"rank set: %s and %s both resolve to %s — their relative order is internal to %s and cannot be set against outside issues; run rank set among siblings instead"`.
- Rewrites the frame's own slots in place with `rankSetOrder` — the representatives first, in the order named, then every other frame-mate in its current order; nothing outside the frame moves (`internal/storage/memory/rank.go`).
- Returns one `RankSetResolution{NamedID, RankedID}` per input, in input order.

**`detach`** — `slices.DeleteFunc` on id equality.
**`insertAt`** — `slices.Insert`; **clamps nothing**, deliberately: a clamp would turn a resolution bug into a silent placement at the top of the backlog.

**`resolveRankPair(issueID, targetID)`** — both relative verbs route through this one resolution, so cross-frame semantics cannot drift between above and below.
- `issueID == targetID` → `model.ValidationError` `"cannot rank an issue relative to itself"`.
- `mustRecord(targetID)` **before** `mustRecord(issueID)`.
- Builds both ancestor chains, calls `storage.FrameRepresentatives`.
- Any `storage.FrameRepresentatives` error is returned unwrapped, so a `storage.FrameContainmentError` reaches the caller as itself, whichever side of the pair contains the other.
- Returns `RankMove{MovedID: reps[0], AnchorID: reps[1]}`.

**`ancestorChain(id)`** — self first, root last, following only parents that are still there. Missing id → `NotFoundError`. A parent cycle → `fmt.Errorf("ancestor chain of %s: %w", id, storage.ParentCycleError{Cycle: chain[slices.Index(chain, parent):]})`, the loop from the revisited member up to the last hop.

**`parentOf(childID)`** — among the edges with `SrcID == childID` that `frames` (parent record exists and `storage.Frames` holds: a `RelParentChild` edge whose parent is **not** `model.Deleted`), the lowest parent id, the rule `storage.RankAncestry` lists a two-parent child by. A deleted parent is skipped: work in the trash frames nothing.

**`frames(rel)`** — the parent record exists and `storage.Frames(rel, parent.retention)`; the one rule for `parentOf` and `rankAncestry` alike.

**`storage.FrameContainmentError{ContainerID, ContainedID}`** (`internal/storage/rank.go`, shared with the Dolt store) — `Error()` renders `"%s is inside %s; no comparable frame contains both, so neither can be ranked relative to the other — rank each against its own siblings instead"`; it is a `model.Refusal`.

### 2.13 Bulk / import (`internal/storage/memory/bulk.go`)

**`BulkApply(ctx, prefix, actor, specs)`**
1. `existingTypes` maps each id among `storage.BulkExistingRefs(specs)` that names an issue in `e.issues` to its type; `file, err := storage.ParseBulkFile(specs, existingTypes)` (`internal/storage/import_validate.go`, shared with the Dolt engine) — the entire file is gated before any document is applied, and the gate returns it parsed: `file.Creates` in write order, `file.Reparents`, `file.BlockedBy` and `file.Updates` in file order. Its error is returned as is. The engine parses nothing itself.
2. Everything after the gate runs inside `e.withBatch(fn)` (`memory/engine.go`), under the lock `BulkApply` already holds: it takes `e.state.clone(e.records)` — a deep copy of every issue record, the order, relations, labels, and every record collection's rows (`Registry.CloneSet`: comments, events, plan reviews and purges), which the engine keeps as one `state` value so the copy is taken where the fields are declared — runs `fn`, and puts the copy back if `fn` returns an error. A refused file therefore writes nothing, whichever write refused it, and `BulkApply` returns the zero result beside the error.
3. Per create in `file.Creates`: `e.createIssue(create.Input(batch.resolve(create.Parent), prefix, actor))`. On failure → `fmt.Errorf("bulk: create doc %d: %w", create.Index, err)`. Records into the batch; `result.Created` is the batch's mappings, under `create.LocalID` if set, else under the new real id.
4. **The edges**: `file.WriteEdges(batch.createdIDs, edgeWriter{e, actor})` (`internal/storage/bulk.go`) into the `storage.EdgeStep` `edges`, recorded by `result.RecordEdges(edges)`. `WriteEdges` takes every edge set the file states, in this order: each update document's parent (a set of zero or one), each create's `blocked_by`, each update document's `blocked_by`. For each set it reads `Edges` — `mustRecord` first, so a set on an id naming no issue is a not-found error — resolves its targets with `storage.ResolveRef` against the ids its creates were minted under, and removes, raw, every edge the set drops; a set with nothing to drop or add is held. Only then does it `Add` (`addRelation`) every edge any set introduces, in set order, so the cycle, same-epic and containment rules judge the graph the file ends with, with the hierarchy written before any `blocked-by` edge. An error → `"bulk: %s of %s -> %q: %w"` (`parent` or `blocked_by`; the document as its quoted id or `doc %d`; the target as the file states it).
5. **The ordering**, when `file.RankedIDs(batch.createdIDs)` is non-empty: one `e.rankSet(ranked)` — `RankSet` under the lock `BulkApply` already holds — into `result.Ranked`. On failure → `fmt.Errorf("bulk: rank: %w", err)`.
6. **Updates last**, per `file.Updates` in file order: `e.apply(update.ID, change)`, then `e.notify`. On failure → `fmt.Errorf("bulk: update %q: %w", update.ID, err)`. Appends `issue.ID` to `result.Updated`.
7. Inside a batch `notify` queues each change (`e.hearing`); `withBatch` delivers the queue once the batch lands and drops it on refusal, so a refused file is heard by nobody.

**`ImportTree(ctx, prefix, actor, specs)`**
1. `creates, err := storage.ParseImportTreeFile(specs)` (`internal/storage/import_validate.go`, shared with the Dolt engine) — the parsed creates in write order; its error is returned as is.
2. The creates and their `BlockedBy` run inside `e.withBatch`, as `BulkApply`'s writes do, so a refused tree writes nothing. Per create: `createIssue(create.Input(batch.resolveLocal(create.Parent), prefix, actor))`; failure → `fmt.Errorf("import: create %q: %w", create.LocalID, err)`.
   - Note: `Lane` and `Placement` are not carried from `ImportTreeSpec` (it has no such fields).
3. Second pass over the creates in write order wires `BlockedBy`; failure → `fmt.Errorf("import: blocked_by %q -> %q: %w", create.LocalID, dep, err)`.
4. Returns `ImportTreeResult{Created: batch.createdMappings()}`.

**`wireDependency(dependent, dependency, actor)`** — `addRelation` with `Type: model.RelBlockedBy`, `CreatedBy: actor`.

**`batchIDs`** — `byIndex []string`, `byLocalID map[string]string`, `createdIDs []string` (oldest first: the order the file's edge and rank steps name its creates in).
- `resolve(ref)` — returns the local mapping if present, otherwise **passes the reference through unchanged**; a reference matching nothing local is a real, pre-existing id, and the write that receives it decides whether it is real.
- `resolveLocal(ref)` — plain map lookup; an unresolved reference yields `""`, which the create path reads as "no parent". Validation, not this lookup, is what makes it total.

**`storage.FileCreate`** (`internal/storage/bulk.go`) — one parsed create document: `Index` (its file position), `LocalID`, `Parent` and `BlockedBy` (unresolved references), and the create it writes. `Input(parentID, prefix, actor)` returns that `CreateIssueInput` with the resolved parent, the prefix and the actor filled in.

**`storage.bulkUpdatePatch(doc)`** (`internal/storage/fields.go`)
- Builds `UpdateIssueInput` with `Reason: strings.TrimSpace(doc.Reason)`, then lets each row of `issueFields` set its own pointer from the document.
- `Title`, `Description`, `Prompt`, `Plan`, `Assignee`, `Lane`, `Labels` pass through as the document's pointers; trimming is the field's write in `ApplyIssueFields`.
- `IssueType` and `Priority` are parsed by `model.ParseIssueType` / `model.ParsePriority`; a parse error → `fmt.Errorf("has invalid %s %#v: %w", key, raw, err)` with `key` `type` / `priority`.
- The engine applies `storage.Change{Actor: actor, Fields: patch}` — **an update document never carries an Action**.

**`storage.ParseBulkFile(specs, existingTypes)`** / **`storage.ParseImportTreeFile(specs)`** (`internal/storage/import_validate.go`) — run `parseBulkSpecs` / `parseImportTreeSpecs`, then `storage.writeOrder(format, specs, refsOf)` (`internal/storage/import_validate.go`) with `format` `"bulk"` / `"import"` and each spec's references as `Parent` followed by `BlockedBy`. In a bulk file a `parent` or `blocked_by` resolves to a document by its `local_id`, then by an update document's `id`, so a create blocked by an issue the file reparents is judged where the file puts it. `ParseBulkFile` then refuses a `parent: ""` on an update whose stored type is not a container, by `storage.RejectDetachingALeaf` → `"bulk: parent of %q -> %q: %w"`, before any write. Every refusal either returns is a `model.ValidationError`; the `%w` rows below wrap the containment helpers' own `ValidationError`.

`storage.writeOrder(format, specs, refsOf)` (`internal/storage/import_validate.go`) — DFS topological sort over intra-file references only. States `unvisited`/`visiting`/`done`; re-entering `visiting` → `model.ValidationError{Message: fmt.Sprintf("%s: cycle detected involving %q", format, localIDs[i])}`. A reference matching no local_id is not an edge.

**`storage.parseBulkSpecs`** (`internal/storage/import_validate.go`)
- Empty input → `"bulk: no issues in input"`.
- Per doc: `id`, `local_id`, `parent` must have no surrounding whitespace → `"bulk: doc %d %s %q has surrounding whitespace"`.
- Each `blocked_by` entry, on a create or an update: no surrounding whitespace; an entry naming the document itself — its `id` on an update, its `local_id` on a create — → `"bulk: doc %d (%q) cannot depend on itself"`; an entry named twice → `fmt.Errorf("bulk: doc %d: %w", i, err)` around `"blocked_by names %q twice"`.
- `Labels` set → parsed by `model.CanonicalizeLabels`, the parser either write runs; its refusal → `fmt.Errorf("bulk: doc %d: %w", i, err)`.
- `ID != ""` → `parseBulkUpdateDoc`; duplicate `ID` → `"bulk: duplicate id %q"`.
- Else → `parseBulkCreateDoc`, whose parsed create is kept; duplicate non-empty `LocalID` → `"bulk: duplicate local_id %q"`.
- Second pass over the create documents: a non-container type with `Parent == ""` → `fmt.Errorf("bulk: doc %d: %w", i, storage.RejectLeafWithoutParent(...))`; a `Parent` naming a create document in the file whose type is not a container → `fmt.Errorf("bulk: doc %d: %w", i, storage.RejectParentThatIsNotAContainer(...))`; a `Parent` matching no `local_id` is left to `createIssue`.

**`parseBulkCreateDoc`** (`internal/storage/import_validate.go`)
- `storage.ParseTitle(Title)` and `storage.ParseLane(Lane)` refuse → `fmt.Errorf("bulk: doc %d: %w", i, err)`.
- `Topic == nil` → `"bulk: doc %d missing topic"`; otherwise parsed by `issueid.NormalizeTopicForCreate`, the parser `CreateIssue` runs; its refusal → `fmt.Errorf("bulk: doc %d: %w", i, err)`.
- Missing `IssueType` → `"bulk: doc %d missing type"`.
- Unparseable type → `fmt.Errorf("bulk: doc %d: %w", i, invalidValue("type", *spec.IssueType, err))`, so it reads `bulk: doc 0: has invalid type "ghost": issue type must be …`; unparseable priority (when set) → the same around `invalidValue("priority", *spec.Priority, err)`. `invalidValue` (`internal/storage/fields.go`) is the `has invalid %s %#v: %w` an update document's refusal also wraps.
- `Reason != ""` on a create → `"bulk: doc %d sets reason without id (reason only applies to updates)"`.
- The create it returns: the parsed Title and Lane; Topic `strings.TrimSpace`'d; Description/Prompt/Assignee/Labels from `valueOr(ptr, zero)`; Priority `model.PriorityNormal` when the doc sets none. **`Placement` is left at its zero value**, so a batch keeps its file order in the ranked order, whichever authored format the file is.

**`parseBulkUpdateDoc`** — refuses the fields an update document has no business setting, which no update makes, and otherwise returns the update's patch:
- `LocalID != ""` → `"bulk: doc %d (id %q) sets local_id; local_id only applies to new tickets"`.
- `Topic != nil` → `"... sets topic; topic is immutable and update cannot change it"`.
- A `bulkUpdatePatch` error → `fmt.Errorf("bulk: doc %d (id %q): %w", i, spec.ID, err)`, so an invalid type reads `bulk: doc 0 (id "x"): has invalid type "ghost": issue type must be …`.
- A stated `Parent` (non-nil) becomes a `storage.FileReparent{ID, Parent}` in `file.Reparents`; `""` clears. A stated `BlockedBy` (non-nil) becomes a `storage.FileBlockedBy{ID, BlockedBy}` in `file.BlockedBy`; `[]` empties the set. `bulkUpdatePatch(spec).IsEmpty()` with no `parent`, no `blocked_by` and no `rank` → `"bulk: doc %d (id %q) has no fields to update, no parent, no blocked_by and no rank"`; a document stating only `parent`, `blocked_by` and/or `rank: top` writes no `BulkUpdate`, and one that also states a `reason` → `"bulk: doc %d (id %q) sets reason but changes no field; reason annotates a field change, and parent, blocked_by and rank write none"`. A `rank` other than `top` → `"bulk: doc %d: rank %q is not a placement; …"`. Updatable fields are exactly the rows of `issueFields`: `Title`, `Description`, `Prompt`, `Plan`, `IssueType`, `Priority`, `Assignee`, `Labels`, `Lane`.

**`storage.parseImportTreeSpecs`** (`internal/storage/import_validate.go`) — returns each spec parsed, its type and priority the ones the create writes
- Empty → `"import: no issues in input"`.
- Blank `LocalID` → `"import: spec %d missing local_id"`; untrimmed → `"import: spec %d local_id %q has surrounding whitespace"`.
- `storage.ParseTitle(Title)`, `issueid.NormalizeTopicForCreate(Topic)` or `model.CanonicalizeLabels(Labels)` refuses → `"import: spec %q: %w"`, the parsers `CreateIssue` runs.
- Invalid type or priority → `"import: spec %q: %w"` around `invalidValue("type", …)` / `invalidValue("priority", …)`.
- Duplicate `LocalID` → `"import: duplicate local_id %q"`.
- Second loop: `Parent` untrimmed → error; **`Parent` must name a spec in the file** → `"import: spec %q references missing parent %q"`; a `Parent` whose spec is not a container → `"import: spec %q: %w"` around `storage.RejectParentThatIsNotAContainer`; a non-container spec with no `Parent` → `"import: spec %q: %w"` around `storage.RejectLeafWithoutParent`.
- Each `BlockedBy` entry: untrimmed → error; self-reference → `"import: spec %q cannot depend on itself"`; **must name a spec in the file** → `"import: spec %q references missing blocked_by %q"`.
- So: **`ImportTree` references must all resolve inside the file; `BulkApply` references may resolve to pre-existing real ids.**

### 2.14 `Export` (`internal/storage/memory/export.go`)

- Locks, then builds issues via `listIssues(ListIssuesFilter{IncludeArchived: true, IncludeDeleted: true})` — **the WHOLE store**, out-of-flow work included, because an export honoring the listing default would silently drop exactly the rows a diff exists to notice.
- Labels: flattened from the `labels` map, then sorted by `(IssueID, Name)` via `cmpThen`.
- Builds `model.Export{Version: model.ExportVersion (7), WorkspaceID: e.workspaceID, ExportedAt: e.clock.Now(), Issues, Relations: e.relationsWhere(all), Labels}`, then sets every record collection through `e.records.ExportSet(e.rows, &export)` and returns it.
- `Relations` come back sorted by `storage.RelationOrdering` (`relationsWhere` keeping every row); each record collection is a copy in its declaration's order — `Comments` by `model.CommentOrdering`, `Events` in `(created_at, id)` order, `PlanReviews` copied with their `Laws` slices and sorted by `model.PlanReviewOrdering` (`created_at` instant, then id), `Purges` in issue-id, then birth order (`internal/model/record_collections.go`); `Issues` in rank order; `Labels` in `(issue, name)` order.
- Every collection comes back in a total order so two stores holding the same facts serialize to the same bytes rather than to the same multiset.

### 2.14a `Purge` (`internal/storage/memory/purge.go`)

- Locks `e.mu` for the whole operation, so no reader sees the issue half gone.
- Not a key of `e.issues` → `storage.NotFoundError{Entity: "issue", ID: id}`.
- `storage.RejectPurgeOfOccupiedContainer(id, e.detachedChildren(id))` — `detachedChildren` returns one `storage.DetachedChild` per `RelParentChild` relation whose `DstID` is the issue, whatever the child's retention, with the child's type and `parentsLeftWithout(child, id)` — its count of other `RelParentChild` relations (`internal/storage/memory/edges.go`), the same count `RemoveRelation`'s detach check reads.
- Removes, counting each: the issue's comments, events and plan reviews (each counted by the length of its run in `e.rows`, then every owned record collection's rows of the issue removed by `e.records.CutSet`); relations with `SrcID == id` or `DstID == id` (`dropRelations`, which counts through `removeWhere`, `internal/storage/memory/edges.go`); the issue's label set (counted by its length); its entry in `e.order` (`detach`); its `e.issues` record.
- Builds `model.Purge{IssueID: id, IssueCreatedAt: <the record's createdAt>, PurgedAt: e.clock.Now(), PurgedBy: in.Actor}` before removing the `e.issues` record, appends it to the purge run (`model.Purges().In(e.rows)`), and returns it in `storage.PurgeResult` with the five counts.

### 2.14b `ApplyConfig` (`internal/storage/memory/config_apply.go`)

- Under the engine lock: `storage.PlanApply` plans the apply against the config in force (`model.InForce`) and the store's heads, over every issue hydrated under the status set that config puts in force; its refusal fails the apply before anything is written.
- The apply is filed; then, for each settle in id order, one event with `action: model.ActionSettle` (`"settle"`), `reason: storage.ConfigApplySettleReason(<apply id>)`, `actor: in.By` and `storage.StatusChanges(settle.Before, settle.After)`, stamped past the newest instant in the ticket's lane family, and the ticket is written at its new status with that stamp as `UpdatedAt` — all inside the one hold, so no reader sees the apply beside a ticket in a status it renamed or removed.
- Returns the `model.ConfigApplied` and `model.SettleRecords(settles)`, one `model.StatusSettle` per settle.

### 2.15 Capabilities offered by the memory engine

- **None of the seven.** No remote to sync with, no divergence to reconcile, no history to check point, no faults of its own making to repair, no schema to migrate, no engine-native language for a raw statement. `storage.Offered` reports the empty set (`internal/storage/memory/doc.go`).
- Tested: `Offered(engine)` is empty; every `Capability.OfferedBy` is false; `storage.Sync.Of(engine)` returns an `UnsupportedError` with `Capability == "sync"` and a non-empty `Engine` (`internal/storage/memory/capabilities_test.go`).
- `var _ storage.Store = (*Engine)(nil)` — a contract method added or a signature moved stops the engine compiling (`internal/storage/memory/engine.go`).

### 2.16 Behaviors the memory engine deliberately copies from Dolt rather than improving

Stated in `internal/storage/memory/doc.go`:
1. History comes back ordered by `(created_at, id)` rather than by recording order. Event ids are random, so on a coarse clock both engines can hand back a title change ahead of the creation that preceded it (`internal/storage/memory/doc.go`).
- Nothing is shared with the Dolt engine — not the field-patch diff, the transition planner, the frame resolution, or the atomic bulk apply — deliberately, because two engines calling one implementation would destroy the proof the conformance suite provides (`internal/storage/memory/doc.go`).

---

## PART 3 — `internal/storage/conformance` (what the suite requires of any backend)

### 3.1 Harness

- `NewEngine func(t *testing.T) storage.Store` — mints a fresh, empty engine for one case, already registered for cleanup. Every case gets its own store (`internal/storage/conformance/conformance.go`).
- `Run(t, newEngine)` walks the `cases` table, running each as a subtest with `context.Background()` and a fresh engine (`internal/storage/conformance/conformance.go`).
- `engineCase{name string; run func(t, ctx, st)}` — the suite is a table walked by one loop; adding a statement is adding data (`internal/storage/conformance/conformance.go`).
- `const prefix = "conf"` — every case creates under this cosmetic prefix; **cases assert on ids only by comparing ids the engine returned, never by predicting their shape** (`internal/storage/conformance/conformance.go`).
- `mustCreate` forcibly sets `in.Prefix = prefix` on every create (`internal/storage/conformance/conformance.go`).
- Rule for what may be asserted: only what a caller can observe through the contract; no case may reach past the interface into engine internals (`internal/storage/conformance/conformance.go`).
- Dolt's behavior is the tiebreak where a behavior was ambiguous; where the second engine answered better, it was moved to match rather than the contract moved to meet it (`internal/storage/conformance/conformance.go`).

### 3.2 The 106 registered cases (`internal/storage/conformance/conformance.go`)

`create_read_roundtrip`, `create_defaults`, `create_requires_title`, `an_update_moving_a_title_or_lane_onto_a_line_break_is_refused`, `restating_the_stored_title_and_lane_is_no_change`, `create_normalizes_topic`, `create_under_missing_parent_is_not_found`, `get_missing_issue_is_not_found`, `apply_field_patch`, `an_assignee_no_filter_can_select_is_refused`, `apply_status_transition`, `apply_missing_issue_is_not_found`, `apply_to_container_is_refused`, `apply_to_frozen_names_the_thaw`, `container_state_follows_live_children`, `history_records_mutations`, `a_move_records_its_event`, `verbs_follow_categories_under_a_custom_set`, `an_apply_carries_tickets_onto_its_statuses`, `an_apply_refuses_a_rename_across_categories`, `every_editable_field_records_history`, `a_new_checkout_taking_a_ticket_records`, `a_reported_handover_is_the_one_recorded`, `an_event_holds_its_changes_in_key_order`, `a_write_on_a_slow_clock_sorts_after_the_history_it_saw`, `a_stamp_is_past_the_newest_instant_not_the_newest_spelling`, `one_issues_history_matches_the_whole_log`, `list_defaults_to_rank_order`, `list_filters_select`, `list_by_parent`, `list_hides_archived_and_deleted`, `list_sorts_and_limits`, `list_breaks_sort_ties_by_id`, `list_orders_by_each_value_key`, `list_sorts_status_by_derived_state`, `stamps_come_from_the_clock_the_engine_was_given`, `list_orders_timestamps_by_instant_not_spelling`, `events_are_totally_ordered`, `relations_and_comments_are_totally_ordered`, `adjacency_holds_what_its_edges_name`, `the_graph_answers_as_the_engine_does`, `tree_order_reads_containers_a_row_does_not_show`, `rank_intents_reorder`, `rank_intents_resolve_across_frames`, `rank_to_edge_stays_inside_its_frame`, `rank_to_edge_ignores_a_deleted_frame_mate`, `create_at_top_files_inside_its_frame`, `create_at_top_of_an_empty_frame_takes_a_distinct_key`, `placing_at_a_frame_edge_keeps_the_key_beside_its_frame`, `a_relative_move_keeps_every_rank_distinct`, `rank_set_imposes_order`, `rank_set_stays_inside_its_frame`, `rank_set_over_a_whole_frame_permutes_its_keys`, `rank_set_from_mid_frame_leads_it`, `rank_verbs_refuse_a_deleted_issue`, `a_container_lists_before_everything_inside_it`, `close_redirects_to_a_canonical`, `follow_ups_link_both_ways`, `a_purge_removes_the_issue_and_everything_it_owns`, `a_purge_refuses_a_container_that_holds_tickets`, `a_purge_of_a_missing_issue_is_not_found`, `a_purged_id_is_never_minted_again`, `comments_roundtrip`, `a_plan_review_judges_one_version`, `a_config_apply_is_decided_against_the_config_in_force`, `labels_roundtrip`, `relations_roundtrip`, `relations_batch_buckets_edges`, `parent_by_child_maps_every_child`, `a_lane_family_is_the_issue_and_what_is_filed_beside_it`, `a_lane_family_reads_what_the_backlog_reads`, `rank_inversions_read_tree_order`, `interleaved_epics_hold_no_rank_inversion`, `parent_wiring`, `every_ticket_lives_inside_a_container`, `an_import_file_that_breaks_a_rule_is_refused_whole`, `an_import_file_refused_at_a_write_writes_nothing`, `the_hierarchy_stays_a_tree`, `blocks_never_runs_along_the_hierarchy`, `blocks_never_orders_two_leaves_of_one_epic`, `topics_derive_from_issues`, `issue_identities_cover_every_row`, `export_carries_whole_store`, `bulk_apply_creates_and_updates`, `bulk_file_orders_its_rank_top_documents`, `bulk_file_ranks_a_create_at_the_top_of_its_epic`, `a_bulk_file_reparents_its_update_documents`, `a_bulk_file_read_out_of_the_store_goes_back_in_as_a_no_op`, `a_read_out_file_keeps_what_other_writers_changed`, `a_bulk_file_stating_a_parent_cycle_writes_nothing`, `a_refused_reparent_applies_no_document`, `a_bulk_file_is_judged_on_the_hierarchy_it_ends_with`, `a_bulk_file_clears_a_parent_with_an_empty_one`, `a_bulk_file_ranks_issues_in_the_frame_it_moves_them_to`, `a_bulk_file_judges_its_blocked_by_on_the_hierarchy_it_ends_with`, `a_bulk_file_wires_a_dependency_chain_across_existing_issues`, `a_bulk_file_closing_a_dependency_cycle_changes_nothing`, `a_bulk_file_replaces_a_blocked_by_set_whole`, `a_bulk_file_stating_blocked_by_on_a_missing_issue_is_refused`, `a_bulk_file_judges_an_updates_blocked_by_on_the_hierarchy_it_ends_with`, `a_bulk_file_refusal_names_the_target_as_the_file_states_it`, `import_tree_maps_local_ids`, `attribution_stamps_events`, `observers_hear_every_change`, `local_issue_count_tracks_creates`, `a_create_is_written_by_its_actor`.

### 3.3 Every enforced invariant, by case

**`create_read_roundtrip`**
- Surrounding whitespace is stripped on the way in for `Title`, `Description`, `Prompt`, `Plan`.
- A `GetIssue` read returns the *same* record, field for field: `ID`, `Title`, `Description`, `Prompt`, `Plan`, `Topic`, `Assignee`, `Lane`, `IssueType`, `StatusName()`.
- A create with `IssueType: model.TypeBug` reads back `bug`, and `StatusName()` is `open`.
- `Priority` survives as `PriorityUrgent`.
- `Labels: []string{"perf"}` reads back as `["perf"]`.
- `Rank` is non-empty — every issue must land somewhere in the order.

**`create_defaults`**
- Unspecified `IssueType` → `model.TypeTask`.
- New issue's `StatusName()` is `open`, the default set's first not-started status.
- Unspecified `Priority` → `model.PriorityNormal`.
- Default placement **appends**: a second create files below the first.
- `Placement: storage.RankTop` leads the whole order.

**`create_requires_title`**
- Both `""` and `"   "` are rejected; the trim happens before the requirement.

**`create_normalizes_topic`**
- `"  Renderer Cleanup  "` is stored as `"renderer-cleanup"`.
- `ListTopics` then returns exactly `["renderer-cleanup"]`.
- These topics are refused at create: `""`, `"   "`, `"ab"` (too short), `"-!-"`.

**`create_under_missing_parent_is_not_found`**
- Creating with `ParentID: "no-such-issue"` returns `NotFoundError` with `Entity == "issue"`.

**`get_missing_issue_is_not_found`**
- Both `GetIssue` and `GetIssueDetail` on a missing id return `NotFoundError{Entity: "issue"}`.

**`apply_field_patch`**
- A `Change` with `Fields{Title, Priority, Reason}` returns the updated values.
- A field the patch never mentions (`Assignee`) is untouched — the whole reason the patch is pointers.
- The patch persists: a subsequent `GetIssue` shows the new title.

**`an_assignee_no_filter_can_select_is_refused`**
- Fixture: epic `epic` with `issue` (assignee `ada`) under it. Each of these is a `model.ValidationError`: `CreateIssue` with `Assignee: "Doe, J"`; `Apply` of a field update setting `Assignee` to `"Doe, J"`; `Apply` of `Start{Assignee: "Doe, J"}`.
- Afterwards the issue count (listing with `IncludeDeleted` and `IncludeArchived`) is unchanged, and `issue` still has assignee `ada` and status `open`.

**`apply_status_transition`**
- `model.Start{Assignee: "ada"}` → `StatusName() == plan` and `Assignee == "ada"`; Start is the one action that rewrites ownership.
- `model.Done{}` → `StatusName() == closed`.
- `model.Reopen{}` → `StatusName() == open`.

**`apply_missing_issue_is_not_found`**
- `Apply` on a missing id returns `NotFoundError{Entity: "issue"}`.

**`apply_to_container_is_refused`**
- Applying `model.Start` to an epic with children returns a `model.ContainerActionError` whose `.ID` is the epic's id.

**`apply_to_frozen_names_the_thaw`**
- For each of `Archive{}` and `Delete{}`: an epic, then a child of it, then the action applied to the child; `Apply(child, Reopen{})` is a `model.FrozenIssueError`.
- Its message is exactly ``issue <id> is archived, so its status cannot change: run `lit unarchive <id>` first`` after `Archive{}`, and ``issue <id> is deleted, so its status cannot change: run `lit restore <id>` first`` after `Delete{}`.

**`container_state_follows_live_children`**
- Epic with two children, one `Done` → epic derives `active`.
- Archiving the unfinished child takes it out of the epic's reading → epic derives `finished`.
- Archiving the epic itself freezes its reading: every child counts again, so the epic reverts to `active` — the category it had when it left.

**`history_records_mutations`**
- A pure no-op `Apply` (no action, no fields) writes **no** events.
- A status action whose target category AND resulting claimant already hold is the same no-op: a repeated `Start{Assignee:"ada"}` writes no event.
- A same-category start naming a NEW owner (the reclaim path) **does** record, and the assignee becomes the new owner.
- Every event's `IssueID` matches the issue mutated.
- A field write records a change row with `Field == "title"`.
- Events are oldest-first by `CreatedAt`.

**`a_move_records_its_event`** (default status set)
- Fixture: epic `epic` with `issue` under it. `Move{To: "impl"}` on the open `issue` is a `model.CategoryMoveError`, and the ticket stays `open`.
- After `Start{Assignee: "ada"}`, the status is `plan`.
- `Move{To: "review"}` writes exactly one event; the event with action `move` carries the one change `{Field: "status", From: "plan", To: "review"}`; the returned `UpdatedAt` is the pinned clock's instant; the status reads `review`.
- `Move{To: "review"}` again succeeds and writes no event. `Move{To: "impl"}` with the clock unmoved succeeds: it is stamped past the move it was planned against.
- `Move{To: "bogus"}` is a `model.UnknownStatusError`; `Move{To: "impl"}` on `epic` is a `model.ContainerActionError`.
- After `Reopen`, `Move{To: "impl"}` is a `model.CategoryMoveError`; after a later `Start`, the status is `plan` again, whatever status the earlier run reached.

**`verbs_follow_categories_under_a_custom_set`** (`internal/storage/conformance/statuses.go`)
- Fixture: the set `not_started = ["todo", "icebox"]`, `active = ["doing", "qa"]`, `finished = ["shipped", "dropped"]`, applied with `configtest.Apply`; epic `epic` with `work` and `idle` under it. A create enters `todo`.
- `Start` enters `doing`. `Move{To: "doing"}` on `idle` (not started) is a `model.CategoryMoveError`; `Move{To: "icebox"}` on it lands. `Move{To: "qa"}` on `work` lands, and a second `Start` keeps it in `qa`. The epic derives `active`.
- `Statuses: CategoryCriteria(active)` lists `[epic, work]`; the name criterion `qa` lists `[work]`; the name criterion `review`, which this set does not define, is a `model.UnknownStatusError`.
- `Done` enters `shipped` with a close time and no resolution; `Move{To: "dropped"}` keeps the close time; `Reopen` enters `todo` with no close time; `Close{Wontfix}` on `idle` enters `shipped` with its resolution.

**`an_apply_carries_tickets_onto_its_statuses`** (`internal/storage/conformance/statuses.go`)
- Fixture: four children of one epic: `renamed` started and moved to `review`, `removed` started and moved to `merge`, `closed` closed `wontfix`, `kept` left `open`. `ApplyConfig` with `active = ["plan", "impl", "qa"]`, `finished = ["shipped"]` (the default `open` kept) and `[statuses.renamed_from] qa = ["review"]`.
- `ApplyConfig` returns the settles `{renamed, review → qa}`, `{removed, merge → plan}` and `{closed, closed → shipped}`, in id order.
- Afterwards `renamed` is in `qa`, `removed` in `plan` (the first active status), `closed` in `shipped`, finished, with the close time and resolution it had, and `kept` is still `open`.
- Each moved ticket has exactly one `settle` event, carrying the one change `{Field: "status", From: <old>, To: <new>}`; `kept` has none.

**`an_apply_refuses_a_rename_across_categories`** (`internal/storage/conformance/statuses.go`)
- Fixture: one child of an epic, started and moved to `review`. `ApplyConfig` with `finished = ["shipped"]` and `[statuses.renamed_from] shipped = ["review"]`.
- The apply is refused naming `"review" is active and "shipped" is finished`; the config in force is unchanged and the ticket is still in `review`.

**`every_editable_field_records_history`**
- For each of nine fields, a fresh `TypeTask` child of one epic is created and given a one-field `UpdateIssueInput` patch (`Actor: "ada"`); each `Apply` succeeds.
- After each patch, the change rows across all of that issue's `ListEvents` include a `FieldChange` whose `Field` is the patched field name.
- That row's `To` is the expected value: `title` → `"retitled"`, `description` → `"described"`, `prompt` → `"render at 1024x768"`, `plan` → `"drop the cache"`, `issue_type` (`model.TypeBug`) → `"bug"`, `priority` (`model.PriorityUrgent`) → `"1"`, `assignee` → `"ada"`, `lane` → `"left"`, `labels` (`["beta"]`) → `"beta"`.

**`a_new_checkout_taking_a_ticket_records`**
- An epic and a child; `AttributeTo("checkout-a")`, then `Start{Assignee: "ada"}` (`Actor: "ada"`) on the child. A second identical `Start` from the same checkout leaves the `ListAllEvents` count unchanged.
- After `AttributeTo("checkout-b")` and the same `Start{Assignee: "ada"}`, `ListAllEvents` contains an event whose `Attribution.Stream() == "checkout-b"`.
- The last such event has `IssueID == child.ID`.
- The last such event has `Action == "start"` (`model.ActionStart`).

**`one_issues_history_matches_the_whole_log`**
- Fixture: the clock pinned to one instant, so only the id tie-break orders the events; an epic, then children `subject` and `other`; for each title `"one"`, `"two"`, `"three"` in turn, a title patch to `subject` then to `other` (six patches, three per issue), then `Start{Assignee: "ada"}` on each.
- The case fatals if every event in `ListAllEvents` belongs to `subject`.
- `ListEvents(subject)` returns, by event `ID` and in order, exactly the `ListAllEvents` events with `IssueID == subject.ID`, sorted by `model.EventOrdering`.

**`list_defaults_to_rank_order`**
- Three creates come back in creation order — an unsorted listing is rank ascending with ties broken by id, and `lit backlog` is this order.

**`list_filters_select`** — each filter is asserted to select exactly the listed ids:
| Filter | Expected |
|---|---|
| `Statuses: CategoryCriteria(active)` | the epic and the started task — a category matches the epic its children make active |
| `IssueTypes: [bug]` | the bug |
| `ExcludeIssueTypes: [bug]` | the task |
| `Assignees: ["grace"]` | the task |
| `IDs: [bug.ID]` | the bug |
| `SearchTerms: ["widget"]` | the bug — matches title |
| `SearchTerms: ["parser"]` | the task — **search matches topic too** |
| `LabelsAll: ["perf","ui"]` | the bug — conjunctive |
| `LabelsAll: ["perf","absent"]` | nothing — a label the issue lacks excludes it |
| `HasComments: &true` | the commented bug |
| `UpdatedBefore: now+1h` | both |
| `UpdatedAfter: now+1h` | nothing |
| `UpdatedAfter: now-1h` | both |
| `IssueTypes:[bug] + Assignees:["grace"]` | nothing — **criteria AND across axes**, so no caller can widen a listing by adding a criterion |
| `Assignees: ["ada","grace"]` | both — **a slice ORs within itself** |

**`list_by_parent`** — fixture: two epics, two children under the first, a grandchild under the second child, a cousin under the other epic, and one parentless issue; the first child is started:
| Filter | Expected |
|---|---|
| `ParentIDs: [epic]` | the two children, in rank order — not the grandchild |
| `ParentIDs: [second]` | the grandchild |
| `ParentIDs: [cousin]` | nothing |
| `ParentIDs: [epic, other]` | both children and the cousin — **a slice ORs within itself** |
| `ParentIDs: [epic]` + `Statuses: CategoryCriteria(active)` | the started child — criteria AND across axes |

`ParentIDs: [epic, "no-such-issue"]` → `NotFoundError{Entity: "issue"}`, not an empty listing.

**`list_hides_archived_and_deleted`**
- Default listing shows only live issues.
- `IncludeArchived: true` → live + archived.
- `IncludeDeleted: true` → live + deleted.
- Both → all three.
- Expected order in each case is creation order (live, archived, deleted), i.e. rank order is preserved across the retention filter.

**`list_sorts_and_limits`**
- `SortBy: [{title}]` ascending, `{title, Desc:true}` descending.
- `Limit: 2` returns the **head** of the ordered result, not a sample.
- `Limit: 0` is the absence of a limit, not a limit of zero.
- Sorting by an unknown field (`"nonsense"`) is an error.

**`list_breaks_sort_ties_by_id`**
- Four issues sharing one title, the epic included: the result is ordered by id ascending.
- Descending on the named key leaves the id tie-break **ascending**.
- `SortBy: [{id, Desc: true}]` → the four ids in descending order.

**`list_orders_by_each_value_key`**
- One pair per key, under one epic. In each pair `second` is created with the clock pinned to `2026-01-01T00:00:00.12Z`, then `first` at `2026-01-01T00:00:00.123456789Z`; every other value a key reads is equal. Listings are narrowed to the pair and take `created_at` as their second key, in the first key's direction.
- `title`: `"Zeta"` / `"alpha"`. `assignee`: `"Zed"` / `"ada"`. `topic`: `alpha` / `beta`. `type`: `bug` / `task`. `priority`: `normal` / `urgent` (first / second).
- `SortBy: [{key}, {created_at}]` → first, second; `[{key, Desc: true}, {created_at, Desc: true}]` → second, first.

**`list_sorts_status_by_derived_state`**
- Fixture: epic `home` with children `closedLeaf` (then `Done{}`) and `openLeaf`; a second epic with one child that is then `Start{Assignee: "ada"}`. The second epic's `Category()` is `active`.
- `ListIssues{IDs: [closedLeaf, openLeaf, epic], SortBy: [{status}]}` → openLeaf, epic, closedLeaf — categories in the order work moves through them.
- The same with `{status, Desc: true}` → closedLeaf, epic, openLeaf.

**`stamps_come_from_the_clock_the_engine_was_given`**
- With the clock pinned to `2026-01-01T00:00:00.12Z` before an epic and then a child of it are created, the child's returned `CreatedAt` equals the pinned instant (`time.Time.Equal`).
- The returned `UpdatedAt` equals the pinned instant.
- The `CreatedAt` read back through `GetIssue` equals the pinned instant.

**`list_orders_timestamps_by_instant_not_spelling`**
- Fixture: an epic on the unpinned clock; then, under it, `newer` created with the clock pinned to `2026-01-01T00:00:00.123456789Z`, then `older` created with the clock pinned to `2026-01-01T00:00:00.12Z`. A description patch then moves `newer`'s `UpdatedAt` to `2026-01-01T00:00:00.13Z` and `older`'s to `2026-01-01T00:00:00.1300001Z`. Listings are narrowed to `IDs: [older, newer]`.
- `SortBy: [{created_at}, {updated_at}]` → older, newer; `[{created_at, Desc: true}, {updated_at, Desc: true}]` → newer, older.
- `SortBy: [{updated_at}, {created_at}]` → newer, older; `[{updated_at, Desc: true}, {created_at, Desc: true}]` → older, newer.

**`events_are_totally_ordered`**
- After a create plus three title changes, `ListAllEvents` returns at least 4 events.
- The sequence never steps backwards under `cmp.Or(CreatedAt.Compare, strings.Compare(ID))` — the property that holds tie or no tie.

**`rank_intents_reorder`**
- Three creates → order a, b, c.
- `RankAbove(c, a)` → order c, a, b; the returned `RankMove` is the inputs unchanged for frame-mates.
- `RankBelow(c, b)` → order a, b, c.
- `RankToTop(b)` → order b, a, c.
- `RankToBottom(b)` → order a, c, b.
- `RankAbove` with a missing anchor is an error; `RankToTop` of a missing issue is an error.

**`rank_intents_resolve_across_frames`**
- `RankAbove(child_of_epic, standalone)` succeeds and reports `MovedID == epic.ID`, `AnchorID == standalone.ID`.
- Nothing inside the epic is reordered, and the epic precedes the standalone in the listing.
- `RankAbove(child, its own epic)` is an error.
- `RankBelow(epic, its own child)` is an error.

**`rank_to_edge_stays_inside_its_frame`**
- Fixture: an epic, children `first` then `second`, then a second top-level epic `standalone`. `RankToTop(second)` returns `RankEnd.Frame == storage.Frame(epic.ID)` and `Moved == true`.
- In the default listing afterwards, `second` precedes `first`, and `epic` precedes `standalone`.
- A repeated `RankToTop(second)` returns `Moved == false` and `Frame == storage.Frame(epic.ID)`.
- A new epic `lone` with one child `only`: `RankToTop(only)` and `RankToBottom(only)` each return `Moved == false` and `Frame == storage.Frame(lone.ID)`.

**`rank_to_edge_ignores_a_deleted_frame_mate`**
- Fixture: an epic with children `gone`, `lead`, `tail` in that order; `Delete{}` applied to `gone`. `RankToTop(lead)` returns `Moved == false`.
- It returns `Frame == storage.Frame(epic.ID)`.
- In the default listing, `lead` precedes `tail`.

**`create_at_top_files_inside_its_frame`**
- Fixture, in creation order: epic `outsider`, epic `firstEpic`, `firstChild` under it, epic `secondEpic`, `secondChild` under it, then `firstLead` under `firstEpic` and `secondLead` under `secondEpic`, both with `Placement: storage.RankTop`. No two issues in the default listing share a non-empty `Rank`.
- `firstLead` precedes `firstChild`; `secondLead` precedes `secondChild`.
- `firstLead` precedes `secondLead`.
- `firstChild` precedes `secondChild`.
- A further parentless epic `topLead` created with `Placement: storage.RankTop`: no two listed issues share a non-empty `Rank`, and `topLead` precedes both `outsider` and `firstEpic`.

**`create_at_top_of_an_empty_frame_takes_a_distinct_key`**
- Fixture, in creation order: epics `first`, `epic`, `trailing`; then `only` under `epic` with `Placement: storage.RankTop`. No two issues in the default listing share a non-empty `Rank`.
- `first` precedes `only`; `epic` precedes `only`.
- `only` precedes `trailing`.
- A second child of `epic` created with `Placement: storage.RankTop`: no two listed issues share a non-empty `Rank`, and the second child precedes `only`.

**`placing_at_a_frame_edge_keeps_the_key_beside_its_frame`**
- Fixture: an epic, `child` under it, epic `trailing`, epic `leading` with `Placement: storage.RankTop`, then `RankBelow(trailing, leading)`. Then `lead` created under the epic with `Placement: storage.RankTop`: no two issues in the default listing share a non-empty `Rank`.
- `lead` precedes `child`, and `epic` precedes `lead`.
- A further child `moved` created under the epic with default placement, then `RankToTop(moved)`: no two listed issues share a non-empty `Rank`, `moved` precedes `lead`, and `epic` precedes `moved`.

**`a_relative_move_keeps_every_rank_distinct`**
- Fixture: epic `epic`, epic `standalone`, then `child` under `epic`. After `RankBelow(child, standalone)`, no two issues in the default listing share a non-empty `Rank`.
- `standalone` precedes `epic`, and `epic` precedes `child`.
- After a following `RankAbove(child, standalone)`: no two listed issues share a non-empty `Rank`, `epic` precedes `standalone`, and `epic` precedes `child`.

**`rank_set_imposes_order`**
- `RankSet([c, a, b])` yields listing order c, a, b.
- Exactly one resolution per named id, in the order named, with `NamedID == RankedID` for frame-mates.

**`rank_set_stays_inside_its_frame`**
- Fixture: epic `outsider`, epic `epic`, children `c1`, `c2`, `c3` under `epic`. After `RankSet([c3, c1])`, no two issues in the default listing share a non-empty `Rank`.
- `c3` precedes `c1`, and `c1` precedes `c2`.
- `outsider`'s `Rank` (via `GetIssue`) is unchanged.
- `epic`'s `Rank` (via `GetIssue`) is unchanged.

**`rank_set_over_a_whole_frame_permutes_its_keys`**
- Fixture: epics `epic`, `outsider`, `low`, `mid`, `high`; then `RankAbove(low, epic)`, `RankAbove(mid, epic)`, `RankBelow(high, low)`; then children `c1`, `c2`, `c3` under `epic`. After `RankSet([c3, c1, c2])`, no two issues in the default listing share a non-empty `Rank`.
- The three children appear in the default listing in the order c3, c1, c2.
- Every issue in the pre-`RankSet` default listing other than the three children has the same `Rank` afterwards.
- The children's `Rank` values, sorted, are the same set before and after.

**`rank_verbs_refuse_a_deleted_issue`**
- Fixture: an epic with children `gone`, `sibling`, `bystander` in that order; `Delete{}` applied to `gone`. Each of `RankToTop(gone)`, `RankToBottom(gone)`, `RankAbove(gone, sibling)`, `RankBelow(gone, sibling)`, `RankAbove(sibling, gone)`, `RankSet([gone, sibling])` is an error.
- Each of those errors' `Error()` is exactly `"cannot rank deleted issue <gone.ID>; restore it first"`, and each is a `model.ValidationError`.
- `bystander` is still in the default listing afterwards.
- `bystander`'s `Rank` (via `GetIssue`) is unchanged.
- `sibling` precedes `bystander` in the default listing.

**`a_container_lists_before_everything_inside_it`**
- Fixture: epic `outer`, epic `epic`, `child` under `epic`, epic `nested` under `epic`, `grandchild` under `nested`, epic `last`. After `RankBelow(epic, last)`, no two issues in the default listing share a non-empty `Rank`, and the listing is exactly outer, last, epic, child, nested, grandchild.
- `SortBy: [{rank, Desc: true}]` → exactly grandchild, nested, child, epic, last, outer.
- `IDs: [outer, last, child, nested, grandchild]` (the epic left out) → exactly outer, last, child, nested, grandchild.
- After `RankAbove(epic, outer)`, the default listing is exactly epic, child, nested, grandchild, outer, last.
- After `RankSet([outer, last])`, no two listed issues share a non-empty `Rank`, and the default listing is exactly outer, last, epic, child, nested, grandchild.
- After `AddRelation` of `outer` `RelBlockedBy` `grandchild`, `epic`, and `last` (in that order), `GetIssueDetail(outer).BlockedBy` is exactly last, epic, grandchild.

**`close_redirects_to_a_canonical`**
- `Close{Outcome: Duplicate{Of: canonical}}` → `StatusName() == closed`, `ResolutionValue() == ResolutionDuplicate`, `RedirectTargetValue() == canonical.ID`, `ClosedAtValue() != nil`.
- `Reopen{}` clears the **whole** close payload together: resolution, redirect target, and closed-at all become nil.
- Closing as a duplicate of a missing issue → `NotFoundError{Entity: "issue"}`.
- Closing an issue as a duplicate of **itself** is an error.

**`follow_ups_link_both_ways`**
- Fixture: an epic, `origin` under it, then `first` (`FollowsUp: "  " + origin.ID + "  "`) and `second` (`FollowsUp: origin.ID`) under the same epic. `first`'s returned `FollowsUp == origin.ID`.
- `GetIssue(first).FollowsUp == origin.ID`.
- `GetIssue(origin).FollowsUp == ""`.
- `GetIssueDetail(first).FollowsUp` is non-nil with `ID == origin.ID`.
- `GetIssueDetail(first).FollowUps` is empty.
- `GetIssueDetail(first).Parent` is non-nil with `ID == epic.ID`.
- `GetIssueDetail(origin).FollowUps` is exactly first, second.
- `GetIssueDetail(origin).FollowsUp` is nil.
- `GetIssueDetail(origin).Children` is empty.
- `ListEvents(first)` holds an event with `Action == "created"` carrying a change with `Field == "follows_up"`, `From == ""`, `To == origin.ID`.
- After a title patch on `first`, the returned issue's `FollowsUp == origin.ID`.
- `Export().Issues` contains `first` with `FollowsUp == origin.ID`.
- `CreateIssue` with `FollowsUp: "core-nope"` → `NotFoundError{Entity: "issue"}`.

**`a_purge_removes_the_issue_and_everything_it_owns`** (`internal/storage/conformance/purge.go`)
- With the clock pinned, `Purge` returns the record `{IssueID, IssueCreatedAt: the issue's CreatedAt, PurgedAt: the pinned instant, PurgedBy: the input actor}`.
- The purged issue and one other issue each carry a plan and one `pass` review naming that plan's digest.
- The counts are exactly the purged issue's comments (1), labels (1), relations at either end (3: its parent edge, the blocked-by edge it holds, the blocked-by edge onto it — a related-to edge between two other issues is not counted), events (its whole history, non-empty), and plan reviews (1).
- `GetIssue(purged)` → `NotFoundError{Entity: "issue"}`.
- The export holds no issue, relation, comment, label, event, or plan review of the purged id, and exactly one purge record, equal to the returned one.
- Every other issue's title, description, `follows_up`, and redirect target, and every other comment's body, are unchanged — a follow-up keeps `FollowsUp` naming the purged id and a duplicate keeps its redirect target naming it.

**`a_purge_refuses_a_container_that_holds_tickets`** (`internal/storage/conformance/purge.go`)
- Purging an epic that holds a **deleted** leaf and a child epic is refused with `model.ValidationError` (`assertRefused`); the refusal names the leaf and not the child epic; the epic still reads back and the export holds no purge record.
- After the leaf is purged, the epic holding only the child epic purges; the export holds no row of it, the child epic still reads back, and no parent-child relation has the child epic as its source (it is top-level).

**`a_purge_of_a_missing_issue_is_not_found`** (`internal/storage/conformance/purge.go`)
- `Purge("no-such-issue")` → `NotFoundError{Entity: "issue"}`.
- Purging an already-purged id → `NotFoundError{Entity: "issue"}`, and the export still holds only the first record (first actor).

**`a_purged_id_is_never_minted_again`** (`internal/storage/conformance/purge.go`)
- With the clock pinned, creating, purging, and re-creating an issue with identical content mints a different id the second time.

**`comments_roundtrip`**
- `AddComment` returns the comment as written (`Body`, `CreatedBy`, `IssueID`).
- The second return is the issue as it stands after the write.
- `GetIssueDetail.Comments` holds exactly the added comment.
- `DeleteComment` returns the removed comment (id and body).
- After delete, `GetIssueDetail.Comments` is empty.
- `DeleteComment("no-such-comment")` → `NotFoundError{Entity: "comment"}`.
- `AddComment` on a missing issue → `NotFoundError{Entity: "issue"}`.

**`a_plan_review_judges_one_version`**
- An issue is created with plan `"add a retry"`, then patched to `"remove the retry"`, so its plan has two versions.
- With the clock pinned to `laterInstant`, `AddPlanReview{Plan: DigestPlan("add a retry"), Verdict: "fail", Laws: ["one-source-of-truth", "carrying-cost", "one-source-of-truth"], CreatedBy: " grace "}` returns a review with the issue's id, a non-empty `ID`, `PlanDigest == model.DigestPlan("add a retry")`, `Verdict` `fail`, `CreatedBy` `"grace"`, and `Laws` `["carrying-cost", "one-source-of-truth"]` — sorted, each once.
- Each of these is refused (`assertRefused`): verdict `"maybe"`; a `fail` with law `"a,b"`; a `fail` citing no law; `Plan: "v2"`.
- The digest of a text the plan never held → `storage.PlanDigestNotFoundError` with the issue's id and that digest.
- `AddPlanReview` on a missing issue → `NotFoundError{Entity: "issue"}`.
- With the clock pinned to `earlierInstant`, `AddPlanReview{Plan: " " + DigestPlan("remove the retry") + " ", Verdict: "pass"}` judges `"remove the retry"` and cites no law.
- Writing through the returned fail's `Laws` does not change the stored review's laws.
- `GetIssueDetail.PlanReviews` holds the pass then the fail — oldest first by instant, though the fail was recorded first and the earlier instant's RFC3339Nano spelling sorts after the later one's. Of them, `Judges(current plan)` selects only the pass while the plan is `"remove the retry"`; none after the plan is revised to a third text; only the fail after the plan returns to `"add a retry"`.
- `Export.PlanReviews` holds both, the pass first.

**`labels_roundtrip`**
- `Apply` of `AddLabel`/`RemoveLabel` returns the resulting set in `Applied.Issue.Labels`, and records one event whose only change is `labels` From→To (the comma-joined sets), by the plan's actor.
- The set is **ordered by name**, not by arrival: adding `zeta` then `alpha` yields `["alpha","zeta"]`.
- Adding a label twice is the same end state, **not an error**, and records nothing.
- A label the edits did not add or remove keeps its row, `CreatedAt` and `CreatedBy` included.
- Removing an absent label → `NotFoundError{Entity: "label"}`, and writes nothing.
- `AddLabel` on a missing issue → `NotFoundError{Entity: "issue"}`.

**`relations_roundtrip`**
- `AddRelation` with `RelBlockedBy` returns the edge with `src == dependent`, `dst == dependency` — the direction convention is contract.
- `ListRelationsForIssue(id)` with no type argument returns **every** edge type (2 here).
- `ListRelationsForIssue(id, RelBlockedBy)` narrows to the one blocked-by edge — naming no type means every type, never no types.
- Edges are readable **from either end**: the dependency sees its dependent.
- `RemoveRelation` succeeds once; a second call → `NotFoundError{Entity: "relation"}`.
- `related-to` is symmetric, so an issue cannot be related to itself.

**`relations_batch_buckets_edges`**
- `GetRelationsByIDs([epic, child, dependency])` returns 3 entries.
- The child's `Parent` is the epic.
- The child's `BlockedBy` is `[dependency]`.
- The epic's `Children` is `[child]`.
- The dependency's `Blocks` is `[child]` — `BlockedBy` and `Blocks` are the two readings of one edge set, with no second row existing.
- `GetRelationsByIDs(nil)` returns an empty map, not an error.

**`the_graph_answers_as_the_engine_does`** (`internal/storage/conformance/graph.go`)
- Fixture: epics nested two deep, a finished and an archived child under a live epic, an archived epic and a deleted epic each keeping a live child, blocked-by edges crossing frames both ways, one onto a finished issue and one from the deleted epic's child, a `related-to` edge, and labels.
- `ReadIssueGraph`'s `Issues()` equals `ListIssues` with `IncludeArchived` and `IncludeDeleted`.
- Its `GetRelationsByIDs` over every id plus a missing one equals the engine's.
- Its `Live()` equals the listing of the `not_started` and `active` categories (`storage.CategoryCriteria`) with the engine's relations for each row; that listing is, in order, `outer`, `inner`, `inner live`, `outer live`, `other`, `other first`, `other second`, `shelved` (under the archived epic) and `orphan` (under the deleted one).
- Its `DependencyOrder` has the engine's `Constraints()`, `Interleaved()` and `Inverted` answer for every pair; its `ParentByChild()` equals the engine's.
- Writing into a returned `Live()` or `Issues()` slice leaves the next call's answer unchanged.

**`rank_inversions_read_tree_order`**
- Epics `early`, `late`, `top`, each with one task; `late` then `top` ranked to the top; the listing is top, top task, late, late task, early, early task.
- `late task` blocked by `early task`: `DependencyOrder().Inverted` is true — its dependency's epic lists after its own.
- `early task` blocked by `top task`: `Inverted` is false.

**`interleaved_epics_hold_no_rank_inversion`**
- Epics `first` (tasks `later`, `base`) and `second` (task `middle`); `later` blocked by `middle`, `middle` blocked by `base`.
- `Interleaved()` is the one group of the two epics; neither edge is `Inverted`; `Constraints()` is empty.
- After `base` is started and done, `Interleaved()` is empty and `later` blocked by `middle` is `Inverted` — only live work is ordered.

**`parent_wiring`**
- `SetParent` wires a child under an epic; `mustChildren` (a `ListIssues` with `ParentIDs: [parent]`, `IncludeArchived` and `IncludeDeleted`) shows it.
- **Reparenting replaces rather than adds**: after a second `SetParent`, the old epic has no children and the new one has the child.
- `ClearParent` detaches; the parent then has no children.
- `ClearParent` on a parentless child → `storage.RelationAbsentError{SrcID: child, Type: RelParentChild}`.
- `SetParent` to itself is an error.
- `SetParent` under a missing parent → `NotFoundError{Entity: "issue"}`.

**`every_ticket_lives_inside_a_container`**
- Fixture: an epic, `leaf` under it, epic `nested` under it. A parentless `CreateIssue` with `IssueType` `TypeTask`, `TypeBug`, `TypeFeature`, or `TypeChore` returns a `model.ValidationError`.
- A parentless `CreateIssue` with no `IssueType` is an error.
- A parentless `CreateIssue` with `IssueType: model.TypeEpic` succeeds.
- `CreateIssue` with `ParentID: leaf.ID` is an error, both with the default type and with `TypeEpic`.
- `SetParent{ChildID: nested, ParentID: leaf}` is an error.
- `AddRelation{SrcID: nested, DstID: leaf, Type: RelParentChild}` is an error.
- After those refusals, `leaf` has no children and the epic's children are exactly leaf, nested (listing with `IncludeArchived` and `IncludeDeleted`).
- Each of these returns a `model.ValidationError`: `ImportTree` of an epic plus a parentless `task`; `ImportTree` of epic `e` > task `l` > bug under `l`; `BulkApply` of an epic plus a parentless `task`; `BulkApply` of epic `e` > task `l` > bug under `l`.
- After the four refused imports, the number of issues listed with `IncludeDeleted` and `IncludeArchived` is unchanged.
- `ClearParent(leaf)` and `RemoveRelation(leaf, epic, RelParentChild)` each return a `model.ValidationError` whose message contains `"lit parent set"`.
- After those refusals, the epic's children are still exactly leaf, nested.
- `RemoveRelation(nested, epic, RelParentChild)` succeeds, and the epic's children become exactly leaf.
- `ClearParent(nested)` then returns `storage.RelationAbsentError`.
- `RemoveRelation(leaf, nested, RelParentChild)` returns `NotFoundError{Entity: "relation"}`.

**`an_import_file_that_breaks_a_rule_is_refused_whole`**
- Fixture: epic `existing`. Each of these imports is a `model.ValidationError`:
  - `ImportTree`: no specs; a spec missing its title; after a spec that would land, a spec missing its topic, with topic `"x"`, with label `"a,b"`, or with assignee `"Doe, J"`; a duplicate local_id; a parent no spec names; a blocked_by cycle; a blocked_by naming one record twice; a task blocked by the epic it sits under; a task blocked by an epic two levels above it; a task blocked by a task beside it under one epic.
  - `BulkApply`: no documents; a create missing its topic; after a create that would land, a create with topic `"x"` or label `"a,b"`, an update emptying `existing`'s title, an update setting its label `"a,b"`, a create with assignee `"Doe, J"`, or an update setting that assignee; a duplicate local_id; a blocked_by cycle; a blocked_by naming `existing` twice; a task with no local_id blocked by the epic it sits under; a task blocked by a task beside it under one epic; an update retitling `existing`, then two tasks under `existing`, one blocked by the other.
- Afterwards the issue count (listing with `IncludeDeleted` and `IncludeArchived`) is unchanged, and `existing`'s title is still `"existing"`.

**`the_hierarchy_stays_a_tree`**
- Fixture: epic `root`, epic `mid` under `root`, `leaf` under `mid`. Before any refusal, `root`'s children are exactly mid and `mid`'s children are exactly leaf (listing with `IncludeArchived` and `IncludeDeleted`).
- For each of (child `root`, parent `mid`), (child `root`, parent `leaf`), (child `mid`, parent `leaf`): `SetParent{ChildID, ParentID}` is an error, and `AddRelation{SrcID: child, DstID: parent, Type: RelParentChild}` is an error.
- After those refusals, `root`'s children are still exactly mid and `mid`'s children are still exactly leaf.
- A new parentless epic `sibling`: `SetParent{ChildID: leaf, ParentID: sibling}` succeeds; `sibling`'s children become exactly leaf and `mid` has no children.

**`blocks_never_runs_along_the_hierarchy`**
- Fixture: epic `root`, epic `mid` under `root`, `leaf` under `mid`, `child` under `root`. Each of these `AddRelation{SrcID: dependent, DstID: dependency, Type: RelBlockedBy}` calls is an error that is a `model.ValidationError` and whose message contains `storage.SameEpicBlocksRejectionMessage` (`"Do not set a blocked-by relationship between an epic and any issue beneath it, or between two non-epic issues directly under the same epic.  Use rank to specify that one issue must be completed before another issue"`): (root, leaf), (leaf, root), (root, mid), (mid, root), (mid, leaf), (root, child).
- Afterwards, `ListRelationsForIssue(id, RelBlockedBy)` is empty for each of root, mid, leaf, child.
- `AddRelation{SrcID: leaf, DstID: child, Type: RelBlockedBy}` succeeds.
- With epic `holder` added under `root` and `held` under `holder`, each of these `RelBlockedBy` edges is accepted (each removed again before the next): (holder, mid), (mid, held), (held, mid).
- `ImportTree` of epic `e` > epic `s` > task `l` with `l` `BlockedBy: ["e"]` is a `model.ValidationError` whose message contains `storage.SameEpicBlocksRejectionMessage`.
- `BulkApply` of one task with `Parent: mid.ID` and `BlockedBy: [root.ID]` is a `model.ValidationError` whose message contains `storage.SameEpicBlocksRejectionMessage`.

**`blocks_never_orders_two_leaves_of_one_epic`**
- Fixture: epic `epic` with task `first`, bug `second` and epic `sub` under it; epic `other` with task `elsewhere` under it.
- `AddRelation{SrcID: second, DstID: first, Type: RelBlockedBy}` is a `model.ValidationError` whose message contains `storage.SameEpicBlocksRejectionMessage`, and `ListRelationsForIssue(second, RelBlockedBy)` is empty afterwards.
- Each of these is a `model.ValidationError` whose message contains `storage.SameEpicBlocksRejectionMessage`: `ImportTree` of epic `e` with tasks `a` and `b` under it, `b` `BlockedBy: ["a"]`; `BulkApply` of the same shape by local_id; `BulkApply` of one task with `Parent: epic.ID` and `BlockedBy: [first.ID]`.
- Each of these `RelBlockedBy` edges is accepted (each removed again before the next): (first, sub), (sub, first), (first, elsewhere).
- With `second` moved under `other`, `AddRelation{SrcID: second, DstID: first, Type: RelBlockedBy}` succeeds, and `second` is moved back under `epic`. `AddRelation{SrcID: first, DstID: second, Type: RelBlockedBy}`, which would also close a cycle, is a `model.ValidationError` whose message contains `storage.SameEpicBlocksRejectionMessage`.

**`topics_derive_from_issues`**
- Three issues across two topics yield exactly `["parser","renderer"]` — distinct, ascending, never a stored list that could disagree with the issues.

**`issue_identities_cover_every_row`**
- An epic, its child, an archived and a deleted issue: `ListIssueIdentities` returns all four, id ascending, each with the topic it was created under — retention is ignored because an archived or deleted id still occupies its prefix.

**`export_carries_whole_store`**
- Export carries the **whole** store, archived work included; an export honoring the listing default would silently drop archived work from every backup and every diff.
- Exported issue ids and their order: epic, child, archived, then the ten tied issues.
- `export.Relations` holds the one parent edge with `SrcID == child.ID`.
- `export.Comments` holds the one comment.
- `export.Labels` holds the one label `"perf"`.
- `export.Events` is non-empty — the history must travel with the state.
- `export.Events` order **equals** `ListAllEvents` order, compared by event id. The case deliberately manufactures ten same-tick tie groups (each a create plus a combined action-and-fields `Apply`, which records several events sharing one timestamp) to make ordering observable; ten groups put agreement-by-coincidence at 2^-10.
- `export.ExportedAt` is non-zero.

**`bulk_apply_creates_and_updates`**
- A batch of two create docs wired by `local_id`/`parent` yields `Created` entries keyed `"root"` and `"leaf"`, and the parent relationship is wired.
- A doc naming a real `ID` is an **update**, not a second create: `Updated == [leafID]` and `Created` is empty.
- The update persists.

**`an_import_file_refused_at_a_write_writes_nothing`**
- Files the gate admits and a write refuses — a parent or `blocked_by` naming no issue, an ordering `RankSet` refuses, an update naming no issue after a reparent, a rank, a cleared parent and a replaced `blocked_by` set — each leave the whole export exactly as it was before (`assertWroteNothing`): no create left behind as a deleted issue, no reparent, edge, rank key or update kept.
- The refused result is the zero `BulkApplyResult`.

**`import_tree_maps_local_ids`**
- A three-spec tree returns `Created` (`[]storage.IDMapping`) with an entry per spec, in creation order: `root`, `leaf`, `other`.
- `parent: "root"` wires `leaf` as a child of `root`.
- `blocked_by: ["leaf"]` on `other` produces exactly one `RelBlockedBy` edge with `Src == other`, `Dst == leaf` — the dependent is the edge's src.

**`attribution_stamps_events`**
- Before `AttributeTo` is called, every event of an issue created then has `Attribution.Present() == false` — unattributed rather than half-attributed.
- After `AttributeTo("stream-token")`, an issue created then records at least one event.
- **Every** event that mutation produced carries attribution — it is stamped at the store's one insertion point, not by call sites that remembered.
- `Attribution.Stream() == "stream-token"`.
- `Attribution.Workspace()` is non-empty — the pair is complete or absent.

**`observers_hear_every_change`**
- Fixture: epic `epic` with `task` under it, and one function registered with `ObserveChanges` that records each call's `Change.Action`, issue id and issue title.
- `Apply` of a title update to `"by apply"`; `Apply` of `Start{Assignee: "ada"}`; then `BulkApply` of an update retitling `task` to `"by bulk"` followed by an update naming `task.ID + "-missing"`, which is an error.
- The observer heard exactly, in order: (no action, `task`, `"by apply"`), (`Start{Assignee: "ada"}`, `task`, `"by apply"`), (no action, `task`, `"by bulk"`).

**`local_issue_count_tracks_creates`**
- A fresh engine reports 0 rather than failing.
- After two creates, one of which is soft-deleted, the count is **2** — it counts what the store holds, because a soft-deleted issue is still work that would be lost.

### 3.4 Assertion helpers and what they imply

- `assertOrder` pins the order of a **default (unsorted) listing**, which is the only surface through which rank is observable across engines — **the `Rank` value itself is an engine's own encoding and is deliberately never asserted**.
- `assertState` reads an issue back with `GetIssue` and pins its derived `Category()`, including out-of-flow issues a default listing would not show.
- `assertPrecedes` pins a relative position without pinning the whole listing.
- `assertStrings` compares by content and order joined with `"|"`; **a nil result and an empty one compare equal on purpose** — an engine spelling "nothing here" as nil rather than a zero-length slice has not behaved differently.
- `assertNotFound` requires `errors.As` to a `storage.NotFoundError` **and** an exact `Entity` match — callers dispatch on the type, and the entity tells a user WHICH thing was missing when an operation touches several.
- Entity strings the suite pins: `"issue"`, `"comment"`, `"label"`, `"relation"`.
- Every helper fails the test rather than returning an error, so a case body reads as the behavioral statement it is.

### 3.5 What the conformance suite does NOT require

Derived from what the suite never exercises (the `cases` table at is the complete list):
- Any capability interface (`Syncer`, `Reconciler`, `Checkpointer`, `Repairer`, `SchemaMigrator`, `Importer`, `RawExecutor`) — capability presence is tested per-engine, not by the suite (`internal/storage/memory/capabilities_test.go`; `internal/storage/capabilities_test.go`).
- Concurrency/thread safety — the suite is sequential by construction, so the memory engine tests it separately (`internal/storage/memory/engine_test.go`).
- The exact `Rank` string encoding.
- The exact minted-id shape.
- `ListIssuesFilter.Resolutions` filtering (declared at `internal/storage/issues.go`, implemented at `internal/storage/memory/list.go`, but no case in the table exercises it).
- `Close()` behavior beyond the engine factory's own cleanup.
- `AddRelation` cycle rejection for `blocked-by` (implemented at `internal/storage/memory/edges.go`, not exercised by any listed case).
- `ParseSortSpecs`, `ParseBulkSpecs`, `ParseImportTreeSpecs` — tested in the contract package instead (`internal/storage/specs_test.go`).
