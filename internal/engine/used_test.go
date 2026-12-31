package engine_test

import (
	"cmp"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestEngine_covering(t *testing.T) {
	t.Run("should read an index alone where its key has every column that the statement names", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select v from t where g = 1 order by v, k", nil, "t search t_gv covering: 5"},
			{"select k, G, \"v\", t.v as w from t where g = 1 order by v, k", nil, "t search t_gv covering: 5"},
			{"select count(*) from t where g = 1", nil, "t search t_gv covering: 5"},
			{"select v from t where g = 1 order by k", nil, "t search t_gv covering: 5"},
			{"select v, count(*) from t where g = 1 group by v order by v", nil, "t search t_gv covering: 5"},
			{"select distinct s from t where g = 1 order by s", nil, "t search t_gs covering: 5"},
			{"select t.v from t where t.g = 1 order by t.v, t.k", nil, "t search t_gv covering: 5"},
			{"select x.v from t as x where x.g = 1 order by x.v, x.k", nil, "t search t_gv covering: 5"},
			// Columns of the primary key that the statement does not name tell the rows of a window apart.
			{"select v, count(*) over () as n from t where g = 1 and v > 1 order by v", nil, "t range t_gv covering: 4"},
			// Another index has as many pinned columns, and only the second covers.
			{"select s from t where g = 1 order by k", nil, "t search t_gs covering: 5"},
		})
	})

	t.Run("should look the row up for a column that the key does not have, wherever the statement names it", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select r from t where g = 1 order by v, k", nil, "t search t_gv: 5"},
			{"select v from t where g = 1 and r > 1.0 order by v, k", nil, "t search t_gv: 5"},
			{"select v from t where g = 1 order by r, k", nil, "t search t_gv: 5"},
			{"select v from t where g = 1 group by v having max(r) > 1.0 order by v", nil, "t search t_gv: 5"},
			{"select * from t where g = 1 order by v, k", nil, "t search t_gv: 5"},
			{"select x.* from t as x where g = 1 order by v, k", nil, "t search t_gv: 5"},
			{"select v, (select a from u where a = k and r > 0.0 limit 1) as n from t where g = 1 order by v, k", nil, "t search t_gv,u scan primary_key: 17"},
		})
	})

	t.Run("should look up the rows that an update and a delete change", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"update t set v = 5 where g = 1", nil, "t search t_gv: 10"},
			{"delete from t where g = 1", nil, "t search t_gv: 5"},
		})
		d.same()
	})

	t.Run("should fail, and give no answer, where a planted bug reads an index alone that lacks a column that the statement uses", func(t *testing.T) {
		// The index of the first pinned column holds every column of these but r.
		for _, src := range []string{
			"select v, r from t where g = 1 order by v, k",
			"select r as x from t where g = 1 order by v, k",
			"select r + 1.0 as x from t where g = 1 order by v, k",
			"select r is null as x from t where g = 1 order by v, k",
			"select coalesce(r, 2.5) as x from t where g = 1 order by v, k",
			"select case when r is null then 1 else 2 end as x from t where g = 1 order by v, k",
			"select typeof(r) as x from t where g = 1 order by v, k",
			"select v from t where g = 1 and r is null order by v, k",
			"select v from t where g = 1 and r is not null order by v, k",
			"select v from t where g = 1 and r > 1.0 order by v, k",
			"select v from t where g = 1 and r in (1.5, 2.5) order by v, k",
			"select v from t where g = 1 and r not in (1.5, 2.5) order by v, k",
			"select v from t where g = 1 and r + 1.0 > 2.0 order by v, k",
			"select v from t where g = 1 and (r is null or v = 9) order by v, k",
			"select v from t where g = 1 and cast(r as text) like '1%' order by v, k",
			"select min(r) from t where g = 1",
			"select max(r) from t where g = 1",
			"select count(r) from t where g = 1",
			"select count(distinct r) from t where g = 1",
			"select total(r order by k) from t where g = 1",
			"select v, max(r) from t where g = 1 group by v order by v",
			"select r, count(*) from t where g = 1 group by r order by r",
			"select v from t where g = 1 group by v having min(r) is null order by v",
			"select distinct r from t where g = 1 order by r",
			"select v + 1 as x from t where g = 1 order by r, x, k",
			"select t.v, u.a from t join u on u.g = t.g where t.g = 1 order by r, t.k",
			"select v, count(*) as n from t where g = 1 group by v, r order by n, v, r",
			"select v, row_number() over (order by r, k) as n from t where g = 1 order by v, k",
			"select v, (select r from u where a = 10) as n from t where g = 1 order by v, k",
			"select t.v, x.a from t join u as x on x.g = t.g and t.r is null where t.g = 1 order by t.k",
			"select v, (select count(*) from u where cast(a as real) > r) as n from t where g = 1 order by v, k",
			"select v, exists (select 1 from u where r is null) as n from t where g = 1 order by v, k",
			"with c as (select v, r, k from t where g = 1) select v from c where r is null order by k",
			"insert into u select k + 10, coalesce(v, 0) from t where g = 1 and r is not null order by v, k",
		} {
			t.Run(src, func(t *testing.T) {
				h := &events{}
				options := engine.Options{Logger: slog.New(h)}
				options.Plant("columnsLacking")
				d := &duo{t: t, i: newInstance(t, options), o: newOracle(t)}
				for _, src := range readsSetUp {
					d.run(src).ok()
				}
				var got []string
				rows, err := d.i.c.Query(t.Context(), src)
				if err == nil {
					for row, e := range rows.All() {
						err = cmp.Or(err, e)
						got = append(got, fmt.Sprint(row))
					}
				}
				e, _ := h.last(t)
				if !strings.Contains(e[engine.AttrReads], "t_gv covering") {
					t.Errorf("reads %q, with the error %v", e[engine.AttrReads], err)
				}
				if err == nil || !strings.Contains(err.Error(), "which the scan did not ask for") && !strings.Contains(err.Error(), "of kind not set") {
					t.Errorf("gives %v and the error %v", got, err)
				}
				// The statement fails, and the instance goes on.
				if _, err := d.i.c.Exec(t.Context(), "select a from u where g = 1"); err != nil {
					t.Error(err)
				}
			})
		}
	})
}

func TestEngine_scanColumns(t *testing.T) {
	ct, indexes := planTable(t, readsSetUp[:3])
	for _, c := range []struct {
		src      string
		columns  []int
		covering bool
	}{
		{"select r from t order by k", []int{0, 4}, false},
		{"select r from t where g = 1 order by v, k", []int{0, 1, 2, 4}, false},
		{"select r from t where g = 1 order by k", []int{0, 1, 4}, false},
		{"select v from t where g = 1 order by k", []int{0, 1, 2}, true},
		{"select count(*) from t", []int{0}, false},
		{"select count(*) from t where s is null", []int{0, 3}, false},
		{"select r, count(*) from t group by r order by r", []int{0, 4}, false},
		{"select row_number() over (order by r, k) as n from t order by k", []int{0, 4}, false},
		{"delete from t where g = 1 returning s", []int{0, 1, 3}, false},
		{"update t set r = r + 1.0 where g = 1", []int{0, 1, 2, 4}, false},
	} {
		t.Run(c.src, func(t *testing.T) {
			a, ok := engine.AccessOf(c.src, ct, indexes, nil)
			is.True(t, ok)
			is.Equal(t, c.covering, a.Covering)
			is.Equal(t, 1, len(a.Scans))
			is.EqualSlice(t, c.columns, a.Scans[0].Columns)
		})
	}
}

// TestEngine_scanColumns_plantedBugs omits one column at the boundary with the cache, before SQLite
// prepares the scan or get. Each use has a statement of its own. The aliasing bug overwrites the
// blob of the preceding row, so the test reads the values again after the scan ends.
func TestEngine_scanColumns_plantedBugs(t *testing.T) {
	n := simSeeds(t, 50)
	d := newDuo(t, 0, readsSetUp...)
	d.run("create table w (k int primary key, a int, b int, c int references u (g), payload blob, unique (a, b)) strict, without rowid").ok()
	d.run("insert into w values (1, 2, 1, 1, x'0011'), (2, 2, 2, 2, x'22ff'), (3, 5, 1, 3, x'aa00')").ok()
	for _, c := range []struct {
		name, table string
		position    int
		sql         string
	}{
		{"select", "t", 4, "select r from t where k >= ? order by k"},
		{"point", "t", 4, "select r from t where k = ?"},
		{"condition", "t", 4, "select k from t where k >= ? and r is null order by k"},
		{"order", "t", 4, "select v + 1 as x from t where k >= ? order by r, x, k"},
		{"aggregate order", "t", 4, "select sum(v order by r) from t where k >= ?"},
		{"group", "t", 4, "select r, count(*) from t where k >= ? group by r order by r"},
		{"window", "t", 4, "select row_number() over (order by r, k) as n from t where k >= ? order by k"},
		{"join probe", "t", 1, "select t.k, u.a from t join u on t.g = u.g where t.k >= ? order by t.k"},
		{"join result", "u", 1, "select t.k, u.a from t join u on t.g = u.g where t.k >= ? order by t.k"},
		{"outer reference", "t", 4, "select k, (select count(*) from u where cast(a as real) > r) as n from t where k >= ? order by k"},
		{"returning", "t", 3, "delete from t where k = ? returning s"},
		{"set", "t", 1, "update t set v = g where k = ? returning v"},
		{"index order", "t", 2, "update t set r = 2.0 where g = ?"},
		{"unique", "w", 2, "update w set a = a + 1 where k = ?"},
		{"foreign key", "w", 3, "update w set a = a + 1 where k = ?"},
		{"unchanged", "w", 4, "update w set a = a + 1 where k = ?"},
		{"alias", "w", 4, "select payload from w where k >= ? order by k"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var found uint64
			for seed := range n {
				rnd := rand.New(rand.NewPCG(seed, 1))
				k := 1 + rnd.IntN(11)
				if c.table == "w" || c.name == "index order" {
					k = 1 + rnd.IntN(5)
				}
				// Give each seed its own row values on both sides, and roll the statement back between runs.
				x := rnd.Int64N(1 << 32)
				begin := func() {
					d.begin()
					if c.table == "w" {
						d.run("update w set payload = ? where k = 1", []byte{byte(x), byte(x >> 8), byte(x >> 16), byte(x >> 24)}).ok()
					} else {
						d.run("update t set v = ?, r = ? where k = ?", x, float64(x)+0.5, int64(k)).ok()
					}
				}
				run := func() ([]string, error) {
					rows, err := d.i.c.Query(t.Context(), c.sql, values([]any{int64(k)})...)
					if err != nil {
						return nil, err
					}
					var held [][]*s4qlpb.Value
					for row, err := range rows.All() {
						if err != nil {
							return nil, err
						}
						held = append(held, row)
					}
					var result []string
					for _, row := range held {
						var texts []string
						for _, v := range row {
							texts = append(texts, valueText(t, v))
						}
						result = append(result, strings.Join(texts, ","))
					}
					return result, nil
				}
				begin()
				want, err := run()
				is.NotError(t, err)
				control := d.o.run(t, c.sql, int64(k))
				is.Equal(t, "", control.err, c.sql)
				is.EqualSlice(t, control.rows, want, c.sql)
				d.end(false)
				begin()
				d.i.c.BreakColumn(c.table, c.position, c.name == "alias")
				got, err := run()
				d.end(false)
				if c.name == "alias" {
					is.NotError(t, err)
					if !slices.Equal(got, want) {
						found++
					}
				} else if err != nil {
					is.Error(t, engine.ErrInternal, err)
					if !strings.Contains(err.Error(), "which the scan did not ask for") {
						t.Fatalf("seed %d: %v", seed, err)
					}
					found++
				} else {
					is.EqualSlice(t, want, got, c.sql)
				}
			}
			t.Logf("%d of %d seeds found the bug", found, n)
			if n >= 50 && found*20 <= n {
				t.Fatal("at most one in twenty seeds found the bug")
			}
		})
	}
}
