// Added by lit (README.lit-patch.md, "First-row query errors"); not part of upstream.

package embedded

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	gms "github.com/dolthub/go-mysql-server/sql"
	"github.com/stretchr/testify/require"
)

// firstRowErrIter is a non-idempotent iterator: its first Next() raises a real
// (non-EOF) error, and every later Next() returns io.EOF. A driver that
// consumes the first row's error anywhere but the caller's Next() and then
// re-drives the iterator sees io.EOF and reports an empty result set.
type firstRowErrIter struct {
	err   error
	calls int
}

func (it *firstRowErrIter) Next(*gms.Context) (gms.Row, error) {
	it.calls++
	if it.calls == 1 {
		return nil, it.err
	}
	return nil, io.EOF
}

func (it *firstRowErrIter) Close(*gms.Context) error { return nil }

// TestDoltRowsNextSurfacesFirstRowError pins that the first row's error is
// what Next() returns, and that reaching it drives the iterator exactly once.
func TestDoltRowsNextSurfacesFirstRowError(t *testing.T) {
	sentinel := errors.New("no common ancestor")
	iter := &firstRowErrIter{err: sentinel}
	rows := &doltRows{rowIter: iter}

	err := rows.Next(make([]driver.Value, 1))
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, 1, iter.calls, "reaching the first row's error must drive the iterator once")
}

// TestQueryFirstRowErrorIsNotAnEmptyResult pins the same contract through
// database/sql and the driver's query path: a query whose first row fails
// reports that failure. Its second row succeeds, so a driver that read the
// first row before the caller and drove on would hand the caller that row.
func TestQueryFirstRowErrorIsNotAnEmptyResult(t *testing.T) {
	_, conn := initializeTestDatabaseConnection(t, false)
	ctx := t.Context()
	_, err := conn.ExecContext(ctx, "CREATE TABLE docs (pk INT PRIMARY KEY, body TEXT)")
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, `INSERT INTO docs VALUES (1, 'not json'), (2, '{"a": 1}')`)
	require.NoError(t, err)

	var v any
	err = conn.QueryRowContext(ctx, "SELECT JSON_EXTRACT(body, '$') FROM docs ORDER BY pk").Scan(&v)
	require.Error(t, err, "the first row's failure, not the second row (%v)", v)
	require.NotErrorIs(t, err, sql.ErrNoRows)
}
