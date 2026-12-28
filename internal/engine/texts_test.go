package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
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
}
