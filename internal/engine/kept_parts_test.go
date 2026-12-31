package engine_test

import (
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// Run the same trials with each fault and without one. A trial earns
// credit only for the difference that its change should expose.
func TestEngine_keptParts_plantedBugs(t *testing.T) {
	trials := []struct{ bug, sql, change string }{
		{"resolvedTableKept", "select * from a where k = ?", "alter table a add column extra int not null default 7"},
		{"resolvedIndexKept", "select k from a where k >= ? order by v limit 0", "drop index ia"},
		{"resolvedDrop", "select k from a where k >= ? order by k limit 0", "drop table a"},
		{"resolvedPartIndex", "select k, (select max(x) from b where x >= ?) from a order by k", "create index ib on b(x)"},
		{"resolvedTypes", "select v + ? from a where k = 99", ""},
		{"resolvedCheck", "select j from b where x = ? order by j limit 0", ""},
		{"resolvedItems", "select k + ?, (select max(x) from b) from a order by k", ""},
	}
	seeds := simSeeds(t, 100)
	for n := -1; n < len(trials); n++ {
		name := "control"
		var options engine.Options
		if n >= 0 {
			name = trials[n].bug
			options.Plant(name)
		}
		t.Run(name, func(t *testing.T) {
			i := newInstanceBuffered(t, options, 0, 1)
			i.asWritten = true
			for _, sql := range []string{"create table a (k int primary key, v int not null) strict, without rowid", "create table b (j int primary key, x int not null) strict, without rowid", "insert into a values (1, 21), (2, 22)", "insert into b values (1, 3), (2, 4)", "create unique index ia on a(v)"} {
				is.Equal(t, "", i.exec(sql).err)
			}
			other := i.e.Conn()
			defer func() { is.NotError(t, other.Close(t.Context())) }()
			found := 0
			for seed := range seeds {
				r := rand.New(rand.NewPCG(seed, 0))
				at := r.IntN(len(trials))
				trial := trials[at]
				arg := 1 + r.IntN(2)
				i.e.ForgetTexts()
				for _, c := range []*engine.Conn{i.c, other} {
					_, err := runText(t, c, trial.sql, arg)
					is.NotError(t, err, trial.sql)
				}
				is.True(t, i.e.TextsHaveResolution(trial.sql), trial.sql)
				if trial.change != "" {
					is.NotError(t, i.c.Begin(t.Context()))
					_, err := runText(t, i.c, trial.change)
					is.NotError(t, err)
				}
				var violation bool
				switch trial.bug {
				case "resolvedItems":
					rows, err := i.c.Query(t.Context(), trial.sql, integers([]int64{int64(arg)})...)
					is.NotError(t, err)
					_, err = runText(t, other, trial.sql, arg+1+r.IntN(10))
					is.NotError(t, err)
					for row, err := range rows.All() {
						is.NotError(t, err)
						arg++
						violation = violation || row[0].GetInteger() != int64(arg)
					}
				case "resolvedPartIndex":
					rows, err := i.c.Query(t.Context(), trial.sql, integers([]int64{int64(arg)})...)
					is.NotError(t, err)
					for _, err := range rows.All() {
						is.NotError(t, err)
					}
					violation = !strings.Contains(strings.Join(rows.Readings(), " "), " ib")
				case "resolvedCheck", "resolvedTypes":
					_, err := runText(t, i.c, trial.sql, fmt.Sprint(arg))
					violation = err == nil
				case "resolvedTableKept":
					rows, err := runText(t, i.c, trial.sql, arg)
					is.NotError(t, err)
					violation = len(rows) == 1 && strings.Count(rows[0], ",") == 1
				default:
					_, err := runText(t, i.c, trial.sql, arg)
					violation = err == nil
				}
				if trial.change != "" {
					is.NotError(t, i.c.Rollback(t.Context()))
				}
				if violation {
					switch {
					case n == at:
						found++
					case name == "resolvedIndexKept" && trial.bug == "resolvedPartIndex", name == "resolvedTypes" && trial.bug == "resolvedCheck":
						// The wider fault also breaks the narrower trial. Count only its own.
					default:
						t.Fatalf("seed %d with %s found %s", seed, name, trial.bug)
					}
				}
			}
			i.e.ForgetTexts()
			if n >= 0 {
				t.Logf("%d of %d seeds find %s", found, seeds, name)
				is.True(t, uint64(found)*20 > seeds, name)
			}
		})
	}
}

// TestEngine_keptProfiles follows a generated sequence of each profile.
// Repeat one deterministic read or write in eight. Each trial starts in
// the same state, also for writes. A run with the cache off is the control for
// each set of arguments, including in the middle of changing the schema.
// Even profiles with no parameters try one parameterized subquery against
// the first table they create.
func TestEngine_keptProfiles(t *testing.T) {
	var eligible, sampled, kept, changed, ddl int
	for _, profile := range stmttest.Profiles {
		t.Run(profile.Name, func(t *testing.T) {
			seed := profile.Seed(0)
			q := newSequence(t, seed)
			i := newInstanceBuffered(t, engine.Options{}, 0, seed)
			i.asWritten = true
			other := i.e.Conn()
			defer func() { is.NotError(t, other.Close(t.Context())) }()
			probe := false
			for range max(80, q.OpeningLen()) {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if err != nil || s == nil {
					continue
				}
				args := values(c.Args)
				var table string
				switch s := s.(type) {
				case *stmt.Select:
					if names := s.Tables(); len(names) > 0 {
						table = names[0].Value
						if strings.HasPrefix(strings.ToLower(table), "sqlite_") {
							table = ""
						}
					}
				case *stmt.Update:
					table = s.Table.Value
				case *stmt.Delete:
					table = s.Table.Value
				case *stmt.Insert:
					table = s.Table.Value
				default:
					a := i.execValues(c.Src, args)
					if ct, ok := s.(*stmt.CreateTable); ok && !probe && a.err == "" {
						table = ct.Table.Value
						src := "select (select count(*) from " + keptName(table) + " where ? is not null)"
						probe = compareKept(t, i, other, src, table, integers([]int64{1}))
					}
					continue
				}
				low := strings.ToLower(c.Src)
				if !slices.ContainsFunc([]string{"random", "now", "date", "time", "current", "changes("}, func(word string) bool { return strings.Contains(low, word) }) {
					eligible++
					if crc32.ChecksumIEEE([]byte(c.Src))%8 == 0 {
						sampled++
						if compareKept(t, i, other, c.Src, table, args) {
							kept++
							if len(args) != 0 {
								changed++
							}
							if table != "" {
								ddl++
							}
						}
					}
				}
				if _, read := s.(*stmt.Select); !read {
					i.execValues(c.Src, args)
				}
			}
			if !probe {
				// Some openings have only calls of several statements.
				is.Equal(t, "", i.exec("create table kept_probe (k int primary key) strict, without rowid").err)
				is.True(t, compareKept(t, i, other, "select (select count(*) from kept_probe where ? is not null)", "kept_probe", integers([]int64{1})), profile.Name)
			}
		})
	}
	t.Logf("%d of %d deterministic calls sampled, %d kept, %d with parameters, %d with tables, plus %d parameterized probes", sampled, eligible, kept, changed, ddl, len(stmttest.Profiles))
}

func keptName(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// compareKept returns whether the text left a resolution for the third run.
func compareKept(t *testing.T, i *instance, other *engine.Conn, src, table string, args []*s4qlpb.Value) bool {
	t.Helper()
	var changes []string
	type outcome struct {
		answer answer
		table  []string
	}
	run := func(c *engine.Conn, args []*s4qlpb.Value, inspect bool) outcome {
		t.Helper()
		saved := i.c
		i.c = c
		defer func() { i.c = saved }()
		is.NotError(t, c.Begin(t.Context()))
		defer func() { is.NotError(t, c.Rollback(t.Context())) }()
		for _, change := range changes {
			_, err := runText(t, c, change)
			is.NotError(t, err, change, src)
		}
		a := i.queryCall(src, typedCall{src: src, args: args})
		if a.open {
			slices.Sort(a.rows)
		}
		out := outcome{answer: a}
		if inspect && table != "" && a.result.SetsChanges {
			// The change count and RETURNING can agree even if the stored row differs.
			i.e.WithoutTexts(func() {
				rows, err := runText(t, c, "select * from "+keptName(table)+" order by random()")
				is.NotError(t, err, src)
				slices.Sort(rows)
				out.table = rows
			})
		}
		return out
	}
	i.e.ForgetTexts()
	if a := run(i.c, args, false); a.answer.err != "" {
		return false
	}
	run(other, args, false)
	if !i.e.TextsHaveResolution(src) {
		return false
	}
	next := slices.Clone(args)
	for j, v := range args {
		switch {
		case v.HasInteger():
			next[j] = s4qlpb.Value_builder{Integer: new(v.GetInteger() ^ 1)}.Build()
		case v.HasReal():
			next[j] = s4qlpb.Value_builder{Real: new(v.GetReal() + 1)}.Build()
		case v.HasText():
			next[j] = s4qlpb.Value_builder{Text: new(v.GetText() + "x")}.Build()
		case v.HasBlob():
			next[j] = s4qlpb.Value_builder{Blob: append(slices.Clone(v.GetBlob()), 1)}.Build()
		default:
			next[j] = integers([]int64{1})[0]
		}
	}
	check := func(c *engine.Conn) {
		t.Helper()
		got := run(c, next, true)
		var want outcome
		i.e.WithoutTexts(func() { want = run(c, next, true) })
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s with %v after %v: kept %+v (%s), fresh %+v (%s)", src, next, changes, got, got.answer.message, want, want.answer.message)
		}
	}
	check(i.c)
	if table != "" {
		name := keptName(table)
		for _, change := range []string{"alter table " + name + " add column kept_extra int", "create index kept_ix on " + name + "(kept_extra)", "drop index kept_ix"} {
			changes = append(changes, change)
			check(other)
		}
		changes = nil
		check(i.c)
	}
	is.NotError(t, i.e.CheckTexts(), src)
	return true
}
