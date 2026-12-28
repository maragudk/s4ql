package drivercheck_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// anyOrderDriver is the name of mattn's driver with the texts of [stmttest.AnyOrder]: a sum, an avg, or a total without an ORDER BY
// in its call overflows an integer where it does in some order of its rows, as in s4ql.
const anyOrderDriver = "sqlite3_any_order"

func init() {
	sql.Register(anyOrderDriver, anyOrder{})
}

type anyOrder struct{}

// Open as [driver.Driver] describes.
func (anyOrder) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return anyOrderConn{c.(*sqlite3.SQLiteConn)}, nil
}

// anyOrderConn is a connection of [anyOrder].
type anyOrderConn struct {
	*sqlite3.SQLiteConn
}

// PrepareContext as [driver.ConnPrepareContext] describes.
func (c anyOrderConn) PrepareContext(ctx context.Context, src string) (driver.Stmt, error) {
	text := stmttest.AnyOrder(src, nil)
	s, err := c.SQLiteConn.PrepareContext(ctx, text)
	if err != nil || text == src {
		return s, err
	}
	return anyOrderStmt{s.(*sqlite3.SQLiteStmt), c.SQLiteConn, src}, nil
}

// QueryContext as [driver.QueryerContext] describes.
func (c anyOrderConn) QueryContext(ctx context.Context, src string, args []driver.NamedValue) (driver.Rows, error) {
	text := stmttest.AnyOrder(src, nil)
	rows, err := c.SQLiteConn.QueryContext(ctx, text, args)
	if err != nil || text == src {
		return rows, err
	}
	return withNames(rows, func() (driver.Rows, error) { return c.SQLiteConn.QueryContext(ctx, src, args) })
}

// ExecContext as [driver.ExecerContext] describes.
func (c anyOrderConn) ExecContext(ctx context.Context, src string, args []driver.NamedValue) (driver.Result, error) {
	return c.SQLiteConn.ExecContext(ctx, stmttest.AnyOrder(src, nil), args)
}

// anyOrderStmt is a statement of an [anyOrderConn] with another text than src, its own.
type anyOrderStmt struct {
	*sqlite3.SQLiteStmt
	conn *sqlite3.SQLiteConn
	src  string
}

// QueryContext as [driver.StmtQueryContext] describes.
func (s anyOrderStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.SQLiteStmt.QueryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	return withNames(rows, func() (driver.Rows, error) { return s.conn.QueryContext(ctx, s.src, args) })
}

// anyOrderRows are rows with the names of the columns of another statement.
type anyOrderRows struct {
	*sqlite3.SQLiteRows
	names []string
}

// Columns as [driver.Rows] describes.
func (r anyOrderRows) Columns() []string {
	return r.names
}

// withNames gives the rows the names of the columns of those that query gives, of which it reads none, so that nothing runs.
func withNames(rows driver.Rows, query func() (driver.Rows, error)) (driver.Rows, error) {
	other, err := query()
	if err != nil {
		return nil, errors.Join(err, rows.Close())
	}
	names := slices.Clone(other.Columns())
	if err := other.Close(); err != nil {
		return nil, errors.Join(err, rows.Close())
	}
	return anyOrderRows{rows.(*sqlite3.SQLiteRows), names}, nil
}

// openSums gives what the text of the statement s, src, says of its sums, averages, and totals on the tables of o: the refusals of those
// that can add a real where nothing in the text settles the order of the rows for certain, and the offsets of those of integers
// with an ORDER BY in the call that is like that, which may tie or not.
func (p *pair) openSums(src string, s stmt.Statement, args []any, o runner) (refusals []string, tied map[int]bool) {
	tied = map[int]bool{}
	for _, c := range stmttest.AddingCalls(src, s, args, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }) {
		switch {
		case c.Settled:
		case c.Real:
			refusals = append(refusals, c.Refusal())
		case c.Ordered:
			tied[c.Offset] = true
		}
	}
	return refusals, tied
}

// sumsRefused judges the outcome got of src through the call c, with the arguments of each run, where s4ql refuses a sum of reals for its
// order. It gives what is wrong, and whether it is such an outcome, or one that ran where nothing can settle the order.
func (p *pair) sumsRefused(src string, c call, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	refused := func(r outcome) bool { return stmttest.RefusesOrder(r.err) }
	if !slices.ContainsFunc(got.runs(), refused) {
		if s, err := stmt.Check(src); err == nil && s != nil && got.err == "" && got.failed == "" && stmttest.Adds(src) {
			for _, call := range stmttest.AddingCalls(src, s, boundArgs(runs[0]), func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }) {
				if call.Open {
					return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it with %q", src, runs[0], got, call.Refusal()), true
				}
			}
		}
		return "", false
	}
	s, err := stmt.Check(src)
	if err != nil {
		return fmt.Sprintf("%q: s4ql gives %v, and the text has the error %v", src, got, err), true
	}
	before, _ := stages(c)
	for i, r := range got.runs() {
		refusals, _ := p.openSums(src, s, boundArgs(runs[i]), o)
		if r.failed != before || !slices.Contains(refusals, r.err) {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it with one of %q", src, runs[i], r, refusals), true
		}
	}
	p.y.excused(excusedListedRefusal)
	what, _, _ := strings.Cut(strings.TrimPrefix(got.err, "s4ql: not supported: "), " (at offset ")
	p.y.reached("adding: " + what)
	return "", true
}
