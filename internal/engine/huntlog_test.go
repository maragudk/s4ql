package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store/simstore"
)

// logCase is a series of writes whose tables must be the same in the instance that wrote them, in one
// that replays the log from empty, in one that catches up on the cache that it kept, and in SQLite.
type logCase struct {
	name  string
	limit int
	// atEnd is set for a case that is compared only after its last step, so that one instance and one
	// catch-up write it all.
	atEnd bool
	steps []huntStep
	// reads are queries that each of the instances answers as SQLite does, beside its tables. Before the
	// last step, one can fail in all of them for a table or a column that is not there yet, or be refused
	// for a join without an index.
	reads []string
}

// logSteps are statements without arguments, each of which is run on both.
func logSteps(srcs ...string) []huntStep {
	var steps []huntStep
	for _, src := range srcs {
		steps = append(steps, huntStep{src: src})
	}
	return steps
}

// logHunt is a duo whose instance has a second cache, which another instance keeps and catches up on.
type logHunt struct {
	*duo
	kept  string
	reads []string
}

// differ says how the live instance, one on the kept cache, one on an empty cache, and SQLite differ in
// their tables and in the answers of the reads, or how the files of the caches do, or gives "". The
// instance goes on afterwards on the kept cache, so that the caches take turns to be the writer's.
func (h *logHunt) differ(last bool) string {
	h.t.Helper()
	want, answers := h.o.state(h.t), []string{}
	for _, src := range h.reads {
		answers = append(answers, h.o.run(h.t, src).String())
	}
	holds := func(what string) string {
		if got := h.i.state(); got != want {
			return fmt.Sprintf("%v holds\n%v\nand SQLite\n%v", what, got, want)
		}
		for i, src := range h.reads {
			for seed := range 2 { // in several directions
				h.i.e.SetSeed(uint64(seed + 1))
				got := h.i.queryValues(src, nil)
				if got.err == "not supported" && !last {
					continue
				}
				if got.String() != answers[i] {
					return fmt.Sprintf("%v gives %v %q for %v, and SQLite %v", what, got, got.message, src, answers[i])
				}
			}
		}
		return ""
	}
	if s := holds("the live instance"); s != "" {
		return s
	}
	live := h.i.path
	h.i.close()
	file := cacheText(h.t, live)
	for _, what := range []string{"an instance from empty", "an instance on a kept cache"} {
		kept := what != "an instance from empty" && h.kept != ""
		if kept {
			h.i.path = h.kept
		}
		h.i.open(!kept, engine.Options{})
		if s := holds(what); s != "" {
			return s
		}
		path := h.i.path
		h.i.close()
		if got := cacheText(h.t, path); got != file {
			return fmt.Sprintf("the cache of %v holds\n%v\nand that of the live one\n%v", what, got, file)
		}
	}
	h.kept = live
	h.i.open(false, engine.Options{})
	return ""
}

// cacheText is all that the cache file at path holds: its own row with the position in the log, the
// schema in the order in which it was made, and the rows of every table, read from the table and from
// each of its indexes. It fails the test if SQLite finds the file damaged.
func cacheText(t *testing.T, path string) string {
	t.Helper()
	c, err := sqlite.OpenExistingVFS(path, "")
	is.NotError(t, err)
	defer func() { is.NotError(t, c.Close()) }()
	read := func(src string) []string {
		s, err := c.Prepare(src)
		is.NotError(t, err, src)
		defer func() { is.NotError(t, s.Finalize(), src) }()
		var rows []string
		for {
			more, err := s.Step()
			is.NotError(t, err, src)
			if !more {
				return rows
			}
			var row []string
			for i := range s.ColumnCount() {
				switch s.ColumnType(i) {
				case sqlite.TypeInteger:
					row = append(row, fmt.Sprint(s.ColumnInt64(i)))
				case sqlite.TypeFloat:
					row = append(row, realText(s.ColumnDouble(i)))
				case sqlite.TypeText:
					row = append(row, strconv.Quote(s.ColumnText(i)))
				case sqlite.TypeBlob:
					row = append(row, blobText(s.ColumnBlob(i)))
				default:
					row = append(row, "null")
				}
			}
			rows = append(rows, strings.Join(row, ","))
		}
	}
	is.EqualSlice(t, []string{`"ok"`}, read("pragma integrity_check"))
	var b strings.Builder
	fmt.Fprintln(&b, read("select * from s4ql_cache"))
	for _, name := range read("select name from sqlite_schema where type = 'table' and name not like 's4ql%' order by name") {
		table := stmttest.Quote(unquoted(t, name))
		literal := "'" + strings.ReplaceAll(unquoted(t, name), "'", "''") + "'"
		fmt.Fprintln(&b, name, read("select type, name, sql from sqlite_schema where tbl_name = "+literal+" order by rowid"))
		fmt.Fprintln(&b, read("select * from "+table+" not indexed"))
		var key []string
		for _, column := range read("select name from pragma_table_info(" + literal + ") where pk > 0 order by pk") {
			// The unary plus makes SQLite read the index that it is told to, and sort by the key.
			key = append(key, "+"+stmttest.Quote(unquoted(t, column)))
		}
		for _, index := range read("select name from sqlite_schema where type = 'index' and tbl_name = " + literal + " and sql is not null order by name") {
			fmt.Fprintln(&b, index, read("select * from "+table+" indexed by "+stmttest.Quote(unquoted(t, index))+" order by "+strings.Join(key, ", ")))
		}
	}
	return b.String()
}

// run the steps of the case, of which "tick" moves the clock of both, on a new logHunt that compares the four after every so many of the steps
// that commit, and after the last one, and say what differs first, or give "".
func (c logCase) run(t *testing.T, every int) string {
	t.Helper()
	h := &logHunt{duo: newDuo(t, c.limit), reads: c.reads}
	inTx, commits, now := false, 0, standing
	for i, s := range c.steps {
		switch s.src {
		case "begin", "commit", "rollback":
			inTx = s.src == "begin"
			do, both := h.i.c.Begin, oracleBegin(false)
			switch s.src {
			case "commit":
				do, both = h.i.c.Commit, oracleEnd(false, true)
			case "rollback":
				do, both = h.i.c.Rollback, oracleEnd(false, false)
			}
			is.NotError(t, do(t.Context()), s.src)
			for _, src := range both {
				is.Equal(t, "", h.o.run(t, src).err, src)
			}
		case "tick":
			now = now.Add(90 * time.Minute)
			h.i.clock.set(now)
			h.o.vfs.Set(now)
			continue
		default:
			if differs := h.hunt(s, inTx); differs != "" {
				return fmt.Sprintf("%v: %v", s.src, differs)
			}
		}
		if inTx {
			continue
		}
		if commits++; commits%every == 0 || i == len(c.steps)-1 {
			if differs := h.differ(i == len(c.steps)-1); differs != "" {
				return fmt.Sprintf("after %v: %v", s.src, differs)
			}
		}
	}
	return ""
}

func TestHuntLog(t *testing.T) {
	big := strings.Repeat("ab", 150_000)
	cases := []logCase{
		{name: "columns added to rows one after another, with an update between them, then a unique index over old and new, dropped and made again", steps: logSteps(
			"create table t (k int primary key, a text) strict, without rowid",
			"insert into t values (1, 'x'), (2, 'y'), (3, null)",
			"alter table t add column b int not null default 7",
			"update t set b = k where k > 1",
			"alter table t add column c text default ''",
			"update t set c = null where k = 2",
			"create unique index i on t (a, b desc, c)",
			"insert into t (k, a) values (4, 'x') on conflict (a, b, c) do update set k = k + 10 returning *",
			"drop index i",
			"insert into t (k, a) values (4, 'x')",
			"delete from t where k = 4",
			"create unique index i on t (c, a, b)",
			"insert into t (k, a) values (5, 'x')",
			"begin", "drop table t", "create table t (k int primary key, c text) strict, without rowid", "insert into t values (1, 'new')",
			"alter table t add column b int default 7", "create unique index i on t (b)", "commit",
			"insert into t (k, b) values (2, 8)",
		), reads: []string{"select b, c, count(*) from t group by b, c", "select * from t where b = 7", "select k from t where c = ''"}},
		{name: "an added default of every kind read by the key, an index, a scan, a join, a body, and a subquery, and written over", steps: logSteps(
			"create table t (a int, b text, n int, primary key (b, a)) strict, without rowid",
			"insert into t values (1, 'x', 5), (2, 'x', 5), (1, '', null), (9223372036854775807, 'z', 0)",
			"alter table t add column r real default 3.0",
			"alter table t add column z real not null default -0.0",
			"alter table t add column e text default ''",
			"alter table t add column q blob default x''",
			"alter table t add column g integer default -9223372036854775808",
			"alter table t add column m int default (1 + 2 * 3)",
			"alter table t add column u text default null",
			"create index i on t (r, e desc)", "create index j on t (g, q)", "create index l on t (z desc)",
			"update t set r = null, e = null, q = null, g = null where a = 1",
			"update t set r = 3.0, e = '', q = x'', g = -9223372036854775808 where a = 1 and b = ''",
			"delete from t where a = 2", "insert into t (a, b) values (2, 'x')",
			"insert into t (a, b, n) values (2, 'x', 6), (1, 'x', 8) on conflict (a, b) do update set n = excluded.n, r = excluded.r, e = excluded.e",
			"update t set b = 'moved' where a = 9223372036854775807",
		), reads: []string{
			"select * from t where b = 'x' and a = 2", "select * from t where r = 3.0", "select a, typeof(r), typeof(z), z from t where g = -9223372036854775808 and q = x''",
			"select x.a, y.e from t x join t y on y.r = x.r and y.e = x.e", "with w as (select r, count(*) as c from t group by r) select * from w",
			"select a from t where r in (select r from t where e = '')", "select max(g), min(r), count(q), count(distinct z) from t",
		}},
		{name: "a default of the clock, computed for the rows of each statement and never by a replay", steps: logSteps(
			"create table t (k int primary key, at int default (unixepoch())) strict, without rowid",
			"insert into t (k) values (1), (2)", "tick", "insert into t (k) values (3)",
			"alter table t add column on_day text default (current_timestamp)",
			"delete from t", "alter table t add column on_day text not null default (current_timestamp)", "tick",
			"insert into t (k) values (1), (2)", "tick", "update t set at = unixepoch() where k = 2", "tick",
			"insert into t (k) values (2), (4) on conflict (k) do update set on_day = current_timestamp, at = excluded.at",
			"begin", "insert into t (k) values (5)", "tick", "insert into t (k) values (6)", "update t set on_day = date() where k = 5", "commit",
		), reads: []string{"select k, at from t order by at, k"}},
		{name: "unique values that SQLite takes for equal or for different, by cast, by normal form, by sign of zero, and NULL", steps: logSteps(
			"create table t (k int primary key, r real unique, s text unique, b blob, unique (r, b)) strict, without rowid",
			"insert into t values (1, 1.0, 'é', null)", "insert into t values (2, cast('1' as real), 'x', null)",
			"insert into t values (2, 0.0, 'e\u0301', null)", "insert into t values (3, -0.0, 'y', null)",
			"insert into t values (3, null, null, x'00'), (4, null, null, x'00'), (5, null, null, x'')",
			"update t set r = -0.0 where k = 2", "update t set r = cast(9007199254740993 as real) where k = 3", "update t set r = 9007199254740992.0 where k = 4",
			"insert into t values (6, 1.0, null, null) on conflict (r) do update set b = cast(r as blob)",
			"update t set s = cast(b as text) where k = 5", "insert into t values (7, 5.0, cast(x'' as text), null)",
		), reads: []string{"select k from t where r = 0.0", "select k, r from t order by r, k", "select k from t where s = 'é'"}},
		{name: "unique values that rows exchange in one transaction, so that a replay takes rows out before it writes them", steps: logSteps(
			"create table t (a int, b text, u int unique, v text, w real, primary key (a, b), unique (v, w)) strict, without rowid",
			"create unique index x on t (w desc, u)",
			"insert into t values (1, 'p', 10, 'one', 1.0), (1, 'q', 20, 'two', 2.0), (2, 'p', 30, 'three', 3.0), (3, 'p', null, null, null)",
			"update t set u = case u when 10 then 20 when 20 then 10 else u end",
			"begin", "update t set u = -u", "update t set u = case u when -10 then 20 when -20 then 30 when -30 then 10 end", "commit",
			"begin", "delete from t where u = 20", "insert into t values (0, 'z', 20, 'one', 1.0)", "update t set u = null where a = 2", "update t set u = 10 where a = 3", "commit",
			"begin", "delete from t where a = 3", "insert into t values (9, '', 77, 'two', 2.5), (1, 'q', 10, 'x', 9.0) on conflict (a, b) do update set u = excluded.u, v = excluded.v", "commit",
			"begin", "alter table t add column n int default 4", "update t set v = 'aside'  where a = 0", "update t set v = 'one' , w = 1.0, n = 5 where a = 9", "update t set v = 'two', w = 2.5 where a = 0", "commit",
		), reads: []string{"select a, b from t where u = 20", "select * from t where v = 'two'", "select u from t where w > 1.0 order by w"}},
		{name: "an upsert onto the unique value of a row deleted before in the transaction, and one that fails in a later row", steps: logSteps(
			"create table t (k int primary key, u text unique, n int not null default 1) strict, without rowid",
			"insert into t (k, u) values (1, 'a'), (2, 'b'), (3, 'c')",
			"begin", "delete from t where u = 'a'", "insert into t (k, u) values (2, 'q') on conflict (k) do update set u = 'a', n = n + 1", "insert into t (k, u) values (1, 'b')",
			"insert into t (k, u) values (7, 'd'), (8, 'c')", "insert into t (k, u) values (7, 'd'), (3, 'e') on conflict (k) do update set u = 'a'", "commit",
			"insert into t (k, u) values (4, 'x'), (5, 'y'), (6, 'x')", "insert into t (k, u) values (4, 'y')",
			"begin", "insert into t (k, u) values (9, 'z'), (10, 'z')", "delete from t where k = 4", "rollback", "delete from t where k = 4",
		), reads: []string{"select * from t where u = 'a'"}},
		{name: "a key of every type, whose rows move onto the keys of others", steps: logSteps(
			"create table t (i int, r real, s text, b blob, v int unique, primary key (r, b, i, s)) strict, without rowid",
			"insert into t values (1, 1.0, 'a', x'00', 1), (1, 1.0, 'b', x'00', 2), (1, 1.5, 'a', x'00', 3), (2, 0.0, '', x'', 4)",
			"update t set s = 'a' where s = 'b'", "update t set s = 'b' where s = 'a' and r = 1.5", "update t set r = -0.0 where i = 2",
			"begin", "delete from t where s = 'a'", "update t set s = 'a', v = 1", "commit",
			"begin", "delete from t where v = 2", "update t set s = 'b' where v = 3", "update t set r = 1.0 where v = 3", "insert into t values (1, 1.5, 'b', x'00', 2)", "commit",
			"insert into t values (2, 0.0, '', x'', 9) on conflict (s, i, b, r) do update set v = excluded.v", "update t set i = 3 where i = 2",
			"alter table t add column n text default 'n'", "update t set b = x'ff', n = null where i = 3",
		), reads: []string{"select * from t where r = 1.0 and b = x'00'", "select * from t where r = 0.0 and b = x'ff' and i = 3 and s = ''"}},
		{name: "errors in a transaction, one rolled back, one that changes nothing, and one that undoes itself", steps: logSteps(
			"create table t (k int primary key, u int unique) strict, without rowid", "insert into t values (1, 1), (2, 2)",
			"begin", "insert into t values (3, 3), (4, 1)", "insert into t values (3, 3)", "update t set u = 3 where k = 1", "alter table t add column k int",
			"alter table t add column n int not null", "alter table t add column n int default 6", "create unique index i on t (n)", "delete from t where k = 2", "commit",
			"begin", "commit", "begin", "alter table t add column z int default 1", "drop table t", "rollback",
			"begin", "insert into t (k, u) values (8, 8)", "update t set u = 9 where k = 8", "delete from t where k = 8", "commit",
			"begin", "create table x (k int primary key) strict, without rowid", "insert into x values (1)", "drop table x", "commit",
			"begin", "update t set n = 0 where k = 1", "update t set n = 6 where k = 1", "commit", "create unique index j on t (n)",
			"begin", "drop index i", "create index i on t (k, n)", "commit", "delete from t", "alter table t add column e int not null default (abs(-3))", "insert into t (k) values (1)",
		), reads: []string{"select * from t where n = 6"}},
		{name: "several columns added in one transaction, among changes of the rows, and on a table that it emptied", steps: append(logSteps(
			"create table t (k int primary key, a text) strict, without rowid", "insert into t values (1, 'x'), (2, 'y')",
			"begin", "update t set a = 'z' where k = 1", "alter table t add column b int default 5", "insert into t (k) values (3)", "alter table t add column c text default 'c'",
			"update t set b = 6 where k = 2", "alter table t add column d int default 5", "commit",
			"begin", "delete from t where k < 3", "alter table t add column e blob default x'00'", "alter table t add column f int default 9", "insert into t (k, d) values (1, 0)", "commit",
			"begin", "delete from t"),
			huntStep{src: "alter table t add column g int not null default (length('abc'))", refused: "the column g, which only a table without rows takes, on the table t, whose rows the transaction deleted"},
			huntStep{src: "alter table t add column g int not null default 3"},
			huntStep{src: "insert into t (k) values (1), (5)"},
			huntStep{src: "commit"},
		), reads: []string{"select b, d, c, a from t where f = 9"}},
		{name: "rows and a schema at a small limit of length", limit: 1000, steps: logSteps(
			"create table t (k int primary key, s text unique, b blob) strict, without rowid", "create unique index i on t (b, s)",
			"insert into t values (1, '"+strings.Repeat("a", 400)+"', x'"+strings.Repeat("0a", 60)+"'), (2, '"+strings.Repeat("b", 400)+"', x'"+strings.Repeat("0b", 60)+"')",
			"begin", "update t set s = 'x' || s", "update t set s = case k when 1 then replace('"+strings.Repeat("c", 400)+"', 'c', 'b') else replace('"+strings.Repeat("c", 400)+"', 'c', 'a') end", "commit",
			"alter table t add column n text default '"+strings.Repeat("d", 60)+"'", "update t set n = n || n || n", "update t set k = -k",
		), reads: []string{"select k, length(n), length(s) from t where b is not null"}},
		{name: "rows so large that the write-ahead log of the cache is moved into its file between the steps", atEnd: true, steps: logSteps(
			"create table t (k int primary key, s text, u int unique) strict, without rowid",
			"insert into t values (1, '"+big+"', 1), (2, '"+big+"', 2), (3, '"+big+"', 3)",
			"insert into t values (4, '"+big+"', 4), (5, '"+big+"', 5), (6, '"+big+"', 6), (7, '"+big+"', 7), (8, '"+big+"', 8)", "alter table t add column n int default 3",
			"begin", "update t set u = -u, s = s || 'x' where k > 2", "update t set u = 11 + u where k > 2", "commit", "create unique index i on t (n, u desc)", "delete from t where k < 5", "alter table t add column m text default 'm'", "update t set n = null",
		), reads: []string{"select k, length(s), n from t"}},
	}
	for _, c := range cases {
		for _, every := range []int{1, 3, 1000} {
			if c.atEnd && every < 1000 {
				continue
			}
			t.Run(fmt.Sprintf("%v, compared after every %v", c.name, every), func(t *testing.T) {
				is.Equal(t, "", c.run(t, every))
			})
		}
	}
}

// changesText of a commit: each change on a line, with the values of its rows.
func changesText(t *testing.T, c logCommit) string {
	t.Helper()
	row := func(vs []*s4qlpb.Value) string {
		var texts []string
		for _, v := range vs {
			texts = append(texts, valueText(t, v))
		}
		return "(" + strings.Join(texts, ",") + ")"
	}
	var lines []string
	for _, ch := range c.changes {
		switch {
		case ch.HasCreateTable():
			lines = append(lines, "create "+ch.GetCreateTable().GetTable())
		case ch.HasDropTable():
			lines = append(lines, "drop "+ch.GetDropTable().GetTable())
		case ch.HasAddColumn():
			lines = append(lines, "add "+ch.GetAddColumn().GetTable()+"."+ch.GetAddColumn().GetColumn().GetName())
		case ch.HasCreateIndex():
			lines = append(lines, "index "+ch.GetCreateIndex().GetIndex())
		case ch.HasDropIndex():
			lines = append(lines, "drop index "+ch.GetDropIndex().GetIndex())
		case ch.HasDeleteRows():
			line := "delete " + ch.GetDeleteRows().GetTable()
			for _, k := range ch.GetDeleteRows().GetPrimaryKeys() {
				line += " " + row(k.GetValues())
			}
			lines = append(lines, line)
		case ch.HasUpsertRows():
			line := "upsert " + ch.GetUpsertRows().GetTable()
			for _, r := range ch.GetUpsertRows().GetRows() {
				line += " " + row(r.GetValues())
			}
			lines = append(lines, line)
		default:
			t.Fatalf("a change of another kind: %v", ch)
		}
	}
	return strings.Join(lines, "; ")
}

func TestHuntLog_contents(t *testing.T) {
	t.Run("should commit exactly the changes that survive a transaction", func(t *testing.T) {
		tests := []struct {
			name  string
			steps []string
			// want is the commit that the transaction of the steps makes, or "" for none.
			want string
		}{
			{"an error in a later row leaves nothing of its statement", []string{"insert into t values (3, 30, 'c'), (4, 10, 'd')", "insert into t values (5, 50, 'e')"}, `upsert t (5,50,"e")`},
			{"a row inserted and deleted", []string{"insert into t values (3, 30, 'c')", "delete from t where k = 3"}, ""},
			{"a row deleted and inserted again as another", []string{"delete from t where k = 1", "insert into t values (1, 11, null)"}, "upsert t (1,11,null)"},
			{"a key that moves away and back", []string{"update t set k = 9 where k = 1", "update t set k = 1 where k = 9"}, `upsert t (1,10,"a")`},
			{"a key that moves", []string{"update t set k = 9 where k = 1"}, `delete t (1); upsert t (9,10,"a")`},
			{"a table made and dropped", []string{"create table x (k int primary key) strict, without rowid", "insert into x values (1)", "create index xi on x (k)", "drop table x"}, ""},
			{"an index made and dropped", []string{"create unique index i on t (s)", "drop index i"}, ""},
			{"columns added, one refused", []string{"alter table t add column a int default 1", "alter table t add column a int", "update t set s = 'z' where k = 2", "alter table t add column b text"}, `add t.a; add t.b; upsert t (2,20,"z",1,null)`},
			{"a table dropped and made again", []string{"alter table t add column a int", "drop table t", "create table t (k int primary key) strict, without rowid", "insert into t values (1), (2)", "delete from t where k = 1"}, "drop t; create t; upsert t (2)"},
			{"no statement", nil, ""},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				d := newDuo(t, 0, "create table t (k int primary key, u int unique, s text) strict, without rowid", "insert into t values (1, 10, 'a'), (2, 20, 'b')")
				before := len(readLog(d.i.store))
				is.NotError(t, d.i.c.Begin(t.Context()))
				is.Equal(t, "", d.o.run(t, "begin").err)
				for _, src := range test.steps {
					d.run(src)
				}
				is.NotError(t, d.i.c.Commit(t.Context()))
				is.Equal(t, "", d.o.run(t, "commit").err)
				var got []string
				for _, c := range readLog(d.i.store)[before:] {
					got = append(got, changesText(t, c))
				}
				is.Equal(t, test.want, strings.Join(got, " | "))
				d.same()
				d.i.restart(true, engine.Options{})
				d.same()
			})
		}
	})

	t.Run("should leave nothing of a commit that the store refuses as too large, and go on", func(t *testing.T) {
		d := newDuo(t, 0)
		d.i.close()
		d.i.store = simstore.New(d.i.host, simstore.Options{MaxSize: 4000})
		d.i.open(true, engine.Options{})
		h := &logHunt{duo: d, reads: []string{"select * from t where u = 1"}}
		d.run("create table t (k int primary key, u int unique, s text) strict, without rowid").ok()
		d.run("insert into t values (1, 1, 'a'), (2, 2, 'b')").ok()
		for size := 1500; size <= 2100; size += 10 {
			is.NotError(t, d.i.c.Begin(t.Context()))
			var errs []error
			// Three statements beside the large row: a swap in the unique column, and a delete.
			srcs := []string{"update t set u = -u", "update t set u = 3 + u", fmt.Sprintf("insert into t values (%v, %v, '%v')", size, size, strings.Repeat("x", size)), fmt.Sprintf("delete from t where k = %v", size-10)}
			for _, src := range srcs {
				is.Equal(t, "", d.i.execValues(src, nil).err, src)
			}
			if err := d.i.c.Commit(t.Context()); err != nil {
				is.Error(t, engine.ErrTooLarge, err)
				errs = append(errs, err)
			} else {
				for _, src := range srcs {
					is.Equal(t, "", d.o.run(t, src).err, src)
				}
				d.o.setChanges(t, d.i.changes)
			}
			is.Equal(t, d.o.state(t), d.i.state(), fmt.Sprint(size, errs))
		}
		is.Equal(t, "", h.differ(true))
		commits := len(readLog(d.i.store)) - 2
		is.True(t, commits > 20 && commits < 60, fmt.Sprintf("%v of the 61 commits fit", commits))
	})
}

func TestHuntLog_faults(t *testing.T) {
	t.Run("should stop or be right when any one write, sync, or truncation of the cache fails, or all from it on, while it catches up on schema changes and exchanged unique values", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, u int unique, s text) strict, without rowid", "insert into t values (1, 10, 'a'), (2, 20, 'b'), (3, 30, 'c')")
		// The cache stays here, and catches up on the rest.
		d.i.close()
		kept := d.i.path
		d.i.open(true, engine.Options{})
		run := func(srcs ...string) {
			is.NotError(t, d.i.c.Begin(t.Context()))
			is.Equal(t, "", d.o.run(t, "begin").err)
			for _, src := range srcs {
				d.run(src).ok()
			}
			is.NotError(t, d.i.c.Commit(t.Context()))
			is.Equal(t, "", d.o.run(t, "commit").err)
		}
		run("alter table t add column a int not null default 7", "update t set a = k where k = 2", "alter table t add column b text default ''")
		run("update t set u = -u", "update t set u = 40 + u")
		run("create unique index i on t (b, a, u)", "delete from t where k = 1", "insert into t (k, u) values (4, 30)")
		run("drop index i", "alter table t add column c real default 1.0", "create unique index i on t (u desc, c)")
		want := d.o.state(t)
		d.i.close()
		live := cacheText(t, d.i.path)

		stopped, right := 0, 0
		for _, times := range []int{1, 0} {
			for after := 0; ; after++ {
				d.i.caches++
				d.i.path = filepath.Join(d.i.dir, fmt.Sprint("cache", d.i.caches, ".db"))
				content, err := os.ReadFile(kept)
				is.NotError(t, err)
				is.NotError(t, os.WriteFile(d.i.path, content, 0o600))

				vfs, err := faultvfs.New()
				is.NotError(t, err)
				vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write | faultvfs.Sync | faultvfs.Truncate, Files: faultvfs.AnyFile, After: after, Times: times})
				db, err := core.Open(t.Context(), d.i.host, d.i.store.Client(fmt.Sprint("client-", d.i.host.Uint64()), nil), d.i.path, "db", core.Options{BusyTimeout: time.Minute, Lease: time.Hour, VFS: vfs.Name()})
				if err == nil {
					if err = db.Wait(t.Context()); err == nil {
						c := engine.New(db, d.i.clocked(d.i.host), engine.Options{}).Conn()
						rows, err := c.Query(t.Context(), "select k, u, s, a, b, c from t")
						if err == nil {
							a := d.o.run(t, "select k, u, s, a, b, c from t")
							var got []string
							for row, rowErr := range rows.All() {
								if err = rowErr; err != nil {
									break
								}
								var vs []string
								for _, v := range row {
									vs = append(vs, valueText(t, v))
								}
								got = append(got, strings.Join(vs, ","))
							}
							if err == nil {
								slices.Sort(got)
								slices.Sort(a.rows)
								is.EqualSlice(t, a.rows, got, fmt.Sprintf("a read after the failure %v", after))
							}
						}
						_ = c.Close(t.Context())
						right++
					} else {
						stopped++
					}
					_ = db.Close(t.Context())
				} else {
					stopped++
				}
				failures := vfs.Failures()
				is.NotError(t, vfs.Close())

				d.i.open(false, engine.Options{})
				is.Equal(t, want, d.i.state(), fmt.Sprintf("a restart after the failure %v", after))
				d.i.close()
				is.Equal(t, live, cacheText(t, d.i.path), fmt.Sprintf("the cache of a restart after the failure %v", after))
				if failures == 0 {
					is.True(t, after > 20, fmt.Sprintf("the catch-up wrote only %v times", after))
					break
				}
			}
		}
		is.True(t, stopped > 20, fmt.Sprintf("the instance stopped %v times and was right %v times", stopped, right))
		t.Logf("stopped %v times, right %v times", stopped, right)
		d.i.path = kept
		d.i.open(false, engine.Options{})
		is.Equal(t, want, d.i.state())
	})
}
