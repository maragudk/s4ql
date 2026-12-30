package engine_test

import (
	"cmp"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/engine"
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
