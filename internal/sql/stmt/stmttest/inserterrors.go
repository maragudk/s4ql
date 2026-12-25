package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// The errors that the text of an insert can have, as [Call.Errors] names them, in the order in which SQLite
// mostly gives them: the numbers of values of the rows that it computes together come before the table, and
// those of the others among the names of the rows, as [stmt.RowsError] and [stmt.NamesError] say.
const (
	errorTooMany   = "a first row of more than 2000 values"
	errorWidths    = "rows of other numbers of values"
	errorTable     = "a table that is not there"
	errorColumn    = "a wrong column in the list"
	errorValue     = "a name in VALUES"
	errorCount     = "another number of values than columns"
	errorTarget    = "a wrong conflict target"
	errorSet       = "a wrong name in DO UPDATE"
	errorReturning = "a wrong name in RETURNING"
)

// insertErrorSequence draws the calls of [Profile.InsertErrors]: inserts of one row and of several with
// values with a CAST, whose rows SQLite checks later than others, and with up to several errors in one text,
// of which SQLite gives one, beside updates, deletes, and selects of what the others stored.
type insertErrorSequence struct {
	setup []string
	// queue holds the setup, and then the calls that follow the advice of a refusal.
	queue []Call
}

// insertErrorDraw draws the parts of one call, each with its arguments in the order of the text, and
// collects the errors of its text.
type insertErrorDraw struct {
	*timeDraw
	errors []string
}

// newInsertErrorSequence draws the tables, of which one is there from the start and one comes and goes.
func newInsertErrorSequence(r Rand) *insertErrorSequence {
	d := &insertErrorDraw{timeDraw: &timeDraw{r: r}}
	s := &insertErrorSequence{setup: []string{
		"create table if not exists e (k int primary key, n int" + d.pick("", " not null") + d.pick("", " default 7") + ", s text, u int unique) strict, without rowid",
		"create table if not exists f (s text primary key, n int" + d.pick("", " not null default 1") + ") strict, without rowid",
	}}
	for range 3 {
		// Again, for a sequence whose first creation failed.
		s.queue = append(s.queue, Call{Src: s.setup[0], Supported: true})
	}
	s.queue = append(s.queue, Call{Src: s.setup[1], Supported: true}, Call{Src: "insert into e (k, n, s, u) values (1, 1, 'a', 1), (cast('2' as int), 2, 'b', 2) on conflict (k) do nothing", Supported: true})
	return s
}

func (s *insertErrorSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	return s.draw(&insertErrorDraw{timeDraw: &timeDraw{r: r}})
}

// call of the text src, with the errors that the draw collected.
func (d *insertErrorDraw) call(src string) Call {
	c := d.timeDraw.call(src)
	c.Errors = d.errors
	return c
}

// wrong reports, one time in n, that the text gets the error, and notes it.
func (d *insertErrorDraw) wrong(n int, name string) bool {
	if d.r.IntN(n) > 0 {
		return false
	}
	if !slices.Contains(d.errors, name) {
		d.errors = append(d.errors, name)
	}
	return true
}

// value for the column of the name, a CAST one time in three, which stands alone or in an expression: only
// one that stands alone gives its row a part of its own. named reports whether it is a name that VALUES
// never finds.
func (d *insertErrorDraw) value(column string, named bool) string {
	if named {
		return d.pick("zz", "yy", "e.k", "cast(zz as int)", "yy + 1", "cast(1 as int) + zz", "excluded.k")
	}
	n := int64(d.r.IntN(9))
	if column != "n" {
		n = int64(d.r.IntN(30))
	}
	if column == "s" {
		switch d.r.IntN(9) {
		case 0:
			return "cast(" + d.param(n) + " as text)"
		case 1:
			return "cast(" + fmt.Sprint(n) + " as text)"
		case 2:
			return "cast('c' as text) || 'd'"
		case 3:
			return "null"
		case 4:
			return "lower(" + d.param("X") + ")"
		}
		return "'" + d.pick("a", "b", "c") + fmt.Sprint(n) + "'"
	}
	switch d.r.IntN(12) {
	case 0:
		return "cast('" + fmt.Sprint(n) + "' as int)"
	case 1:
		return "cast(" + d.param(n) + " as integer)"
	case 2:
		return "cast(cast(" + fmt.Sprint(n) + " as text) as int)"
	case 3:
		return "cast(" + d.param(n) + " as int) + 1"
	case 4:
		return "1 + cast('" + fmt.Sprint(n) + "' as int)"
	case 5:
		return d.param(n) + " + 1"
	case 6:
		return d.param(n)
	case 7:
		if column != "k" {
			return d.pick("null", "cast(null as int)")
		}
	}
	return fmt.Sprint(n)
}

// insert with a list of columns three times in four, of one row to four, and up to one of each error.
func (d *insertErrorDraw) insert() Call {
	table, columns := "e", []string{"k", "n", "s", "u"}
	switch {
	case d.wrong(9, errorTable):
		table = "nope"
	case d.r.IntN(6) == 0:
		table, columns = "f", []string{"s", "n"}
	}
	src := "insert into " + table
	if d.r.IntN(4) > 0 {
		for i := len(columns) - 1; i > 0; i-- {
			j := d.r.IntN(i + 1)
			columns[i], columns[j] = columns[j], columns[i]
		}
		columns = columns[:min(len(columns), 2+d.r.IntN(3))]
		if d.wrong(7, errorColumn) {
			columns[d.r.IntN(len(columns))] = d.pick("zz", "yy")
		}
		if d.r.IntN(8) == 0 && !slices.Contains(d.errors, errorColumn) && d.wrong(1, errorColumn) {
			columns[0], columns[1] = "zz", "yy"
		}
		src += " (" + strings.Join(columns, ", ") + ")"
	}
	width := len(columns)
	if d.wrong(9, errorCount) {
		width += []int{-1, 1}[d.r.IntN(2)]
	}
	count := []int{1, 2, 2, 3, 3, 4}[d.r.IntN(6)]
	rows := make([]string, count)
	other := 0
	if count > 1 && d.wrong(5, errorWidths) {
		other = 1 + d.r.IntN(count-1)
	}
	// Two rows of one text have a wrong name as often as one, since SQLite finds that of the later first.
	named := map[int]bool{}
	if d.wrong(6, errorValue) {
		named[d.r.IntN(count)] = true
		named[d.r.IntN(count)] = true
	}
	for n := range rows {
		w := width
		if n == other && n > 0 {
			w += []int{-1, 1}[d.r.IntN(2)]
			if w == 0 {
				w = 2
			}
		}
		at := -1
		if named[n] {
			at = d.r.IntN(w)
		}
		row := make([]string, w)
		for i := range row {
			column := "n"
			if i < len(columns) {
				column = columns[i]
			}
			row[i] = d.value(column, i == at)
		}
		rows[n] = "(" + strings.Join(row, ", ") + ")"
	}
	if count > 1 && d.wrong(50, errorTooMany) {
		// The arguments that the row had stay out.
		d.args = nil
		many := "(" + strings.Repeat("1, ", 2000) + d.pick("1", "cast(1 as int)") + ")"
		rows = []string{many, d.pick(many, "(1, 2)")}
		d.errors = slices.DeleteFunc(d.errors, func(e string) bool { return e == errorCount || e == errorWidths || e == errorValue })
		if rows[1] != many {
			d.errors = append(d.errors, errorWidths)
		}
		d.errors = append(d.errors, errorCount)
	}
	src += " values " + strings.Join(rows, ", ")
	if d.r.IntN(5) < 2 {
		target := map[string]string{"e": d.pick("k", "k", "k", "u"), "f": "s", "nope": "k"}[table]
		if d.wrong(3, errorTarget) {
			// A column that no DO UPDATE here sets, which s4ql refuses before it looks for the target.
			target = d.pick("zz", target+", zz", map[string]string{"e": "s", "f": "zz, s", "nope": "s"}[table])
		}
		src += " on conflict (" + target + ") do "
		if d.r.IntN(2) == 0 {
			src += "nothing"
		} else {
			src += "update set " + map[bool]string{false: d.pick("n = excluded.n", "n = 5", "n = n + 1"), true: d.pick("yy = 1", "n = zz", "n = excluded.zz")}[d.wrong(4, errorSet)]
		}
	}
	if d.r.IntN(3) == 0 {
		src += " returning " + map[bool]string{false: d.pick("*", "n", "s, n"), true: d.pick("zz", "n, zz", "nope.n")}[d.wrong(3, errorReturning)]
	}
	return d.call(src)
}

func (s *insertErrorSequence) draw(d *insertErrorDraw) Call {
	switch d.r.IntN(24) {
	case 0:
		return d.call(s.setup[d.r.IntN(len(s.setup))])
	case 1:
		return d.call("drop table if exists f")
	case 2, 3:
		return d.call("delete from e where k > " + d.param(int64(d.r.IntN(20))))
	case 4:
		return d.call("delete from f where n < " + d.param(int64(d.r.IntN(9))))
	case 5:
		return d.call("select * from e")
	case 6:
		return d.call("select s, n from f where n > " + d.param(int64(d.r.IntN(5))))
	case 7:
		return s.refused(d)
	}
	return d.insert()
}

// refused gives an INSERT OR or a REPLACE beside an ON CONFLICT, which s4ql refuses with advice, and puts the
// insert that follows it in the queue.
func (s *insertErrorSequence) refused(d *insertErrorDraw) Call {
	row := fmt.Sprintf("(%v, %v, 'r', null)", 1+d.r.IntN(9), d.r.IntN(5))
	forms := []struct{ why, head, conflict, advice, follow string }{
		{"leave OR IGNORE out for DO NOTHING without columns", "insert or ignore", " on conflict (k) do nothing", "write ON CONFLICT DO NOTHING without columns and without OR IGNORE", " on conflict do nothing"},
		{"leave OR IGNORE out beside DO UPDATE", "insert or ignore", " on conflict (k) do update set n = excluded.n", "leave OR IGNORE out if no row has unique values that another row has", ""},
		{"leave OR REPLACE out", "insert or replace", " on conflict (k) do update set n = excluded.n", "leave OR REPLACE out if no row has unique values that another row has", ""},
		{"write INSERT for REPLACE", "replace", " on conflict (k) do nothing", "write INSERT if no row has unique values that another row has", ""},
		{"leave OR FAIL out beside DO UPDATE", "insert or fail", " on conflict (k) do update set n = excluded.n", "leave OR FAIL out", ""},
	}
	f := forms[d.r.IntN(len(forms))]
	follow := f.conflict
	if f.follow != "" {
		follow = f.follow
	}
	s.queue = append(s.queue, Call{Src: "insert into e values " + row + follow, Follows: f.why, Supported: true})
	c := d.call(f.head + " into e values " + row + f.conflict)
	c.Supported, c.Refusal, c.Advice = false, f.why, f.advice
	return c
}

// insertMessages are parts of SQLite's messages for the errors that [Call.Errors] names, in their order there,
// and of those that an insert has when it runs.
var insertMessages = []string{"too many columns in result set", "all VALUES must have the same number of terms", "no such table", "has no column named", "no such column",
	"values were supplied", " values for ", "ON CONFLICT clause does not match", "UNIQUE constraint failed", "NOT NULL constraint failed", "attempt to write a readonly database"}

// InsertErrorKinds counts with count what a call of [Profile.InsertErrors] reached, whose answer is SQLite's
// error err, or "" for none: that error with each of the errors that its text has.
func InsertErrorKinds(c Call, err string, count func(kind string)) {
	first := ""
	for _, m := range insertMessages {
		if first == "" && strings.Contains(err, m) {
			first = strings.TrimSpace(m)
		}
	}
	if err == "" {
		if strings.HasPrefix(c.Src, "insert") {
			count("an insert without an error")
		}
		if c.Follows != "" {
			count("advice followed: " + c.Follows)
		}
		return
	}
	if first == "" || !strings.HasPrefix(c.Src, "insert") {
		return
	}
	for _, e := range c.Errors {
		count(first + ", of a text with " + e)
	}
	if len(c.Errors) == 0 {
		count(first + ", of a text without an error")
	}
}
