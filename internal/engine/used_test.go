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
			case "group", "spool", "body":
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
		{"select t.k, x.b from t join (select distinct b, s from t) as x on x.s = t.s order by t.k, x.b", false, false},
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
