package engine_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestEngine_texts(t *testing.T) {
	const table = "create table t1 (v1 int primary key, v2 int) strict, without rowid"

	t.Run("should read a text once, and run it with the arguments of each run", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		read := i.e.TextsRead()
		for n := range int64(3) {
			is.Equal(t, "", i.exec("insert into t1 (v1, v2) values (?, ?)", n, 10*n).err)
			is.Equal(t, fmt.Sprint([]string{fmt.Sprint(10 * n)}), fmt.Sprint(i.query("select v2 from t1 where v1 = ?", n).rows))
			_, err := i.execAll("update t1 set v2 = v2 + ? where v1 = ?", 1, n)
			is.NotError(t, err)
			is.Equal(t, fmt.Sprint([]string{fmt.Sprint(10*n + 1)}), fmt.Sprint(i.query("select v2 from t1 where v1 = ?", n).rows))
		}
		is.Equal(t, 3, i.e.TextsRead()-read)
	})

	t.Run("should run a text that it keeps on the schema of each run", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		const sql = "select * from t1 where v2 = 10 order by 1"
		for _, test := range []struct{ change, expected string }{
			{table, "[]"},
			{"insert into t1 (v1, v2) values (1, 10)", "[1,10]"},
			{"create index i1 on t1 (v2)", "[1,10]"},
			{"alter table t1 add column v3 text not null default 'a'", "[1,10,a]"},
			{"drop index i1", "[1,10,a]"},
			{"alter table t1 rename column v1 to v4", "[1,10,a]"},
			{"alter table t1 drop column v3", "[1,10]"},
			{"alter table t1 rename column v2 to v5", "no such column: v2"},
			{"drop table t1", "no such table: t1"},
			{"create table t1 (v2 int primary key) strict, without rowid", "[]"},
			{"insert into t1 (v2) values (10)", "[10]"},
		} {
			// The change comes from another connection.
			c := i.e.Conn()
			_, err := c.Exec(t.Context(), test.change)
			is.NotError(t, err, test.change)
			is.NotError(t, c.Close(t.Context()))
			a := i.query(sql)
			if a.err != "" {
				is.True(t, strings.Contains(a.err, test.expected), a.err)
				continue
			}
			is.Equal(t, test.expected, strings.ReplaceAll(fmt.Sprint(a.rows), `"`, ""), test.change)
		}
	})

	t.Run("should give the errors of a text as before when another way to run it keeps the text", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		const sql = "insert into t1 (v1) values (?)"
		is.Equal(t, "", i.exec(sql, 1).err)
		for range 2 {
			is.True(t, i.exec(sql).err != "")
			is.True(t, i.exec(sql, 1, 2).err != "")
			_, err := i.execAll(sql)
			is.Error(t, engine.ErrArguments, err)
		}
	})

	t.Run("should keep a bounded number of texts, those that ran last, and none that is long or changes the schema", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		kept, bytes := i.e.TextsKept()
		is.Equal(t, 0, kept)
		is.Equal(t, 0, bytes)
		first := "select v1 from t1 order by v1"
		for n := range engine.MaxTexts + 10 {
			is.Equal(t, "", i.query(fmt.Sprint("select v2 from t1 where v1 = ", n)).err)
			is.Equal(t, "", i.query(first).err)
		}
		kept, _ = i.e.TextsKept()
		is.Equal(t, engine.MaxTexts, kept)
		read := i.e.TextsRead()
		is.Equal(t, "", i.query(first).err)
		is.Equal(t, read, i.e.TextsRead())
		is.Equal(t, "", i.query("select v2 from t1 where v1 = 0").err)
		is.Equal(t, read+1, i.e.TextsRead())

		long := func(n, size int) string {
			return fmt.Sprint("select v2 from t1 where v1 = ", n, strings.Repeat(" ", size))
		}
		is.Equal(t, "", i.query(long(1, engine.MaxText)).err)
		again, _ := i.e.TextsKept()
		is.Equal(t, kept, again)
		for n := range 100 {
			is.Equal(t, "", i.query(long(n, engine.MaxText-50)).err)
			_, bytes = i.e.TextsKept()
			is.True(t, bytes <= engine.MaxTextsBytes, fmt.Sprint(bytes))
		}
	})

	t.Run("should keep plans of a bounded number of bytes, also of texts whose plans are far longer than they are", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		chain := func(n, length int) string {
			var b strings.Builder
			fmt.Fprintf(&b, "with c0 as (select v1 from t1 where v1 = %v)", n)
			for c := range length {
				fmt.Fprintf(&b, ", c%v as (select a.v1 from c%v as a join c%v as b on a.v1 = b.v1)", c+1, c, c)
			}
			fmt.Fprintf(&b, " select v1 from c%v order by v1", length)
			return b.String()
		}
		for _, test := range []struct {
			name string
			text func(n int) string
			// kept is whether the engine keeps any.
			kept bool
		}{
			{"a chain of CTEs that each read the last one twice", func(n int) string { return chain(n, 8) }, false},
			{"a shorter chain", func(n int) string { return chain(n, 4) }, true},
			{"many conditions", func(n int) string {
				return fmt.Sprint("select v1 from t1 where v1 = ", n, strings.Repeat(" or v2 = 1", 40), " order by v1")
			}, true},
			{"a parameter of a large number", func(n int) string { return fmt.Sprint("select v2 from t1 where v1 = ?", 32766-n, " order by v1") }, false},
		} {
			i.e.ForgetTexts()
			for n := range 60 {
				// One of these has no argument for its parameter, and fails after their text was read.
				i.query(test.text(n))
				_, _ = i.execAll(test.text(n))
			}
			kept, bytes := i.e.TextsKept()
			is.Equal(t, test.kept, kept > 0, test.name)
			size := i.e.TextsSize()
			is.True(t, bytes <= engine.MaxTextsBytes && size <= engine.MaxTextsBytes, fmt.Sprintf("%v: %v bytes, counted as %v", test.name, size, bytes))
		}
	})

	t.Run("should keep a text, and the name of a table, without the longer text that they are a part of", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		held := func() int64 {
			runtime.GC()
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		const texts, length = 8, 1 << 20
		before := held()
		for n := range texts {
			for _, sql := range []string{"select v2 from t1 where v1 = ", "delete from t1 where v1 = ", "select v2 from t2 where v1 = "} {
				long := fmt.Sprint(sql, n, strings.Repeat(" ", length))
				short := long[:len(long)-length]
				i.query(short)
				_, _ = i.execAll(short)
				// One that is too long to keep.
				i.query(long)
			}
		}
		more := held() - before
		// The last text can still be there.
		is.True(t, more < texts*length/2, fmt.Sprintf("%v bytes", more))
		runtime.KeepAlive(i)
	})

	t.Run("should give each of several connections its own answer to a text that they run at the same time, also for the race detector", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec(table).err)
		is.Equal(t, "", i.exec("insert into t1 (v1, v2) values (1, 10), (2, 10), (3, 20), (4, 20), (5, 30)").err)
		texts := []string{
			"select v2 from t1 where v1 = ?1",
			"select t1.v2 from t1 join t1 as t2 on t1.v1 = t2.v1 where t2.v1 = ?1 order by t1.v1",
			"select v2 from t1 where v1 = ?1 group by v2 having count(*) = 1 order by sum(v1)",
			"select distinct v2 from t1 where v1 in (select v1 from t1 where v1 = ?1) order by 1",
			"select v2 from t1 where v1 = ?1 union all select v2 from t1 where v1 = ?1 + 5 order by 1",
			"with t2 as (select v1, v2, row_number() over (order by v1) as v3 from t1) select v2 from t2 where v3 = ?1 order by 1",
		}
		var wg sync.WaitGroup
		for g := range 8 {
			c := i.e.Conn()
			wg.Go(func() {
				defer func() {
					if err := c.Close(t.Context()); err != nil {
						t.Error(err)
					}
				}()
				for n := range 60 {
					src, v1 := texts[n%len(texts)], int64((g+n)%5+1)
					rows, err := c.Query(t.Context(), src, s4qlpb.Value_builder{Integer: new(v1)}.Build())
					if err != nil {
						t.Errorf("%v: %v", src, err)
						return
					}
					var got []int64
					for row, err := range rows.All() {
						if err != nil {
							t.Errorf("%v: %v", src, err)
							return
						}
						got = append(got, row[0].GetInteger())
					}
					if expected := (v1 + 1) / 2 * 10; len(got) != 1 || got[0] != expected {
						t.Errorf("%v of %v: got %v, expected %v", src, v1, got, expected)
					}
				}
			})
		}
		wg.Wait()
	})
}

// TestEngine_keptState runs a few texts over and over, on several connections and in an order that a seed gives,
// between changes of the schema, transactions that are rolled back, statements that fail, and statements that
// end early, and compares each answer with SQLite's, which prepares every text again. So nearly every
// statement runs on what an earlier one left: the plan of its text, the statements and the tables of its
// connection, and the temporary tables of the writer.
//
// It also reads the text of every select anew, with a comment that no other has, right after it, and compares the two answers: what a text
// keeps must not show, also where the engine refuses a select that SQLite runs.
func TestEngine_keptState(t *testing.T) {
	reached := map[string]int{}
	for seed := range uint64(40) {
		if violation := runKeptState(t, seed, engine.Options{}, reached); violation != "" {
			t.Fatalf("seed %v: %v", seed, violation)
		}
	}
	t.Log(reached)
	for _, what := range []string{"read rows", "read refused", "read ended early", "commit", "rollback", "schema", "schema that fails", "schema in a transaction",
		"schema in a transaction that fails", "write", "write that fails", "write in a transaction", "write in a transaction that fails"} {
		is.True(t, reached[what] >= 20, fmt.Sprint(what, ": ", reached[what]))
	}
}

// runKeptState runs one seed of [TestEngine_keptState] with the options, counts in reached what it reached, and gives the
// first answer that is wrong, or an empty text.
func runKeptState(t *testing.T, seed uint64, options engine.Options, reached map[string]int) (violation string) {
	t.Helper()
	const steps = 150
	// Each changes the schema that the others can leave, or fails.
	schema := []string{
		"create table t1 (v1 int primary key, v2 int, v3 int) strict, without rowid",
		"create table t1 (v3 int, v2 int not null, v1 int, primary key (v1, v2)) strict, without rowid",
		"create table t1 (v2 int primary key, v1 int unique) strict, without rowid",
		"drop table t1",
		"create index i1 on t1 (v2)",
		"create index i1 on t1 (v2 desc, v1)",
		"create unique index i1 on t1 (v3, v1)",
		"create unique index i1 on t1 (v2)",
		"drop index i1",
		// Again, since an order of v2, and a conflict on it, hold on to the index above.
		"create unique index i1 on t1 (v2)",
		"drop index i1",
		"alter table t1 add column v3 int",
		"alter table t1 add column v4 text not null default 'a'",
		"alter table t1 drop column v4",
		"alter table t1 rename column v3 to v4",
		"alter table t1 rename column v1 to v3",
		"alter table t1 rename to t2",
		"alter table t2 rename to t1",
	}
	// Each takes two integers.
	writes := []string{
		"insert into t1 (v1, v2) values (?1, ?2)",
		"insert into t1 (v1, v2) values (?1, ?2), (?1 + 3, ?2 + 1), (?1 + ?2, ?2)",
		"insert into t1 (v1, v2) values (?1, ?2) on conflict (v2) do nothing",
		"insert into t1 (v1, v2) select v1 + 10 * ?1, v2 + ?2 from t1 where v1 < 10",
		"update t1 set v2 = v2 + ?1 where v1 >= ?2",
		"update t1 set v1 = v1 + ?1 where v2 > ?2",
		"update t1 set v2 = (select max(v1) from t1) where v1 = ?1 or v1 = ?2",
		"delete from t1 where v2 = ?1 or v1 = ?2",
		"delete from t1 where v1 in (select v2 from t1 where v2 > ?1 + ?2)",
	}
	reads := []string{
		"select * from t1 where v1 >= ?1 and v2 <> ?2 order by v2, v1",
		"select * from t1 where v2 = ?1 or v2 = ?2 order by v2, v1",
		"select v1, v2 + ?1 from t1 where v2 >= ?2 order by v2, v1",
		"select v2, count(*), sum(v1 + ?1) from t1 where v1 <> ?2 group by v2 order by v2",
		"select a.v1, b.v2 from t1 as a join t1 as b on a.v2 = b.v1 where a.v1 > ?1 or b.v2 < ?2 order by a.v2, 1, 2",
		"select distinct v2 from t1 where v1 >= ?1 and v1 <= ?2 order by v2",
		"select v1 from t1 where v3 = ?1 union select v2 from t1 where v2 = ?2 order by 1",
		"select v1, row_number() over (order by v2, v1) from t1 where v1 > ?1 - ?2 order by v2, 1",
		// The order of each is total by a unique index alone, or by a key of v2.
		"select v1, v2 from t1 where v1 >= ?1 - ?2 order by v2",
		"select v2 + ?1 from t1 where v2 is not null order by v2 desc limit ?2",
	}
	i := newInstanceBuffered(t, options, 0, seed+1)
	i.asWritten, i.planted = true, options != engine.Options{}
	// inside is SQLite with the statements of the transaction that is open, and outside without them.
	inside, outside := newOracle(t), newOracle(t)
	conns := []*engine.Conn{i.c, i.e.Conn(), i.e.Conn()}
	defer func() {
		i.c = conns[0]
		for _, c := range conns[1:] {
			is.NotError(t, c.Close(t.Context()))
		}
		i.end()
		inside.close()
		outside.close()
	}()
	// In is the connection of the write transaction that is open, or nil, and ran its statements that succeeded.
	var in *engine.Conn
	type call struct {
		src  string
		args []any
	}
	var ran []call
	var log []string
	r := rand.New(rand.NewPCG(seed, 1))
	end := func(how string) {
		err := in.Rollback
		if how == "commit" {
			err = in.Commit
		}
		is.NotError(t, err(t.Context()))
		is.Equal(t, "", inside.run(t, how).err)
		// After an ALTER TABLE that failed and a rollback, SQLite prepares statements on the schema of the
		// transaction until one that it steps reads the version of the schema in the file.
		is.Equal(t, "", inside.run(t, "select count(*) from sqlite_schema").err)
		if how == "commit" {
			for _, c := range ran {
				is.Equal(t, "", outside.run(t, c.src, c.args...).err)
			}
		}
		in, ran = nil, nil
		reached[how]++
	}
	for step := range steps {
		c := conns[r.IntN(len(conns))]
		args := []int64{r.Int64N(9), r.Int64N(9)}
		values := []any{args[0], args[1]}
		o := outside
		if c == in {
			o = inside
		}
		kind := r.IntN(20)
		if in != nil && c != in && kind >= 10 {
			// The place of the writer is taken.
			kind = 0
		}
		i.c = c
		// The limits of what a statement holds in memory change between two runs of a text.
		i.e.SetSortBuffer(engine.SortBufferOf(r.Uint64()))
		i.e.SetReturningMemory(engine.ReturningMemoryOf(r.Uint64()))
		var src string
		switch {
		case kind < 8:
			src = reads[r.IntN(len(reads))]
			log = append(log, fmt.Sprint(src, args))
			got, anew := i.query(src, args...), i.query(fmt.Sprint(src, " -- ", step), args...)
			if got.String() != anew.String() || got.message != anew.message {
				return fmt.Sprintf("%v gives %v (%v), and its text read anew %v (%v), after:\n%v", src, got, got.message, anew, anew.message, strings.Join(log, "\n"))
			}
			if got.err == "not supported" {
				reached["read refused"]++
				continue
			}
			if expected := o.run(t, src, values...); got.String() != expected.String() {
				return fmt.Sprintf("%v gives %v (%v), and SQLite %v, after:\n%v", src, got, got.message, expected, strings.Join(log, "\n"))
			}
			if got.err == "" && len(got.rows) > 0 {
				reached["read rows"]++
			}
			continue
		case kind < 10:
			// The rows end after the first, by a break, by a close from the loop, or by the end of the context.
			src = reads[r.IntN(len(reads))]
			how := r.IntN(3)
			log = append(log, fmt.Sprint(src, args, " ended early by ", how))
			ctx, cancel := context.WithCancel(t.Context())
			rows, err := c.Query(ctx, src, integers(args)...)
			expected := o.run(t, src, values...)
			if (expected.err != "") != (err != nil) && !errors.Is(err, stmt.ErrNotSupported) {
				cancel()
				return fmt.Sprintf("%v gives %v, and SQLite %v, after:\n%v", src, err, expected, strings.Join(log, "\n"))
			}
			if err == nil {
				first := true
				for row, err := range rows.All() {
					if !first {
						// The end that the last turn of the loop asked for.
						is.True(t, how > 0 && err != nil, fmt.Sprint("seed ", seed, ": ", src, ": ", err))
						continue
					}
					first = false
					if err != nil {
						violation = fmt.Sprintf("%v gives %v in place of a row, and SQLite %v, after:\n%v", src, err, expected, strings.Join(log, "\n"))
						break
					}
					var got []string
					for _, v := range row {
						got = append(got, valueText(t, v))
					}
					if !slices.Contains(expected.rows, strings.Join(got, ",")) {
						violation = fmt.Sprintf("%v gives the row %v, and SQLite %v, after:\n%v", src, got, expected, strings.Join(log, "\n"))
						break
					}
					reached["read ended early"]++
					if how == 0 {
						break
					}
					if how == 1 {
						_ = rows.Close()
						continue
					}
					cancel()
				}
				_ = rows.Close()
			}
			cancel()
			if violation != "" {
				return violation
			}
			continue
		case kind < 12 && in == nil:
			log = append(log, "begin")
			is.NotError(t, c.Begin(t.Context()))
			is.Equal(t, "", inside.run(t, "begin").err)
			in = c
			continue
		case kind < 12:
			how := []string{"commit", "rollback"}[r.IntN(2)]
			log = append(log, how)
			end(how)
			continue
		case kind < 15:
			src, args, values = schema[r.IntN(len(schema))], nil, nil
		default:
			src = writes[r.IntN(len(writes))]
		}
		log = append(log, fmt.Sprint(src, args, " in a transaction: ", in != nil))
		var got answer
		if alone := r.IntN(2) == 0; alone && !i.planted {
			got = i.exec(src, args...)
		} else if _, err := i.execAll(src, args...); err != nil {
			if _, cached := errors.AsType[*sqlite.Error](err); cached && i.planted {
				// The cache refuses what the engine lets through.
				return fmt.Sprintf("%v gives %v by the cache, after:\n%v", src, err, strings.Join(log, "\n"))
			}
			got = i.errAnswer(src, err)
		}
		expected := inside.run(t, src, values...)
		// The engine refuses with an error of its own to drop a column that an index or a constraint holds, and which of
		// several rows breaks a constraint first is up to the order in which a statement reads them.
		refused := strings.Contains(src, " drop column ") && got.err == "not supported" && (strings.HasPrefix(expected.err, "1/1: error in index i1 ") || strings.HasPrefix(expected.err, "1/1: cannot drop "))
		broken := strings.Contains(src, " select ") && strings.HasPrefix(got.err, "19/") && strings.HasPrefix(expected.err, "19/")
		if got.err != expected.err && !refused && !broken {
			return fmt.Sprintf("%v gives %q (%v), and SQLite %q, after:\n%v", src, got.err, got.message, expected.err, strings.Join(log, "\n"))
		}
		what := "write"
		if args == nil {
			what = "schema"
		}
		if in != nil {
			what += " in a transaction"
		}
		if got.err != "" {
			reached[what+" that fails"]++
			continue
		}
		if args != nil {
			if changes, _ := inside.changes(t); changes != i.changes {
				return fmt.Sprintf("%v changes %v rows, and in SQLite %v, after:\n%v", src, i.changes, changes, strings.Join(log, "\n"))
			}
		}
		reached[what]++
		if in != nil {
			ran = append(ran, call{src, values})
		} else {
			is.Equal(t, "", outside.run(t, src, values...).err)
		}
	}
	if in != nil {
		end("rollback")
	}
	for _, table := range []string{"t1", "t2"} {
		all := outside.inOrder(t, "select * from "+table)
		for _, c := range conns {
			i.c = c
			if got, expected := i.query(all).String(), outside.run(t, all).String(); got != expected {
				return fmt.Sprintf("the table %v has %v, and in SQLite %v, after:\n%v", table, got, expected, strings.Join(log, "\n"))
			}
		}
	}
	return ""
}

// TestEngine_keptState_plantedBugs runs the seeds of [TestEngine_keptState] with each planted bug of what the runs of a text share,
// until two of them have found it by its own violation. The same seeds find nothing without it. With S4QL_ENGINE_SIM_SEEDS, it runs
// that many seeds of each and logs how many find it.
func TestEngine_keptState_plantedBugs(t *testing.T) {
	seeds, night := simSeeds(t, 100), os.Getenv("S4QL_ENGINE_SIM_SEEDS") != ""
	if night {
		t.Run("control", func(t *testing.T) {
			for seed := range seeds {
				is.Equal(t, "", runKeptState(t, seed, engine.Options{}, map[string]int{}), fmt.Sprint("seed ", seed))
			}
		})
	}
	const anew = ", and its text read anew "
	for _, test := range []struct {
		bug string
		// own are parts of the violations that show the bug, one of which a seed has to give.
		own []string
	}{
		{"resolvedIndexKept", []string{anew + "not supported (s4ql: not supported: SELECT with an ORDER BY that can tie", `no such index: "i1"`, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint (code 1) by the cache"}},
		{"resolvedTableKept", []string{anew, "that the engine had checked: invalid: a row of "}},
		{"resolvedRolledBack", []string{anew, `that the engine had checked: no such table: "t1"`}},
		{"resolvedRefusal", []string{" gives not supported (s4ql: not supported: SELECT with an ORDER BY that can tie"}},
	} {
		t.Run(test.bug, func(t *testing.T) {
			found, other := 0, 0
			ways := map[string]int{}
			for seed := range seeds {
				var options engine.Options
				options.Plant(test.bug)
				violation, _, _ := strings.Cut(runKeptState(t, seed, options, map[string]int{}), ", after:")
				if violation == "" {
					continue
				}
				if !slices.ContainsFunc(test.own, func(own string) bool { return strings.Contains(violation, own) }) {
					other++
					t.Logf("seed %v: %v", seed, violation)
					continue
				}
				ways[violation]++
				is.Equal(t, "", runKeptState(t, seed, engine.Options{}, map[string]int{}))
				if found++; found == 2 && !night {
					break
				}
			}
			t.Logf("%v of %v seeds find %v, and %v by another violation", found, seeds, test.bug, other)
			for _, way := range slices.Sorted(maps.Keys(ways))[:min(5, len(ways))] {
				t.Log(way)
			}
			is.True(t, found >= 2, test.bug)
			is.True(t, other <= found, test.bug)
		})
	}
}
