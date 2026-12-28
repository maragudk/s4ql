package bench

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// statement of a workload, which is prepared once on each engine.
type statement struct {
	sql string
	// unordered says that the statement does not determine the order of its rows, so that the rows of
	// the two engines are compared as a set, in which a row can be there more than once.
	unordered bool
}

// answer of one run of a statement.
type answer struct {
	statement *statement
	args      []any
	// columns of a query by their names, and its rows, or nil.
	columns []string
	rows    [][]any
	// changed is the number of rows that a write changed, and -1 for a query.
	changed int64
}

// task is one operation, or one part of a load, with its arguments drawn. It runs on each engine, any
// number of times, so it changes nothing but the database of the session. What it does may depend on
// what its statements answer.
type task func(ctx context.Context, s *session) error

// session on one engine, which keeps the answers of its statements until [session.take].
type session struct {
	name    string
	db      *sql.DB
	stmts   map[*statement]*sql.Stmt
	tx      *sql.Tx
	answers []answer
}

// newSession on db, with the statements prepared.
func newSession(ctx context.Context, name string, db *sql.DB, statements []*statement) (*session, error) {
	s := &session{name: name, db: db, stmts: map[*statement]*sql.Stmt{}}
	for _, st := range statements {
		prepared, err := db.PrepareContext(ctx, st.sql)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("%v: prepare %q: %w", name, st.sql, err), s.close())
		}
		s.stmts[st] = prepared
	}
	return s, nil
}

func (s *session) close() error {
	var errs []error
	for _, prepared := range s.stmts {
		errs = append(errs, prepared.Close())
	}
	return errors.Join(errs...)
}

// take the answers since the last call.
func (s *session) take() []answer {
	answers := s.answers
	s.answers = nil
	return answers
}

func (s *session) prepared(ctx context.Context, st *statement) (*sql.Stmt, error) {
	prepared, ok := s.stmts[st]
	if !ok {
		return nil, fmt.Errorf("%v: the workload does not list the statement %q", s.name, st.sql)
	}
	if s.tx != nil {
		return s.tx.StmtContext(ctx, prepared), nil
	}
	return prepared, nil
}

// query runs st and reads all its rows.
func (s *session) query(ctx context.Context, st *statement, args ...any) ([][]any, error) {
	prepared, err := s.prepared(ctx, st)
	if err != nil {
		return nil, err
	}
	rows, err := prepared.QueryContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("%v: %q with %v: %w", s.name, st.sql, args, err)
	}
	columns, all, err := readRows(rows)
	if err != nil {
		return nil, fmt.Errorf("%v: %q with %v: %w", s.name, st.sql, args, err)
	}
	s.answers = append(s.answers, answer{statement: st, args: args, columns: columns, rows: all, changed: -1})
	return all, nil
}

// queryOne runs st, and fails unless it gives one row.
func (s *session) queryOne(ctx context.Context, st *statement, args ...any) ([]any, error) {
	rows, err := s.query(ctx, st, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("%v: %q with %v gave %v rows, not one", s.name, st.sql, args, len(rows))
	}
	return rows[0], nil
}

// readRows to the end, with the names of their columns, and close them.
func readRows(rows *sql.Rows) (columns []string, all [][]any, err error) {
	defer func() { _ = rows.Close() }()
	if columns, err = rows.Columns(); err != nil {
		return nil, nil, err
	}
	pointers := make([]any, len(columns))
	for rows.Next() {
		row := make([]any, len(columns))
		for i := range row {
			pointers[i] = &row[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, nil, err
		}
		all = append(all, row)
	}
	return columns, all, rows.Err()
}

// exec runs st, a write, and gives the number of rows that it changed.
func (s *session) exec(ctx context.Context, st *statement, args ...any) (int64, error) {
	prepared, err := s.prepared(ctx, st)
	if err != nil {
		return 0, err
	}
	res, err := prepared.ExecContext(ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("%v: %q with %v: %w", s.name, st.sql, args, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%v: %q with %v: %w", s.name, st.sql, args, err)
	}
	s.answers = append(s.answers, answer{statement: st, args: args, changed: changed})
	return changed, nil
}

// inTx runs f in a write transaction, and commits it if f succeeds.
func (s *session) inTx(ctx context.Context, f func() error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%v: begin: %w", s.name, err)
	}
	s.tx = tx
	defer func() { s.tx = nil }()
	if err := f(); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%v: commit: %w", s.name, err)
	}
	return nil
}

// compare the answers of the same tasks from two sessions, and fail at the first difference.
func compare(aName, bName string, a, b []answer) error {
	for i := range min(len(a), len(b)) {
		x, y := a[i], b[i]
		if x.statement != y.statement {
			return fmt.Errorf("%v ran %q where %v ran %q", aName, x.statement.sql, bName, y.statement.sql)
		}
		if err := compareAnswer(aName, bName, x, y); err != nil {
			return fmt.Errorf("%q with %v: %w", x.statement.sql, x.args, err)
		}
	}
	if len(a) != len(b) {
		return fmt.Errorf("%v ran %v statements and %v ran %v", aName, len(a), bName, len(b))
	}
	return nil
}

func compareAnswer(aName, bName string, a, b answer) error {
	if !slices.Equal(encodeRow(a.args), encodeRow(b.args)) {
		return fmt.Errorf("%v had the arguments %v", bName, b.args)
	}
	if a.changed != b.changed {
		return fmt.Errorf("%v changed %v rows and %v changed %v", aName, a.changed, bName, b.changed)
	}
	if !slices.Equal(a.columns, b.columns) {
		return fmt.Errorf("the columns are %q in %v and %q in %v", a.columns, aName, b.columns, bName)
	}
	return compareRows(aName, bName, a.rows, b.rows, a.statement.unordered)
}

// compareRows value by value, by their types and bits, in their order or, if unordered, as sets.
func compareRows(aName, bName string, a, b [][]any, unordered bool) error {
	x, y := encodeRows(a), encodeRows(b)
	if unordered {
		slices.Sort(x)
		slices.Sort(y)
	}
	for i := range min(len(x), len(y)) {
		if x[i] != y[i] {
			return fmt.Errorf("row %v is (%v) in %v and (%v) in %v", i+1, x[i], aName, y[i], bName)
		}
	}
	if len(x) != len(y) {
		return fmt.Errorf("%v gave %v rows and %v gave %v", aName, len(x), bName, len(y))
	}
	return nil
}

func encodeRows(rows [][]any) []string {
	encoded := make([]string, len(rows))
	for i, row := range rows {
		encoded[i] = strings.Join(encodeRow(row), ", ")
	}
	return encoded
}

// encodeRow gives each value as a text that no other value has, with its type.
func encodeRow(row []any) []string {
	encoded := make([]string, len(row))
	for i, v := range row {
		switch v := v.(type) {
		case nil:
			encoded[i] = "null"
		case float64:
			encoded[i] = fmt.Sprintf("real %v, bits %016x", v, math.Float64bits(v))
		case string:
			encoded[i] = fmt.Sprintf("text %q", v)
		case []byte:
			encoded[i] = "blob " + hex.EncodeToString(v)
		default:
			encoded[i] = fmt.Sprintf("%T %v", v, v)
		}
	}
	return encoded
}

// digest the answers into h: the statements, their arguments, and what they gave.
func digest(h io.Writer, answers []answer) {
	for _, a := range answers {
		rows := encodeRows(a.rows)
		if a.statement.unordered {
			slices.Sort(rows)
		}
		_, _ = fmt.Fprintf(h, "%q %v %q %v %q %q\n", a.statement.sql, a.statement.unordered, encodeRow(a.args), a.changed, a.columns, rows)
	}
}
