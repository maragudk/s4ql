package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestConn_Exec_rename(t *testing.T) {
	const tail = ") strict, without rowid"
	// The parent p, and the child c, which also references itself, with an index on each.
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
			"alter table p rename column n to m", "select id, m from p where m > 1 order by m desc", "select n from p", "insert into p (id, n) values (4, 1)", "insert into p (id) values (4)",
			"update p set m = m + 1 where id = 4", "select * from p where id = 4", "create index pm on p (n)", "create index pm on p (m)",
		}},
		{"a column of a constraint of uniqueness, which names it in its error", []string{
			"alter table p rename u to \"new name\"", "insert into p values (5, 'a', 1)", "update p set \"new name\" = 'b' where id = 1", "insert into p values (5, 'a', 1) on conflict (\"new name\") do update set n = 9", "insert into p values (5, 'a', 1) on conflict (u) do nothing",
		}},
		{"a column of the primary key, which names it in its error and on a conflict", []string{
			"alter table p rename column id to pk", "insert into p values (1, 'z', 1)", "insert into p values (1, 'z', 1) on conflict (pk) do update set n = 7", "select * from p where pk = 1", "insert into p (pk) values (null)",
		}},
		{"a column that a foreign key references, and keep the key", []string{
			"alter table p rename column id to pk", "alter table p rename column u to w", "delete from p where pk = 1", "select * from c", "delete from p where w = 'b'", "select * from c", "insert into c values (9, 9, null, null)",
		}},
		{"a column with a foreign key, and keep the key", []string{
			"alter table c rename column a to parent", "insert into c values (9, 9, null, null)", "delete from p where id = 1", "select k, parent from c",
		}},
		{"a column of a unique index, which names it in its error", []string{
			"alter table c rename column b to B2", "drop index cb", "create unique index cb on c (B2)", "insert into c values (8, null, 'a', null)",
		}},
		{"a column that does not take NULL, which names it in its error", []string{"alter table p rename n to m", "insert into p values (7, 'q', null)", "update p set m = null"}},
		{"a column to another case, to the same name, and to a keyword", []string{
			"alter table p rename n to N", "select * from p", "alter table p rename column n to N", "alter table p rename N to n", "alter table p rename n to \"select\"", "select \"select\" from p", "alter table p rename \"SELECT\" to rename", "select rename from p",
		}},
		{"two columns to each other's names", []string{
			"begin", "alter table p rename id to t", "alter table p rename n to id", "alter table p rename t to n", "insert into p values (6, 'f', 60)", "commit",
			"select id, n from p order by n", "delete from p where n = 1", "select * from c",
		}},
		{"nothing where a table, a column, or a name is missing or taken", []string{
			"alter table nosuch rename column a to b", "alter table p rename column nosuch to b", "alter table p rename column \"no such\" to b", "alter table p rename column id to U", "alter table p rename column n to ID",
			"alter table p rename column nosuch to id", "alter table \"No Such\" rename to p", "alter table p rename to c", "alter table p rename to C", "alter table p rename to P", "alter table p rename to p", "alter table p rename to pn", "alter table p rename to CB",
			"select * from p",
		}},
		{"a table, and find it by its new name only", []string{
			"alter table p rename to q", "select * from q", "select * from p", "insert into p values (4, 'd', 1)", "insert into q values (1, 'd', 1)", "insert into q values (4, 'a', 1)", "delete from q where id = 1", "select * from c",
			"create index pn on q (id)", "drop index pn", "create table p (k int primary key" + tail, "insert into p values (1)", "alter table q rename to p",
		}},
		{"a child, and keep its keys", []string{
			"alter table c rename to kid", "delete from p where id = 2", "select * from kid", "insert into kid values (9, 9, null, null)", "drop table kid", "drop table p",
		}},
		{"a table that references itself", []string{
			"create table s (k int primary key, up int references s (k) on delete cascade" + tail, "insert into s values (1, 1), (2, 1), (3, 2)", "alter table s rename to r", "alter table r rename k to id", "delete from r where id = 1", "select * from r", "insert into r values (5, 6)",
		}},
		{"a table and use the old name for another in one transaction", []string{
			"begin", "update p set n = 9 where id = 2", "alter table p rename to old", "insert into old values (4, 'd', 4)", "create table p (id int primary key" + tail, "insert into p values (2), (4)", "delete from old where id = 3", "select * from p", "select * from old",
			"alter table old rename column n to m", "insert into c values (5, 4, 'd', null)", "commit", "select * from c", "delete from old where id = 4", "select * from c",
		}},
		{"a table and back, with a failing statement between", []string{
			"begin", "alter table p rename to q", "insert into q values (1, 'x', 1)", "alter table q rename to c", "alter table q rename column id to u", "insert into q values (7, 'x', 1)", "alter table q rename to p", "commit", "select * from p", "delete from p where id = 7",
		}},
		{"by the rebuild of a table under another name", []string{
			"begin", "create table n (k int primary key, a int references p (id)" + tail, "insert into n values (1, 1), (2, 2)", "drop table c", "alter table n rename to c", "create index cb on c (a)", "commit", "select * from c", "delete from p where id = 1", "delete from p where id = 3",
		}},
		{"nothing that a roll back undoes", []string{
			"begin", "alter table p rename to q", "alter table q rename column id to pk", "insert into q values (8, 'h', 1)", "rollback", "select id from p", "select * from q", "delete from p where id = 1", "select * from c",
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

	t.Run("should not support a new name with which a statement of the cache is too long, and go on", func(t *testing.T) {
		const limit = 1000
		i := newInstanceLimited(t, engine.Options{}, nil, limit)
		is.Equal(t, "", i.exec("create table t (k int primary key"+tail).err)
		is.Equal(t, "", i.exec("create table "+strings.Repeat("c", 200)+" (k int primary key references t (k)"+tail).err)
		is.Equal(t, "", i.exec("insert into t values (1)").err)
		for src, what := range map[string]string{
			"alter table t rename column k to %v": "column",
			"alter table t rename to %v":          "table",
		} {
			name := strings.Repeat("n", 400)
			_, err := i.c.Exec(t.Context(), fmt.Sprintf(src, name))
			is.Error(t, stmt.ErrNotSupported, err)
			is.True(t, strings.Contains(err.Error(), "the name "+name+" of the "+what+", with which a statement in the cache is longer than the length limit; choose a shorter one"), err.Error())
		}
		is.Equal(t, "", i.exec("alter table t rename column k to id").err)
		is.Equal(t, "", i.exec("insert into t (id) values (2)").err)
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

// TestEngine_renameRewrites follows what a refusal around a rename says to write.
func TestEngine_renameRewrites(t *testing.T) {
	t.Run("should rename a table to another case of its name through a third name, which SQLite's error leaves to do", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table t (k int primary key) strict, without rowid", "insert into t values (1)")
		is.Equal(t, "1/1: there is already another table or index with this name: T", p.run("alter table t rename to T").err)
		p.begin(false)
		is.Equal(t, "", p.run("alter table t rename to other").err)
		is.Equal(t, "", p.run("alter table other rename to T").err)
		p.end(false, true)
	})

	t.Run("should not support a new name that create table does not support either", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key) strict, without rowid").err)
		for _, name := range []string{"sqlite_x", "s4ql_x", "json_each", "'x'", "[x]", `""`} {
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
