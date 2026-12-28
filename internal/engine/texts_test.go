package engine_test

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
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
		const sql = "select * from t1 where v2 = 10"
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
		first := "select v1 from t1"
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
			fmt.Fprintf(&b, " select v1 from c%v", length)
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
				return fmt.Sprint("select v1 from t1 where v1 = ", n, strings.Repeat(" or v2 = 1", 40))
			}, true},
			{"a parameter of a large number", func(n int) string { return fmt.Sprint("select v2 from t1 where v1 = ?", 32766-n) }, false},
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
			"select distinct v2 from t1 where v1 in (select v1 from t1 where v1 = ?1)",
			"select v2 from t1 where v1 = ?1 union all select v2 from t1 where v1 = ?1 + 5",
			"with t2 as (select v1, v2, row_number() over (order by v1) as v3 from t1) select v2 from t2 where v3 = ?1",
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
