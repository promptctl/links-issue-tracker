package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
	"github.com/promptctl/links-issue-tracker/internal/suiteenv"
)

// The listing hot path hydrates every open epic's children. The contract under
// test is that the number of SQL round-trips it issues does NOT scale per epic:
// a tree of one epic and a tree of many epics of the same shape and depth must
// cost the identical number of queries. (links-query-efficiency-988d.1)
//
// "Identical" holds at any size, not only while the ids are few: every
// id-keyed read is one join against an idSet, so the label load — which
// receives two ids per epic, the epic and its child — costs one query for 80
// ids as for 2. The counts below compare 1 epic against 40, which under the
// 16-id batching this replaced would have cost four more label queries and
// four more children queries.
//
// This is observed behaviorally — real prepared statements are counted at the
// driver boundary — rather than by asserting the shape of the Go code, so the
// test fails if a future change reintroduces per-epic query fan-out regardless
// of how the loop is written.
func TestLifecycleHydrationQueryCountIsEpicCountIndependent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// A single epic carrying one child, and forty epics each carrying one child,
	// are the same depth and per-epic shape — only the epic count differs. Their
	// listing query counts must be equal.
	oneEpicCount := listingQueryCount(t, ctx, 1)
	fortyEpicCount := listingQueryCount(t, ctx, 40)

	if oneEpicCount != fortyEpicCount {
		t.Fatalf("listing query count scales with epic count: 1 epic = %d queries, 40 epics = %d queries; the per-recursion-level count must be epic-independent", oneEpicCount, fortyEpicCount)
	}
	if oneEpicCount == 0 {
		t.Fatalf("counting driver observed no queries during ListIssues; the wrapper is not on the read path")
	}
}

// listingQueryCount builds a store holding epicCount epics, each with one leaf
// child, then counts the SQL statements ListIssues issues over the full open
// backlog.
func listingQueryCount(t *testing.T, ctx context.Context, epicCount int) int64 {
	t.Helper()
	st := openIssueStore(t, ctx)
	for e := 0; e < epicCount; e++ {
		epic, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Epic"), Lane: storage.SharedLane, Topic: "qcount", IssueType: "epic", Priority: 1})
		if err != nil {
			t.Fatalf("CreateIssue(epic) error = %v", err)
		}
		if _, err := st.CreateIssue(ctx, storage.CreateIssueInput{Prefix: "test", Title: storage.MustParseTitle("Child"), Lane: storage.SharedLane, Topic: "qcount", IssueType: "task", Priority: 0, ParentID: epic.ID, Placement: storage.RankBottom}); err != nil {
			t.Fatalf("CreateIssue(child) error = %v", err)
		}
	}

	counter := swapInCountingDB(t, st)
	atomic.StoreInt64(counter, 0)
	issues, err := st.ListIssues(ctx, storage.Listing{})
	if err != nil {
		t.Fatalf("ListIssues() error = %v", err)
	}
	// Guard against the count being trivially equal because nothing was hydrated.
	gotEpics := 0
	for _, issue := range issues {
		if issue.IssueType.IsContainer() {
			gotEpics++
		}
	}
	if gotEpics != epicCount {
		t.Fatalf("expected %d epics in listing, got %d", epicCount, gotEpics)
	}
	return atomic.LoadInt64(counter)
}

// swapInCountingDB replaces the store's live Dolt connection with one whose
// driver counts every prepared statement, returning the counter.
func swapInCountingDB(t *testing.T, st *Store) *int64 {
	t.Helper()
	n, _ := swapInWatchedDB(t, st)
	return n
}

// swapInRecordingDB replaces the store's live Dolt connection with one whose
// driver records every query it runs, with the values bound to it.
func swapInRecordingDB(t *testing.T, st *Store) *[]issued {
	t.Helper()
	_, ran := swapInWatchedDB(t, st)
	return ran
}

// swapInWatchedDB replaces the store's live Dolt connection with one whose
// driver counts every prepared statement and records every query it runs. It
// mirrors reconnect()'s open-new-then-close-old rotation against the same Dolt
// root, so the replacement sees the data the original committed.
func swapInWatchedDB(t *testing.T, st *Store) (*int64, *[]issued) {
	t.Helper()
	var n int64
	var ran []issued
	inner, err := newDoltConnector(testEnv(), st.doltRootDir, st.workspaceID, doltDatabaseName, newLockHold(context.Background(), testStderr(), suiteenv.Deadlines(), st.doltRootDir, st.access, &longPhase{}))
	if err != nil {
		t.Fatalf("newDoltConnector error = %v", err)
	}
	next := sql.OpenDB(&countingConnector{inner: inner, n: &n, ran: &ran})
	next.SetMaxOpenConns(1)
	next.SetMaxIdleConns(1)
	next.SetConnMaxLifetime(0)
	prev := st.db
	st.db = next
	// Dolt returns a benign context.Canceled on connection shutdown, which the
	// Store boundary normalizes away; mirror that here.
	if err := prev.Close(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("close prior connection error = %v", err)
	}
	t.Cleanup(func() { _ = next.Close() })
	return &n, &ran
}

// countingConnector wraps the real Dolt driver and produces connections that
// tally prepared statements. It deliberately implements only the base
// driver.Conn surface (no QueryerContext/ExecerContext), so database/sql routes
// every QueryContext and ExecContext through Prepare — making one Prepare call
// equal to one query and counting exact.
type countingConnector struct {
	inner driver.Connector
	n     *int64
	ran   *[]issued
}

func (c *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{inner: conn, n: c.n, ran: c.ran}, nil
}

func (c *countingConnector) Driver() driver.Driver { return c.inner.Driver() }

// Close forwards to the wrapped connector so sql.DB.Close really closes the
// inner engine — with the singleton cache bypassed, an unforwarded Close would
// leak the engine (and its journal lock) for the rest of the test process.
func (c *countingConnector) Close() error {
	if closer, ok := c.inner.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

type countingConn struct {
	inner driver.Conn
	n     *int64
	ran   *[]issued
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	atomic.AddInt64(c.n, 1)
	stmt, err := c.inner.Prepare(query)
	if err != nil {
		return nil, err
	}
	return recordingStmt{Stmt: stmt, query: query, ran: c.ran}, nil
}

// issued is one query a connection ran, with the values bound to it.
type issued struct {
	query string
	args  []any
}

// recordingStmt records each query it runs. The connection is held to one at a
// time (swapInWatchedDB), so the record needs no lock.
type recordingStmt struct {
	driver.Stmt
	query string
	ran   *[]issued
}

func (s recordingStmt) QueryContext(ctx context.Context, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]any, len(named))
	for i, v := range named {
		args[i] = v.Value
	}
	*s.ran = append(*s.ran, issued{query: s.query, args: args})
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, named)
}

func (s recordingStmt) ExecContext(ctx context.Context, named []driver.NamedValue) (driver.Result, error) {
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, named)
}

func (c *countingConn) Close() error { return c.inner.Close() }

func (c *countingConn) Begin() (driver.Tx, error) { return c.inner.Begin() } //nolint:staticcheck // base driver.Conn surface is intentional; see type doc.
