package engine_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/store/simstore"
)

const allObjects = "select type, name, tbl_name from sqlite_master order by name"

func TestEngine_schema(t *testing.T) {
	// schemaTables are tables and indexes of every form that a schema has, among them each place of a
	// constraint of uniqueness beside a primary key, which decides the number in the name of its index.
	schemaTables := []string{
		"create table t (a int primary key, b int unique) strict, without rowid",
		"create table tk (a integer primary key, b int unique, c text unique) strict, without rowid",
		"create table tu (b int unique, a int primary key) strict, without rowid",
		"create table ti (b int unique, a integer primary key) strict, without rowid",
		"create table tb (a int, b int unique, c text, unique (c, b), primary key (b, a), unique (a)) strict, without rowid",
		"create table tc (a integer, b int, unique (b), primary key (a), unique (b, a)) strict, without rowid",
		"create table td (a int, b int unique, unique (a), unique (b, a), primary key (a, b)) strict, without rowid",
		"create table te (a int unique, b int, unique (b, a), primary key (b), unique (a, b)) strict, without rowid",
		"create table tf (a int primary key, b int unique, unique (a, b), unique (b, a)) strict, without rowid",
		`create table "T b" (a text primary key, b text unique) strict, without rowid`,
		`create table "it's ""q""" (a blob primary key, b blob unique) strict, without rowid`,
		"create table ÆØ (a text primary key, æ text unique) strict, without rowid",
		"create table without_any (a int primary key) strict, without rowid",
		`create index Ix on "t B" (a)`,
		`create unique index uX on "T B" (b, a)`,
		"create index sql on TC (b desc, a)",
		"alter table T add zz int",
	}

	t.Run("should list the tables and the indexes of every form of a schema as SQLite does, also after a replay and a restart on the same cache", func(t *testing.T) {
		d := newDuo(t, 0)
		d.run(allObjects).ok()
		for _, src := range schemaTables {
			d.run(src).ok()
			d.run(allObjects).ok()
		}
		for _, empty := range []bool{true, false} {
			d.i.restart(empty, engine.Options{})
			d.run(allObjects).ok()
		}
		for _, src := range []string{"drop index IX", `drop table "t B"`, "drop table tk", "create table TK (a int primary key) strict, without rowid", "drop index if exists nosuch"} {
			d.run(src).ok()
			d.run(allObjects).ok()
		}
	})

	t.Run("should answer what an application asks of the schema as SQLite does", func(t *testing.T) {
		d := newDuo(t, 0, append(schemaTables[:6:6], schemaTables[9:]...)...)
		for _, test := range []struct {
			src  string
			args []any
		}{
			{"select name from sqlite_master where type = 'table' order by name", nil},
			{"select name from sqlite_master where type = 'index' and tbl_name = 't' order by name desc", nil},
			{"select name from sqlite_master where type = ? and name = ?", []any{"table", "T b"}},
			{"select name from sqlite_master where type = ? and name = ?", []any{"table", "t b"}},
			{"select count(*) from sqlite_master where type = 'table' and name = 't'", nil},
			{"select count(*) from sqlite_master where type = 'table' and name = 'nosuch'", nil},
			{"select count(*) from sqlite_master", nil},
			{"select exists (select 1 from sqlite_master where type = 'table' and name = 't')", nil},
			{"select exists (select * from sqlite_master where type = 'view')", nil},
			{"select 1 from sqlite_master where type = 'table' and name = 't'", nil},
			{"select NAME, Type as t, sqlite_master.tbl_name from SQLite_Master where name = 't'", nil},
			{`select m."name" from "sqlite_master" as m where m.name in ('t', 'tk', 'uX') order by name`, nil},
			{"select type, count(*) from sqlite_master group by type order by type", nil},
			{"select tbl_name, count(*) as c from sqlite_master where type = 'index' group by tbl_name having count(*) > 1 order by c desc, tbl_name", nil},
			{"select distinct tbl_name from sqlite_master order by tbl_name", nil},
			{"select name from sqlite_master where name > 'T' and name <= 'tk' order by name desc limit 2", nil},
			{"select name from sqlite_master order by type desc, name limit 3", nil},
			{"select name from sqlite_master where name like 't%' order by name", nil},
			{"select name from sqlite_master where name not like 'sqlite!_%' escape '!' and type = 'index' order by name", nil},
			{"select name from sqlite_master where name is null or type <> 'table' order by name", nil},
			{"select min(name), max(name) from sqlite_master where type = 'index'", nil},
			{"select name from sqlite_master where name = 't' or name > 'u' order by name", nil},
			{"select name from sqlite_master where 1 / (length(name) - 2) < 0 and (name = 't' or name = 'x') order by type, name", nil},
			{"select t.name, i.name from sqlite_master t join sqlite_master i on i.tbl_name = t.name where t.type = 'table' and i.type = 'index' order by t.name, i.name", nil},
			{"select t.name, i.name from sqlite_master t left join sqlite_master i on i.tbl_name = t.name and i.type = 'index' where t.type = 'table' order by t.name, i.name", nil},
			{"select t.a, m.name from t join sqlite_master m on m.type = 'table' order by t.a, m.name", nil},
			{"select name from sqlite_master m where type = 'table' and not exists (select 1 from sqlite_master i where i.tbl_name = m.name and i.type = 'index') order by name", nil},
			{"select name, (select count(*) from sqlite_master i where i.type = 'index' and i.tbl_name = m.name) from sqlite_master m where m.type = 'table' order by m.name", nil},
			{"with tables as (select name from sqlite_master where type = 'table') select name from tables where name <> 't' order by name", nil},
			{"select n from (select name as n, type from sqlite_master) where type = 'index' order by n", nil},
			{"with sqlite_master as (select 1 as name, 2 as sql) select * from sqlite_master", nil},
			{"with SQLITE_master (sql) as (select 1) select sqlite_master.sql from sqlite_master", nil},
			{"select name from sqlite_master where type = 'table' union select name from sqlite_master where type = 'index' order by name", nil},
			{"select row_number() over (order by name) as n, name from sqlite_master order by name", nil},
			{"select a from t where 't' in (select name from sqlite_master where type = 'table') order by a", nil},
			{"select sqlite_master.a from t sqlite_master order by a", nil},
			{"select upper(name) || '.' from sqlite_master where length(name) < 3 order by name", nil},
			{"update t set b = (select count(*) from sqlite_master)", nil},
			{"delete from t where a in (select 1 from sqlite_master where name = 't')", nil},
		} {
			got := d.run(test.src, test.args...)
			got.ok()
			if strings.HasPrefix(test.src, "select") || strings.HasPrefix(test.src, "with") {
				is.EqualSlice(t, d.o.run(t, test.src, test.args...).rows, got.got.rows)
			}
		}
	})

	t.Run("should take a name for that of the table or the alias that SQLite takes it for, also where it is one that sqlite_master has not", func(t *testing.T) {
		d := newDuo(t, 0, "create table z (name text primary key, sql int) strict, without rowid", "insert into z values ('other', 1), ('z', 2)", "create index b on z (sql)")
		for _, src := range []string{
			"select name as sql from sqlite_master order by sql desc",
			"select type as rowid, count(*) from sqlite_master group by type order by rowid",
			"select exists (select distinct * from sqlite_master limit 1)",
			"select name, type from sqlite_master union all select type, name from sqlite_master as m order by 1 desc, 2",
			"select name from sqlite_master m where exists (select 1 from z m where m.name = 'z' and m.type = 'table') order by name",
		} {
			got := d.run(src)
			got.ok()
			is.EqualSlice(t, d.o.run(t, src).rows, got.got.rows)
		}
	})

	t.Run("should give SQLite's errors, with their offsets", func(t *testing.T) {
		for _, test := range []struct{ src, want string }{
			{"select nosuch from sqlite_master", "1/1: no such column: nosuch"},
			{"select t.name from sqlite_master", "1/1: no such column: t.name"},
			{"select sqlite_master.name from sqlite_master m", "1/1: no such column: sqlite_master.name"},
			{"select sqlite_schema.name from sqlite_master m", "1/1: no such column: sqlite_schema.name"},
			{"select sqlite_master.name from t", "1/1: no such column: sqlite_master.name"},
			{"select name from sqlite_master a join sqlite_master b on a.name = b.name", "1/1: ambiguous column name: name"},
			{"select name from (select type from sqlite_master)", "1/1: no such column: name"},
		} {
			t.Run(test.src, func(t *testing.T) { pin(t, schemaTables[:1], test.src, test.want) })
		}
	})

	t.Run("should show a transaction its own changes of the schema, and another connection none before the commit", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			d := newDuo(t, 0, "create table t (a int primary key, b int unique) strict, without rowid", "create index i on t (b)")
			c := d.i.e.Conn()
			other := func() string {
				var rows []string
				got, err := c.Query(t.Context(), allObjects)
				is.NotError(t, err)
				for row, err := range got.All() {
					is.NotError(t, err)
					rows = append(rows, fmt.Sprintf("%q,%q,%q", row[0].GetText(), row[1].GetText(), row[2].GetText()))
				}
				return strings.Join(rows, " ")
			}
			before := other()
			d.begin()
			d.run("drop index i").ok()
			d.run(allObjects).ok()
			d.run("create table u (a int primary key, b int unique) strict, without rowid").ok()
			d.run(allObjects).ok()
			d.run("insert into u values (1, 2)").ok()
			d.run("update u set b = (select count(*) from sqlite_master where type = 'index')").ok()
			is.Equal(t, before, other())
			d.end(commit)
			d.run(allObjects).ok()
			is.Equal(t, strings.Join(d.i.query(allObjects).rows, " "), other())
			is.NotError(t, c.Close(t.Context()))
			d.same()
		}
	})
}

func TestConn_schema(t *testing.T) {
	const names = "select name from sqlite_master order by name"

	for _, write := range []bool{true, false} {
		t.Run(fmt.Sprintf("should end a loop over the schema at its next row with ErrTxDone when the transaction rolls back, for write=%v", write), func(t *testing.T) {
			i := newInstance(t, forward())
			for _, src := range []string{"create table t (a int primary key) strict, without rowid", "create table u (a int primary key) strict, without rowid"} {
				is.Equal(t, "", i.exec(src).err)
			}
			begin := i.c.BeginReadOnly
			if write {
				begin = i.c.Begin
			}
			is.NotError(t, begin(t.Context()))
			rows, err := i.c.Query(t.Context(), names)
			is.NotError(t, err)
			var got []string
			for row, err := range rows.All() {
				if err != nil {
					got = append(got, txErr(err))
					continue
				}
				got = append(got, row[0].GetText())
				is.NotError(t, i.c.Rollback(t.Context()))
				is.Equal(t, "rows open", do(t, i.c, names))
			}
			is.Equal(t, "t tx done", strings.Join(got, " "))
			is.NotError(t, rows.Close())
			is.EqualSlice(t, []string{`"t"`, `"u"`}, i.query(names).rows)
			noneOpen(t, i)
		})
	}

	t.Run("should end the rows of the schema that a loop over a write transaction reads at their next row when the lease is lost", func(t *testing.T) {
		leaseLost(t, func(t *testing.T, ca *simstore.Client, openA, openB func() (*core.DB, *engine.Conn), _ *events) {
			a, c := openA()
			is.Equal(t, "", do(t, c, "create table t (a int primary key) strict, without rowid"))
			is.NotError(t, c.Begin(t.Context()))
			is.Equal(t, "", do(t, c, "create table u (a int primary key) strict, without rowid"))
			rows, err := c.Query(t.Context(), names)
			is.NotError(t, err)
			next, stop := iter.Pull2(rows.All())
			defer stop()
			row, err, ok := next()
			is.True(t, ok)
			is.NotError(t, err)
			is.Equal(t, "t", row[0].GetText())

			ca.CutOff(t.Context(), 5*time.Minute)
			b, cb := openB()
			is.Equal(t, "", do(t, cb, "drop table t"))
			time.Sleep(10 * time.Minute)
			is.NotError(t, b.Close(t.Context()))
			time.Sleep(time.Hour)

			_, err, ok = next()
			is.True(t, ok)
			isLeaseLost(t, err)
			_, _, ok = next()
			is.True(t, !ok)
			is.NotError(t, rows.Close())
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			is.NotError(t, a.Wait(ctx))
			is.NotError(t, c.Rollback(t.Context()))
			is.Equal(t, "rows", do(t, c, names))
		})
	})

	t.Run("should list the schema that another instance left, when an instance that lost its lease serves again on its cache", func(t *testing.T) {
		leaseLost(t, func(t *testing.T, ca *simstore.Client, openA, openB func() (*core.DB, *engine.Conn), _ *events) {
			rows := func(c *engine.Conn) []string {
				got, err := c.Query(t.Context(), names)
				is.NotError(t, err)
				var names []string
				for row, err := range got.All() {
					is.NotError(t, err)
					names = append(names, row[0].GetText())
				}
				return names
			}
			a, c := openA()
			for _, src := range []string{"create table t (a int primary key, b int unique) strict, without rowid", "create table u (a int primary key) strict, without rowid", "create index i on t (b)"} {
				is.Equal(t, "", do(t, c, src))
			}
			is.EqualSlice(t, []string{"i", "sqlite_autoindex_t_2", "t", "u"}, rows(c))

			ca.CutOff(t.Context(), 5*time.Minute)
			b, cb := openB()
			is.EqualSlice(t, []string{"i", "sqlite_autoindex_t_2", "t", "u"}, rows(cb))
			for _, src := range []string{"drop index i", "drop table u", "create table v (a int unique, b int primary key) strict, without rowid"} {
				is.Equal(t, "", do(t, cb, src))
			}
			_, err := c.Query(t.Context(), names)
			is.Error(t, core.ErrNoLease, err)
			time.Sleep(10 * time.Minute)
			is.NotError(t, b.Close(t.Context()))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			is.NotError(t, a.Wait(ctx))
			is.EqualSlice(t, []string{"sqlite_autoindex_t_2", "sqlite_autoindex_v_1", "t", "v"}, rows(c))
		})
	})
}

func TestEngine_schemaEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, src := range []string{"create table t (a int primary key, b int unique) strict, without rowid", "create table u (a int primary key) strict, without rowid", "create index i on t (b)"} {
		is.Equal(t, "", i.exec(src).err)
	}
	for _, test := range []struct {
		name, src string
		want      map[string]string
	}{
		{"should name the table and the access as for another table, and count every object of the schema for a lookup by the name", "select 1 from sqlite_master where type = 'table' and name = 't'",
			map[string]string{"statement.kind": "select", "statement.table": "sqlite_master", "statement.access": "primary_key", "statement.rows_read": "4", "statement.rows": "1", "outcome": "ok"}},
		{"should name a scan as for another table", "select name from sqlite_master order by name",
			map[string]string{"statement.table": "sqlite_master", "statement.access": "full_scan", "statement.rows_read": "4", "statement.rows": "4"}},
		{"should name the index of a type", "select name from sqlite_master where type = 'index' order by name",
			map[string]string{"statement.table": "sqlite_master", "statement.access": "index", "statement.index": "sqlite_master_type", "statement.rows_read": "4", "statement.rows": "2"}},
		{"should name the index of the name of the table in a join", "select m.name, i.name from sqlite_master m left join sqlite_master i on i.tbl_name = m.name order by m.name, i.name",
			map[string]string{"statement.join.table": "sqlite_master", "statement.join.access": "index", "statement.join.index": "sqlite_master_tbl_name", "statement.join.lookups": "4", "statement.join.unmatched": "2"}},
		{"should say that a pragma is not supported", "pragma table_list", map[string]string{"outcome": "not_supported"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			i.query(test.src)
			got, _ := h.last(t)
			for k, v := range test.want {
				is.Equal(t, v, got[k], k)
			}
		})
	}
}

func TestEngine_schemaRefusals(t *testing.T) {
	for _, test := range []struct{ src, want string }{
		{"pragma other.index_list(t)", "1/1: unknown database other"},
		{"create table sqlite_master (a int primary key) strict, without rowid", "1/1: object name reserved for internal use: sqlite_master"},
		{"create table SQLITE_x (a int primary key) strict, without rowid", "1/1: object name reserved for internal use: SQLITE_x"},
	} {
		t.Run(test.src, func(t *testing.T) {
			pin(t, nil, test.src, test.want)
		})
	}

	for _, test := range []struct {
		src, want string
	}{
		{src: "select * from sqlite_master", want: "* of sqlite_master (at offset 7)"},
		{src: "select m.* from sqlite_master m", want: "* of sqlite_master (at offset 7)"},
		{src: "select a, * from sqlite_master x join t on t.a = 1 join sqlite_master \"Y\" on x.name = y.name", want: "* of sqlite_master (at offset 10)"},
		{src: "select m.name, i.name from sqlite_master m left join pragma_index_list(m.name) i on i.origin <> 'pk' and (i.name = 'i' or i.name = 'sqlite_autoindex_t_2') where m.type = 'table'", want: "pragma_index_list (at offset 53)"},
		{src: "select * from sqlite_master x join sqlite_master y on x.name = y.name", want: "* of sqlite_master (at offset 7)"},
		{src: "select name, SQL from sqlite_master", want: "column sql of sqlite_master (at offset 13)"},
		{src: `select "sql" from sqlite_master`, want: "column sql of sqlite_master (at offset 7)"},
		{src: "select a from t where exists (select 1 from sqlite_master where sql = 2)", want: "column sql of sqlite_master (at offset 64)"},
		{src: "select m.name from t join sqlite_master m on sql = 2", want: "column sql of sqlite_master (at offset 45)"},
		{src: "select m.name, (select max(sql) from t) from sqlite_master m", want: "column sql of sqlite_master (at offset 27)"},
		{src: "select name from sqlite_master as m order by m.sql", want: "column sql of sqlite_master (at offset 45)"},
		{src: "select rootpage from sqlite_master", want: "column rootpage of sqlite_master (at offset 7)"},
		{src: "select sqlite_master.rowid from sqlite_master", want: "column rowid of sqlite_master (at offset 7)"},
		{src: "select name from sqlite_master order by _ROWID_", want: "column _rowid_ of sqlite_master (at offset 40)"},
		{src: "select sqlite_schema.name from sqlite_master", want: "sqlite_schema before a column beside sqlite_master (at offset 7)"},
		{src: "select name from sqlite_schema where type = 'table'", want: "sqlite_schema (at offset 17)"},
		{src: "select name from main.sqlite_master where type = 'table'", want: "schema name before sqlite_master (at offset 17)"},
		{src: `select name from "Main".SQLite_schema`, want: "schema name before sqlite_schema (at offset 17)"},
		{src: "select name from temp.sqlite_master", want: "schema name before sqlite_master (at offset 17)"},
		{src: "select name from sqlite_temp_master", want: "sqlite_temp_master (at offset 17)"},
		{src: "select name from sqlite_temp_schema", want: "sqlite_temp_schema (at offset 17)"},
		{src: "select seq from sqlite_sequence", want: "sqlite_sequence (at offset 16)"},
		{src: "pragma table_list", want: "PRAGMA table_list (at offset 0)"},
		{src: "select name from pragma_table_list", want: "pragma_table_list (at offset 17)"},
		{src: "PRAGMA main.index_list('t')", want: "PRAGMA index_list (at offset 0)"},
		{src: "select name from pragma_index_list(?)", want: "pragma_index_list (at offset 17)"},
		{src: `pragma table_info("it's")`, want: "PRAGMA table_info (at offset 0)"},
		{src: "pragma table_xinfo = nosuch", want: "PRAGMA table_xinfo (at offset 0)"},
		{src: "select name from t join pragma_table_info(?1)", want: "pragma_table_info (at offset 24)"},
		{src: "pragma index_info(i)", want: "PRAGMA index_info (at offset 0)"},
		{src: "select 1 from pragma_index_xinfo('nosuch')", want: "pragma_index_xinfo (at offset 14)"},
		{src: "select exists (select * from sqlite_master order by 4)", want: "* of sqlite_master (at offset 22)"},
		{src: "select *, length(name) from sqlite_master order by 6, 2", want: "* of sqlite_master (at offset 7)"},
		{src: "select exists (select *, * from sqlite_master)", want: "* of sqlite_master (at offset 22)"},
		{src: "select name, type from sqlite_master union all select type, name from sqlite_master as sqlite_schema order by sqlite_schema.name, 2", want: "name of a column in the ORDER BY of a compound that reads sqlite_master (at offset 110)"},
		{src: "select t.sql as v, m.name from t join sqlite_master m on m.name = 't' union all select 0, 'u' as sql order by sql", want: "name of a column in the ORDER BY of a compound that reads sqlite_master (at offset 110)"},
		{src: "select *, length(name) from sqlite_master union all select *, length(name) from sqlite_master order by 6, 2", want: "* of sqlite_master (at offset 7)"},
		{src: "select sqlite_schema.* from sqlite_master join t as sqlite_schema on sqlite_master.name = 't'", want: "sqlite_schema before a column beside sqlite_master (at offset 7)"},
		{src: "select name from sqlite_master m where exists (select 1 from u m where m.sql is not null)", want: "column sql of sqlite_master (at offset 71)"},
		{src: "select name from sqlite_master m where exists (select 1 from t m where m.sql = 2)", want: "column sql of sqlite_master (at offset 71)"},
		{src: "select name from sqlite_master where exists (select 1 from u as sqlite_schema where sqlite_schema.name = 't')", want: "sqlite_schema before a column beside sqlite_master (at offset 84)"},
		{src: "select name from sqlite_master where exists (select 1 from u as sqlite_master where sqlite_schema.name = 't')", want: "sqlite_schema before a column beside sqlite_master (at offset 84)"},
		{src: "select a from t sqlite_schema where exists (select 1 from sqlite_master where sqlite_schema.a = 1)", want: "sqlite_schema before a column beside sqlite_master (at offset 78)"},
		{src: "select sqlite_schema.name from sqlite_master join sqlite_master as sqlite_schema on sqlite_master.name = sqlite_schema.name", want: "sqlite_schema before a column beside sqlite_master (at offset 7)"},
		{src: "select sqlite_schema.a from sqlite_master m join sqlite_master on m.name = sqlite_master.name join t as sqlite_schema on sqlite_schema.a = 1", want: "sqlite_schema before a column beside sqlite_master (at offset 7)"},
		{src: "with sqlite_master as (select 'shadow' as name) select name from main.sqlite_master", want: "schema name before sqlite_master (at offset 65)"},
		{src: "with sqlite_master as (select 'shadow' as name) select name from sqlite_schema", want: "sqlite_schema (at offset 65)"},
		{src: "with sqlite_schema as (select 1 as a) select a from sqlite_schema", want: "reserved table name (at offset 52)"},
		{src: "with pragma_table_info as (select 1 as a) select a from pragma_table_info", want: "name of a virtual table of SQLite (at offset 56)"},
		{src: "pragma table_list(T)", want: "PRAGMA table_list (at offset 0)"},
		{src: "select name from pragma_table_list(?)", want: "pragma_table_list (at offset 17)"},
		{src: "pragma table_info(T)", want: "PRAGMA table_info (at offset 0)"},
		{src: "pragma index_list(T)", want: "PRAGMA index_list (at offset 0)"},
		{src: "pragma index_info(I)", want: "PRAGMA index_info (at offset 0)"},
		{src: "pragma temp.index_list(t)", want: "PRAGMA index_list (at offset 0)"},
		{src: "select name from pragma_index_list('t', 'temp')", want: "pragma_index_list (at offset 17)"},
		{src: "select name from pragma_index_list('t', 'main')", want: "pragma_index_list (at offset 17)"},
		{src: "select name from pragma_index_list('t', ?)", want: "table-valued function (at offset 17)"},
		{src: "select m.name, p.name from sqlite_master m join pragma_index_list(m.name) p where m.type = 'table' and p.origin <> 'pk'", want: "pragma_index_list (at offset 48)"},
		{src: "select name, (select count(*) from pragma_index_list(m.name) where origin <> 'pk') from sqlite_master m", want: "pragma_index_list (at offset 35)"},
		{src: "select i.name, x.name from sqlite_master i join pragma_index_list(i.name) x where i.type = 'table' and x.origin <> 'pk'", want: "pragma_index_list (at offset 48)"},
		{src: "select 1 from sqlite_master i join pragma_index_list(i.name)", want: "pragma_index_list (at offset 35)"},
		{src: "select name from temp.pragma_index_list('t')", want: "pragma_index_list (at offset 17)"},
		{src: "pragma foreign_key_list(t)", want: "PRAGMA foreign_key_list (at offset 0)"},
		{src: "pragma journal_mode", want: "PRAGMA (at offset 0)"},
		{src: "select 1 from pragma_journal_mode", want: "name of a virtual table of SQLite (at offset 14)"},
		{src: "explain pragma table_info(t)", want: "EXPLAIN (at offset 0)"},
		{src: "select name from [sqlite_master]", want: "name in brackets (at offset 17)"},
		{src: "select 1 from t where 't' in sqlite_master", want: "IN of a table (at offset 22)"},
		{src: "insert into sqlite_master values (1, 2, 3, 4, 5)", want: "reserved table name (at offset 12)"},
		{src: "insert into sqlite_schema (name) values ('x')", want: "reserved table name (at offset 12)"},
		{src: "update sqlite_master set name = 'x'", want: "reserved table name (at offset 7)"},
		{src: "delete from sqlite_master", want: "reserved table name (at offset 12)"},
		{src: "create index j on sqlite_master (name)", want: "reserved table name (at offset 18)"},
		{src: "drop table sqlite_master", want: "reserved table name (at offset 11)"},
		{src: "alter table sqlite_master add x int", want: "reserved table name (at offset 12)"},
	} {
		t.Run(test.src, func(t *testing.T) {
			_, err := stmt.Check(test.src)
			is.True(t, err != nil, "it is refused")
			is.Equal(t, "s4ql: not supported: "+test.want, err.Error())
		})
	}
}

func TestEngine_schemaColumns(t *testing.T) {
	t.Run("should give the names of a table's columns with a select of no row, as the message of PRAGMA table_info says", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (a int primary key, \"B c\" text not null default 'x', sql blob) strict, without rowid")
		want := d.o.run(t, "select name from pragma_table_info('t')")
		is.Equal(t, 3, len(want.rows))

		rows, err := d.i.c.Query(t.Context(), "SELECT * FROM t WHERE 1 = 0 order by a")
		is.NotError(t, err)
		var got []string
		for _, c := range rows.Columns() {
			got = append(got, fmt.Sprintf("%q", c.Name))
		}
		for _, err := range rows.All() {
			t.Fatalf("it gives a row, or the error %v", err)
		}
		is.NotError(t, rows.Close())
		is.EqualSlice(t, want.rows, got)

		is.Equal(t, "1/1: no such table: nosuch", d.i.query("SELECT * FROM nosuch WHERE 1 = 0").err)
	})
}

// sameSchema gives what differs from SQLite in sqlite_master of either instance of the pair after the
// statement src, or "". Its query reads forward, so it draws no direction, and moves none of the sequence.
func (p *pair) sameSchema(src string) string {
	p.t.Helper()
	want := p.o.run(p.t, allObjects)
	for n, i := range []*instance{p.i, p.other} {
		forced := i.e.ForcedPath()
		i.e.SetPath(engine.Path{Full: true, Forward: true})
		got := i.query(allObjects)
		i.e.SetPath(forced)
		if got.err != "" || want.err != "" || !slices.Equal(got.rows, slices.SortedFunc(slices.Values(want.rows), byName)) {
			return fmt.Sprintf("after %q, sqlite_master of the instance %v holds %v, and that of SQLite %v", src, n, got, want)
		}
	}
	if p.schemas {
		p.count("schema: listed after a statement that can change it")
	}
	return ""
}

// byName compares two rows of [allObjects] by the bytes of the name, each a row of quoted texts.
func byName(a, b string) int {
	name := func(row string) string {
		_, rest, _ := strings.Cut(row, ",")
		quoted, _ := strconv.QuotedPrefix(rest)
		name, _ := strconv.Unquote(quoted)
		return name
	}
	return strings.Compare(name(a), name(b))
}

// checkSchema runs the call c of the select s of a sequence of [stmttest.Schema] on both instances of the
// pair and compares each with SQLite, as [judgeSchema] says.
func (p *pair) checkSchema(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	return p.checkModel(c, "schema: ", "select", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeSchema(p.t, p.o, c, s, got, event, forced, count)
	})
}

// judgeSchema compares the answer got of the engine to the call c of the select s of a sequence of
// [stmttest.Schema], and the event of the statement, with SQLite on the database of o, as [judgeBody],
// [judgeDistinct], and [judgeJoin] do where their models hold s, for which sqlite_master is a table like any
// other, and else by the rows of the text, in order. An error of SQLite must have its
// offset too.
func judgeSchema(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	if got.err == "not supported" {
		return fail("the engine refuses it: %v", got.message)
	}
	args := oracleArgs(c.Args)
	if se := o.prepare(t, c.Src); se != nil {
		if want := sqliteAnswer(t, se); got.err != want.err || got.offset != se.Offset {
			return fail("the engine gives %v at the offset %v, and SQLite %v at %v", got, got.offset, want, se.Offset)
		}
		if count != nil {
			count("error of a name")
		}
		return ""
	}
	want := o.run(t, c.Src, args...)
	if want.err != "" || got.err != "" {
		return fail("the engine gives %v, and SQLite %v", got, want)
	}
	table := func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}
	rows := o.joinRows(t)
	judge, err := judgeJoin, error(nil)
	switch {
	case s.Body != nil:
		judge = judgeBody
		_, err = stmttest.PlanBody(s, args, table, nil, rows)
	case s.Distinct:
		judge = judgeDistinct
		_, err = stmttest.PlanDistinct(s, args, o.joinTables(t, s), nil, rows)
	case !s.HasTable():
		err = errors.New("it reads no table")
	default:
		_, err = stmttest.PlanJoin(o.named(t, s), args, o.joinTables(t, s), nil, rows)
	}
	switch {
	case err == nil && c.Query:
		if failure := judge(t, o, c, s, got, event, forced, count); failure != "" {
			return failure
		}
	case c.Query && got.String() != want.String():
		return fail("the engine gives %v, and SQLite %v", got, want)
	case c.Query && !slices.Equal(got.rows, want.rows):
		return fail("the engine gives the rows %q in order, and SQLite %q", got.rows, want.rows)
	case count != nil:
		count("select beyond the models")
		if c.Follows != "" {
			count("follows a refusal: " + c.Follows)
		}
	}
	if count != nil && stmttest.ReadsSchema(c.Src) {
		stmttest.CountSchema(c.Src, s, len(want.rows), count)
		countObjects(t, o, count)
	}
	return ""
}

// countObjects counts with count what sqlite_master of o holds as a statement reads it.
func countObjects(t testing.TB, o *oracle, count func(string)) {
	t.Helper()
	numbers := map[string][]string{}
	for _, row := range o.run(t, `select tbl_name, name from sqlite_schema where name like 'sqlite!_autoindex!_%' escape '!' order by rowid`).rows {
		table, name, _ := strings.Cut(row, ",")
		numbers[table] = append(numbers[table], strings.TrimSuffix(name[strings.LastIndex(name, "_")+1:], `"`))
	}
	for _, of := range numbers {
		count("automatic indexes of a table: " + strings.Join(of, ", "))
	}
}
