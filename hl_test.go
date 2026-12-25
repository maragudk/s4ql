package s4ql_test

import (
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"maragu.dev/is"
)

func TestHLPublic(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("HL_N"))
	four, writes, failures, reads := 0, 0, 0, 0
	for seed := range n {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(uint64(seed), 5))
			w := newWorld(t)
			o := newOracle(t)
			var log []string
			pick := func(vs ...any) any { return vs[r.IntN(len(vs))] }
			ints := func() any {
				return pick(int64(0), int64(1), int64(2), int64(3), int64(math.MaxInt64), int64(math.MinInt64), nil)
			}
			reals := func() any { return pick(0.0, math.Copysign(0, -1), 1.0, 1.5, 9007199254740992.0, 1e300, 5e-324, nil) }
			texts := func() any { return pick("", "a", "é", "e\u0301", "it's", "\U0001F600", nil) }
			blobs := func() any { return pick([]byte{}, []byte{0}, []byte("a"), []byte{0xff, 0}, nil) }
			cols := []string{"u", "f", "s", "b"}
			value := map[string]func() any{"u": ints, "f": reals, "s": texts, "b": blobs, "n": ints, "g": reals, "x": texts}
			queries := []string{"select * from t", "select f, typeof(f), count(*) from t group by f", "select k, j from t where s is null or s = ''"}
			check := func(db *sql.DB, what string) {
				for _, q := range queries {
					want, _ := o.rows(t, q)
					got, err := rowsInOrder(t, db, q)
					is.NotError(t, err)
					slices.Sort(want)
					slices.Sort(got)
					is.EqualSlice(t, want, got, fmt.Sprintf("%v: %v\n%v", what, q, log))
					reads++
				}
			}
			caches := []string{"a", "b"}
			db := w.serve(t, "a")
			run := func(q interface {
				querier
			}, src string, args ...any) {
				log = append(log, fmt.Sprintf("%v %#v\n", src, args))
				got, err := rowsInOrder(t, q, src, args...)
				want, serr := o.rows(t, src, args...)
				writes++
				if serr != nil {
					failures++
					is.True(t, err != nil, fmt.Sprintf("SQLite: %v\n%v", serr, log))
					is.Equal(t, serr.Error(), err.Error(), fmt.Sprint(log))
					return
				}
				is.NotError(t, err, fmt.Sprint(log))
				slices.Sort(want)
				slices.Sort(got)
				is.EqualSlice(t, want, got, fmt.Sprint(log))
			}
			run(db, "create table t (k int, j text, u int unique, f real, s text not null default 'd', b blob, primary key (k, j), unique (f, s)) strict, without rowid")
			step := func(q querier) {
				c := cols[r.IntN(len(cols))]
				k, j := int64(r.IntN(4)), pick("", "p", "q")
				switch r.IntN(8) {
				case 0, 1, 2:
					run(q, "insert into t (k, j, u, f, s, b) values (?, ?, ?, ?, ?, ?), (?, ?, ?, ?, 'z', ?) returning *", k, j, ints(), reals(), texts(), blobs(), int64(r.IntN(4)), pick("", "p", "q"), ints(), reals(), blobs())
				case 3:
					run(q, "insert into t (k, j, u, f) values (?, ?, ?, ?) on conflict (k, j) do update set u = excluded.u, f = excluded.f returning k, u, f", k, j, ints(), reals())
				case 4:
					run(q, "update t set "+c+" = ? where k = ? and j = ?", value[c](), k, j)
				case 5:
					run(q, "update t set k = ? where k = ? and j = ?", int64(r.IntN(4)), k, j)
				case 6:
					run(q, "delete from t where k = ? and j <> ? returning *", k, j)
				case 7:
					switch len(cols) {
					case 4:
						run(q, "alter table t add column n int default 9223372036854775807")
						cols = append(cols, "n")
					case 5:
						run(q, "alter table t add column g real not null default 2.0")
						cols = append(cols, "g")
					case 6:
						run(q, "alter table t add column x text default ''")
						cols = append(cols, "x")
						queries = append(queries, "select n, g, x from t where x = '' and g = 2.0")
					default:
						run(q, "update t set "+c+" = ?", value[c]())
					}
				}
			}
			for range 12 {
				for range 1 + r.IntN(4) {
					if r.IntN(3) > 0 {
						step(db)
						continue
					}
					before := slices.Clone(cols)
					tx, err := db.BeginTx(t.Context(), nil)
					is.NotError(t, err)
					o.exec(t, "begin")
					beforeQueries := slices.Clone(queries)
					for range r.IntN(6) {
						step(tx)
					}
					if r.IntN(3) == 0 {
						is.NotError(t, tx.Rollback())
						o.exec(t, "rollback")
						cols, queries = before, beforeQueries
						log = append(log, "rollback\n")
					} else {
						is.NotError(t, tx.Commit())
						o.exec(t, "commit")
						log = append(log, "commit\n")
					}
				}
				check(db, "live")
				is.NotError(t, db.Close())
				if r.IntN(3) == 0 {
					db = w.serve(t, fmt.Sprint("cold", four))
					check(db, "cold")
					is.NotError(t, db.Close())
				}
				caches[0], caches[1] = caches[1], caches[0]
				db = w.serve(t, caches[0])
				check(db, "kept")
				four++
			}
			is.NotError(t, db.Close())
		})
	}
	t.Log("handovers", four, "writes", writes, "failures", failures, "reads", reads)
}
