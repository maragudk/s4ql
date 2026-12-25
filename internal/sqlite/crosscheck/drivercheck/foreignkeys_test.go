package drivercheck_test

import (
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// excusedKey is a statement on the schema that s4ql refuses for a foreign key, where SQLite accepts it and
// fails later: it is checked against [stmttest.KeyRefusal] by [pair.keyRefused], and not run in SQLite.
const excusedKey = "a statement refused for a foreign key, checked against s4ql's rule"

// advisedKeys matches the text of s4ql's error for a broken foreign key.
var advisedKeys = func() *regexp.Regexp {
	const (
		key     = `\w+ \(\w+(, \w+)*\) REFERENCES \w+ \(\w+(, \w+)*\)`
		child   = `a row with the values must be in the table that is referenced when the statement ends: ` + key + `(, ` + key + `)*`
		parent  = `before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: ` + key + `(, ` + key + `)*`
		message = `FOREIGN KEY constraint failed; `
	)
	return regexp.MustCompile(`^` + message + `(` + child + `|` + parent + `|` + child + `; and ` + parent + `)$`)
}()

// keyed is SQLite's database on o as [stmttest.ForeignSchema] reads it.
type keyed struct {
	p *pair
	o runner
}

func (k keyed) Columns(name string) (string, []stmttest.TableColumn) { return k.p.columnsIn(k.o, name) }

func (k keyed) UniqueSets(table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
	return k.p.uniqueSets(table, columns, k.o)
}

func (k keyed) IndexTable(name string) (table string) {
	tb := k.p.tb
	tb.Helper()
	is.NotError(tb, k.o.QueryRowContext(tb.Context(), "select coalesce(max(tbl_name), '') from sqlite_schema where type = 'index' and name = ? collate nocase", name).Scan(&table))
	return table
}

func (k keyed) Keys() (keys []stmttest.TableKey) {
	tb := k.p.tb
	tb.Helper()
	rows, err := k.o.QueryContext(tb.Context(), stmttest.KeysQuery)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	for rows.Next() {
		var child, parent, onDelete, onUpdate string
		var id, column, references int
		is.NotError(tb, rows.Scan(&child, &parent, &id, &column, &references, &onDelete, &onUpdate))
		keys = stmttest.AddKeyColumn(keys, child, parent, id, column, references, onDelete, onUpdate)
	}
	is.NotError(tb, rows.Err())
	return keys
}

// keyRefusal is a part of the message with which s4ql refuses s for a foreign key on the tables of o, or "" for
// a statement that it takes, as every statement in a profile of tables without foreign keys.
func (p *pair) keyRefusal(s stmt.Statement, o runner) string {
	p.tb.Helper()
	if !p.foreigns || p.tx != nil && p.tx.readOnly && !addsKey(s) {
		return ""
	}
	return stmttest.KeyRefusal(s, keyed{p, o})
}

// addsKey reports whether s declares a foreign key, whose refusal comes before SQLite's error of a read-only
// transaction.
func addsKey(s stmt.Statement) bool {
	switch s.(type) {
	case *stmt.CreateTable, *stmt.AddColumn:
		return true
	}
	return false
}

// keyRefused checks the outcome got of s, where s4ql refuses it for a foreign key or its rule does. It gives
// what is wrong, and whether it decided.
func (p *pair) keyRefused(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	p.tb.Helper()
	rule := p.keyRefusal(s, o)
	if rule == "" {
		if failure, decided = p.moveRefused(src, c, s, runs, got, o); !decided {
			failure, decided = p.miscounted(src, c, s, runs, got, o)
		}
		return failure, decided
	}
	for _, r := range got.runs() {
		if !r.notSupported() || !strings.Contains(r.err, rule) {
			return fmt.Sprintf("%q: s4ql gives %v, and refuses it with %q by its rule", src, got, rule), true
		}
	}
	p.y.excused(excusedKey)
	if p.y != nil {
		p.y.reached(p.keyPrefix + "refused: " + rule)
	}
	return "", true
}

// moveRefused checks the outcome got of s where s4ql refuses it since a cascade of an update gives another
// primary key to a row that the update has yet to change, which only an update whose cascades reach the key of
// its own table can do. It does not look at the rows of the moment. SQLite runs the
// runs that s4ql did not refuse. It gives what is wrong, and whether it decided.
func (p *pair) moveRefused(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	p.tb.Helper()
	u, ok := s.(*stmt.Update)
	if !ok || !p.foreigns {
		return "", false
	}
	refused := func(r outcome) bool {
		return r.notSupported() && strings.Contains(r.err, "changes the primary key of another before the UPDATE comes to it")
	}
	if !slices.ContainsFunc(got.runs(), refused) {
		return "", false
	}
	table, columns := p.columnsIn(o, u.Table.Value)
	if _, moves := stmttest.CascadeKinds(u.Set, table, columns, keyed{p, o}.Keys(), func(table string) []int {
		_, columns := p.columnsIn(o, table)
		return stmttest.KeyOf(columns)
	}); !moves {
		return fmt.Sprintf("%q: s4ql gives %v, and no cascade can change a primary key of the table", src, got), true
	}
	p.y.excused("an update whose cascade changes the primary key of a row that it has yet to change")
	return p.compareRuns(src, firstStatement(src), c, s, runs, got, o, func(i int) bool { return !refused(got.runs()[i]) }), true
}

// compareRuns compares the runs of s in the outcome got that ran picks with those that SQLite makes of the text.
func (p *pair) compareRuns(src, text string, c call, s stmt.Statement, runs [][]any, got outcome, o runner, ran func(int) bool) string {
	p.tb.Helper()
	var picked []outcome
	var with [][]any
	for i, r := range got.runs() {
		if ran(i) {
			r.next = nil
			picked, with = append(picked, r), append(with, runs[i])
		}
	}
	if picked == nil {
		return ""
	}
	picked[0].call, picked[0].next = c, picked[1:]
	if want := p.poolAffected(s, p.runSQLite(o, c, s, text, with)); p.poolAffected(s, picked[0]).full() != want.full() {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite\n%v", src, with, picked[0].full(), want.full())
	}
	return ""
}

// miscounted checks the outcome got of s where SQLite's count of the rows without their parent is wrong, which it
// can be after an update of a table that references itself, also by a cascade. It takes a run for one if SQLite's
// own check finds such a row after a statement that it lets pass, or if it refuses an update that it takes, with
// no such row left, once the update also sets a referencing column to itself, as [stmttest.CountedRight] writes
// it. It tries the runs in SQLite in a savepoint that it takes back, and then compares those that SQLite can be
// followed in. It gives what is wrong, and whether it decided.
func (p *pair) miscounted(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	tb := p.tb
	tb.Helper()
	switch s.(type) {
	case *stmt.Update, *stmt.Insert:
	default:
		return "", false
	}
	if !p.foreigns || len(got.runs()) > len(runs) {
		return "", false
	}
	broken := func(r outcome) bool { return strings.HasPrefix(r.err, "19/787: ") }
	first := firstStatement(src)
	counted := stmttest.CountedRight(s, first, keyed{p, o})
	if !slices.ContainsFunc(got.runs(), func(r outcome) bool { return broken(r) || r.failed == "" && counted != "" }) {
		return "", false
	}
	on := o
	done := func() {}
	if db, ok := o.(*sql.DB); ok {
		// The savepoints need one connection.
		conn, err := db.Conn(tb.Context())
		is.NotError(tb, err)
		on, done = conn, func() { is.NotError(tb, conn.Close()) }
	}
	exec := func(src string) {
		_, err := on.ExecContext(tb.Context(), src)
		is.NotError(tb, err)
	}
	orphans := func() (found bool) {
		is.NotError(tb, on.QueryRowContext(tb.Context(), "select exists (select * from pragma_foreign_key_check)").Scan(&found))
		return found
	}
	try := func(text string, args []any) outcome {
		return p.runSQLite(on, callExec, s, text, [][]any{args})
	}
	exec("savepoint s4ql_keys")
	missed := map[int]bool{}
	text := first
	for i, r := range got.runs() {
		exec("savepoint s4ql_run")
		want := try(first, runs[i])
		switch {
		case broken(r) && want.failed == "" && orphans():
			missed[i] = true
			exec("rollback to s4ql_run")
		case r.failed == "" && counted != "" && broken(want):
			if try(counted, runs[i]).failed == "" && !orphans() {
				text = counted
			}
		}
		exec("release s4ql_run")
	}
	exec("rollback to s4ql_keys")
	exec("release s4ql_keys")
	done()
	if len(missed) > 0 {
		p.y.excused("SQLite's count of broken keys misses a row without its parent, which its own check finds")
	}
	if text != first {
		p.y.excused("SQLite's count of broken keys refuses an update after which every row has its parent")
	}
	if len(missed) == 0 && text == first {
		return "", false
	}
	return p.compareRuns(src, text, c, s, runs, got, o, func(i int) bool { return !missed[i] }), true
}

// reachForeign counts what the write s, whose outcome is got, does with the foreign keys on o, as
// [stmttest.ForeignKeyWrite] names it.
func (p *pair) reachForeign(s stmt.Statement, got outcome, o runner) {
	p.tb.Helper()
	name, _ := tableWhere(s)
	if insert, ok := s.(*stmt.Insert); ok {
		name = insert.Table
	}
	if name.Raw == "" {
		return
	}
	table, columns := p.columnsIn(o, name.Value)
	if columns == nil {
		return
	}
	what := stmttest.ForeignKeyWrite(s, table, columns, keyed{p, o}.Keys())
	switch {
	case what == "":
	case got.failed == "":
		p.y.reached(p.keyPrefix + what)
	case strings.HasPrefix(got.err, "19/787: "):
		p.y.reached(p.keyPrefix + what + " that fails: FOREIGN KEY constraint failed")
	default:
		p.y.reached(p.keyPrefix + what + " that fails")
	}
}
