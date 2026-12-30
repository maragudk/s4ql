package drivercheck_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"
	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// anyOrderDriver is the name of mattn's driver with the texts of [stmttest.AnyOrder]: a sum, an avg, or a total without an ORDER BY
// in its call overflows an integer where it does in some order of its rows, as in s4ql. A REAL column refuses -0.0 by
// [stmttest.NegativeZeroChecks], with s4ql's error.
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
	conn := c.(*sqlite3.SQLiteConn)
	// The checks of -0.0 call it, and mattn builds SQLite without its mathematical functions.
	if err := conn.RegisterFunc("atan2", math.Atan2, true); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return &anyOrderConn{SQLiteConn: conn}, nil
}

// anyOrderConn is a connection of [anyOrder].
type anyOrderConn struct {
	*sqlite3.SQLiteConn
	// noIndex is whether SQLite makes no index for a join, as for a text with [zerosMark].
	noIndex bool
}

// zerosMark starts a text of [pair.openZeros], which runs after [stmttest.OpenZeroPragmas].
const zerosMark = "/*zeros*/"

// text of src that SQLite runs.
func (c *anyOrderConn) text(ctx context.Context, src string) (string, error) {
	if noIndex := strings.HasPrefix(src, zerosMark); noIndex != c.noIndex {
		for _, pragma := range stmttest.OpenZeroPragmas(!noIndex) {
			if _, err := c.SQLiteConn.ExecContext(ctx, pragma, nil); err != nil {
				return "", err
			}
		}
		c.noIndex = noIndex
	}
	text := stmttest.AnyOrder(src, nil)
	if text != src {
		return text, nil
	}
	for _, part := range slices.Backward(partsOf(src)) {
		of := part.Span
		text = text[:of.Start] + stmttest.NegativeZeroChecks(src[of.Start:of.End]) + text[of.End:]
	}
	if text != src {
		// An error of the text itself is that of the text of s4ql.
		s, err := c.SQLiteConn.PrepareContext(ctx, src)
		if err != nil {
			return src, nil
		}
		return text, s.Close()
	}
	return text, nil
}

// partsOf the text src, each a statement: those before the first that s4ql refuses.
func partsOf(src string) []stmt.Part {
	parts, _ := stmt.Split(src)
	return parts
}

// negativeZero is the error of a write of -0.0, with s4ql's message.
type negativeZero struct {
	message string
}

// Error as error describes.
func (e negativeZero) Error() string {
	return e.message
}

// changes is SQLite's count of changes.
func (c *anyOrderConn) changes() (int64, error) {
	values, err := c.values("select changes()")
	if err != nil {
		return 0, err
	}
	return values[0].(int64), nil
}

// values of the first column of the rows of the select src.
func (c *anyOrderConn) values(src string, args ...driver.Value) ([]driver.Value, error) {
	var named []driver.NamedValue
	for i, a := range args {
		named = append(named, driver.NamedValue{Ordinal: i + 1, Value: a})
	}
	rows, err := c.SQLiteConn.QueryContext(context.Background(), src, named)
	if err != nil {
		return nil, err
	}
	var all []driver.Value
	row := make([]driver.Value, len(rows.Columns()))
	for err = rows.Next(row); err == nil; err = rows.Next(row) {
		all = append(all, row[0])
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return all, errors.Join(err, rows.Close())
}

// errorOf the text src, which began with the count of changes: err, or [negativeZero] where a check of [stmttest.NegativeZeroChecks]
// failed. That is s4ql's own error, so it leaves the count as it was. A text of several statements runs after each of them alone, which
// left the count that s4ql has too.
func (c *anyOrderConn) errorOf(src string, changes int64, err error) error {
	e, ok := errors.AsType[sqlite3.Error](err)
	if !ok {
		return err
	}
	column, ok := stmttest.NegativeZeroColumn(e.Error())
	if !ok {
		return err
	}
	parts := partsOf(src)
	table := ""
	for _, part := range parts {
		of := stmttest.WrittenTable(src[part.Span.Start:part.Span.End])
		names, other := c.values("select t.name from sqlite_schema as t join pragma_table_info(t.name) as c where t.type = 'table' and t.name = ? collate nocase and c.name = ? collate nocase and c.type = 'REAL' collate nocase", of, column)
		if other != nil {
			return errors.Join(err, other)
		}
		for _, name := range names {
			if table != "" && table != name {
				return negativeZero{fmt.Sprint(negativeZeroOf, anyTable, ".", column)}
			}
			table = name.(string)
		}
	}
	if other := c.setChanges(changes); other != nil {
		return errors.Join(err, other)
	}
	return negativeZero{fmt.Sprint(negativeZeroOf, table, ".", column)}
}

// setChanges makes SQLite's count of changes n, as [keepChanges] does.
func (c *anyOrderConn) setChanges(n int64) error {
	only, err := c.values("pragma query_only")
	if err != nil {
		return err
	}
	for _, q := range []string{
		"pragma query_only = 0", "create temp table if not exists s4ql_changes (x int primary key) without rowid", "delete from temp.s4ql_changes",
		fmt.Sprintf("with recursive c(x) as (select 1 union all select x + 1 from c where x < %[1]v) insert into temp.s4ql_changes select x from c where %[1]v > 0", n),
		fmt.Sprintf("pragma query_only = %v", only[0]),
	} {
		if _, err := c.SQLiteConn.ExecContext(context.Background(), q, nil); err != nil {
			return err
		}
	}
	return nil
}

// PrepareContext as [driver.ConnPrepareContext] describes.
func (c *anyOrderConn) PrepareContext(ctx context.Context, src string) (driver.Stmt, error) {
	text, err := c.text(ctx, src)
	if err != nil {
		return nil, err
	}
	s, err := c.SQLiteConn.PrepareContext(ctx, text)
	if err != nil {
		return nil, err
	}
	return &anyOrderStmt{s.(*sqlite3.SQLiteStmt), c, src, text}, nil
}

// QueryContext as [driver.QueryerContext] describes.
func (c *anyOrderConn) QueryContext(ctx context.Context, src string, args []driver.NamedValue) (driver.Rows, error) {
	text, err := c.text(ctx, src)
	if err != nil {
		return nil, err
	}
	changes, err := c.changes()
	if err != nil {
		return nil, err
	}
	rows, err := c.SQLiteConn.QueryContext(ctx, text, args)
	return c.rowsOf(ctx, src, text, args, changes, rows, err)
}

// ExecContext as [driver.ExecerContext] describes.
func (c *anyOrderConn) ExecContext(ctx context.Context, src string, args []driver.NamedValue) (driver.Result, error) {
	text, err := c.text(ctx, src)
	if err != nil {
		return nil, err
	}
	changes, err := c.changes()
	if err != nil {
		return nil, err
	}
	res, err := c.SQLiteConn.ExecContext(ctx, text, args)
	return res, c.errorOf(src, changes, err)
}

// anyOrderStmt is a statement of an [anyOrderConn], of the text for src.
type anyOrderStmt struct {
	*sqlite3.SQLiteStmt
	conn      *anyOrderConn
	src, text string
}

// ExecContext as [driver.StmtExecContext] describes.
func (s *anyOrderStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	changes, err := s.conn.changes()
	if err != nil {
		return nil, err
	}
	res, err := s.SQLiteStmt.ExecContext(ctx, args)
	return res, s.conn.errorOf(s.src, changes, err)
}

// QueryContext as [driver.StmtQueryContext] describes.
func (s *anyOrderStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	changes, err := s.conn.changes()
	if err != nil {
		return nil, err
	}
	rows, err := s.SQLiteStmt.QueryContext(ctx, args)
	if err != nil {
		// The statement goes on until its end, which sets the count of changes.
		again, other := s.conn.SQLiteConn.PrepareContext(ctx, s.text)
		if other = errors.Join(other, s.Close()); other != nil {
			return nil, errors.Join(err, other)
		}
		s.SQLiteStmt = again.(*sqlite3.SQLiteStmt)
	}
	return s.conn.rowsOf(ctx, s.src, s.text, args, changes, rows, err)
}

// anyOrderRows are the rows of the statement src, with the names of its columns, and the texts of its tables as they are without
// [stmttest.NegativeZeroChecks].
type anyOrderRows struct {
	*sqlite3.SQLiteRows
	conn  *anyOrderConn
	src   string
	names []string
	// changes is the count of changes before the statement.
	changes int64
}

// Columns as [driver.Rows] describes.
func (r anyOrderRows) Columns() []string {
	return r.names
}

// Next as [driver.Rows] describes.
func (r anyOrderRows) Next(values []driver.Value) error {
	if err := r.SQLiteRows.Next(values); err != nil {
		if errors.Is(err, io.EOF) {
			return err
		}
		// SQLite sets the count of changes when the statement ends. The end of a prepared one gives its error again.
		_ = r.Close()
		return r.conn.errorOf(r.src, r.changes, err)
	}
	for i, v := range values {
		if text, ok := v.(string); ok {
			values[i] = stmttest.WithoutNegativeZeroChecks(text)
		}
	}
	return nil
}

// rowsOf gives the rows and the error of a query of the text for src. Where that is another select than src, the names of the columns
// are those of src, of which it reads no row, so that nothing runs.
func (c *anyOrderConn) rowsOf(ctx context.Context, src, text string, args []driver.NamedValue, changes int64, rows driver.Rows, err error) (driver.Rows, error) {
	if err != nil {
		return nil, c.errorOf(src, changes, err)
	}
	names := rows.Columns()
	if text != src && text == stmttest.AnyOrder(src, nil) {
		other, err := c.SQLiteConn.QueryContext(ctx, src, args)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		names = slices.Clone(other.Columns())
		if err := other.Close(); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
	}
	return anyOrderRows{rows.(*sqlite3.SQLiteRows), c, src, names, changes}, nil
}

// anyTable stands for the name of the table in the message of [negativeZero] for a text that writes several tables with the column.
const anyTable = "?"

// openZero is the start of the message of [s4ql.ErrOpenZero].
var openZero = s4ql.ErrOpenZero.Error()

// negativeZeroOf is the message of [s4ql.ErrNegativeZero] up to the names of the table and the column.
var negativeZeroOf = s4ql.ErrNegativeZero.Error() + " for the REAL column "

// openZeros judges the outcome got of src through the call c, with the arguments of each run, by the zeros whose sign the order of the
// rows decides, as [stmttest.OpenZeros.Judge] finds them on o. It gives what is wrong, and whether nothing else judges the outcome.
func (p *pair) openZeros(src string, c call, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	tb := p.tb
	tb.Helper()
	if s, err := stmt.Check(src); err != nil || s == nil || got.failed == "prepare" {
		return "", false
	}
	for i, r := range got.runs() {
		fails := strings.HasPrefix(r.err, openZero)
		if strings.HasPrefix(r.err, negativeZeroOf) {
			p.y.reached("zeros: -0.0 written")
		}
		if i >= len(runs) || !reaches(src, runs[i]) || !fails && r.failed != "" {
			break
		}
		if s, _ := stmt.Check(src); i > 0 && !isSelect(s) {
			// The runs before it changed the tables.
			if fails {
				return "", true
			}
			break
		}
		args := boundArgs(runs[i])
		z, ok := stmttest.OpenZerosOf(firstStatement(src), args, func(table string) []stmttest.TableColumn {
			_, columns := p.columnsIn(o, table)
			return columns
		})
		order := stmttest.ZeroOrder{}
		if !fails && c == callQueryRow {
			// It reads one row, and the zero may be in another.
			ok = false
		}
		if ok && p.trial(o, z.Text(0), args) == "" || ok && fails {
			// Few orders rarely miss that one decides, and an error needs one that does.
			orders := 4
			if fails {
				orders = 20_000
			}
			order = z.Judge(orders, "float64:0", "float64:-0", func(text string, optional bool) ([][]string, bool) {
				rows, err := p.valuesOf(o, zerosMark+text, stmttest.Used(text, args))
				return rows, err == nil
			})
		}
		switch {
		case fails && !order.Due && !order.Unsure:
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and no order of the rows shows two signs of a zero", src, runs[i], r), true
		case fails:
			p.y.reached("zeros: decided by the order of the rows")
			decided = true
		case order.Due:
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the order of the rows decides the sign of a zero", src, runs[i], r), true
		}
	}
	return "", decided
}

// isSelect reports whether s is a select.
func isSelect(s stmt.Statement) bool {
	_, ok := s.(*stmt.Select)
	return ok
}

// valuesOf gives the rows of the select src with args on o, each with the texts of its values.
func (p *pair) valuesOf(o runner, src string, args []any) ([][]string, error) {
	tb := p.tb
	tb.Helper()
	rows, err := o.QueryContext(tb.Context(), src, args...)
	if err != nil {
		return nil, err
	}
	defer func() { is.NotError(tb, rows.Close()) }()
	names, err := rows.Columns()
	is.NotError(tb, err)
	var all [][]string
	for rows.Next() {
		values, dest := make([]any, len(names)), make([]any, len(names))
		for i := range values {
			dest[i] = &values[i]
		}
		is.NotError(tb, rows.Scan(dest...))
		texts := make([]string, len(names))
		for i, v := range values {
			texts[i] = fmt.Sprintf("%T:%v", v, v)
		}
		all = append(all, texts)
	}
	return all, rows.Err()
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
