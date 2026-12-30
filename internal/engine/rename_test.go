package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestConn_Exec_rename(t *testing.T) {
	const tail = ") strict, without rowid"
	// The parent p, and the child c, with an index on each.
	setup := []string{
		"create table p (id int primary key, u text unique, n int not null default (1 + 2)" + tail,
		"create index pn on p (n desc, u)",
		"insert into p (id, u) values (1, 'a'), (2, 'b'), (3, null)",
		"create table c (k int, a int references p (id) on delete cascade, b text references p (u) on delete set null, up int, primary key (k)" + tail,
		"create unique index cb on c (b, k)",
		"insert into c values (1, 1, 'b', null), (2, 2, 'a', 1), (3, null, null, 2)",
	}

	for _, c := range []struct {
		name string
		// statements run after the setup, each with SQLite's answer, and begin and commit end a transaction.
		statements []string
	}{
		{"a column, and read and write it by its new name only", []string{
			"alter table p rename column n to m", "select id, m from p where m > 1 order by m desc, id", "select n from p", "insert into p (id, n) values (4, 1)", "insert into p (id) values (4)",
			"update p set m = m + 1 where id = 4", "select * from p where id = 4", "create index pm on p (n)", "create index pm on p (m)",
		}},
		{"a column of a constraint of uniqueness, which names it in its error", []string{
			"alter table p rename u to \"new name\"", "insert into p values (5, 'a', 1)", "update p set \"new name\" = 'b' where id = 1", "insert into p values (5, 'a', 1) on conflict (\"new name\") do update set n = 9", "insert into p values (5, 'a', 1) on conflict (u) do nothing",
		}},
		{"a column of the primary key, which names it in its error and on a conflict", []string{
			"alter table p rename column id to pk", "insert into p values (1, 'z', 1)", "insert into p values (1, 'z', 1) on conflict (pk) do update set n = 7", "select * from p where pk = 1", "insert into p (pk) values (null)",
		}},
		{"a column that a foreign key references, and keep the key", []string{
			"alter table p rename column id to pk", "alter table p rename column u to w", "delete from p where pk = 1", "select * from c order by k", "delete from p where w = 'b'", "select * from c order by k", "insert into c values (9, 9, null, null)",
		}},
		{"a column with a foreign key, and keep the key", []string{
			"alter table c rename column a to parent", "insert into c values (9, 9, null, null)", "delete from p where id = 1", "select k, parent from c order by k",
		}},
		{"a column of a unique index, which names it in its error", []string{
			"alter table c rename column b to B2", "drop index cb", "create unique index cb on c (B2)", "insert into c values (8, null, 'a', null)",
		}},
		{"a column that does not take NULL, which names it in its error", []string{"alter table p rename n to m", "insert into p values (7, 'q', null)", "update p set m = null"}},
		{"a column to another case, to the same name, and to a keyword", []string{
			"alter table p rename n to N", "select * from p order by id", "alter table p rename column n to N", "alter table p rename N to n", "alter table p rename n to \"select\"", "select \"select\" from p order by id", "alter table p rename \"SELECT\" to rename", "select rename from p order by id",
		}},
		{"two columns to each other's names", []string{
			"begin", "alter table p rename id to t", "alter table p rename n to id", "alter table p rename t to n", "insert into p values (6, 'f', 60)", "commit",
			"select id, n from p order by n", "delete from p where n = 1", "select * from c order by k",
		}},
		{"nothing where a table, a column, or a name is missing or taken", []string{
			"alter table nosuch rename column a to b", "alter table p rename column nosuch to b", "alter table p rename column \"no such\" to b", "alter table p rename column id to U", "alter table p rename column n to ID",
			"alter table p rename column nosuch to id", "alter table \"No Such\" rename to p", "alter table p rename to c", "alter table p rename to C", "alter table p rename to P", "alter table p rename to p", "alter table p rename to pn", "alter table p rename to CB",
			"select * from p order by id",
		}},
		{"a table, and find it by its new name only", []string{
			"alter table p rename to q", "select * from q order by id", "select * from p order by id", "insert into p values (4, 'd', 1)", "insert into q values (1, 'd', 1)", "insert into q values (4, 'a', 1)", "delete from q where id = 1", "select * from c order by k",
			"create index pn on q (id)", "drop index pn", "create table p (k int primary key" + tail, "insert into p values (1)", "alter table q rename to p",
		}},
		{"a child, and keep its keys", []string{
			"alter table c rename to kid", "delete from p where id = 2", "select * from kid order by k", "insert into kid values (9, 9, null, null)", "drop table kid", "drop table p",
		}},
		{"a table that references itself", []string{
			"create table s (k int primary key, up int references s (k) on delete cascade" + tail, "insert into s values (1, 1), (2, 1), (3, 2)", "alter table s rename to r", "alter table r rename k to id", "delete from r where id = 1", "select * from r order by id", "insert into r values (5, 6)",
		}},
		{"a table and use the old name for another in one transaction", []string{
			"begin", "update p set n = 9 where id = 2", "alter table p rename to old", "insert into old values (4, 'd', 4)", "create table p (id int primary key" + tail, "insert into p values (2), (4)", "delete from old where id = 3", "select * from p order by id", "select * from old order by id",
			"alter table old rename column n to m", "insert into c values (5, 4, 'd', null)", "commit", "select * from c order by k", "delete from old where id = 4", "select * from c order by k",
		}},
		{"a table and back, with a failing statement between", []string{
			"begin", "alter table p rename to q", "insert into q values (1, 'x', 1)", "alter table q rename to c", "alter table q rename column id to u", "insert into q values (7, 'x', 1)", "alter table q rename to p", "commit", "select * from p order by id", "delete from p where id = 7",
		}},
		{"by the rebuild of a table under another name", []string{
			"begin", "create table n (k int primary key, a int references p (id)" + tail, "insert into n values (1, 1), (2, 2)", "drop table c", "alter table n rename to c", "create index cb on c (a)", "commit", "select * from c order by k", "delete from p where id = 1", "delete from p where id = 3",
		}},
		{"nothing that a roll back undoes", []string{
			"begin", "alter table p rename to q", "alter table q rename column id to pk", "insert into q values (8, 'h', 1)", "rollback", "select id from p order by id", "select * from q order by id", "delete from p where id = 1", "select * from c order by k",
		}},
	} {
		t.Run("should rename "+c.name+", as SQLite does, also after a replay", func(t *testing.T) {
			p := newIndexPair(t, 0, setup...)
			for _, src := range c.statements {
				switch src {
				case "begin":
					p.begin(false)
				case "commit", "rollback":
					p.end(false, src == "commit")
				default:
					p.run(src)
				}
			}
			p.i.restart(true, engine.Options{})
			p.same("a replay of the log into an empty cache")
			// The keys still act, on both.
			for _, table := range []string{"p", "q", "old"} {
				p.run("delete from " + table + " where 1 = 1")
			}
		})
	}

	t.Run("should give SQLite's error of a rename in a read-only transaction, and the readonly error for one that SQLite would run", func(t *testing.T) {
		p := newIndexPair(t, 0, setup...)
		p.begin(true)
		for src, want := range map[string]string{
			"alter table nosuch rename to q":      "1/1: no such table: nosuch",
			"alter table p rename column x to y":  `1/1: no such column: "x"`,
			"alter table p rename to c":           "1/1: there is already another table or index with this name: c",
			"alter table p rename to q":           "8/8: attempt to write a readonly database",
			"alter table p rename column n to m":  "8/8: attempt to write a readonly database",
			"alter table p rename column n to id": "8/8: attempt to write a readonly database",
			"alter table p rename column n to n":  "8/8: attempt to write a readonly database",
		} {
			is.Equal(t, want, p.run(src).err, src)
		}
		p.end(true, true)
	})

	t.Run("should not support the drop of a renamed table that a foreign key references", func(t *testing.T) {
		p := newIndexPair(t, 0, setup...)
		p.run("alter table p rename to q")
		err := p.i.exec("drop table q").err
		is.Equal(t, "not supported", err)
		p.run("alter table c rename to d")
		p.run("drop table d")
		p.run("drop table q")
	})

	t.Run("should commit nothing for a column that has the name already", func(t *testing.T) {
		p := newIndexPair(t, 0, setup...)
		before := len(logAnnotations(t, p.i.store))
		p.run("alter table p rename column n to n")
		is.Equal(t, before, len(logAnnotations(t, p.i.store)))
		p.run("alter table p rename column n to N")
		is.Equal(t, before+1, len(logAnnotations(t, p.i.store)))
	})

	t.Run("should not support a new name with which a statement of the cache or of SQLite is too long, and go on", func(t *testing.T) {
		long := func(n int) string { return strings.Repeat("n", n) }
		const shorter = " with which a statement in the cache or one of SQLite's may be longer than the length limit"
		const table = " for whose name a statement of SQLite's may be longer than the length limit"
		// A child with a long name, and a table with nothing beside it.
		child, alone := "create table "+strings.Repeat("c", 200)+" (k int primary key references t (k)"+tail, ""
		for _, c := range []struct{ setup, src, want string }{
			{child, "alter table t rename column k to " + long(400), "the name " + long(400) + " of the column," + shorter},
			{alone, "alter table t rename column k to " + long(800), "the name " + long(800) + " of the column," + shorter},
			{alone, "alter table t rename column k to " + long(1001), "the name " + long(1001) + " of the column," + shorter},
			{alone, "alter table t rename to " + long(67), "the name " + long(67) + " of the table," + shorter},
			{alone, "alter table t rename to " + long(1001), "the name " + long(1001) + " of the table," + shorter},
			{"create table " + long(80) + " (k int primary key" + tail, "alter table " + long(80) + " rename to u", "the rename of the table " + long(80) + "," + table},
		} {
			i := newInstanceLimited(t, engine.Options{}, nil, 1000)
			is.Equal(t, "", i.exec("create table t (k int primary key"+tail).err)
			if c.setup != "" {
				is.Equal(t, "", i.exec(c.setup).err)
			}
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", i.exec("insert into t values (1)").err)
			_, err := i.c.Exec(t.Context(), c.src)
			is.Error(t, stmt.ErrNotSupported, err)
			is.True(t, strings.Contains(err.Error(), c.want), err.Error())
			is.Equal(t, "", i.exec("alter table t rename column k to id").err)
			is.Equal(t, "", i.exec("insert into t (id) values (2)").err)
			is.NotError(t, i.c.Commit(t.Context()))
		}
	})

	t.Run("should run a rename under a lowered length limit where SQLite does, and refuse one that SQLite may find too big", func(t *testing.T) {
		quotes := func(n int) string { return `"` + strings.Repeat("'", n) + `"` }
		for _, c := range []struct {
			table, src string
			runs       bool
		}{
			{"t", "alter table t rename to " + strings.Repeat("n", 60), true},
			{"t", "alter table t rename to " + strings.Repeat("n", 300), false},
			{"t", "alter table t rename to " + quotes(30), true},
			{"t", "alter table t rename to " + quotes(150), false},
			{quotes(30), "alter table " + quotes(30) + " rename to t", true},
			{"t", "alter table t rename k to " + strings.Repeat("n", 600), true},
			{"t", "alter table t rename k to " + strings.Repeat("n", 930), false},
			{"t", "alter table t rename k to " + quotes(300), true},
			{"t", "alter table t rename k to " + quotes(550), false},
			{quotes(90), "alter table " + quotes(90) + " rename k to n", true},
		} {
			i, o := newInstanceLimited(t, engine.Options{}, nil, 1000), newOracleLimited(t, 1000)
			create := "create table " + c.table + " (k int primary key" + tail
			is.Equal(t, "", i.exec(create).err)
			is.Equal(t, "", o.run(t, create).err)
			got, want := i.exec(c.src).err, o.run(t, c.src).err
			if c.runs {
				is.Equal(t, "", got, c.src)
				is.Equal(t, "", want, c.src)
			} else {
				is.Equal(t, "not supported", got, c.src)
				is.Equal(t, "18/18: string or blob too big", want, c.src)
			}
		}
	})

	t.Run("should log each rename with its table, its new name, and its outcome", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range setup {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"alter table P rename column n to \"M\"", "rename_column P M ok"},
			{"alter table p rename column n to x", "rename_column p x sqlite_error"},
			{"alter table p rename to q", "rename_table p q ok"},
			{"alter table p rename to q", "rename_table p q sqlite_error"},
			{"drop index pn", "drop_index  <nil> ok"},
		} {
			_ = i.exec(c.src)
			e, _ := h.last(t)
			renamed, ok := e["statement.renamed_to"]
			if !ok {
				renamed = "<nil>"
			}
			is.Equal(t, c.want, fmt.Sprint(e[engine.AttrKind], " ", e[engine.AttrTable], " ", renamed, " ", e[engine.AttrOutcome]), c.src)
		}
	})
}

func TestEngine_renameNames(t *testing.T) {
	t.Run("should rename a table to another case of its name through a third name, which SQLite's error leaves to do", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table t (k int primary key) strict, without rowid", "insert into t values (1)")
		is.Equal(t, "1/1: there is already another table or index with this name: T", p.run("alter table t rename to T").err)
		p.begin(false)
		is.Equal(t, "", p.run("alter table t rename to other").err)
		is.Equal(t, "", p.run("alter table other rename to T").err)
		p.end(false, true)
	})

	t.Run("should give SQLite's reserved name error on CREATE and refuse the name on RENAME", func(t *testing.T) {
		const reserved = "1/1: object name reserved for internal use: sqlite_x"
		pin(t, nil, "create table sqlite_x (k int primary key) strict, without rowid", reserved)

		// SQLite looks up the old table before it checks the new name.
		const rename = "alter table t rename to sqlite_x"
		is.Equal(t, "1/1: no such table: t", newOracle(t).runAsWritten(t, rename).err)
		d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid")
		is.Equal(t, reserved, d.o.runAsWritten(t, rename).err)
		d.refused("reserved table name", "sqlite_x", rename)
	})

	t.Run("should not support a new name that create table does not support either", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key) strict, without rowid").err)
		for _, name := range []string{"s4ql_x", "json_each", "'x'", "[x]", `""`} {
			_, renamed := i.c.Exec(t.Context(), "alter table t rename to "+name)
			_, created := i.c.Exec(t.Context(), "create table "+name+" (k int primary key) strict, without rowid")
			a, ok := errors.AsType[*stmt.NotSupportedError](renamed)
			is.True(t, ok, name)
			b, ok := errors.AsType[*stmt.NotSupportedError](created)
			is.True(t, ok, name)
			is.Equal(t, b.What, a.What, name)
		}
	})
}

// renames reports whether s is an ALTER TABLE RENAME COLUMN or RENAME TO, and gives the table that it names, the
// new name, and the kind of its event.
func renames(s stmt.Statement) (table, name stmt.Name, kind string, ok bool) {
	switch s := s.(type) {
	case *stmt.RenameColumn:
		return s.Table, s.New, "rename_column", true
	case *stmt.RenameTable:
		return s.Table, s.New, "rename_table", true
	}
	return stmt.Name{}, stmt.Name{}, "", false
}

// renamesToSame reports whether src is an ALTER TABLE RENAME COLUMN to the same name in some case, which
// changes nothing if the column has that name.
func renamesToSame(src string) bool {
	s, _ := stmtOf(src).(*stmt.RenameColumn)
	return s != nil && s.Column.Fold() == s.New.Fold()
}

// renameState of the table of the name in o, for [stmttest.RuleOfRename], in a read-only transaction if readOnly.
func (o *oracle) renameState(t testing.TB, table stmt.Name, readOnly bool) stmttest.RenameState {
	t.Helper()
	st := stmttest.RenameState{ReadOnly: readOnly}
	for _, name := range o.runAsWritten(t, "select name from sqlite_schema").rows {
		st.Taken = append(st.Taken, unquoted(t, name))
	}
	name, columns := o.columns(t, table.Value)
	if columns == nil {
		return st
	}
	st.Table = name
	roles := make([][]string, len(columns))
	add := func(role string, positions ...int) {
		for _, p := range positions {
			if !slices.Contains(roles[p], role) {
				roles[p] = append(roles[p], role)
			}
		}
	}
	add("of the key", stmttest.KeyOf(columns)...)
	indexes, _ := o.tableIndexes(t, name, columns)
	for _, ix := range indexes {
		for _, c := range ix.GetColumns() {
			add(map[bool]string{true: "of a unique set", false: "of an index"}[ix.GetUnique()], int(c.GetColumn()))
		}
	}
	for i, c := range columns {
		if c.Default != "" {
			add("with a default", i)
		}
	}
	for _, k := range (keyed{t, o}).Keys() {
		if strings.EqualFold(k.Child, name) {
			st.References = true
			add("that references", k.Columns...)
		}
		if strings.EqualFold(k.Parent, name) {
			st.Referenced = true
			add("that is referenced", k.ParentColumns...)
		}
	}
	for i, c := range columns {
		st.Columns = append(st.Columns, stmttest.RenamedColumn{Name: c.Name, Roles: roles[i]})
	}
	return st
}

// judgeRename runs s, an ALTER TABLE RENAME of the text src, on the database of o, in a read-only transaction
// if readOnly, and compares the engine's answer got, with the offset of its error, and the event of the statement with
// [stmttest.RuleOfRename] and with SQLite, whose table must then have the names of the rule and the rows
// that it had. An answer that is not known is of a statement of the log, which succeeded. It counts with count
// what the statement renamed, and gives what is wrong, or "".
func judgeRename(t testing.TB, o *oracle, src string, s stmt.Statement, known bool, got answer, event map[string]string, readOnly bool, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q: %v", src, fmt.Sprintf(format, args...))
	}
	table, name, kind, _ := renames(s)
	st := o.renameState(t, table, readOnly)
	rule := stmttest.RuleOfRename(s, st)
	ruled, outcome := "", "ok"
	if rule.Err != "" {
		// The extended code of each of the errors is its code.
		code, _, _ := strings.Cut(rule.Err, ": ")
		ruled, outcome = code+"/"+rule.Err, "sqlite_error"
	}
	rowsOf := func(name string) []string {
		a := o.unlimited(t, "select * from "+stmttest.Quote(name))
		is.Equal(t, "", a.err, name)
		return slices.Sorted(slices.Values(a.rows))
	}
	var before []string
	if st.Table != "" {
		before = rowsOf(st.Table)
	}
	want := o.run(t, src)
	switch {
	case want.err != ruled:
		return fail("the rules give %q, and SQLite %v", ruled, want)
	case !known && ruled != "":
		return fail("the name is in the log, and the rules give %v", ruled)
	case !known:
	case got.err != ruled || got.offset != want.offset:
		return fail("the engine gives %v (%q at %v), and the rules %q at %v", got, got.message, got.offset, ruled, want.offset)
	case got.result.SetsChanges || got.columns != "" || len(got.rows) > 0:
		return fail("the engine gives the columns %q, the rows %v, and the result %+v", got.columns, got.rows, got.result)
	case event == nil:
		return fail("the statement logs no event")
	case event[engine.AttrKind] != kind || event[engine.AttrTable] != table.Value || event[engine.AttrRenamedTo] != name.Value || event[engine.AttrOutcome] != outcome:
		return fail("the event of the statement is %v, and its outcome %v", event, outcome)
	}
	count(rule.Kind)
	if rule.Table == "" {
		return ""
	}
	after := rule
	if rule.Err != "" {
		after = stmttest.RenameRule{Table: st.Table}
		for _, c := range st.Columns {
			after.Columns = append(after.Columns, c.Name)
		}
	}
	held, columns := o.columns(t, after.Table)
	var names []string
	for _, c := range columns {
		names = append(names, c.Name)
	}
	if held != after.Table || !slices.Equal(names, after.Columns) {
		return fail("SQLite holds the table %v with the columns %q, and by the rules %v with %q", held, names, after.Table, after.Columns)
	}
	if rows := rowsOf(held); !slices.Equal(rows, before) {
		return fail("SQLite holds the rows %v after it, and %v before it", rows, before)
	}
	return ""
}

// checkRename runs the call c of s, an ALTER TABLE RENAME, on both instances of the pair and in SQLite, as
// [judgeRename] says, and compares the table in each instance after it with SQLite's, also by the name that it had.
func (p *pair) checkRename(c stmttest.Call, s stmt.Statement) string {
	t := p.t
	t.Helper()
	table, name, kind, _ := renames(s)
	instances := []*instance{p.i, p.other}
	if p.walking || p.other == nil {
		// The other instance runs the whole text, after the instance has run its statements.
		instances = instances[:1]
	}
	var got answer
	var event map[string]string
	for n, i := range instances {
		if i.events != nil {
			i.events.keep(true)
		}
		run := i.execValues
		if c.Query {
			run = i.queryValues
		}
		a := run(c.Src, values(c.Args))
		if n == 0 {
			got = a
			// An instance on a database in memory has no events.
			event = map[string]string{engine.AttrKind: kind, engine.AttrTable: table.Value, engine.AttrRenamedTo: name.Value, engine.AttrOutcome: map[bool]string{true: "ok", false: "sqlite_error"}[a.err == ""]}
			if i.events != nil {
				event = i.events.keep(false)
			}
			continue
		}
		if i.events != nil {
			i.events.keep(false)
		}
		if a.String() != got.String() || a.message != got.message || a.offset != got.offset {
			return fmt.Sprintf("%q: an engine gives %v (%q at %v), and the other %v (%q at %v)", c.Src, got, got.message, got.offset, a, a.message, a.offset)
		}
	}
	p.last = got
	p.y.add(c.Src, got)
	if kind, failure := checkArguments(c, got); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	count := func(string) {}
	if p.renames {
		count = func(kind string) { p.count("renames: " + kind) }
	}
	if failure := judgeRename(t, p.o, c.Src, s, true, got, event, p.readOnly, count); failure != "" {
		return failure
	}
	p.y.compared()
	tables := []string{table.Value}
	if _, ok := s.(*stmt.RenameTable); ok {
		tables = append(tables, name.Value)
	}
	if p.walking {
		// The events of the text are compared with those of its statements, so the pair runs nothing else.
		tables = nil
	}
	for _, table := range tables {
		read := p.o.tableRows(t, table)
		want := p.o.unlimited(t, read)
		for _, i := range instances {
			held := i.queryValues(read, nil)
			if held.String() != want.String() {
				return fmt.Sprintf("%q: after it, %v gives\n%v\nand in SQLite\n%v", c.Src, read, held, want)
			}
		}
	}
	if changes, _ := p.o.changes(t); changes != p.prev || changes != p.i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and %v before it, and the engine's results %v", c.Src, changes, p.prev, p.i.changes)
	}
	return ""
}

// renameReached counts with count what the call c of the profile of the renames reached, whose answer has the
// error err: the kind of its statement and its outcome, where it names a table or a column by a name that a
// rename gave.
func renameReached(c stmttest.Call, err string, count func(kind string)) {
	s := stmtOf(c.Src)
	if _, _, _, ok := renames(s); s == nil || ok || !stmttest.NamesRenamed(c.Src) {
		return
	}
	switch {
	case err == "":
		err = "ok"
	case strings.Contains(err, " values were supplied"):
		err = "values were supplied"
	case strings.Contains(err, " has no column named "):
		err = "has no column named"
	case strings.Contains(err, ": "):
		_, err, _ = strings.Cut(err, ": ")
		err, _, _ = strings.Cut(err, ": ")
	}
	count(strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt.")) + " that names what a rename named: " + err)
}

// rename runs s, an ALTER TABLE RENAME of the text src, on the database of o, as [judgeRename] says, and checks
// the answer of the attempt a, which may be nil for a statement of the log whose answer is not to be checked.
// where says what ran the statement, for the counts.
func (r *run) rename(o *oracle, a *attempt, s stmt.Statement, src string, readOnly bool, where string) string {
	r.t.Helper()
	if a == nil || a.state != succeeded && a.state != sqliteFailed {
		return judgeRename(r.t, o, src, s, false, answer{}, nil, readOnly, func(string) {})
	}
	r.mu.Lock()
	event := a.event
	r.mu.Unlock()
	failure := judgeRename(r.t, o, src, s, true, a.answer, event, readOnly, func(kind string) { r.event("renames: " + kind) })
	if failure == "" {
		r.event("renames " + where + ", judged by the rules")
	}
	return failure
}

// renameIn makes the rename of ch in the tables, by their folded names, and reports whether they hold what it renames,
// and no other table of the new name.
func renameIn(tables map[string]*s4qlpb.CreateTable, ch *s4qlpb.Change) bool {
	from := fold(ch.GetRenameTable().GetTable())
	if ch.HasRenameColumn() {
		from = fold(ch.GetRenameColumn().GetTable())
	}
	t := proto.CloneOf(tables[from])
	if t == nil {
		return false
	}
	if rt := ch.GetRenameTable(); ch.HasRenameTable() {
		if tables[fold(rt.GetName())] != nil {
			return false
		}
		delete(tables, from)
		t.SetTable(rt.GetName())
		tables[fold(rt.GetName())] = t
		return true
	}
	rc := ch.GetRenameColumn()
	if int(rc.GetColumn()) >= len(t.GetColumns()) {
		return false
	}
	t.GetColumns()[rc.GetColumn()].SetName(rc.GetName())
	tables[from] = t
	return true
}
