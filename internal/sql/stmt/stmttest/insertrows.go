package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rule of an insert of several rows, as s4ql's documents give it: the statement does what the
// inserts of its rows, each a statement of its own with the same list, ON CONFLICT, and RETURNING, do
// one after another in the order of the text, and where one of them fails, the statement fails with
// its error and does nothing. What comes before the first row, the refusals of every row and the
// defaults of the first among them, is judged by the rules of an insert of one row.

// InsertRow is the insert of one row of an insert of several.
type InsertRow struct {
	// Src is the text of the insert of the row alone, S its statement, and Args its arguments.
	Src  string
	S    *stmt.Insert
	Args []any
	// Twice is the text of an insert of the row two times, and TwiceArgs its arguments. SQLite writes
	// the values of the rows of an insert of several with RETURNING to a table of its own, and checks
	// the length of the record of the first row there whatever its allocator does.
	Twice     string
	TwiceArgs []any
	// Shift is what an offset in Src behind the values has more than in the text of the insert of
	// several rows.
	Shift int
}

// InsertRows of the insert s of the text src, with the arguments args, one for each parameter: the
// insert of each of its rows, in the order of the text. An error is a fault of this function.
func InsertRows(s *stmt.Insert, src string, args []any) ([]InsertRow, error) {
	all := s.Rows()
	last := all[len(all)-1]
	head, tail := src[:s.Values[0].Span.Start], src[last[len(last)-1].Span.End:]
	given := 0
	for _, row := range all {
		for _, v := range row {
			if v.Parameter > 0 {
				given++
			}
		}
	}
	var rows []InsertRow
	at := 0
	for _, row := range all {
		values := src[row[0].Span.Start:row[len(row)-1].Span.End]
		r := InsertRow{Src: head + values + tail, Twice: head + values + "),(" + values + tail}
		n := at
		for _, v := range row {
			if v.Parameter > 0 {
				n++
			}
		}
		r.Args = slices.Concat(args[at:n], args[given:])
		r.TwiceArgs = slices.Concat(args[at:n], args[at:n], args[given:])
		at = n
		one, err := stmt.Check(r.Src)
		if err != nil {
			return nil, fmt.Errorf("the insert of a row alone, %q, of %q: %w", r.Src, src, err)
		}
		r.S, r.Shift = one.(*stmt.Insert), len(r.Src)-len(src)
		if len(r.Args) != r.S.Parameters() || r.S.More != nil {
			return nil, fmt.Errorf("the insert of a row alone, %q, has %v arguments", r.Src, len(r.Args))
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// InsertWalk is what an insert of several rows does by its rule.
type InsertWalk struct {
	// Rows are the rows of its RETURNING, in the order of the text, none if it fails.
	Rows []string
	// Changes is the number of rows that it inserts or changes, 0 if it fails, and Updated how many of
	// them its DO UPDATE changes, those before the row that fails if it does.
	Changes, Updated int64
	// Failed is the number, from 1, of the row that fails, or 0, and Err its error, or "" where
	// stop gave the row up for an evaluation error.
	Failed int
	Err    string
	// Met counts the rows that met a row of their key that an earlier row of the statement wrote.
	Met int
}

// WalkInsert walks the rows of an insert, as [InsertRows] gives them, into the table whose key is the
// column of the name key, by running the insert of each in SQLite. run runs a statement there and
// gives its rows, SQLite's count of changes, and its error, or "". stop, if not nil, reports for a row,
// before it runs, whether s4ql fails on it where SQLite does not, and with which error, or "" for an
// evaluation error. WalkInsert
// leaves the database as it was, by a savepoint, and the count of changes as the last statement set
// it.
func WalkInsert(rows []InsertRow, key string, run func(src string, args []any) ([]string, int64, string), stop func(r InsertRow) (bool, string)) (InsertWalk, error) {
	var w InsertWalk
	must := func(src string) error {
		if _, _, err := run(src, nil); err != "" {
			return fmt.Errorf("%v: %v", src, err)
		}
		return nil
	}
	// conflicts reports whether the table has a row of the key of the row r, which SQLite takes.
	conflicts := func(r InsertRow) (bool, error) {
		src, args := InsertConflictQuery(r, key)
		if err := must("savepoint s4ql_row"); err != nil {
			return false, err
		}
		_, n, failed := run(src, args)
		if err := must("rollback to s4ql_row"); err != nil {
			return false, err
		}
		return failed == "" && n == 0, must("release s4ql_row")
	}
	if err := must("savepoint s4ql_rows"); err != nil {
		return w, err
	}
	first := make([]bool, len(rows))
	for i, r := range rows {
		var err error
		if first[i], err = conflicts(r); err != nil {
			return w, err
		}
	}
	for i, r := range rows {
		conflict, err := conflicts(r)
		if err != nil {
			return w, err
		}
		if conflict && !first[i] {
			w.Met++
		}
		if stop != nil {
			if stopped, err := stop(r); stopped {
				w.Failed, w.Err = i+1, err
				break
			}
		}
		given, n, failed := run(r.Src, r.Args)
		if failed != "" {
			w.Failed, w.Err = i+1, failed
			break
		}
		w.Rows, w.Changes = append(w.Rows, given...), w.Changes+n
		if conflict {
			w.Updated += n
		}
	}
	if w.Failed > 0 {
		w.Rows, w.Changes = nil, 0
	}
	if err := must("rollback to s4ql_rows"); err != nil {
		return w, err
	}
	return w, must("release s4ql_rows")
}

// InsertConflictQuery is [UpsertConflictQuery] of the row r, also for an insert without ON CONFLICT.
func InsertConflictQuery(r InsertRow, key string) (string, []any) {
	n := 0
	for _, v := range r.S.Values {
		if v.Parameter > 0 {
			n++
		}
	}
	end := r.S.Values[len(r.S.Values)-1].Span.End
	end += strings.IndexByte(r.Src[end:], ')') + 1
	return r.Src[:end] + " on conflict (" + Quote(key) + ") do nothing", r.Args[:n]
}

// InsertShape names the shape of an insert of several rows for a count of what a test reaches: its
// ON CONFLICT clause and whether it has a RETURNING.
func InsertShape(s *stmt.Insert) string {
	shape := "insert"
	switch s.Conflict.Action {
	case stmt.DoNothing:
		shape = "do nothing"
	case stmt.DoUpdate:
		shape = "do update"
	}
	if s.Returning.Present() {
		shape += " with RETURNING"
	}
	return shape
}

// InsertRefused are inserts of several rows and forms beside them that the statement pass refuses and
// SQLite takes: the name of the form, a part of the advice of its message, and its text with the name
// of a table and that of a column.
var InsertRefused = []struct{ Form, Advice, Src string }{
	{"INSERT OR IGNORE", "write ON CONFLICT (key) DO NOTHING", "insert or ignore into %[1]v (%[2]v) values (1), (2)"},
	{"INSERT OR REPLACE", "write ON CONFLICT (key) DO UPDATE SET", "insert or replace into %[1]v (%[2]v) values (1), (2)"},
	{"INSERT OR ABORT", "leave OR ABORT out", "insert or abort into %[1]v (%[2]v) values (1), (2)"},
	{"INSERT OR FAIL", "insert each row in a statement of its own", "insert or fail into %[1]v (%[2]v) values (1), (2)"},
	{"INSERT OR ROLLBACK", "leave OR ROLLBACK out", "insert or rollback into %[1]v (%[2]v) values (1), (2)"},
	{"REPLACE", "write ON CONFLICT (key) DO UPDATE SET", "replace into %[1]v (%[2]v) values (1), (2)"},
	{"INSERT with SELECT", "insert them with one INSERT of several rows", "insert into %[1]v (%[2]v) select %[2]v from %[1]v where %[2]v = 1"},
	{"DEFAULT VALUES", "name one column and give its default in VALUES", "insert into %[1]v default values"},
	{"VALUES", "write SELECT with the values of one row", "values (1), (2)"},
	{"WITH", "run its SELECT as a statement of its own", "with w as (select 1) select %[2]v from %[1]v"},
}

// AdviceKind is the name under which a test counts kind, what [Call.JudgeAdvice] gives for the call c:
// of the inserts of several rows for a form of [InsertRefused], and of the joins for any other.
func (c Call) AdviceKind(kind string) string {
	for _, f := range InsertRefused {
		if c.Refusal == f.Form {
			return "rows: " + kind
		}
	}
	return "joins: " + kind
}

// The rows after the first of an insert that a [Sequence] writes, all of it drawn from the stream of
// the area of several rows: one insert in [Profile.Rows] has them.

// moreRows of an insert into table with the list of columns list, or nil for the order of the shape,
// and the values first of its first row: one insert in [Profile.Rows] has from one to five of them,
// and one of those in 16 thirty, whose RETURNING is longer.
//
// The key of a row is, in 16 draws, eight times one that no row has, as [keyOfStep] gives it with a
// number of its own, three times that of an earlier row of the statement, three times one that an
// insert gave the key, and twice a value of its type. Every other value is NULL one time in five
// where the column takes it, that of the row before one time in five, and else a value of the type of
// its column. The faults of the area are, for each row, NULL in any column one time in 16, a value of
// any type one time in 16, a value more or less one time in 40, and a text or a blob longer than
// [LengthLimit] one time in 40.
func (q *Sequence) moreRows(table stmt.Name, list []string, first []stmt.Value) [][]stmt.Value {
	r := q.rRows
	if r.IntN(q.profile.Rows) != 0 {
		return nil
	}
	shape := q.shapeOf(table)
	// columns of the values, nil for one that the shape does not have.
	columns := make([]*stmt.Column, len(first))
	for i := range first {
		switch {
		case list != nil && i < len(list):
			columns[i] = columnOfShape(shape, nameOf(list[i], 0).Fold())
		case list == nil && i < len(shape):
			columns[i] = &shape[i]
		}
	}
	n := 1 + r.IntN(5)
	if r.IntN(16) == 0 {
		n = 30
	}
	rows := [][]stmt.Value{first}
	for m := range n {
		row := make([]stmt.Value, len(first))
		for i, c := range columns {
			switch {
			case c == nil:
				row[i] = q.valueOf(r, anyType(r))
			case c.PrimaryKey:
				row[i] = q.rowKey(table, c, rows, i, m)
			case !c.NotNull && r.IntN(5) == 0:
				row[i] = stmt.Null{}
			case r.IntN(5) == 0:
				row[i] = rows[m][min(i, len(rows[m])-1)]
			default:
				row[i] = q.valueOf(r, c.Type)
			}
		}
		if q.fault(r, areaRows, 16) {
			row[r.IntN(len(row))] = stmt.Null{}
		}
		if q.fault(r, areaRows, 16) {
			row[r.IntN(len(row))] = q.valueOf(r, anyType(r))
		}
		if q.fault(r, areaRows, 40) {
			for i, c := range columns {
				if c != nil && !c.PrimaryKey && (c.Type == stmt.TypeText || c.Type == stmt.TypeBlob) {
					long := strings.Repeat("w", LengthLimit+1)
					row[i] = stmt.Text(long)
					if c.Type == stmt.TypeBlob {
						row[i] = stmt.Blob(long)
					}
					break
				}
			}
		}
		if q.fault(r, areaRows, 40) {
			if r.IntN(2) == 0 {
				row = append(row, q.valueOf(r, anyType(r)))
			} else if len(row) > 1 {
				row = row[:len(row)-1]
			}
		}
		q.store(table, shape, list, row)
		rows = append(rows, row)
	}
	return rows[1:]
}

// rowKey is the key, the column c, of the row number m after the first of an insert into table, whose
// rows before it are rows, with the key at the place i, as [Sequence.moreRows] says.
func (q *Sequence) rowKey(table stmt.Name, c *stmt.Column, rows [][]stmt.Value, i, m int) stmt.Value {
	r := q.rRows
	stored := q.stored[[2]string{table.Fold(), c.Name.Value}]
	switch k := r.IntN(16); {
	case k < 8:
		return keyOfStep(c.Type, 1000*(q.step+1)+uint64(m))
	case k < 11:
		if row := rows[r.IntN(len(rows))]; i < len(row) {
			return row[i]
		}
	case k < 14 && len(stored) > 0:
		return stored[r.IntN(len(stored))]
	}
	return q.valueOf(r, c.Type)
}
