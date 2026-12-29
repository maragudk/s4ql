package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestEngine_groupsAtTheEdge(t *testing.T) {
	t.Run("should refuse a key of GROUP BY whose types do not fit, also where the table has no row", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, table := range []string{"t", "e"} {
			for _, src := range []string{
				"select count(*) from " + table + " group by s + 1",
				"select count(*) from " + table + " group by k, s + 1",
				"select count(*) from " + table + " group by s + 1, k",
			} {
				w.refused("column of type TEXT in arithmetic", "s + 1", src)
			}
		}
	})

	t.Run("should count the columns of a condition of HAVING with random bytes in the record of the grouping, as SQLite does", func(t *testing.T) {
		d := newDuo(t, 1000, "create table g (k int primary key, s text) strict, without rowid")
		d.run("insert into g values (1, ?)", strings.Repeat("x", 900)).ok()
		d.run("select count(*) from g where k = 1 group by lower(s)").ok()
		d.run("select count(*) from g where k = 1 group by lower(s) having lower(s) > 'a'").ok()
		d.run("select count(*) from g group by lower(s) having lower(s) > hex(randomblob(1)) order by 1").is("18/18: string or blob too big")
	})

	t.Run("should refuse more than 999 sort keys of groups with the keys that break ties, at the first key of GROUP BY", func(t *testing.T) {
		var columns, keys []string
		for i := range 999 {
			columns = append(columns, fmt.Sprintf("c%v int", i))
			keys = append(keys, fmt.Sprintf("c%v", i))
		}
		d := newDuo(t, 0, "create table g (k int primary key, "+strings.Join(columns, ", ")+") strict, without rowid", "insert into g (k) values (1)")
		src := func(n int) string {
			return "select count(*) from g group by " + strings.Join(keys[:n], ", ") + " order by count(*)"
		}
		d.run(src(998)).ok()
		got := d.i.query(src(999))
		is.Equal(t, "not supported", got.err)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: more than 999 sort keys including group tie-breakers (at offset %v)", strings.Index(src(999), "c0")), got.message)
	})
}
