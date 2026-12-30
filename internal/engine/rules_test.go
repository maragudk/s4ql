package engine_test

import (
	"fmt"
	"log/slog"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

// readsSetUp is the table of the tests of the rules by which a statement reads: rows with NULL and with ties in every column
// of a prefix g, with an index in each direction, and a prefix of NULL alone.
var readsSetUp = []string{
	"create table t (k int primary key, g int not null, v int, s text, r real) strict, without rowid",
	"create index t_gv on t (g, v)",
	"create index t_gs on t (g, s desc)",
	"insert into t values (1, 1, null, null, 1.5), (2, 1, 3, 'c', 2.5), (3, 1, 3, 'a', null), (4, 1, 9, 'c', 4.5), (5, 1, 7, 'b', 0.5)",
	"insert into t values (6, 2, null, null, 1.5), (7, 2, null, null, 7.5)",
	"insert into t values (8, 4, 1, 'x', 1.5), (9, 4, 2, 'y', 1.5)",
	"create table u (g int primary key, a int not null) strict, without rowid",
	"insert into u values (1, 10), (2, 20), (3, 30)",
}

// readDuo is a [duo] whose engine logs to the events, with the statements of setup run on both.
func readDuo(t *testing.T, setup ...string) (*duo, *events) {
	t.Helper()
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range setup {
		d.run(src).ok()
	}
	return d, h
}

// readCase is a statement with its arguments, how it reads each table, and how many rows it reads from the cache.
type readCase struct {
	src  string
	args []any
	want string
}

// checkReads runs each case on the engine and SQLite, which must give the same answer, and compares how the engine read.
func checkReads(t *testing.T, d *duo, h *events, cases []readCase) {
	t.Helper()
	for _, c := range cases {
		got := d.run(c.src, c.args...)
		is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		e, _ := h.last(t)
		is.Equal(t, c.want, fmt.Sprintf("%v: %v", e[engine.AttrReads], e[engine.AttrRowsRead]), fmt.Sprint(c.src, " with ", c.args))
	}
}

func TestEngine_reads(t *testing.T) {
	t.Run("should say how the statement reads each table, by which key, and whether the index covers it", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select * from t order by k", nil, "t scan primary_key: 9"},
			{"select * from t where k = 1", nil, "t row: 1"},
			{"select * from t where k = ?", []any{nil}, "t none: 0"},
			{"select * from t where g = 1 order by k", nil, "t search t_gv: 5"},
			{"select * from t where k in (1, 2) order by k", nil, "t search primary_key: 2"},
			{"select * from t where g = 1 and v > 3 order by k", nil, "t range t_gv: 2"},
			{"select * from t where k > 7 order by k", nil, "t range primary_key: 2"},
			{"select g, v from t order by g, v, k", nil, "t scan t_gv covering: 9"},
			{"select u.a, t.v from u join t on t.g = u.g order by u.g, t.k", nil, "u scan primary_key,t search t_gv covering: 10"},
			{"select a, (select max(v) from t where t.g = u.g) from u order by g", nil, "u scan primary_key,t end t_gv covering: 5"},
			{"with c as (select g, count(*) as n from t where v = 3 group by g) select n from c order by g", nil, "t scan t_gv covering: 9"},
		})
	})

	t.Run("should read as the text of the statement says where it is one of several", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		const src = "select v from t where g = 1 order by v, k"
		d.run(src).ok()
		alone, _ := h.last(t)
		is.Equal(t, "t search t_gv covering", alone[engine.AttrReads])
		// The names of a statement beside it are not its own.
		_, err := d.i.c.ExecAll(t.Context(), "select r from t order by k; "+src)
		is.NotError(t, err)
		e, _ := h.last(t)
		is.Equal(t, alone[engine.AttrReads], e[engine.AttrReads])
	})

	t.Run("should say the same of a write that a read-only transaction refuses", func(t *testing.T) {
		d, h := readDuo(t, "create table w (k int primary key, v int) strict, without rowid", "create index w_v on w (v)",
			"insert into w values (1, 2), (3, 4)")
		// A write uses whole rows, which this index holds.
		const src = "delete from w where v = 5"
		d.run(src).ok()
		ran, _ := h.last(t)
		is.Equal(t, "w search w_v covering", ran[engine.AttrReads])
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		is.True(t, d.i.exec(src).err != "")
		refused, _ := h.last(t)
		is.Equal(t, ran[engine.AttrReads], refused[engine.AttrReads])
		is.NotError(t, d.i.c.Rollback(t.Context()))
	})
}
