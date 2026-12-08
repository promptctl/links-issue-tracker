package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/promptctl/links-issue-tracker/internal/model"
	"github.com/promptctl/links-issue-tracker/internal/rank"
	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// frameColumn is the SQL scalar for an issue's frame: the id of its live
// container, or the empty string — storage.TopLevel — for an issue no
// container holds. Every rank neighbor lookup is scoped with it, which is what
// confines a written rank to the keyspace it will actually be read in.
//
// A deleted container frames nothing, so its edge is passed over and an orphan
// falls back to the top level — the same rule ancestorChain walks by, spelled
// for the query planner. [LAW:one-source-of-truth] The two must agree about what
// contains what; this is that rule's SQL rendering, not a second rule. The
// expression correlates on issues.id, so it belongs only in a query selecting
// FROM issues.
//
// THE SPELLING CARRIES THE SPEED, AND NOTHING ELSE KEEPS IT. Parent liveness is
// a scalar subquery because Dolt costs that at about 7us a row. A `JOIN issues`
// here plans as a merge join on every row, so a read scoped by this column is
// quadratic in the store: 32s at 10,740 rows. `EXISTS` and a LOOKUP_JOIN hint
// inside the subquery are as slow, and EXPLAIN PLAN prints a subquery as text,
// so no plan shows it. TestFrameColumnStaysLinear is what fails if a rewrite or
// a Dolt upgrade loses it.
//
// A child restored data gives two parents is framed by the lower parent id,
// the rule storage.RankAncestry lists it by, so a rank move and the listing
// agree on where it sits until doctor's finding is repaired.
// [LAW:one-source-of-truth]
const frameColumn = `COALESCE((SELECT r.dst_id FROM relations r
		WHERE r.src_id = issues.id AND r.type = 'parent-child'
		AND (SELECT p.id FROM issues p WHERE p.id = r.dst_id AND p.deleted_at IS NULL) IS NOT NULL
		ORDER BY r.dst_id LIMIT 1), '')`

// frameRowsQuery selects frame f's ranked rows; the caller appends the order.
// Membership is frameColumn's in every frame. A container's rows are reached
// from its parent edges, so they cost the frame's size: unhinted the planner
// merge-joins relations with issues, which costs the store's. The top level has
// no edges, so its rows are found by walking the keyspace.
func frameRowsQuery(f storage.Frame) (string, []any) {
	if f == storage.TopLevel {
		return fmt.Sprintf(`SELECT issues.id, issues.item_rank FROM issues
		WHERE issues.deleted_at IS NULL AND issues.item_rank != '' AND %s = ?`, frameColumn), []any{string(f)}
	}
	return fmt.Sprintf(`SELECT /*+ JOIN_ORDER(member, issues) LOOKUP_JOIN(member, issues) */ issues.id, issues.item_rank
		FROM relations member JOIN issues ON issues.id = member.src_id
		WHERE member.dst_id = ? AND member.type = 'parent-child'
		AND issues.deleted_at IS NULL AND issues.item_rank != '' AND %s = ?`, frameColumn), []any{string(f), string(f)}
}

// rankLinksQuery reads the framing edges of from, a FROM clause that binds
// relations as r, with the key each parent holds. Which edges frame is
// frameColumn's rule — a parent that is not deleted — asked of every edge at
// once instead of one. [LAW:one-source-of-truth]
func rankLinksQuery(hint, from string) string {
	return `SELECT ` + hint + ` r.src_id, r.dst_id, p.item_rank FROM ` + from + `
		JOIN issues p ON p.id = r.dst_id
		WHERE r.type = 'parent-child' AND p.deleted_at IS NULL`
}

func queryRankLinks(ctx context.Context, q rowQueryer, query string, args ...any) ([]storage.ParentLink, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query rank ancestry: %w", err)
	}
	defer rows.Close()
	var links []storage.ParentLink
	for rows.Next() {
		var link storage.ParentLink
		if err := rows.Scan(&link.ChildID, &link.ParentID, &link.ParentRank); err != nil {
			return nil, fmt.Errorf("scan rank ancestry: %w", err)
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank ancestry rows: %w", err)
	}
	return links, nil
}

// loadRankAncestry reads every framing edge in the workspace, for a reader that
// orders or judges the whole hierarchy. A caller that knows its rows pays for
// them instead, through sortInTreeOrder or listingOrdering.
func loadRankAncestry(ctx context.Context, q rowQueryer) (storage.RankAncestry, error) {
	links, err := queryRankLinks(ctx, q, rankLinksQuery("", "relations r"))
	if err != nil {
		return storage.RankAncestry{}, err
	}
	observer := rankObserverFrom(ctx)
	observer.ReadParentEdges(len(links))
	return observedAncestry(observer, links), nil
}

// observedAncestry builds the ancestry a read's edges make and tells observer
// its shape, whether or not the write around the read stands: a refused repair
// still met the damage it refused over.
func observedAncestry(observer RankObserver, links []storage.ParentLink) storage.RankAncestry {
	ancestry := storage.NewRankAncestry(links)
	observer.Ancestry(ancestry.Shape())
	return ancestry
}

// rankClimbQuery reads the framing edges of frontier. The hint keeps it a run of
// point lookups: unhinted the planner can merge-join relations with issues,
// which costs the store's size and looks fine on a small store.
func rankClimbQuery(frontier []model.ID) (string, any) {
	set, arg := newIDSet(frontier).rows("frontier")
	return rankLinksQuery(`/*+ JOIN_ORDER(frontier, r, p) LOOKUP_JOIN(frontier, r) LOOKUP_JOIN(r, p) */`, set+` JOIN relations r ON r.src_id = frontier.id`), arg
}

// loadRankAncestryAbove reads the framing edges above ids, one level of parents
// a query, at about 6us an edge against the whole read's 1us a row. reached
// holds ids from the start, so a loop restored data carries ends the climb and
// no edge is read twice, which NewRankAncestry would call a second parent.
//
// What comes back places ids and what contains them and nothing else: any other
// issue reads as top level, and its Conflicts are only what the climb met. So it
// stays inside the functions below, which are handed the rows it covers.
func loadRankAncestryAbove(ctx context.Context, q rowQueryer, ids []model.ID) (storage.RankAncestry, error) {
	reached := make(map[model.ID]bool, len(ids))
	for _, id := range ids {
		reached[id] = true
	}
	observer := rankObserverFrom(ctx)
	var links []storage.ParentLink
	for frontier := ids; len(frontier) > 0; {
		query, arg := rankClimbQuery(frontier)
		level, err := queryRankLinks(ctx, q, query, arg)
		if err != nil {
			return storage.RankAncestry{}, err
		}
		observer.ReadParentEdges(len(level))
		links = append(links, level...)
		frontier = nil
		for _, link := range level {
			if !reached[link.ParentID] {
				reached[link.ParentID] = true
				frontier = append(frontier, link.ParentID)
			}
		}
	}
	return observedAncestry(observer, links), nil
}

// sortInTreeOrder puts each group in tree order, reading the ancestry of the
// rows that need one. A group of one has nothing to order, so the cost is the
// issues with two or more neighbours on one side, and no query at all when none
// has.
func sortInTreeOrder(ctx context.Context, q rowQueryer, groups ...[]model.Issue) error {
	var seed []model.ID
	for _, group := range groups {
		if len(group) > 1 {
			for _, issue := range group {
				seed = append(seed, issue.ID)
			}
		}
	}
	ancestry, err := loadRankAncestryAbove(ctx, q, seed)
	if err != nil {
		return err
	}
	for _, group := range groups {
		ancestry.Sort(group)
	}
	return nil
}

// listingOrdering is the comparison a listing sorts by, for the rows selected
// names. A listing not restricted to known rows has none to climb from until
// its query has run, and the listing that reaches most of the store pays less
// for the whole read than for a climb from every row, so it reads every framing
// edge.
func (s *Store) listingOrdering(ctx context.Context, specs []storage.SortSpec, selected []model.ID, restricted bool, set model.StatusSet) (func(a, b model.Issue) int, error) {
	var ancestry storage.RankAncestry
	var err error
	if restricted {
		ancestry, err = loadRankAncestryAbove(ctx, s.db, selected)
	} else {
		ancestry, err = loadRankAncestry(ctx, s.db)
	}
	if err != nil {
		return nil, err
	}
	return storage.IssueOrdering(specs, ancestry, set)
}

// rankEdge is one end of a frame's keyspace as the query and the key algebra
// see it: the ordering that brings that end to the front of a result, the way
// a new key pairs with the one it lands beside, the step outward to the key
// that bounds it there, the population a create files against, and the word
// for it. The end a caller asked for crosses as this value, so one statement
// and one assignment serve both ends instead of two near-copies free to
// drift. [LAW:dataflow-not-control-flow]
type rankEdge struct {
	name  string
	order string
	// outside is the SQL for the nearest key the whole workspace holds on the
	// far side of a key at this end: the comparison that steps away from the
	// edge, and the ordering that brings the closest such key back first. The
	// two halves are one string because they have to agree about which way
	// "away" points, and text that sits together cannot drift apart.
	outside string
	// beside pairs a key landing next to an anchor with the key bounding it on
	// the anchor's far side, in (lower, upper) order. An end with nothing
	// outside it passes "" and gets the open bound, which is then a true
	// statement about the keyspace rather than an assumption about it.
	beside func(anchorRank, outsideRank string) (lower, upper string)
	// filingRank is the key a create's placement is computed against at this
	// end. The two ends genuinely ask different populations — see
	// nextRankForPlacement — so the population is carried by the edge the
	// dispatch already returns rather than chosen by a second test on the
	// placement at the one call site.
	filingRank func(ctx context.Context, tx *sql.Tx, f storage.Frame, edge rankEdge) (string, error)
}

var (
	topEdge = rankEdge{
		name:       "top",
		order:      "ASC",
		outside:    `item_rank < ? ORDER BY item_rank DESC`,
		beside:     func(anchor, outside string) (string, string) { return outside, anchor },
		filingRank: frameEdgeRankTx,
	}
	bottomEdge = rankEdge{
		name:       "bottom",
		order:      "DESC",
		outside:    `item_rank > ? ORDER BY item_rank ASC`,
		beside:     func(anchor, outside string) (string, string) { return anchor, outside },
		filingRank: workspaceEdgeRankTx,
	}
)

// outsideQuery reads the two keys nearest an anchor on this edge's far side.
func (e rankEdge) outsideQuery() string {
	return fmt.Sprintf(`SELECT id, item_rank FROM issues
		WHERE deleted_at IS NULL AND item_rank != '' AND %s LIMIT 2`, e.outside)
}

// roomBesideTx is the pair a new key sits between when it lands beside
// anchorRank at this edge: the anchor itself, and the nearest key the WHOLE
// workspace holds on the anchor's far side.
//
// The split is the whole point. WHICH key you land beside is a question about
// a FRAME — a child sent to the top leads its siblings and nobody else, and
// every caller has already resolved that anchor before it gets here. HOW MUCH
// ROOM there is beside it is a question about the KEYSPACE, and the keyspace is
// one order shared by every frame. Scoping this read to the frame too would
// answer the second question with the first one's scope: it would call a span
// empty when a top-level issue or another epic's child is sitting in it, and
// rank.Between, asked to divide a range that is not empty, returns a key another
// issue is already holding. Bounding the key by its real neighbor
// is what makes a duplicate unrepresentable rather than checked for afterwards.
// [LAW:types-are-the-program]
//
// It is also what makes the two engines one behavior rather than two that agree
// by inspection. The memory engine has no keyspace to collide in: it inserts at
// a position — immediately before the frame's first mate for an edge, at the
// anchor's own index for a relative move. "Between that issue and the key
// before it" is exactly those positions, spelled in keys.
// [LAW:one-source-of-truth]
//
// A key at the workspace's own end has nothing outside it, and the read says so
// by coming back empty, which beside turns into the open bound — the same pair
// the whole keyspace is measured by. vacating is the issue this write is
// moving, and its key is left out: a key nobody will be holding is not a wall,
// and counting it halves the gap on every repeat of a move that has already
// arrived. A write that moves nothing passes "", which no issue id is, so the
// read excludes nothing.
func (e rankEdge) roomBesideTx(ctx context.Context, tx *sql.Tx, anchorRank string, vacating model.ID) (lower, upper string, err error) {
	// An anchor holding no rank is not a key, and the comparison reads it
	// differently at each end: `item_rank < ''` matches nothing, while
	// `item_rank > ''` matches every rank there is. The same empty anchor would
	// therefore mean "nothing lies beside me" at the top and "the whole
	// workspace lies beside me" at the bottom, and an issue sent to its frame's
	// BOTTOM would be handed a key above every issue in the workspace. There is
	// no room to read beside a key that is not there, and what an absent one
	// means is the caller's to answer, so it is refused here rather than
	// averaged into a position.
	// [LAW:parse-dont-validate] [LAW:no-silent-failure]
	if anchorRank == "" {
		return "", "", fmt.Errorf("no room beside the %s of this frame: the key it was read from is empty", e.name)
	}
	nearest, err := rankRows(ctx, tx, e.outsideQuery(), anchorRank)
	if err != nil {
		return "", "", fmt.Errorf("query the key outside the %s: %w", e.name, err)
	}
	// vacating holds at most one of the two nearest keys, so the other decides.
	outsideRank := ""
	if at := slices.IndexFunc(nearest, func(r rankedIssue) bool { return r.id != vacating }); at >= 0 {
		outsideRank = nearest[at].rank
	}
	lower, upper = e.beside(anchorRank, outsideRank)
	return lower, upper, nil
}

// firstInFrameBoundsTx is the pair for a placement into a frame that holds
// nothing ranked yet.
//
// Such a frame has no order to lead or trail, so the end the caller asked for
// cannot decide anything — but the frame itself can. A first child belongs
// beside the issue that contains it, so it lands just past the container's own
// key, which is also the one key an empty frame does offer to sit beside.
//
// A listing and the dependency-order checks read tree order, so they would
// place the child the same way whichever key it held.
// [LAW:one-source-of-truth] The memory engine says the same thing
// positionally, inserting immediately after the container.
//
// The top level names no containing issue, so it takes the fallback below
// rather than a container's key. It is NOT answered with open bounds: that
// would be reading "this frame has nothing ranked" as "the workspace has
// nothing ranked", and the two part company whenever a top-level container
// carries no rank while its children do.
//
// Nothing is excluded from these reads. A frame reads empty only when the
// issue being placed holds no key of its own, so there is no key it could be
// walled in by.
func firstInFrameBoundsTx(ctx context.Context, tx *sql.Tx, f storage.Frame) (lower, upper string, err error) {
	if f != storage.TopLevel {
		containerRank, err := nearestRank(ctx, tx, `SELECT item_rank FROM issues
			WHERE id = ? AND deleted_at IS NULL AND item_rank != ''`, string(f))
		if err != nil {
			return "", "", fmt.Errorf("query the rank of frame %q: %w", f, err)
		}
		if containerRank != "" {
			return bottomEdge.roomBesideTx(ctx, tx, containerRank, "")
		}
	}
	// No container names a key to sit beside: the top level has no containing
	// issue, and a container carrying no rank of its own names none either. The
	// position then falls back to the far side of the workspace's own last key.
	//
	// That read comes back empty only when nothing at all is ranked, which is
	// the one case where open bounds are true and rank.Between's answer, the
	// first key in a workspace, belongs to nobody.
	// [LAW:no-silent-failure]
	lastRank, err := workspaceEdgeRankTx(ctx, tx, storage.TopLevel, bottomEdge)
	if err != nil {
		return "", "", err
	}
	if lastRank == "" {
		return "", "", nil
	}
	return bottomEdge.roomBesideTx(ctx, tx, lastRank, "")
}

// filingBoundsTx is the pair a create's key is placed between: the population
// this end files against, and then the room beside it.
//
// A frame with nothing ranked in it offers no sibling to sit beside, and its
// two ends are one position anyway — but the key written still has to be
// distinct from every key that exists, and the midpoint of the whole keyspace
// is not: it is the key the workspace's first issue already holds.
// So that case goes to firstInFrameBoundsTx, the same answer ranksBeyondTx gives
// a frame whose edge reads empty, because the two mean the same thing: nothing
// is ranked here yet. [LAW:one-source-of-truth]
func (e rankEdge) filingBoundsTx(ctx context.Context, tx *sql.Tx, f storage.Frame) (lower, upper string, err error) {
	anchorRank, err := e.filingRank(ctx, tx, f, e)
	if err != nil {
		return "", "", err
	}
	if anchorRank == "" {
		return firstInFrameBoundsTx(ctx, tx, f)
	}
	return e.roomBesideTx(ctx, tx, anchorRank, "")
}

// frameEdgeRankTx is the key held at one end of a frame, and it is the whole
// of the top edge's filing population: a child filed at the top leads its
// siblings and nothing else, so the key it takes must be a midpoint against a
// sibling — an issue it is actually read against — rather than against
// whichever issue happens to hold the workspace's first key.
//
// [LAW:single-enforcer] It reads through frameEdgeHolderTx, the same lookup
// RankToTop seeds from, so filing at a frame's top and moving to it cannot
// hold two notions of where that top is.
func frameEdgeRankTx(ctx context.Context, tx *sql.Tx, f storage.Frame, edge rankEdge) (string, error) {
	_, edgeRank, err := frameEdgeHolderTx(ctx, tx, f, edge)
	return edgeRank, err
}

// workspaceEdgeRankTx is the key held at one end of every rank in the
// workspace, ignoring frames. It is the bottom edge's filing population, and
// deliberately so: filing at the bottom must land the new issue after
// everything that already exists, which is what keeps an authored batch — an
// import, a create loop — in the order its file states.
func workspaceEdgeRankTx(ctx context.Context, tx *sql.Tx, _ storage.Frame, edge rankEdge) (string, error) {
	query := fmt.Sprintf(`SELECT item_rank FROM issues
		WHERE deleted_at IS NULL AND item_rank != ''
		ORDER BY item_rank %s LIMIT 1`, edge.order)
	edgeRank, err := nearestRank(ctx, tx, query)
	if err != nil {
		return "", fmt.Errorf("query %s rank: %w", edge.name, err)
	}
	return edgeRank, nil
}

// edgeFor is the single dispatch point on RankPlacement for rank keys: both
// edge verbs and issue creation's placement resolve their end here, so there
// is no second opinion about which direction "top" is.
// [LAW:single-enforcer]
func edgeFor(p storage.RankPlacement) (rankEdge, error) {
	switch p {
	case storage.RankTop:
		return topEdge, nil
	case storage.RankBottom:
		return bottomEdge, nil
	default:
		return rankEdge{}, fmt.Errorf("unknown rank placement: %d", p)
	}
}

// ranksBeyondTx is n keys just past a frame's edge, in key order.
//
// The bounds come from roomBesideTx, the same read a create at this edge and a
// relative move both measure their room with, so no two of them can hold
// different notions of how much room sits beside a key. [LAW:single-enforcer]
//
// The edge is read only inside ranksBetweenTx, never ahead of it. A placement
// with room costs one read, and one that has to make room costs one more, taken
// after the respace has rewritten the edge: [LAW:single-enforcer] every
// placement against stored keys goes through that one function, so an edge
// whose key leaves no room past it is made room for exactly as a relative
// move's neighbors are.
func (e rankEdge) ranksBeyondTx(ctx context.Context, tx *sql.Tx, f storage.Frame, n int, vacating model.ID) ([]string, error) {
	return ranksBetweenTx(ctx, tx, n, func() (string, string, error) {
		edgeRank, err := frameEdgeRankTx(ctx, tx, f, e)
		if err != nil {
			return "", "", err
		}
		// A frame whose edge reads empty holds nothing ranked but the issues
		// being moved, which is the same situation a create meets in an empty
		// frame and takes the same answer. Reading the room beside the absent
		// key instead would send an issue asked for its frame's bottom to the
		// top of the workspace. [LAW:one-source-of-truth]
		if edgeRank == "" {
			return firstInFrameBoundsTx(ctx, tx, f)
		}
		return e.roomBesideTx(ctx, tx, edgeRank, vacating)
	})
}

// frameEdgeHolderTx names the issue holding one end of a frame's rank order
// and the rank it holds there. Both come back empty when the frame has nothing
// ranked in it — a fact about the frame, not a failure, and the one input
// ranksBeyondTx needs to seed a fresh frame.
func frameEdgeHolderTx(ctx context.Context, tx *sql.Tx, f storage.Frame, edge rankEdge) (holderID model.ID, holderRank string, err error) {
	rows, args := frameRowsQuery(f)
	query := rows + fmt.Sprintf(` ORDER BY issues.item_rank %s LIMIT 1`, edge.order)
	err = tx.QueryRowContext(ctx, query, args...).Scan(&holderID, &holderRank)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("query %s of frame %q: %w", edge.name, f, err)
	}
	return holderID, holderRank, nil
}

// frameHeadTx reads the first n rows of a frame, in the order a listing shows
// them. A top-level head costs the keys it walks past to reach n top-level rows,
// not the frame: `ORDER BY issues.id` as well would plan a sort of every row, and
// a tie already arrives in primary-key order, which the Go sort only confirms.
// TestRankSetReadsATieInIDOrder is what fails if a tie stops arriving that way.
func frameHeadTx(ctx context.Context, tx *sql.Tx, f storage.Frame, n int) ([]rankedIssue, error) {
	rows, args := frameRowsQuery(f)
	head, err := rankRows(ctx, tx, rows+` ORDER BY issues.item_rank ASC LIMIT ?`, append(args, n)...)
	if err != nil {
		return nil, fmt.Errorf("read the first %d keys of frame %q: %w", n, f, err)
	}
	slices.SortFunc(head, compareRankedIssues)
	return head, nil
}

// frameOfTx names the frame an issue's own rank lives in: its container, or the
// top level. It reads inside the caller's transaction so the frame a write is
// scoped to is established under the same commit lock as the write itself.
//
// Built on frameColumn, the one SQL rendering of what contains what, so this
// cannot drift from the rule every neighbor lookup is already scoped by.
// [LAW:one-source-of-truth]
func frameOfTx(ctx context.Context, tx *sql.Tx, issueID model.ID) (storage.Frame, error) {
	query := fmt.Sprintf(`SELECT %s FROM issues WHERE id = ? AND deleted_at IS NULL`, frameColumn)
	var f string
	err := tx.QueryRowContext(ctx, query, issueID).Scan(&f)
	// mustRankable has already refused a deleted issue outside the lock, so no
	// row here means it was deleted in the window between that check and this
	// one. Saying so beats surfacing "sql: no rows in result set", which names
	// neither the issue nor what a caller could do about it.
	// [LAW:no-silent-failure]
	if errors.Is(err, sql.ErrNoRows) {
		return storage.TopLevel, fmt.Errorf("cannot rank %s: it was deleted while the move was being applied", issueID)
	}
	if err != nil {
		return storage.TopLevel, fmt.Errorf("frame of %s: %w", issueID, err)
	}
	return storage.Frame(f), nil
}

// filingParentTx reads what a create needs to know about the parent it names:
// the frame the new issue is filed into and the parent's type, which the
// containment rule (storage.RejectParentThatIsNotAContainer) judges. It refuses
// a parent that is not there; a create that names no parent gets the top-level
// frame and the empty type.
//
// The answers are one read because they are one question: a create that names
// a parent is asking to be filed under that parent, and a parent nothing can be
// filed under is the not-found the caller has to hear about.
// [LAW:no-silent-failure]
//
// A deleted container frames nothing, so a child named under one is filed at
// the top level — the same rule frameColumn renders for every neighbor lookup
// and frameOfTx reads back once the edge exists. The new issue's own frame is
// settled here rather than read back after the insert because its rank is
// written by the same statement sequence: reading it afterwards would mean
// placing the key before knowing which keyspace it belongs to.
// [LAW:one-source-of-truth]
func filingParentTx(ctx context.Context, tx *sql.Tx, parentID model.ID) (storage.Frame, model.IssueType, error) {
	if parentID == "" {
		return storage.TopLevel, "", nil
	}
	var issueType model.IssueType
	var deletedAt sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT issue_type, deleted_at FROM issues WHERE id = ?`, parentID).Scan(&issueType, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.TopLevel, "", storage.NotFoundError{Entity: "issue", ID: parentID}
	}
	if err != nil {
		return storage.TopLevel, "", fmt.Errorf("lookup parent issue %q: %w", parentID, err)
	}
	if deletedAt.Valid {
		return storage.TopLevel, issueType, nil
	}
	return storage.Frame(parentID), issueType, nil
}

// mustRankable is the one gate every rank verb passes a named issue through:
// it must exist, and it must not be in the trash. It mirrors the memory
// engine's gate of the same name, so the two engines refuse the same requests.
// [LAW:single-enforcer] [LAW:parse-dont-validate]
//
// GetIssue alone will not do it: that read carries no deleted_at filter by
// design, so it hands back trashed issues quite happily. Every ranking query
// here does filter them, so without this gate the verbs would disagree about
// what a deleted issue even is — one writing a key onto a row no view shows,
// another failing deep inside its transaction on a missing row.
func (s *Store) mustRankable(ctx context.Context, id model.ID) (model.Issue, error) {
	issue, err := s.GetIssue(ctx, id)
	if err != nil {
		return model.Issue{}, err
	}
	if _, gone := issue.Retention().(model.Deleted); gone {
		return model.Issue{}, model.ValidationError{Message: fmt.Sprintf("cannot rank deleted issue %s; restore it first", id)}
	}
	return issue, nil
}

// mutationValue runs a mutation that computes a result, and yields the zero
// value whenever that mutation fails.
//
// Taking the result as the closure's own return value is what removes the state
// rather than guarding against it: there is no partially-assigned result to
// return early, and no guard for a verb to forget. [LAW:types-are-the-program]
func mutationValue[T any](ctx context.Context, s *Store, message string, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	var out T
	if err := s.withMutation(ctx, message, func(ctx context.Context, tx *sql.Tx) error {
		v, err := fn(ctx, tx)
		if err != nil {
			return err
		}
		out = v
		return nil
	}); err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

// requireLiveTx refuses an issue deleted since the verb started. It is the one
// rendering of "still live under this lock", so the rank paths that need that
// answer ask the same question in the same words rather than each carrying its
// own copy of the predicate. [LAW:single-enforcer]
func requireLiveTx(ctx context.Context, q rowQueryer, id model.ID) error {
	var live string
	err := q.QueryRowContext(ctx, `SELECT id FROM issues WHERE id = ? AND deleted_at IS NULL`, id).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("cannot rank %s: it was deleted while the move was being applied", id)
	}
	if err != nil {
		return fmt.Errorf("liveness of %s: %w", id, err)
	}
	return nil
}

// writeRankTx puts a key on an issue, refusing an issue that has been deleted
// since the verb started, and respaces the window around the key when writing
// it spent its spot's gaps (smoothRanksIfNeededTx), so every placement leaves
// room beside it for the next.
//
// The liveness predicate belongs on the write rather than beside it.
// mustRankable asks the same question before the commit lock, where the answer
// is only as fresh as the instant it was read; a delete landing between that
// gate and this statement would otherwise leave a rank on a row no listing
// shows — the state the gate exists to prevent, reached through timing instead
// of through a plain bug.
//
// The read below makes the refusal loud. The predicate itself rides on
// writeRanksTx's UPDATE, which every key write in the store's rank paths runs,
// so "a placement never lands on a deleted issue" has one enforcement site, and
// it holds even if the read is ever removed or reordered. [LAW:single-enforcer]
func writeRankTx(ctx context.Context, tx *sql.Tx, id model.ID, newRank, now string) error {
	if err := requireLiveTx(ctx, tx, id); err != nil {
		return err
	}
	if err := writeRanksTx(ctx, tx, []rankWrite{{id: id, rank: newRank, touched: true}}, now); err != nil {
		return err
	}
	return smoothRanksIfNeededTx(ctx, tx, newRank)
}

// RankToTop moves an issue to the top of its own frame.
func (s *Store) RankToTop(ctx context.Context, issueID model.ID) (storage.RankEnd, error) {
	return s.rankToEdge(ctx, issueID, storage.RankTop)
}

// RankToBottom moves an issue to the bottom of its own frame.
func (s *Store) RankToBottom(ctx context.Context, issueID model.ID) (storage.RankEnd, error) {
	return s.rankToEdge(ctx, issueID, storage.RankBottom)
}

// rankToEdge moves an issue to one end of its own frame.
//
// The end is a frame's end, never the workspace's. A child ranked to the top
// leads its siblings, and seeding its key from the globally-first rank would
// draw that key from a keyspace shared with issues it is never compared
// against — one epic's edits would displace the top level's keys, and the next
// top-level promotion would be computed against a child. Scoping the lookup
// keeps the written key comparable only to the keys it is actually read
// against. [LAW:types-are-the-program]
//
// Which key is a frame's question; how much room sits beside it is not, and
// roomBesideTx is where the two are kept apart — see it for why an open bound
// beside a frame-local key would mint a rank another issue is already holding.
//
// [LAW:single-enforcer] Both edge verbs take their key from frameEdgeHolderTx,
// so there is no second notion of the rank at a frame's edge, and they measure
// the room beside it through the same roomBesideTx a create and a relative
// move do. Creation asks a different population at the bottom — the whole
// workspace, see nextRankForPlacement — and alone answers for an empty one, in
// filingBoundsTx; the rest is shared through edgeFor rather than copied.
func (s *Store) rankToEdge(ctx context.Context, issueID model.ID, placement storage.RankPlacement) (storage.RankEnd, error) {
	if _, err := s.mustRankable(ctx, issueID); err != nil {
		return storage.RankEnd{}, err
	}
	edge, err := edgeFor(placement)
	if err != nil {
		return storage.RankEnd{}, err
	}
	// Both the frame and its edge are read inside the mutation, under the same
	// commit lock as the write they seed. Reading the frame before the lock
	// would leave a window in which a concurrent reparent moves the issue: the
	// edge lookup would then be scoped to a container the issue has already
	// left, and the key written would be drawn from a keyspace it is never read
	// against. [LAW:no-ambient-temporal-coupling]
	return mutationValue(ctx, s, "rank to "+edge.name, func(ctx context.Context, tx *sql.Tx) (storage.RankEnd, error) {
		f, err := frameOfTx(ctx, tx, issueID)
		if err != nil {
			return storage.RankEnd{}, err
		}
		holderID, _, err := frameEdgeHolderTx(ctx, tx, f, edge)
		if err != nil {
			return storage.RankEnd{}, err
		}
		// An issue already holding its frame's edge has nowhere to go. Writing
		// its own rank back would bump updated_at and report a promotion that
		// never happened; the caller is told instead. [LAW:no-silent-failure]
		end := storage.RankEnd{Frame: f, Moved: holderID != issueID}
		if !end.Moved {
			return end, nil
		}
		keys, err := edge.ranksBeyondTx(ctx, tx, f, 1, issueID)
		if err != nil {
			return storage.RankEnd{}, fmt.Errorf("rank to %s: %w", edge.name, err)
		}
		return end, writeRankTx(ctx, tx, issueID, keys[0], s.clock.Now().Format(time.RFC3339Nano))
	})
}

// resolveRankSet maps the named IDs onto the frame-comparable representatives
// a rank-set order is actually about (see storage.FrameRepresentatives). Two
// named IDs collapsing onto one representative is rejected: the requested
// total order places issues from inside one epic relative to outsiders, which
// no frame-coherent write can express — honoring part of the order while
// silently discarding the rest would misrepresent the request.
// [LAW:no-silent-failure]
//
// It reads through whatever querier it is handed so the caller decides whether
// the parentage is walked under the commit lock. RankSet hands it the
// transaction, because the frame this returns is what scopes the read of the
// frame's keys: resolved beforehand, a concurrent reparent leaves it naming a
// container the representatives have already left, and the stack is written
// into a keyspace nothing reads it in. [LAW:no-ambient-temporal-coupling]
func resolveRankSet(ctx context.Context, q rowQueryer, ids []model.ID) ([]storage.RankSetResolution, storage.Frame, error) {
	chains := make([][]model.ID, len(ids))
	for i, id := range ids {
		chain, err := ancestorChain(ctx, q, id)
		if err != nil {
			return nil, storage.TopLevel, err
		}
		chains[i] = chain
	}
	reps, f, err := storage.FrameRepresentatives(chains)
	if err != nil {
		return nil, storage.TopLevel, fmt.Errorf("rank set: %w", err)
	}
	resolutions, err := storage.RankSetResolutions(ids, reps)
	if err != nil {
		return nil, storage.TopLevel, err
	}
	return resolutions, f, nil
}

// RankSet establishes absolute order across the given IDs by stacking them at
// the top of the representatives' own frame in the order supplied: ids[0]
// becomes topmost, ids[1] ranks just below, etc. IDs are first resolved to
// their frame-comparable representatives (a child's stand-in is its epic), so
// the order written is always frame-coherent and nothing inside any epic is
// reordered.
//
// Past a respace that makes room, only named issues are written, so the cost is
// the set's and not the frame's:
// the frame's head is read, the keys of the named issues that already lead it
// are handed round, and every other named issue takes a key past the frame's
// top, placed once for the whole set. An issue the set passes keeps its key, and
// with it its order among the unnamed. Atomic — every assignment commits together
// or none does. Validates IDs exist and rejects duplicates before any write.
// [LAW:single-enforcer] Multi-issue rank reassignment lives in this one
// transaction so partial-application states cannot occur.
func (s *Store) RankSet(ctx context.Context, ids []model.ID) (storage.RankSetResult, error) {
	if err := storage.ValidateRankSetIDs(ids); err != nil {
		return storage.RankSetResult{}, err
	}
	// Existence and liveness run before the lock so a caller naming a missing or
	// deleted issue gets that answer directly, rather than out of a transaction.
	// The answer cannot stay true — the row can be deleted between here and the
	// write — so this gate decides the message, never the invariant: the write
	// owns liveness under the lock, as resolveRankSet owns the frame.
	// [LAW:parse-dont-validate]
	for _, id := range ids {
		if _, err := s.mustRankable(ctx, id); err != nil {
			return storage.RankSetResult{}, err
		}
	}
	return mutationValue(ctx, s, "rank set", func(ctx context.Context, tx *sql.Tx) (storage.RankSetResult, error) {
		resolutions, f, err := resolveRankSet(ctx, tx, ids)
		if err != nil {
			return storage.RankSetResult{}, err
		}
		result := storage.RankSetResult{Resolutions: resolutions, Frame: f}
		account := RankSetAccount{Frame: f, Named: len(ids)}
		observer := rankObserverFrom(ctx)
		ranked := make([]model.ID, len(resolutions))
		for i, r := range resolutions {
			ranked[i] = r.RankedID
		}
		// One row past the set is the most it takes to reach an unnamed issue.
		head, err := frameHeadTx(ctx, tx, f, len(ranked)+1)
		if err != nil {
			return storage.RankSetResult{}, fmt.Errorf("rank set: %w", err)
		}
		// An order that has arrived writes nothing: its issues stand where they
		// were asked to, and a stamp would say otherwise.
		if len(head) >= len(ranked) && slices.EqualFunc(head[:len(ranked)], ranked, func(row rankedIssue, id model.ID) bool { return row.id == id }) {
			hear(ctx, func() { observer.RankSet(account) })
			return result, nil
		}
		if err := refuseReversedTie(head[:min(len(ranked), len(head))], ranked); err != nil {
			return storage.RankSetResult{}, err
		}
		position := make(map[model.ID]int, len(head))
		for i, row := range head {
			position[row.id] = i
		}
		run := rankSetLeadingRun(head, ranked)
		minted, err := topEdge.ranksBeyondTx(ctx, tx, f, len(ranked)-len(run), "")
		if err != nil {
			return storage.RankSetResult{}, fmt.Errorf("rank set: %w", err)
		}
		// Making room rewrites keys and keeps the order, so the run is still the
		// frame's first rows and only its keys have to be read again.
		run, err = frameHeadTx(ctx, tx, f, len(run))
		if err != nil {
			return storage.RankSetResult{}, fmt.Errorf("rank set: %w", err)
		}
		held := make(map[model.ID]string, len(run))
		slots := slices.Clone(minted)
		for _, row := range run {
			held[row.id] = row.rank
			slots = append(slots, row.rank)
		}
		// Each named issue takes its slot's key. Which of them moved is one
		// question with one answer, its place in the frame before and after: a
		// key handed round can leave an issue where it stood, and an issue can
		// move on the key it already held. Only a moved issue is stamped, because
		// updated_at says how long a ticket has sat untouched.
		// [LAW:single-enforcer]
		var writes []rankWrite
		now := s.clock.Now().Format(time.RFC3339Nano)
		for i, id := range ranked {
			stood, inHead := position[id]
			moved := !inHead || stood != i
			if moved || slots[i] != held[id] {
				writes = append(writes, rankWrite{id: id, rank: slots[i], touched: moved})
				if moved {
					account.Touched++
				}
			}
		}
		if err := writeRanksTx(ctx, tx, writes, now); err != nil {
			return storage.RankSetResult{}, fmt.Errorf("rank set: %w", err)
		}
		for _, key := range minted {
			if err := smoothRanksIfNeededTx(ctx, tx, key); err != nil {
				return storage.RankSetResult{}, fmt.Errorf("rank set: %w", err)
			}
		}
		account.Minted = len(minted)
		account.Rewritten = len(writes)
		hear(ctx, func() { observer.RankSet(account) })
		return result, nil
	})
}

// ReversedTieError is the refusal of a rank set that would write Above directly
// over Below while the two share Key, against their ids. Its record names the
// pair on the event of whichever command ran the rank set.
type ReversedTieError struct {
	Above, Below model.ID
	Key          string
}

func (e ReversedTieError) Error() string {
	return fmt.Sprintf("rank set: %s and %s share the key %q, which a listing breaks by id, so %s cannot be written above %s; separate them first with `lit rank %s --above %s`",
		e.Above, e.Below, e.Key, e.Above, e.Below, e.Above, e.Below)
}

// RefusesCommand marks ReversedTieError as a Refusal.
func (ReversedTieError) RefusesCommand() {}

var (
	_ model.Refusal       = ReversedTieError{}
	_ model.RecordedError = ReversedTieError{}
)

// EventRecord puts the refused pair on the failed command's event, the one it
// would have written above first.
func (e ReversedTieError) EventRecord() (map[string]any, map[string]int) {
	return map[string]any{"rank_set.refused_tie": []string{e.Above.Raw(), e.Below.Raw()}}, nil
}

// refuseReversedTie refuses an order that sets one of the issues standing in the
// places it fills directly above an issue sharing its key, against their ids. A
// listing breaks that tie by id. A minted key could write the pair, but a tie is
// parted on purpose: the error names it with the move that gives each issue a key
// of its own, and nothing is written. [LAW:no-silent-failure]
func refuseReversedTie(places []rankedIssue, ranked []model.ID) error {
	held := make(map[model.ID]string, len(places))
	for _, row := range places {
		held[row.id] = row.rank
	}
	for i := 1; i < len(ranked); i++ {
		above, below := ranked[i-1], ranked[i]
		if key, stands := held[above]; stands && held[below] == key && below < above {
			return ReversedTieError{Above: above, Below: below, Key: key}
		}
	}
	return nil
}

// rankSetLeadingRun is the rows of a frame's head whose keys a rank set can hand
// round: those ahead of its first unnamed row, up to the first key two rows
// share. A shared key cannot pass to another issue, because a listing breaks the
// tie by id and the id might sort the wrong way. It stops rather than skips, so
// the run stays the frame's first rows.
func rankSetLeadingRun(head []rankedIssue, ranked []model.ID) []rankedIssue {
	named := make(map[model.ID]struct{}, len(ranked))
	for _, id := range ranked {
		named[id] = struct{}{}
	}
	for i, row := range head {
		_, isNamed := named[row.id]
		if !isNamed || (i+1 < len(head) && head[i+1].rank == row.rank) {
			return head[:i]
		}
	}
	return head
}

// rankWrite is one issue's new key, and whether the write is an update to that
// issue — which a named issue's move is and a key rewritten under an issue that
// stays put is not.
type rankWrite struct {
	id      model.ID
	rank    string
	touched bool
}

// writeRanksTx hands each issue the key its write names, one statement per id
// chunk (see idChunks for why this write chunks where reads join).
//
// A respace or a large rank set rewrites many keys at once, so the keys are
// written as a chunked CASE rather than a statement per issue: the cost of the
// write grows by round trips per chunk, never per row. updated_at rides in the
// same statement: a touched issue takes now, and an untouched one is handed
// NULL, which COALESCE turns back into the stamp it already held. Every key the
// rank paths write goes through here, so the liveness predicate on the UPDATE
// is the one enforcement of "a placement never lands on a deleted issue" (see
// writeRankTx). The open-time backfill, ensureIssueRanks, is no placement: it
// keys every unranked row, deleted ones included, with its own UPDATE.
func writeRanksTx(ctx context.Context, tx *sql.Tx, writes []rankWrite, now string) error {
	byID := make(map[model.ID]rankWrite, len(writes))
	ids := make([]model.ID, len(writes))
	longest := 0
	for i, w := range writes {
		byID[w.id] = w
		ids[i] = w.id
		longest = max(longest, len(w.rank))
	}
	observer := rankObserverFrom(ctx)
	hear(ctx, func() { observer.Wrote(longest) })
	stampOf := map[bool]any{true: now, false: nil}
	for _, chunk := range idChunks(ids) {
		keys := make([]any, 0, 2*len(chunk))
		stamps := make([]any, 0, 2*len(chunk))
		inArgs := make([]any, 0, len(chunk))
		for _, id := range chunk {
			inArgs = append(inArgs, id)
			keys = append(keys, id, byID[id].rank)
			stamps = append(stamps, id, stampOf[byID[id].touched])
		}
		whens := strings.Repeat("WHEN ? THEN ? ", len(chunk))
		query := fmt.Sprintf(`UPDATE issues SET item_rank = CASE id %s END,
			updated_at = COALESCE(CASE id %s END, updated_at)
			WHERE deleted_at IS NULL AND id IN (%s)`, whens, whens, placeholders(len(chunk)))
		if _, err := tx.ExecContext(ctx, query, slices.Concat(keys, stamps, inArgs)...); err != nil {
			return fmt.Errorf("rewrite the keys of %v: %w", chunk, err)
		}
	}
	return nil
}

// ancestorChain returns the parent-child ancestry of an issue, self first,
// root last, following only non-deleted parents. The on-disk relation rows
// are a trust boundary: a parent cycle is corrupt data and fails loudly
// rather than looping. [LAW:no-silent-failure]
//
// The walk refuses a deleted starting id for the same reason it refuses a
// deleted parent. Frame resolution substitutes a representative for an id it
// cannot compare directly — a child of an epic named beside a top-level issue
// resolves to the epic — and from there on it is the representative that every
// later check sees. writeRankTx re-reads the row it writes, but that row is the
// representative; the named id, live when the pre-lock gate read it and
// deleted a moment later, would be re-read by nothing. The chain's seed is
// where that id would otherwise stop being examined, so it is where the
// examination belongs. [LAW:single-enforcer]
func ancestorChain(ctx context.Context, q rowQueryer, id model.ID) ([]model.ID, error) {
	if err := requireLiveTx(ctx, q, id); err != nil {
		return nil, err
	}
	chain := []model.ID{id}
	seen := map[model.ID]struct{}{id: {}}
	for cur := id; ; {
		var parent model.ID
		err := q.QueryRowContext(ctx,
			`SELECT r.dst_id FROM relations r JOIN issues p ON p.id = r.dst_id
			 WHERE r.src_id = ? AND r.type = 'parent-child' AND p.deleted_at IS NULL
			 ORDER BY r.dst_id LIMIT 1`, cur).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			return chain, nil
		}
		if err != nil {
			return nil, fmt.Errorf("ancestor chain of %s: %w", id, err)
		}
		if _, ok := seen[parent]; ok {
			// The chain from parent up to the last hop is the loop, each the
			// child of the next. [LAW:single-enforcer] one refusal type names a
			// loop to the CLI, whichever read met it.
			return nil, fmt.Errorf("ancestor chain of %s: %w", id, storage.ParentCycleError{Cycle: chain[slices.Index(chain, parent):]})
		}
		seen[parent] = struct{}{}
		chain = append(chain, parent)
		cur = parent
	}
}

// resolveComparableFrame maps a relative rank request onto the pair it is
// actually about: ranking a standalone ticket against an epic's child behaves
// as ranking against the epic itself, and ranking the child against the
// standalone moves the epic (see storage.FrameRepresentatives). Ranking an
// issue relative to its own container (or descendant) has no frame-coherent
// meaning and is rejected. [LAW:no-silent-failure]
func resolveComparableFrame(issueChain, targetChain []model.ID) (movedID, anchorID model.ID, f storage.Frame, err error) {
	reps, f, err := storage.FrameRepresentatives([][]model.ID{issueChain, targetChain})
	if err != nil {
		return "", "", storage.TopLevel, err
	}
	return reps[0], reps[1], f, nil
}

// checkRankPair refuses a relative rank request that cannot be served at all:
// an issue ranked against itself, one that does not exist, one in the trash.
//
// It runs before the commit lock so that a caller naming a deleted or missing
// issue gets that answer directly, rather than as a failure surfacing from
// inside a transaction. What it cannot do is keep the answer true: the row can
// be deleted between here and the write. So this gate decides the message, and
// never the invariant — writeRankTx re-establishes liveness under the lock and
// owns "a placement never lands on a deleted issue", exactly as rankPairTx owns the
// frame for the same reason. [LAW:parse-dont-validate]
func (s *Store) checkRankPair(ctx context.Context, issueID, targetID model.ID) error {
	if issueID == targetID {
		return model.ValidationError{Message: "cannot rank an issue relative to itself"}
	}
	if _, err := s.mustRankable(ctx, targetID); err != nil {
		return err
	}
	if _, err := s.mustRankable(ctx, issueID); err != nil {
		return err
	}
	return nil
}

// rankPairTx resolves a relative rank request into the pair it is actually
// about and the frame both representatives live in, read inside the caller's
// transaction.
//
// The frame is why this runs under the lock rather than beside it. It scopes the
// neighbor query, so a frame resolved beforehand and invalidated by a concurrent
// reparent sends the midpoint into a keyspace the issue no longer belongs to:
// the cross-frame bleed these verbs exist to avoid, reached through timing
// instead of arithmetic. [LAW:no-ambient-temporal-coupling]
//
// [LAW:single-enforcer] Both relative rank ops route through this one
// resolution so cross-frame semantics cannot drift between above and below.
func rankPairTx(ctx context.Context, tx *sql.Tx, issueID, targetID model.ID) (storage.RankMove, storage.Frame, error) {
	issueChain, err := ancestorChain(ctx, tx, issueID)
	if err != nil {
		return storage.RankMove{}, storage.TopLevel, err
	}
	targetChain, err := ancestorChain(ctx, tx, targetID)
	if err != nil {
		return storage.RankMove{}, storage.TopLevel, err
	}
	movedID, anchorID, f, err := resolveComparableFrame(issueChain, targetChain)
	if err != nil {
		return storage.RankMove{}, storage.TopLevel, err
	}
	return storage.RankMove{MovedID: movedID, AnchorID: anchorID}, f, nil
}

// anchorRankTx reads the anchor's key inside the caller's transaction, since a key
// another writer replaced is not the one asked for [LAW:no-ambient-temporal-coupling],
// and finds no unranked anchor, whose "" would bound the move as an open end. [LAW:no-silent-failure]
func anchorRankTx(ctx context.Context, tx *sql.Tx, anchorID model.ID) (string, error) {
	var anchorRank string
	err := tx.QueryRowContext(ctx, `SELECT item_rank FROM issues WHERE id = ? AND deleted_at IS NULL AND item_rank != ''`, anchorID).Scan(&anchorRank)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("cannot rank against %s: it was deleted while the move was being applied, or it has no rank", anchorID)
	}
	if err != nil {
		return "", fmt.Errorf("rank of %s: %w", anchorID, err)
	}
	return anchorRank, nil
}

// rankBetweenTx returns a key strictly between the pair of keys bounds reads.
func rankBetweenTx(ctx context.Context, tx *sql.Tx, bounds func() (lower, upper string, err error)) (string, error) {
	keys, err := ranksBetweenTx(ctx, tx, 1, bounds)
	if err != nil {
		return "", err
	}
	return keys[0], nil
}

// ranksBetweenTx returns n ascending keys strictly between the pair of keys
// bounds reads.
//
// Two keys can leave no room between them: a rank can sit next to itself
// extended by zeros, a pair can have nothing inside rank.MaxLength, and a corner
// can be too deep to step out of, and rank.Between refuses each with
// rank.ErrNoRoom. The move asked for is still coherent, so the pair is made room
// for rather than refused: the ranks around it are respaced, which leaves room
// by construction, and the pair is read again, because respacing rewrote both
// keys. [LAW:no-silent-failure] A second refusal is returned, not retried.
func ranksBetweenTx(ctx context.Context, tx *sql.Tx, n int, bounds func() (lower, upper string, err error)) ([]string, error) {
	lower, upper, err := bounds()
	if err != nil {
		return nil, err
	}
	between, err := rank.Between(lower, upper, n)
	if errors.Is(err, rank.ErrNoRoom) {
		// The pair sorts adjacent, so the window around either bound holds both,
		// and an open end refuses only past a corner too deep to step out of.
		if err := smoothRanksTx(ctx, tx, cmp.Or(upper, lower)); err != nil {
			return nil, fmt.Errorf("make room between %q and %q: %w", lower, upper, err)
		}
		if lower, upper, err = bounds(); err != nil {
			return nil, err
		}
		between, err = rank.Between(lower, upper, n)
	}
	if err != nil {
		return nil, fmt.Errorf("place %d keys between %q and %q: %w", n, lower, upper, err)
	}
	return between, nil
}

// rankBesideTx mints the key directly beside anchorID's on e's side: strictly
// between the anchor's key and the nearest key the workspace holds past it,
// leaving out vacating, the issue that will hold the new key. The anchor's key
// is read by id inside the bounds, not once up front, because a pair with no
// room between it is respaced and read again (ranksBetweenTx), and the respace
// rewrites the anchor's key too.
func (e rankEdge) rankBesideTx(ctx context.Context, tx *sql.Tx, anchorID, vacating model.ID) (string, error) {
	return rankBetweenTx(ctx, tx, func() (string, string, error) {
		anchorRank, err := anchorRankTx(ctx, tx, anchorID)
		if err != nil {
			return "", "", err
		}
		return e.roomBesideTx(ctx, tx, anchorRank, vacating)
	})
}

// rankRestore returns a restored issue to the rank order: at the key it held
// when it was deleted, or, when a live issue has since taken that key, at a
// fresh key directly before the holder that lists first. Rank reads count only
// live rows, so while the issue was deleted a create, a respace or a move could
// mint its key, and the holder has held that place in the order since.
//
// A restore is the store verb that brings a deleted row back to the order, so
// it settles its own key here. A sync landing that merges a row back to life
// settles shared keys in landExport instead (separateRankCollisions).
type rankRestore struct{ issue rankedIssue }

// aroundTx owns the order of the restore's steps. [LAW:no-ambient-temporal-coupling]
// The key is decided before update, while the row is still deleted: the holder
// lookup, the room beside the holder and a respace that makes room all read
// live rows only, so none of them counts the stale key. A fresh key is written
// after update, because writeRankTx puts a key only on a live row. A key nobody
// took is not rewritten, so the issue returns to its old place.
func (r rankRestore) aroundTx(ctx context.Context, tx *sql.Tx, now string, update func() error) error {
	holders, err := rankRows(ctx, tx, atRankQuery, r.issue.rank)
	if err != nil {
		return fmt.Errorf("live holders of %s's key %q: %w", r.issue.id, r.issue.rank, err)
	}
	slices.SortFunc(holders, compareRankedIssues)
	decided := RankRestore{Issue: r.issue.id, Holders: make([]model.ID, len(holders))}
	for i, holder := range holders {
		decided.Holders[i] = holder.id
	}
	observer := rankObserverFrom(ctx)
	hear(ctx, func() { observer.Restored(decided) })
	if len(holders) == 0 {
		return update()
	}
	key, err := topEdge.rankBesideTx(ctx, tx, holders[0].id, r.issue.id)
	if err != nil {
		return fmt.Errorf("restore %s to the rank order: %w", r.issue.id, err)
	}
	if err := update(); err != nil {
		return err
	}
	return writeRankTx(ctx, tx, r.issue.id, key, now)
}

// RankAbove moves an issue to rank immediately above the target issue,
// after resolving both to their comparable frame (see resolveComparableFrame).
func (s *Store) RankAbove(ctx context.Context, issueID, targetID model.ID) (storage.RankMove, error) {
	if err := s.checkRankPair(ctx, issueID, targetID); err != nil {
		return storage.RankMove{}, err
	}
	return mutationValue(ctx, s, "rank above", func(ctx context.Context, tx *sql.Tx) (storage.RankMove, error) {
		move, _, err := rankPairTx(ctx, tx, issueID, targetID)
		if err != nil {
			return storage.RankMove{}, err
		}
		// rankPairTx has already resolved the anchor within the pair's frame,
		// which is the frame's whole say in this: it picks the key the move
		// lands beside. The room beside that key is measured across the
		// workspace, because the keyspace is one order every frame shares.
		// Scoping this read to the frame as well would leave the bound open
		// whenever the frame holds nothing further out, and put a moved issue
		// on a key one of its own children is holding. [LAW:single-enforcer]
		// The read is topEdge's, the same one filing at a frame's top measures
		// with.
		//
		// A descendant's key can be the wall here, so ranking a container
		// relative to an outsider can leave it past its own contents. That is
		// the contract rather than an accident of this read: the memory engine
		// inserts at the anchor's own index, carrying no notion of containment
		// either, and the two engines are checked against each other.
		// Excluding the moved issue's subtree would put the store at odds with
		// the memory engine. Tracked as links-rank-omey.
		newRank, err := topEdge.rankBesideTx(ctx, tx, move.AnchorID, move.MovedID)
		if err != nil {
			return storage.RankMove{}, fmt.Errorf("rank-above: %w", err)
		}
		return move, writeRankTx(ctx, tx, move.MovedID, newRank, s.clock.Now().Format(time.RFC3339Nano))
	})
}

// RankBelow moves an issue to rank immediately below the target issue,
// after resolving both to their comparable frame (see resolveComparableFrame).
func (s *Store) RankBelow(ctx context.Context, issueID, targetID model.ID) (storage.RankMove, error) {
	if err := s.checkRankPair(ctx, issueID, targetID); err != nil {
		return storage.RankMove{}, err
	}
	return mutationValue(ctx, s, "rank below", func(ctx context.Context, tx *sql.Tx) (storage.RankMove, error) {
		move, _, err := rankPairTx(ctx, tx, issueID, targetID)
		if err != nil {
			return storage.RankMove{}, err
		}
		// bottomEdge's read, for the same reason RankAbove takes topEdge's: the
		// frame chose the anchor, and the room beside it belongs to the whole
		// keyspace.
		newRank, err := bottomEdge.rankBesideTx(ctx, tx, move.AnchorID, move.MovedID)
		if err != nil {
			return storage.RankMove{}, fmt.Errorf("rank-below: %w", err)
		}
		return move, writeRankTx(ctx, tx, move.MovedID, newRank, s.clock.Now().Format(time.RFC3339Nano))
	})
}

// smoothRanksIfNeededTx re-spaces the window around triggerRank when writing it
// spent its spot's gaps. An edge key never moves, so a neighbour with nothing
// past it is not one a respace could move, and a key nothing holds any more was
// already respaced: a repair's later triggers can name one.
func smoothRanksIfNeededTx(ctx context.Context, tx *sql.Tx, triggerRank string) error {
	if len(triggerRank) < rank.Ceiling(triggerRank) {
		return nil
	}
	held, err := rankRows(ctx, tx, atRankQuery, triggerRank)
	if err != nil {
		return fmt.Errorf("smooth: holders: %w", err)
	}
	if len(held) == 0 {
		return nil
	}
	below, err := rankRows(ctx, tx, belowRankQuery, triggerRank, 2)
	if err != nil {
		return fmt.Errorf("smooth: neighbours below: %w", err)
	}
	above, err := rankRows(ctx, tx, aboveRankQuery, triggerRank, 2)
	if err != nil {
		return fmt.Errorf("smooth: neighbours above: %w", err)
	}
	var movable []string
	for _, side := range [][]rankedIssue{below, above} {
		if len(side) == 2 {
			movable = append(movable, side[0].rank)
		}
	}
	if !rank.Crowded(triggerRank, movable...) {
		return nil
	}
	return smoothRanksTx(ctx, tx, triggerRank)
}

const (
	belowRankQuery = `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank != '' AND item_rank < ? ORDER BY item_rank DESC LIMIT ?`
	aboveRankQuery = `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank > ? ORDER BY item_rank ASC LIMIT ?`
	atRankQuery    = `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL AND item_rank = ?`
)

// rankWindowTx reads the rows within k keys of triggerRank on each side. Each
// side's farthest key stays outside as the bound, clamped to the first or last
// key, and rows tied with a bound stay outside with it. A side is open only
// when the trigger is itself the edge. rows is what the window moves, and every
// ranked row once neither side has a key left to widen to.
func rankWindowTx(ctx context.Context, tx *sql.Tx, triggerRank string, k int) (window rank.Window, rows, whole []rankedIssue, err error) {
	below, err := rankRows(ctx, tx, belowRankQuery, triggerRank, k)
	if err != nil {
		return window, nil, nil, fmt.Errorf("smooth: below: %w", err)
	}
	above, err := rankRows(ctx, tx, aboveRankQuery, triggerRank, k)
	if err != nil {
		return window, nil, nil, fmt.Errorf("smooth: above: %w", err)
	}
	rows, err = rankRows(ctx, tx, atRankQuery, triggerRank)
	if err != nil {
		return window, nil, nil, fmt.Errorf("smooth: at: %w", err)
	}
	if len(below) < k && len(above) < k {
		whole = slices.Concat(below, rows, above)
		slices.SortFunc(whole, compareRankedIssues)
		window.Whole = len(whole)
	}
	for _, side := range []struct {
		rows  []rankedIssue
		bound *string
	}{{below, &window.Lower}, {above, &window.Upper}} {
		if len(side.rows) == 0 {
			continue
		}
		*side.bound = side.rows[len(side.rows)-1].rank
		rows = append(rows, slices.DeleteFunc(slices.Clone(side.rows), func(r rankedIssue) bool { return r.rank == *side.bound })...)
	}
	slices.SortFunc(rows, compareRankedIssues)
	window.Rows = len(rows)
	return window, rows, whole, nil
}

// smoothRanksTx re-spaces the window rank.Respace settles on around triggerRank.
// The window keeps its order, rows sharing a key in id order as every listing
// shows them. An unranked row is never in it: the empty key sorts below every
// other, and a respace that swept it up would rank an issue nobody asked to
// rank.
func smoothRanksTx(ctx context.Context, tx *sql.Tx, triggerRank string) error {
	var rows, every []rankedIssue
	keys, whole, err := rank.Respace(triggerRank, func(k int) (rank.Window, error) {
		var window rank.Window
		var err error
		window, rows, every, err = rankWindowTx(ctx, tx, triggerRank, k)
		return window, err
	})
	if err != nil {
		return fmt.Errorf("smooth: %w", err)
	}
	if whole {
		rows = every
	}
	// A respace is not an update to anyone, so no write in it is touched.
	var writes []rankWrite
	for i, item := range rows {
		if keys[i] != item.rank {
			writes = append(writes, rankWrite{id: item.id, rank: keys[i]})
		}
	}
	if err := writeRanksTx(ctx, tx, writes, ""); err != nil {
		return fmt.Errorf("smooth: %w", err)
	}
	respace := Respace{Rows: len(rows), Rewritten: len(writes), LongestKey: longestKey(keys), Ceiling: rank.Ceiling(triggerRank)}
	observer := rankObserverFrom(ctx)
	hear(ctx, func() { observer.Respaced(respace) })
	return nil
}

// rankRows runs a rank query and returns every row it matches, in the order
// the query asks for. A respace's reads cost the window it respaces, and a rank
// set's the head of the frame it reorders.
func rankRows(ctx context.Context, q rowQueryer, query string, args ...any) ([]rankedIssue, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rankedIssue
	for rows.Next() {
		var item rankedIssue
		if err := rows.Scan(&item.id, &item.rank); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// nearestRank returns the single rank a LIMIT 1 query selects, or "" — the
// open end of the keyspace — when it selects nothing.
func nearestRank(ctx context.Context, q rowQueryer, query string, args ...any) (string, error) {
	var found string
	err := q.QueryRowContext(ctx, query, args...).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return found, nil
}

// rowQueryer abstracts the query surface that *sql.DB and *sql.Tx share, so one
// implementation of a read serves callers that hold the commit lock and callers
// that do not.
// [LAW:single-enforcer] A read reachable from both stances is written once,
// against this interface, so Doctor's lock-free pass and the mutating rank paths
// cannot read the store two different ways. The rule is that there is no second
// site, whoever the readers are.
type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// liveIssueIDs returns the set of non-archived, non-deleted issue IDs whose
// lifecycle is not started or active. Archived issues are user-deprioritized
// and do not generate actionable inversions, for the same reason finished
// issues do not.
//
// The classification is settled in Go, never in SQL, and that is load-bearing.
// Epics store status=NULL by design — the issues_status_check constraint in
// migrations/00001_baseline.sql encodes it: epics have status IS NULL, leaves
// carry a known value — and derive their state from their children via AllOf.
// So a SQL-side `status != 'closed'` test evaluates to NULL rather than TRUE
// for every epic and silently drops every blocks-edge pointing at one, so
// Doctor would report zero inversions where ready flags the same edge.
// Each issue's state is composed through the canonical path instead, an epic's
// from its children's states as hydration composes it, never a raw column peek
// that would lie about an epic. Only the states are read: the classification
// needs nothing else of an issue.
// [LAW:one-source-of-truth] State classification rides the lifecycle here,
// the same predicate ready uses for its rank_inversion annotations.
func (s *Store) liveIssueIDs(ctx context.Context) (map[model.ID]struct{}, error) {
	set, err := storage.StatusesInForce(ctx, s)
	if err != nil {
		return nil, fmt.Errorf("list live issues: %w", err)
	}
	rows, err := s.inFlowStateRows(ctx)
	if err != nil {
		return nil, fmt.Errorf("list live issues: %w", err)
	}
	children, err := s.childStatesUnder(ctx, rows, set)
	if err != nil {
		return nil, fmt.Errorf("list live issues: %w", err)
	}
	out := make(map[model.ID]struct{}, len(rows))
	for _, row := range rows {
		state, err := model.StateOf(row.IssueType, row.Status, children[row.ID], set)
		if err != nil {
			return nil, fmt.Errorf("list live issues: %w", err)
		}
		if model.InPlay(row.Retention, state.Category()) {
			out[row.ID] = struct{}{}
		}
	}
	return out, nil
}

// inFlowStateRows reads the state row of every issue neither archived nor
// deleted: the only rows model.InPlay can keep, so a damaged row that is out
// of the flow cannot fail a read that has no use for it. The WHERE clause is
// model.InPlay's retention half rendered for the planner.
func (s *Store) inFlowStateRows(ctx context.Context) ([]storage.StateRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+stateColumnsBare+` FROM issues WHERE archived_at IS NULL AND deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]storage.StateRow, 0)
	for rows.Next() {
		row, err := scanState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// loadBlocksEdges returns every blocked-by relation whose endpoints are both
// non-deleted. It does not filter on rank: the constraint graph is what it is
// whatever the current ranks say, and every caller asks about the graph rather
// than about placement.
func loadBlocksEdges(ctx context.Context, q rowQueryer) ([]storage.DependencyEdge, error) {
	// ORDER BY makes edge iteration — and therefore the adjacency order that
	// findBlocksCycle's DFS follows — stable across runs and engines, so the
	// reported cycle path is deterministic.
	rows, err := q.QueryContext(ctx, `SELECT r.src_id, r.dst_id FROM `+liveBlocksEdges+` ORDER BY r.src_id, r.dst_id`)
	if err != nil {
		return nil, fmt.Errorf("query blocked-by edges: %w", err)
	}
	defer rows.Close()
	edges := make([]storage.DependencyEdge, 0)
	for rows.Next() {
		var e storage.DependencyEdge
		if err := rows.Scan(&e.Dependent, &e.Dependency); err != nil {
			return nil, fmt.Errorf("scan blocked-by edge: %w", err)
		}
		edges = append(edges, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("blocked-by edges rows: %w", err)
	}
	return edges, nil
}

// blocksPrecedenceAdj builds the precedence adjacency dependency -> []dependent.
func blocksPrecedenceAdj(edges []storage.DependencyEdge) map[model.ID][]model.ID {
	adj := make(map[model.ID][]model.ID, len(edges))
	for _, e := range edges {
		adj[e.Dependency] = append(adj[e.Dependency], e.Dependent)
	}
	return adj
}

// findBlocksCycle returns one cycle in the blocks precedence graph as an
// ordered, repeated-endpoint path (a -> b -> ... -> a), or nil when the graph
// is acyclic. Node iteration is sorted so the reported cycle is deterministic.
func findBlocksCycle(edges []storage.DependencyEdge) []model.ID {
	adj := blocksPrecedenceAdj(edges)
	nodes := make([]model.ID, 0, len(adj))
	for n := range adj {
		nodes = append(nodes, n)
	}
	slices.Sort(nodes)
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[model.ID]int)
	var stack []model.ID
	var dfs func(model.ID) []model.ID
	dfs = func(n model.ID) []model.ID {
		color[n] = gray
		stack = append(stack, n)
		for _, m := range adj[n] {
			switch color[m] {
			case gray:
				for i, s := range stack {
					if s == m {
						return append(append([]model.ID(nil), stack[i:]...), m)
					}
				}
			case white:
				if c := dfs(m); c != nil {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return nil
	}
	for _, n := range nodes {
		if color[n] == white {
			if c := dfs(n); c != nil {
				return c
			}
		}
	}
	return nil
}

// loadRankOrder returns every non-deleted issue in key order: item_rank
// ascending, with id breaking ties so the sequence is total even where two rows
// share a rank — within a frame, the order tree order lists them in. It is the
// set every rank verb places among, so a repair spaced over it writes no key
// any of them holds.
func loadRankOrder(ctx context.Context, q rowQueryer) ([]rankedIssue, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, item_rank FROM issues WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("query rank order: %w", err)
	}
	defer rows.Close()
	order := make([]rankedIssue, 0)
	for rows.Next() {
		var item rankedIssue
		if err := rows.Scan(&item.id, &item.rank); err != nil {
			return nil, fmt.Errorf("scan rank order: %w", err)
		}
		order = append(order, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank order rows: %w", err)
	}
	slices.SortFunc(order, compareRankedIssues)
	return order, nil
}

// DependencyOrder reads the blocked-by edges between live issues in tree order.
func (s *Store) DependencyOrder(ctx context.Context) (storage.DependencyOrder, error) {
	liveIDs, err := s.liveIssueIDs(ctx)
	if err != nil {
		return storage.DependencyOrder{}, fmt.Errorf("dependency order: %w", err)
	}
	ancestry, err := loadRankAncestry(ctx, s.db)
	if err != nil {
		return storage.DependencyOrder{}, fmt.Errorf("dependency order: %w", err)
	}
	edges, err := loadBlocksEdges(ctx, s.db)
	if err != nil {
		return storage.DependencyOrder{}, fmt.Errorf("dependency order: %w", err)
	}
	return storage.NewDependencyOrder(ancestry, storage.LiveDependencies(edges, liveIDs)), nil
}

// FixRankInversions re-ranks the backlog so every dependency outranks its
// dependent in tree order wherever a rank order can: it sorts each frame by
// the constraints storage.DependencyOrder reads off the blocked-by edges
// between live issues (see repairRankOrder), rewrites the issues that order
// moved, stepping around the keys of the issues no listing reads
// (splitRankOrder), and returns how many it moved. A blocked-by dependency cycle between
// live issues refuses the repair (blocksCycle).
//
// [LAW:single-enforcer] Doctor's rank_inversions count and this repair read the
// same blocked-by edges over the same live set through one DependencyOrder, so
// "no edge is inverted" is one predicate seen twice: the count reports the
// edges that break it, and the order this produces satisfies it by
// construction.
func (s *Store) FixRankInversions(ctx context.Context) (int, error) {
	// Liveness is computed once before the tx: the repair only mutates
	// item_rank, so closure status is invariant across the write. Re-classifying
	// inside the tx would require plumbing the queryer through hydrateIssues;
	// the snapshot semantics are equivalent and simpler.
	// [LAW:dataflow-not-control-flow] Liveness is data the repair reads, not a
	// branch it takes.
	liveIDs, err := s.liveIssueIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("fix rank inversions: snapshot live set: %w", err)
	}
	rerankedCount := 0
	if err := s.withMutation(ctx, "fix rank inversions", func(ctx context.Context, tx *sql.Tx) error {
		order, err := loadRankOrder(ctx, tx)
		if err != nil {
			return fmt.Errorf("fix rank inversions: %w", err)
		}
		ancestry, err := loadRankAncestry(ctx, tx)
		if err != nil {
			return fmt.Errorf("fix rank inversions: %w", err)
		}
		edges, err := loadBlocksEdges(ctx, tx)
		if err != nil {
			return fmt.Errorf("fix rank inversions: load blocked-by edges: %w", err)
		}
		live := storage.LiveDependencies(edges, liveIDs)
		if cycle := blocksCycle(order, live); len(cycle) > 0 {
			return fmt.Errorf("fix rank inversions: %w", &blocksCycleError{path: cycle})
		}
		constraints := storage.NewDependencyOrder(ancestry, live).Constraints()
		ordered, held := splitRankOrder(order, liveIDs, constraints)
		rewrites, err := repairRankOrder(ordered, held, constraints)
		if err != nil {
			return fmt.Errorf("fix rank inversions: %w", err)
		}
		now := s.clock.Now().Format(time.RFC3339Nano)
		writes := make([]rankWrite, len(rewrites))
		moved := 0
		for i, rewrite := range rewrites {
			writes[i] = rankWrite{id: rewrite.id, rank: rewrite.newRank, touched: !rewrite.respaced}
			if !rewrite.respaced {
				moved++
			}
		}
		if err := writeRanksTx(ctx, tx, writes, now); err != nil {
			return fmt.Errorf("fix rank inversions: %w", err)
		}
		// Smoothing runs once the repair is fully applied, never interleaved
		// with it: a pass that re-spaced a window mid-repair would move the
		// anchor ranks the remaining placements were computed against. It
		// preserves relative order, so it never undoes the repair and moves no
		// issue; the ranks it re-spaces, anchors included, are not counted.
		for _, rewrite := range rewrites {
			if err := smoothRanksIfNeededTx(ctx, tx, rewrite.newRank); err != nil {
				return fmt.Errorf("fix rank inversions: smooth ranks: %w", err)
			}
		}
		// Assigned, never accumulated: withStampedMutation may re-run this
		// function after a transient failure rolls its writes back, and a
		// running total would count the discarded attempt too.
		rerankedCount = moved
		return nil
	}); err != nil {
		return 0, err
	}
	return rerankedCount, nil
}
