package engine_test

import (
	"cmp"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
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
		{"aggregate order", "t", 4, "select sum(v order by r, k) from t where k >= ?"},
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

// TestEngine_scanColumns_cursors reads each form of a query over a table with more columns than the form
// names. It gives SQLite's rows by a cursor and by a loop, and without one of the columns that it uses it fails, so it
// neither compares nor shows a value that its scan did not read.
func TestEngine_scanColumns_cursors(t *testing.T) {
	names := []string{"a", "k", "b", "s", "r", "f", "x", "y", "z", "g"}
	d := newDuo(t, 0,
		"create table wide (a int, k int primary key, b int, s text, r real, f real not null, x text, y blob, z int, g int) strict, without rowid",
		"create index wide_a on wide (a, b)",
		"create index wide_g on wide (g)",
		"insert into wide values (1, 1, 5, 'p', 1.5, 0.0, 'x1', x'01', 7, 2), (1, 2, 5, 'q', 2.5, 0.0, 'x2', x'02', 7, 1), (1, 3, 6, 'p', null, 1.0, 'x3', null, 8, 2)",
		"insert into wide values (2, 4, 1, null, 1.5, 0.0, null, x'', 8, 1), (2, 5, null, 'q', 0.0, 2.0, 'x5', x'05', 9, 3), (null, 6, 2, null, 0.0, 0.0, 'x6', x'06', 9, 3)")
	for _, c := range []struct {
		name, src string
		// used are the columns that the form reads.
		used string
	}{
		{"groups in the order of an index", "select a, count(*) from wide group by a order by a", "a"},
		{"groups in the order of an index with aggregates of other columns", "select g, sum(b), max(s) from wide group by g order by g", "g b s"},
		{"groups that a spool puts together", "select s, count(*) from wide group by s order by s", "s"},
		{"groups by two columns", "select s, r, min(b) from wide group by s, r order by s, r", "s r b"},
		{"groups by an expression", "select a + b, max(s) from wide group by a + b order by a + b", "a b s"},
		{"groups in the order of an aggregate", "select s from wide group by s order by sum(z) desc, s", "s z"},
		{"groups under conditions", "select g, count(*) from wide where f < 2.0 group by g having min(z) < 9 order by g", "g f z"},
		{"groups with a count of distinct values", "select g, count(distinct s) from wide group by g order by g", "g s"},
		{"groups with a sum in an order", "select g, sum(z order by r, k) from wide group by g order by g", "g z r k"},
		{"one group", "select max(y), count(x) from wide", "y x"},
		{"distinct rows in the order of an index", "select distinct a from wide order by a", "a"},
		{"distinct rows under a condition", "select distinct g from wide where s = 'q' order by g limit 2", "g s"},
		{"distinct rows that a spool puts together", "select distinct s, z from wide order by z, s", "s z"},
		{"distinct expressions", "select distinct a + b as n from wide order by n", "a b"},
		{"distinct signed zeros", "select distinct r * 0.0 as n from wide order by n", "r"},
		{"arms of a union", "select a from wide where r > 0.0 union select g from wide where z < 9 order by 1", "a r g z"},
		{"arms of a union of two columns", "select s, a from wide union select x, b from wide order by 1, 2", "s a x b"},
		{"rows that tie in a sort", "select f * 0.0 as n from wide order by n", "f"},
		{"rows that tie under a limit", "select f * r as n from wide order by n limit 4", "f r"},
		{"rows that tie in a sort of a column", "select z, f * 0.0 as n from wide order by z, n", "z f"},
		{"groups that tie", "select max(f) * 0.0 as n from wide group by g order by n", "f g"},
		{"rows of a body that tie", "select f * 0.0 as n from (select f, g, k from wide) order by g, n", "f g"},
		{"a join by a key", "select o.k, i.s from wide as o join wide as i on i.k = o.a order by o.k, i.k", "k a s"},
		{"a left join by an index with a condition of its own", "select o.b, i.z from wide as o left join wide as i on i.g = o.a and i.r > 0.0 order by o.k, i.k", "b z g a r"},
		{"a join with a condition on the pair", "select o.k from wide as o join wide as i on i.g = o.a where i.b + o.z > 9 order by o.k, i.k", "k g a b z"},
		{"a join of three tables", "select o.k, i.k, j.x from wide as o join wide as i on i.g = o.a left join wide as j on j.k = i.b order by o.k, i.k, j.k", "k g a b x"},
		{"a join of a body that it holds", "select o.k, t.n from wide as o join (select g, max(s) as n from wide group by g) as t on t.g = o.a order by o.k", "k g s a"},
		{"a join in a sort", "select o.k, i.s from wide as o join wide as i on i.k = o.a order by i.s, o.k", "k a s"},
		{"a body whose row runs through", "select n + 1 from (select sum(b) as n from wide where r > 0.0)", "b r"},
		{"a body with a limit", "select a from (select a, z from wide order by z, k limit 1)", "a z"},
		{"arms of a union all whose rows are alike", "select 5 as n from (select z from wide where r > 0.0 union all select b from wide where g > 1)", "z r b g"},
		{"arms of a union all in a sort", "select n from (select z as n from wide union all select b as n from wide) order by n", "z b"},
		{"a row_number and a count of all rows", "select s, row_number() over (partition by g order by z, k) as n, count(*) over () from wide order by k", "s g z k"},
		{"a count of all groups", "select g, sum(b), count(*) over () from wide group by g order by g", "g b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// read the form by a loop, or by a cursor, without the column at the position, or with all for -1.
			read := func(loop bool, without int) ([]string, error) {
				d.i.forms.Force(new(loop))
				defer d.i.forms.Force(nil)
				is.NotError(t, d.i.c.Begin(t.Context()))
				defer func() { is.NotError(t, d.i.c.Rollback(t.Context())) }()
				if without >= 0 {
					d.i.c.BreakColumn("wide", without, false)
				}
				rows, err := d.i.c.Query(t.Context(), c.src)
				if err != nil {
					return nil, err
				}
				defer func() { _ = rows.Close() }()
				is.Equal(t, !loop, rows.Pulls())
				var texts []string
				text := func(row []*s4qlpb.Value) {
					var values []string
					for _, v := range row {
						values = append(values, valueText(t, v))
					}
					texts = append(texts, strings.Join(values, ","))
				}
				if loop {
					for row, err := range rows.All() {
						if err != nil {
							return nil, err
						}
						text(row)
					}
					return texts, nil
				}
				for {
					row, err := rows.Next()
					if row == nil || err != nil {
						return texts, err
					}
					text(row)
				}
			}
			want := d.o.run(t, c.src)
			is.Equal(t, "", want.err)
			for _, loop := range []bool{true, false} {
				got, err := read(loop, -1)
				is.NotError(t, err)
				is.EqualSlice(t, want.rows, got)
				for position, name := range names {
					got, err := read(loop, position)
					if !slices.Contains(strings.Fields(c.used), name) {
						is.NotError(t, err, name)
						is.EqualSlice(t, want.rows, got, name)
						continue
					}
					is.True(t, err != nil, "should fail without the column "+name)
					is.Error(t, engine.ErrInternal, err)
					// An expression names the kind of the value and not the column, and a row of a join has the columns of the table
					// once for each time that it reads it.
					named := strings.HasSuffix(err.Error(), "a value of kind not set")
					for table := range 3 {
						named = named || strings.Contains(err.Error(), fmt.Sprintf("the column at %v, which the scan did not ask for", position+table*len(names)))
					}
					is.True(t, named, err.Error())
				}
			}
		})
	}
}

// TestEngine_reusedRows_plantedBugs keeps every result until its cursor is closed. A scan that
// lends its row has that row poisoned also after the final step. Each fault lets one keeper
// observe the next use of a buffer.
func TestEngine_reusedRows_plantedBugs(t *testing.T) {
	n := simSeeds(t, 50)
	for _, test := range []struct{ keeper, sql string }{
		{"group", "select g, max(b) from t where k >= ? group by g order by g"},
		{"spool", "select k / 2 as x, max(b) from t where k >= ? group by k / 2 order by x"},
		{"sort", "select b, -k as x from t where k >= ? order by x, k"},
		{"cursor", "select b from t where k >= ? order by k"},
		{"returning", "update t set g = g where k >= ? returning b"},
		{"body", "select t.k, x.b from t join (select k, g, max(b) as b from t group by k, g) as x on x.g = t.g where t.k >= ? order by t.k, x.k"},
		{"pairs", "select t.b, x.b from t join t as x on x.g = t.g where t.k >= ? order by t.g desc, x.k, t.k"},
		{"window", "select k, row_number() over (partition by g order by k) as n from t where k >= ? order by g, k"},
	} {
		t.Run(test.keeper, func(t *testing.T) {
			d := newDuo(t, 0,
				"create table t (k int primary key, g int, b blob) strict, without rowid",
				"insert into t values (1, 1, x'01'), (2, 1, x'02'), (3, 2, x'03'), (4, 2, x'04'), (5, 3, x'05')",
				"create index groups_of_t on t (g, k)")
			d.i.e.SetSortBuffer(1 << 20)
			d.i.forms.Force(new(false))
			var found uint64
			var controlRows, faultRows int
			for seed := range n {
				rnd := rand.New(rand.NewPCG(seed, 1))
				k := int64(1 + rnd.IntN(7))
				payload := []byte{byte(rnd.Uint32()), 0, byte(rnd.Uint32())}
				run := func(fault string, poisoned *int) ([]string, []string) {
					d.begin()
					defer d.end(false)
					d.run("update t set b = ? where k = ?", payload, k).ok()
					defer d.i.c.PoisonRows(poisoned, fault)()
					rows, err := d.i.c.Query(t.Context(), test.sql, values([]any{k})...)
					is.NotError(t, err, test.sql)
					if fault == "returning" {
						rows.ReuseReturnedColumn()
					}
					var held [][]*s4qlpb.Value
					for row, err := range rows.All() {
						is.NotError(t, err, test.sql)
						held = append(held, row)
					}
					is.NotError(t, rows.Close())
					var result []string
					for _, row := range held {
						var texts []string
						for _, v := range row {
							texts = append(texts, valueText(t, v))
						}
						result = append(result, strings.Join(texts, ","))
					}
					want := d.o.run(t, test.sql, k)
					is.Equal(t, "", want.err)
					return result, want.rows
				}
				control, want := run("", &controlRows)
				is.EqualSlice(t, want, control, test.sql)
				got, oracle := run(test.keeper, &faultRows)
				is.EqualSlice(t, want, oracle, test.sql)
				if !slices.Equal(want, got) {
					found++
				}
			}
			t.Logf("%d of %d seeds found the bug, %d control and %d faulty rows poisoned", found, n, controlRows, faultRows)
			switch test.keeper {
			case "group", "spool", "body", "pairs":
				if n >= 50 && controlRows == 0 {
					t.Fatal("no borrowed rows in the control")
				}
			case "cursor", "sort", "returning", "window":
				is.Equal(t, 0, controlRows)
			}
			if n >= 50 && found*20 <= n {
				t.Fatal("at most one in twenty seeds found the bug")
			}
		})
	}
}

// A correlated filter's planted bugs must keep the previous input even if the scan
// overwrites its row. The matching outer keys are 1 and 3.
func TestEngine_reusedRows_correlated(t *testing.T) {
	for _, test := range []struct{ bug, where, sum string }{
		{"lateralOnce", "exists (select 1 from u where u.k = t.k)", "6"},
		{"lateralPrevious", "exists (select 1 from u where u.k = t.k)", "3"},
		{"lateralRowKept", "(select t.k from u where u.k = t.k) = 1", "3"},
	} {
		t.Run(test.bug, func(t *testing.T) {
			var opts engine.Options
			opts.Plant(test.bug)
			i := newInstance(t, opts)
			i.e.SetPath(engine.Path{Forward: true})
			for _, src := range []string{
				"create table t(k int primary key) strict, without rowid",
				"create table u(k int primary key) strict, without rowid",
				"insert into t values(1), (2), (3)",
				"insert into u values(1), (3)",
			} {
				is.Equal(t, "", i.exec(src).err, src)
			}
			got := i.query("select sum(k) from t where " + test.where)
			is.Equal(t, "", got.err, got.message)
			is.EqualSlice(t, []string{test.sum}, got.rows)
		})
	}
}

func TestEngine_reusedRows_aggregates(t *testing.T) {
	d := newDuo(t, 0,
		"create table t(k int primary key, s text, b blob, r real) strict, without rowid",
		"insert into t values(1, 'a', x'01', 1.25), (2, null, x'', null), (3, 'a', x'02', 3.5), (4, 'b', x'01', 0.5)")
	d.begin()
	defer d.end(false)
	var poisoned int
	defer d.i.c.PoisonRows(&poisoned, "")()
	for _, src := range []string{
		"select min(b), max(r), min(s), count(distinct b), count(distinct s) from t",
		"select avg(r order by k desc), sum(k order by k), total(r order by k desc) from t where s is not null",
		"select s, max(b), min(r) from t group by s order by s",
	} {
		poisoned = 0
		d.run(src).ok()
		is.Equal(t, 4, poisoned, src)
	}
}

// TestEngine_reusedRows_kept poisons every row that a scan lends once it goes on, and requires that what a sum with an order, a
// DISTINCT, a UNION, and a body keep of the rows is their own, in Go and in a database.
func TestEngine_reusedRows_kept(t *testing.T) {
	// lends is whether the scan lends its rows. force makes it do so for a consumer that copies what it keeps without asking for that.
	for _, test := range []struct {
		src          string
		lends, force bool
	}{
		{"select sum(r order by s desc, k) from t", true, false},
		{"select avg(r order by b desc, k), total(r order by r desc, k desc), sum(k order by b, k desc) from t where k > 1", true, false},
		{"select s, sum(r order by b, k), sum(r order by k desc) from t group by s order by s", true, false},
		{"select b, sum(r order by s, k desc) from t group by b order by b", true, false},
		{"select k / 2 as x, sum(r order by s desc, k) from t group by k / 2 order by x", true, false},
		{"select distinct s from t order by s", false, true},
		{"select distinct b, s from t order by s desc, b", false, true},
		{"select distinct r + 0.25 as x, s from t order by s, x", false, true},
		{"select distinct b from t order by b desc limit 3", false, true},
		{"select b from t union select b from u order by 1", false, true},
		{"select count(*), max(b) from (select distinct b, s from t) as x", false, true},
		{"select sum(r order by b, k) from (select b, k, r from t where k > 1) as x", true, false},
		{"select t.k, x.b, x.n from t join (select b, s, count(*) as n from t group by b, s) as x on x.s = t.s order by t.k, x.b", true, false},
		{"select t.k, x.b from t join (select distinct b, s from t) as x on x.s = t.s order by t.k, x.b", true, false},
		{"select t.b, u.b, t.s from t join u on u.k = t.k order by t.s desc, u.b, t.k", true, false},
		{"select t.b, u.b, t.s from t left join u on u.k = t.k and u.b is not null order by t.s desc, t.k", true, false},
		{"select t.b, x.b from t join t as x on x.k = t.k order by t.s desc, t.k, x.k limit 4", true, false},
		{"select max(t.b), min(u.b), count(distinct t.s) from t join u on u.k = t.k", true, false},
		{"select t.s, max(u.b), sum(t.r order by t.b, t.k) from t left join u on u.k = t.k group by t.s order by t.s", true, false},
		{"select u.k / 2 as x, max(t.b) from t join u on u.k = t.k group by u.k / 2 order by x", true, false},
		{"select t.b, x.s, u.b from t join t as x on x.k = t.k join u on u.k = x.k where x.r is not null order by u.b, t.k", true, false},
	} {
		t.Run(test.src, func(t *testing.T) {
			for _, buffer := range sortBuffers {
				d := newDuo(t, 0,
					"create table t(k int primary key, s text, b blob, r real) strict, without rowid",
					"create table u(k int primary key, b blob) strict, without rowid",
					"insert into t values(1, 'a', x'01', 1e16), (2, null, x'', null), (3, 'a', x'02', 3.5), (4, 'b', x'01', -1e16), (5, 'b', x'01', 0.1), (6, 'c', null, -0.5)",
					"insert into u values(1, x'02'), (2, x'03'), (3, null)")
				d.i.e.SetSortBuffer(buffer)
				d.begin()
				var poisoned int
				fault := ""
				if test.force {
					fault = "sort"
				}
				restore := d.i.c.PoisonRows(&poisoned, fault)
				d.run(test.src).ok()
				restore()
				is.Equal(t, test.lends || test.force, poisoned > 0, fmt.Sprint(poisoned, " rows poisoned with ", buffer))
				d.end(false)
			}
		})
	}
}

// TestEngine_lentRows runs short ranges, reads by an index, and joins in read transactions, whose scans lend their rows, read ahead,
// and start over for the next lookup. Each answer has to be SQLite's, and a query whose rows are all read has to give every row that it read ahead.
func TestEngine_lentRows(t *testing.T) {
	reached := map[string]int{}
	for seed := range simSeeds(t, 60) {
		if violation := runLent(t, seed, engine.Options{}, reached); violation != "" {
			t.Fatalf("seed %v: %v", seed, violation)
		}
	}
	t.Log(reached)
	for _, what := range []string{
		"range", "join", "left join", "chain", "aggregate", "groups", "limit", "backward", "delivered", "sorted", "index", "more than one row", "more than 32 rows",
		"lent", "delivered under a limit", "schema", "index dropped", "index created", "write", "rolled back", "read transaction", "write transaction", "pinned", "NULL",
	} {
		is.True(t, reached[what] >= 20, fmt.Sprint(what, ": ", reached[what]))
	}
}

// TestEngine_readAhead checks that a statement reads no row that it does not need: the rows that its scans give and those that they
// read ahead for nothing are together as many as it takes with one row in each call of the storage.
func TestEngine_readAhead(t *testing.T) {
	// serve 100 rows of t, 10 for each g, 3 rows of u for each of them, and a row of one for each. From k = 9 on, the text v is long. If
	// fails is set, the instance opens again with a length limit, and then fails at such a row, and stops.
	serve := func(t *testing.T, fails bool) (*instance, *events) {
		t.Helper()
		h := &events{}
		options := engine.Options{Logger: slog.New(h)}
		i := newInstance(t, options)
		for _, src := range []string{
			"create table t (k int primary key, g int not null, v text not null) strict, without rowid",
			"create table u (t int, n int, v text not null, primary key (t, n)) strict, without rowid",
			"create table one (k int primary key, v text not null, n int not null) strict, without rowid",
			"create index t_g on t (g, k)", "create unique index one_n on one (n)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		is.NotError(t, i.c.Begin(t.Context()))
		for k := range int64(100) {
			v := "short"
			if k >= 9 {
				v = strings.Repeat("long", 500)
			}
			is.Equal(t, "", i.execValues("insert into t values (?, ?, ?)", values([]any{k, k / 10, v})).err)
			is.Equal(t, "", i.execValues("insert into one values (?, ?, ?)", values([]any{k, v, -k})).err)
			for n := range int64(3) {
				is.Equal(t, "", i.execValues("insert into u values (?, ?, ?)", values([]any{k, n, v})).err)
			}
		}
		is.NotError(t, i.c.Commit(t.Context()))
		if fails {
			i.limit = 1000
			i.restart(false, options)
		}
		return i, h
	}

	// long are the statements that need a row from k = 9 on.
	long := []string{"a LIMIT over an index alone", "a LIMIT over a sort", "a LIMIT over groups", "a LIMIT over a DISTINCT", "the largest value of an index", "a scalar subquery of a group"}
	for _, test := range []struct {
		name, src string
		read      int
		rows      int
	}{
		{"a LIMIT over a range of the key", "select k, v from t order by k limit 8", 8, 8},
		{"a LIMIT of one more", "select k, v from t order by k limit 9", 9, 9},
		{"a LIMIT of one", "select k, v from t order by k limit 1", 1, 1},
		{"a LIMIT over an index", "select k, v from t where g = 0 order by k limit 8", 8, 8},
		{"a LIMIT over an index alone", "select k, g from t where g >= 3 order by g, k limit 11", 11, 11},
		{"a LIMIT over a range backward", "select k, v from t where k < 8 order by k desc limit 5", 5, 5},
		{"a LIMIT of more rows than there are", "select k, v from t where k < 9 order by k limit 50", 9, 9},
		{"a LIMIT over a filter that leaves rows out", "select k, v from t where k <> 1 and k <> 3 and k <> 5 order by k limit 5", 8, 5},
		{"a LIMIT over a filter that takes few", "select t, v from u where n = 2 order by t, n limit 3", 9, 3},
		{"a LIMIT over an OR of ranges", "select k, v from t where k < 3 or k > 5 and k < 9 order by k limit 5", 5, 5},
		{"a LIMIT over the values of an IN", "select k, v from t where k in (1, 3, 5, 7, 20, 30) order by k limit 4", 4, 4},
		{"a LIMIT over the values of an IN on an index", "select k, v from t where g in (0, 5) order by g, k limit 7", 7, 7},
		{"a LIMIT over a sort", "select k, g from t where k < 20 order by g desc, k limit 4", 20, 4},
		{"a LIMIT over an expression", "select k + 1 as x, v || 'x' as y from t order by k limit 8", 8, 8},
		{"a LIMIT over a join that finds one row by a key", "select t.k, one.v from t join one on one.k = t.k order by t.k limit 8", 16, 8},
		{"a LIMIT over a join that finds several rows", "select t.k, u.v from t join u on u.t = t.k order by t.k, u.t, u.n limit 7", 3 + 7, 7},
		{"a LIMIT at the last row of a lookup", "select t.k, u.v from t join u on u.t = t.k order by t.k, u.t, u.n limit 6", 2 + 6, 6},
		{"a LIMIT over a left join", "select t.k, u.v from t left join u on u.t = t.k and u.n = 1 order by t.k limit 8", 16, 8},
		{"a LIMIT over a left join without a match", "select t.k, u.v from t left join u on u.t = t.k and u.n = 7 order by t.k limit 8", 8, 8},
		{"a LIMIT over a join with a filter", "select t.k, u.n from t join u on u.t = t.k where u.n = 2 and u.v <> 'x' order by t.k limit 4", 8, 4},
		{"a LIMIT over three tables", "select t.k, u.n, one.v from t join u on u.t = t.k join one on one.k = u.t order by t.k, u.t, u.n, one.k limit 5", 2 + 5 + 5, 5},
		{"a LIMIT over three tables, the last with several rows", "select t.k, one.v, u.n from t join one on one.k = t.k join u on u.t = one.k order by t.k, one.k, u.t, u.n limit 5", 2 + 2 + 5, 5},
		{"a LIMIT over groups", "select g, count(*) as n from t group by g order by g limit 2", 21, 2},
		{"a LIMIT over groups of a few rows", "select k, max(v) as x from t where k < 50 group by k order by k limit 8", 9, 8},
		{"a LIMIT over a DISTINCT", "select distinct g from t order by g limit 2", 11, 2},
		{"a LIMIT over a body", "select x.k from (select k, v from t where v <> '') as x order by x.k limit 8", 8, 8},
		{"a LIMIT in a body", "select count(*) as n, max(x.v) as v from (select k, v from t order by k limit 8) as x", 8, 1},
		{"a key", "select v from t where k = 8 order by k", 1, 1},
		{"the values of a unique index", "select k, v from one where n = -8 order by k", 1, 1},
		{"the largest value of an index", "select max(k) as x from t where g = 0", 1, 1},
		{"the smallest value of a key", "select min(k) as x from t", 1, 1},
		{"an EXISTS", "select k, exists (select v from t where k >= 8) as x from one where k = 0", 2, 1},
		{"an EXISTS for each row", "select one.k from one where one.k < 3 and exists (select v from u where u.t = one.k) order by one.k", 6, 3},
		{"an IN of a list for each row", "select k, v from t where k < 9 and k in (2, 3) order by k", 2, 2},
		{"a scalar subquery with a LIMIT", "select k, (select v from t order by k limit 1) as x from one where k = 0", 2, 1},
		{"a scalar subquery of a group", "select k, (select count(*) from t group by g order by g limit 1) as x from one where k = 0", 12, 1},
	} {
		t.Run("should read no row too many for "+test.name, func(t *testing.T) {
			i, h := serve(t, !slices.Contains(long, test.name))
			counts := i.e.PoisonReads()
			for _, lends := range []bool{true, false, true} {
				i.lends = !lends
				before := counts.Dropped.Load()
				got := i.queryValues(test.src, nil)
				is.Equal(t, "", got.err, got.message)
				is.Equal(t, test.rows, len(got.rows))
				event, _ := h.last(t)
				is.Equal(t, int64(0), counts.Dropped.Load()-before, "rows read ahead for nothing")
				is.Equal(t, fmt.Sprint(test.read), event[engine.AttrRowsRead])
			}
		})
	}

	t.Run("should give a failure at a row past the LIMIT to nobody, and one without a LIMIT at most a batch early", func(t *testing.T) {
		for _, lends := range []bool{false, true} {
			// The sum overflows at k = 8, and the storage fails at k = 9 where the texts are read.
			for _, test := range []struct {
				src   string
				given int
				err   string
			}{
				{"select k, v from t order by k limit 8", 8, ""},
				{"select k, v from t order by k limit 9", 9, ""},
				{"select k, k + 9223372036854775800 as x from t order by k limit 8", 8, ""},
				// An error of the statement comes at its row in either way.
				{"select k, k + 9223372036854775800 as x from t order by k", 8, "integer overflow"},
				{"select k, v from t order by k", map[bool]int{false: 9, true: 7}[lends], "too big"},
			} {
				i, _ := serve(t, !strings.Contains(test.src, " as x"))
				i.forms.Force(new(false))
				rows, err := i.c.QueryNamed(t.Context(), test.src, nil)
				is.NotError(t, err)
				if lends {
					rows.Lend()
				}
				for n := range test.given {
					row, err := rows.Next()
					is.NotError(t, err, test.src)
					is.True(t, row != nil, fmt.Sprint(test.src, ": ", n))
				}
				row, err := rows.Next()
				is.True(t, row == nil, test.src)
				if test.err == "" {
					is.NotError(t, err, test.src)
				} else {
					is.True(t, err != nil && strings.Contains(err.Error(), test.err), fmt.Sprint(test.src, ": ", err))
				}
				is.NotError(t, rows.Close())
			}
		}
	})

	t.Run("should read ahead for groups of which every one is read, also in a body, and only for those", func(t *testing.T) {
		i, _ := serve(t, false)
		counts := i.e.PoisonReads()
		const groups = "select g, count(*) as n from t group by g"
		for _, test := range []struct {
			src      string
			oneByOne int64
		}{
			{"select count(*) as c, max(x.n) as n from (" + groups + ") as x", 0},
			{"select count(*) as c from (select y.g, y.n from (" + groups + ") as y where y.n > 1) as x", 0},
			{"select x.n, count(*) as c from (" + groups + ") as x group by x.n order by x.n", 0},
			{"select x.g, x.n from (" + groups + ") as x order by x.n, x.g", 0},
			{"select x.g, row_number() over (order by x.n, x.g) as r from (" + groups + ") as x order by x.g", 0},
			{"select x.g, count(*) over () as c from (" + groups + ") as x order by x.g", 0},
			{"select x.g, x.n from (" + groups + ") as x order by random()", 0},
			{"select distinct x.n from (" + groups + ") as x order by x.n", 0},
			{"with x as (" + groups + ") select t.k, x.n from t join x on x.g = t.k where t.k < 5 order by t.k", 0},
			{"select count(*) as c from (select g from t group by g union all select g from t group by g) as x", 0},
			{"select k from one where k < 5 and k in (select g from t group by g) order by k", 0},
			{"select x.g, x.n from (" + groups + " order by g limit 3) as x order by x.n, x.g", 1},
			{"select k, (select count(*) from t group by g order by g limit 1) as x from one where k = 0", 1},
		} {
			before := counts.OneByOne.Load()
			got := i.queryValues(test.src, nil)
			is.Equal(t, "", got.err, test.src, got.message)
			is.Equal(t, test.oneByOne, counts.OneByOne.Load()-before, test.src)
		}
	})

	t.Run("should drop fewer rows than the caller took who stops without a LIMIT, and none after one row", func(t *testing.T) {
		i, _ := serve(t, false)
		counts := i.e.PoisonReads()
		defer i.forms.Force(nil)
		i.forms.Force(new(false))
		for _, src := range []string{
			"select k from t order by k", "select k from t where g >= 0 order by g, k", "select g, count(*) as n from t group by g order by g",
			"select t.k, u.n from t join u on u.t = t.k order by t.k, u.t, u.n", "select t.k, one.k from t join one on one.k = t.k order by t.k",
		} {
			for _, take := range []int{1, 2, 3, 4, 7, 8, 10} {
				before := counts.Dropped.Load()
				rows, err := i.c.QueryNamed(t.Context(), src, nil)
				is.NotError(t, err)
				rows.Lend()
				for range take {
					row, err := rows.Next()
					is.NotError(t, err, src)
					is.True(t, row != nil)
				}
				is.NotError(t, rows.Close())
				dropped := counts.Dropped.Load() - before
				limit := int64(take - 1)
				if strings.Contains(src, "group by") {
					// A group takes ten rows, and one of the next group.
					limit = int64(10 * take)
				}
				is.True(t, dropped <= limit, fmt.Sprint(src, ": ", dropped, " dropped after ", take))
			}
		}
	})
}

// lentTexts draws the texts of [runLent].
type lentTexts struct {
	r *rand.Rand
}

func (d lentTexts) pick(of ...string) string { return of[d.r.IntN(len(of))] }

func (d lentTexts) one(in int) bool { return d.r.IntN(in) == 0 }

// index draws the columns of an index of t1 or t2.
func (d lentTexts) index(name string) string {
	table := d.pick("t1", "t2")
	columns := []string{"g", "k", "a", "b", "c"}
	d.r.Shuffle(len(columns), func(i, j int) { columns[i], columns[j] = columns[j], columns[i] })
	columns = columns[:1+d.r.IntN(3)]
	for i := range columns {
		columns[i] += d.pick("", "", " desc")
	}
	return fmt.Sprintf("create index %v on %v (%v)", name, table, strings.Join(columns, ", "))
}

// condition on a column of the table with the alias, whose value is a parameter that arg counts.
func (d lentTexts) condition(alias string, arg func(class byte) string) string {
	column := d.pick("g", "g", "k", "k", "a", "a", "b", "c")
	if d.one(10) {
		return alias + column + d.pick(" is null", " is not null")
	}
	return alias + column + d.pick(" = ", " = ", " >= ", " > ", " < ", " <= ", " <> ") + arg(column[0])
}

// read draws a select with its arguments, and what it is.
func (d lentTexts) read() (src string, args func() []any, kinds []string) {
	var classes []byte
	arg := func(class byte) string {
		classes = append(classes, class)
		return fmt.Sprint("?", len(classes))
	}
	args = func() []any {
		values := make([]any, len(classes))
		for i, class := range classes {
			if values[i] = d.value(class); class == 'l' {
				// Half of them end a short read too.
				values[i] = int64(d.r.IntN([]int{50, 9}[d.r.IntN(2)]))
			}
		}
		return values
	}
	aliases := []string{"x"}
	from := d.pick("t1", "t2") + " as x"
	if d.one(4) {
		kinds = append(kinds, "range")
	} else {
		kind := "join"
		for _, alias := range []string{"y", "z"}[:1+d.r.IntN(5)/4] {
			join := " join "
			if d.one(3) {
				join, kind = " left join ", "left join"
			}
			outer := aliases[d.r.IntN(len(aliases))]
			on := alias + d.pick(".g = ", ".k = ", ".a = ") + outer + d.pick(".g", ".k", ".a")
			if d.one(3) {
				on = fmt.Sprintf("%v.b = %v.b", alias, outer)
			}
			for d.one(2) {
				if d.one(2) {
					on += " and " + d.condition(alias+".", arg)
				} else {
					on += " and " + alias + d.pick(".g = ", ".k = ", ".a >= ", ".k > ") + outer + d.pick(".g", ".k", ".a")
				}
			}
			from += join + d.pick("t1", "t2") + " as " + alias + " on " + on
			aliases = append(aliases, alias)
		}
		if len(aliases) == 3 {
			kinds = append(kinds, "chain")
		}
		kinds = append(kinds, kind)
	}
	var where []string
	named := map[string]bool{}
	pinned := ""
	if d.one(2) {
		pinned = d.pick("g", "k")
		where = append(where, "x."+pinned+" = "+arg(pinned[0]))
		kinds = append(kinds, "pinned")
	}
	for d.one(2) {
		where = append(where, d.condition(aliases[d.r.IntN(len(aliases))]+".", arg))
	}
	from = " from " + from
	if len(where) > 0 {
		from += " where " + strings.Join(where, " and ")
	}
	column := func() string { return aliases[d.r.IntN(len(aliases))] + d.pick(".g", ".k", ".a", ".b", ".c") }
	switch d.r.IntN(8) {
	case 0:
		return fmt.Sprintf("select count(*), count(%v), min(%v), max(%v)%v", column(), column(), column(), from), args, append(kinds, "aggregate")
	case 1:
		by := column()
		src = fmt.Sprintf("select %v, count(*), max(%v)%v group by %v order by %v", by, column(), from, by, by)
		if kinds = append(kinds, "groups"); d.one(3) {
			src += " limit " + arg('l')
			kinds = append(kinds, "limit")
		}
		return src, args, kinds
	}
	list := []string{column()}
	for d.r.IntN(3) > 0 {
		list = append(list, column())
	}
	for i := range list {
		list[i] += fmt.Sprint(" as v", i)
	}
	// The keys of every table give the rows one order alone. Each goes one way, and can lack the column that is pinned.
	var order []string
	if d.one(3) {
		by := column()
		named[by] = true
		order = append(order, by+d.pick("", " desc"))
		kinds = append(kinds, "by another column")
	}
	for i, alias := range aliases {
		key, way := []string{"g", "k"}, d.pick("", "", " desc")
		if d.one(6) {
			key = []string{"k", "g"}
		}
		if way != "" {
			kinds = append(kinds, "backward")
		}
		for _, name := range key {
			if by := alias + "." + name; !named[by] && (i > 0 || name != pinned || d.one(2)) {
				order = append(order, by+way)
			}
		}
	}
	src = "select " + strings.Join(list, ", ") + from + " order by " + strings.Join(order, ", ")
	if d.one(3) {
		src += " limit " + arg('l')
		kinds = append(kinds, "limit")
	}
	return src, args, kinds
}

// value of a column: few values, so that many rows have the same.
func (d lentTexts) value(class byte) any {
	switch {
	case d.one(9):
		return nil
	case class == 'b':
		return d.pick("", "a", "b", "ab", strings.Repeat("a", 90), strings.Repeat("b", 3000))
	case class == 'c':
		return []float64{0, -1.5, 2, 1e300}[d.r.IntN(4)]
	}
	return d.r.Int64N(7) - 1
}

// runLent runs one seed of [TestEngine_lentRows]: selects, each several times with other arguments, outside a transaction, in one
// that reads, and in one that writes, between writes and changes of the schema, half of them in a transaction that is rolled
// back. It counts in reached what it reached, and gives the first answer that is wrong, after its kind, or an empty text.
func runLent(t *testing.T, seed uint64, options engine.Options, reached map[string]int) string {
	t.Helper()
	i := newInstanceBuffered(t, options, 0, seed+1)
	i.asWritten, i.planted = true, options != engine.Options{}
	counts := i.e.PoisonReads()
	d := lentTexts{rand.New(rand.NewPCG(seed, 3))}
	o := newOracle(t)
	defer func() {
		i.end()
		o.close()
	}()
	lent := false
	// write runs src in both, which have to agree on the error.
	write := func(src string, args ...any) string {
		got, expected := i.execValues(src, values(args)), o.run(t, src, args...)
		if got.err != expected.err && (got.err != "not supported" || expected.err == "") {
			return fmt.Sprintf("a write: %v gives %q (%v), and SQLite %q", src, got.err, got.message, expected.err)
		}
		return ""
	}
	insert := func(table string) string {
		k, g := d.r.Int64N(60), d.r.Int64N(5)
		return write("insert into "+table+" (k, g, a, b, c) values (?, ?, ?, ?, ?) on conflict do nothing", k, g, d.value('a'), d.value('b'), d.value('c'))
	}
	for _, table := range []string{"t1", "t2"} {
		key := d.pick("g, k", "g, k", "k, g")
		if violation := write("create table " + table + " (k int, a int, b text, g int, c real, primary key (" + key + ")) strict, without rowid"); violation != "" {
			return violation
		}
		rows := 1 + d.r.IntN(12)
		if d.one(3) {
			rows = 90
		}
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", o.run(t, "begin").err)
		for range rows {
			if violation := insert(table); violation != "" {
				return violation
			}
		}
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, "", o.run(t, "commit").err)
	}
	// Most joins find a lookup, whatever the changes do.
	for n, columns := range []string{"g, k", "a", "b", "k"} {
		for _, table := range []string{"t1", "t2"} {
			if d.one(4) {
				continue
			}
			if violation := write(fmt.Sprintf("create index %v_%v on %v (%v)", table, n, table, columns)); violation != "" {
				return violation
			}
		}
	}
	// The texts come again between the changes, and so does what the engine keeps of them.
	type text struct {
		src   string
		args  func() []any
		kinds []string
	}
	texts := make([]text, 12)
	for n := range texts {
		texts[n].src, texts[n].args, texts[n].kinds = d.read()
	}
	read := func(n int, where string) string {
		for range n {
			text := texts[d.r.IntN(len(texts))]
			args := text.args()
			reached["reads"]++
			dropped := counts.Dropped.Load()
			got, expected := i.queryValues(text.src, values(args)), o.run(t, text.src, args...)
			lent = i.lends
			if got.err == "not supported" {
				reached["refused"]++
				continue
			}
			if got.String() != expected.String() {
				kind := "other rows"
				if got.err != "" || expected.err != "" {
					kind = "another error"
				}
				return fmt.Sprintf("%v: %v with %.60v %v gives %.600v (%v), and SQLite %.600v (%v)", kind, text.src, args, where, got, got.message, expected, expected.message)
			}
			if got.err != "" {
				reached["error"]++
				continue
			}
			if n := counts.Dropped.Load() - dropped; n > 0 {
				return fmt.Sprintf("rows read past the end: %v with %.60v %v reads %v rows that it does not give", text.src, args, where, n)
			}
			reached[where]++
			for _, kind := range text.kinds {
				reached[kind]++
			}
			if lent {
				reached["lent"]++
			}
			if a := got.access; a != nil {
				if a.Index != "" {
					reached["index"]++
				}
				if a.Delivered {
					reached["delivered"]++
					if lent && slices.Contains(text.kinds, "limit") && len(got.rows) > 0 {
						reached["delivered under a limit"]++
					}
				}
				if a.Sorted {
					reached["sorted"]++
				}
			}
			if slices.ContainsFunc(args, func(v any) bool { return v == nil }) || got.null {
				reached["NULL"]++
			}
			if len(got.rows) > 1 {
				reached["more than one row"]++
			}
			if len(got.rows) > 32 {
				reached["more than 32 rows"]++
			}
		}
		return ""
	}
	// change the rows or the schema.
	change := func() (string, string) {
		name := d.pick("i1", "i2")
		switch d.r.IntN(10) {
		case 0, 1, 2:
			return "index created", write(d.index(name))
		case 3:
			return "index dropped", write("drop index " + name)
		case 4:
			return "schema", write("alter table " + d.pick("t1", "t2") + " add column v9 int not null default 7")
		case 5:
			return "schema", write("alter table " + d.pick("t1", "t2") + " drop column v9")
		case 6:
			return "write", write("delete from "+d.pick("t1", "t2")+" where k = ?", d.r.Int64N(12))
		case 7:
			return "write", write("update "+d.pick("t1", "t2")+" set a = ?, b = ? where g = ?", d.value('a'), d.value('b'), d.r.Int64N(5))
		}
		return "write", insert(d.pick("t1", "t2"))
	}
	for range 10 {
		if violation := read(12, "outside a transaction"); violation != "" {
			return violation
		}
		if d.one(3) {
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			violation := read(8, "read transaction")
			is.NotError(t, i.c.Commit(t.Context()))
			if violation != "" {
				return violation
			}
		}
		undone, within := d.one(3), d.one(2)
		if undone || within {
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", o.run(t, "begin").err)
		}
		what, violation := change()
		if violation == "" && (undone || within) {
			violation = read(6, "write transaction")
		}
		switch {
		case undone:
			is.NotError(t, i.c.Rollback(t.Context()))
			is.Equal(t, "", o.run(t, "rollback").err)
			is.Equal(t, "", o.run(t, "select count(*) from sqlite_schema").err)
			what = "rolled back"
		case within:
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, "", o.run(t, "commit").err)
		}
		if violation != "" {
			return violation
		}
		reached[what]++
	}
	return ""
}

// TestEngine_lentRows_plantedBugs runs the seeds of [TestEngine_lentRows] with each planted bug of rows that are lent and of lookups
// that share a cursor, until two of them have found it. With S4QL_ENGINE_SIM_SEEDS, it runs that many seeds of each, and logs how
// many find it and the fewest that do of 100 in a row.
func TestEngine_lentRows_plantedBugs(t *testing.T) {
	seeds, night := simSeeds(t, 100), os.Getenv("S4QL_ENGINE_SIM_SEEDS") != ""
	for _, bug := range []string{"aliasSorted", "resolvedLent", "joinLookupKept", "readsPastLimit"} {
		finds := "other rows"
		if bug == "readsPastLimit" {
			finds = "rows read past the end"
		}
		t.Run(bug, func(t *testing.T) {
			var found []int
			kinds, first := map[string]int{}, map[string]string{}
			for seed := range seeds {
				var options engine.Options
				options.Plant(bug)
				violation := runLent(t, seed, options, map[string]int{})
				if violation == "" {
					continue
				}
				kind, _, _ := strings.Cut(violation, ":")
				if kinds[kind]++; first[kind] == "" {
					first[kind] = fmt.Sprint("seed ", seed, ": ", violation)
				}
				if kind != finds {
					continue
				}
				if found = append(found, int(seed)); len(found) == 2 && !night {
					break
				}
			}
			fewest := len(found)
			for from := 0; from+100 <= int(seeds); from++ {
				low, _ := slices.BinarySearch(found, from)
				high, _ := slices.BinarySearch(found, from+100)
				fewest = min(fewest, high-low)
			}
			t.Logf("%v of %v seeds find %v, at least %v of any 100 in a row: %v", len(found), seeds, bug, fewest, kinds)
			for _, kind := range slices.Sorted(maps.Keys(first)) {
				t.Logf("%.700v", first[kind])
			}
			is.True(t, len(found) >= 2, bug)
			is.Equal(t, 1, len(kinds), bug)
		})
	}
}
