package engine_test

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

func TestEngine_direct(t *testing.T) {
	t.Run("should keep a select of columns with simple conditions whole for the types of its arguments, and no other", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, sql := range []string{
			"create table t1 (v1 int primary key, v2 int not null, v3 text, v4 real not null) strict, without rowid", "create unique index i1 on t1 (v2)",
			"insert into t1 values (1, 20, 'a', 0.5), (2, 10, null, 1.5), (3, 30, 'b', 0.0)",
		} {
			is.Equal(t, "", i.exec(sql).err)
		}
		for _, test := range []struct {
			sql    string
			args   []any
			direct bool
		}{
			{"select v2, v3 from t1 where v1 = ?", []any{1}, true},
			{"select * from t1 where v1 = 1", nil, true},
			{"select v3, v3 as v5 from t1 as a where a.v1 = ? and v3 is not null", []any{1}, true},
			{"select v1 from t1 where v1 > ? and v1 <= ? order by v1", []any{1, 3}, true},
			{"select v1 from t1 where v1 > ? order by v1 desc limit 1", []any{1}, true},
			{"select v1 from t1 where v2 >= ? order by v2 limit ?", []any{10, 2}, true},
			{"select v4 from t1 where v1 >= ? order by v1", []any{1}, true},
			{"select v4 from t1 where v1 >= ? order by v4, v1", []any{1}, true},
			{"select v4 as v5, v1 as v2 from t1 where v1 >= ? order by v5, v1", []any{1}, true},
			{"select v4 as v5 from t1 where v1 >= ? order by v5", []any{2}, true},
			{"select v1 + 1 from t1 where v1 = ?", []any{1}, false},
			{"select v1 from t1 where v1 = ? + 1", []any{1}, false},
			{"select v1 from t1 where v1 in (?, 2) order by v1", []any{1}, false},
			{"select v1 from t1 where v1 = ? or v2 = 10 order by v1", []any{1}, false},
			{"select v1 from t1 where v3 like ? order by v1", []any{"a%"}, false},
			{"select count(*) from t1 where v1 = ?", []any{1}, false},
			{"select distinct v3 from t1 where v1 >= ? order by v3", []any{1}, false},
			{"select a.v1 from t1 as a join t1 as b on a.v1 = b.v2 where a.v1 = ? order by a.v1, b.v1", []any{1}, true},
			{"select b.v3, a.v2 from t1 as a join t1 as b on b.v1 = a.v1 where a.v1 > ? order by a.v1", []any{1}, true},
			{"select b.v3, a.v2 from t1 as a join t1 as b on b.v1 = a.v1 where a.v1 > ? order by b.v3, a.v1 limit ?", []any{1, 1}, true},
			{"select * from t1 as a left join t1 as b on a.v2 = b.v1 and b.v4 > ? order by a.v1, b.v1", []any{0.5}, true},
			{"select a.v1, c.v3 from t1 as a join t1 as b on a.v1 = b.v1 left join t1 as c on c.v1 = b.v2 where a.v4 >= ? order by a.v1", []any{0.5}, true},
			{"select a.v1 + 1 from t1 as a join t1 as b on a.v1 = b.v1 where a.v1 = ?", []any{1}, false},
			{"select a.v1 from t1 as a join t1 as b on a.v1 = b.v1 where a.v1 + 1 = ? order by a.v1", []any{2}, false},
			{"select a.v1 from t1 as a join (select v1 from t1) as b on a.v1 = b.v1 where a.v1 = ?", []any{1}, false},
			{"select count(*) from t1 as a join t1 as b on a.v1 = b.v1 where a.v1 = ?", []any{1}, false},
			{"select v1 from t1 where v1 = ? order by random()", []any{1}, false},
			{"select v1 from t1 where v1 = (select min(v1) from t1 where v1 >= ?)", []any{1}, false},
		} {
			expected, err := runText(t, i.c, fmt.Sprint(test.sql, " -- anew"), test.args...)
			is.NotError(t, err, test.sql)
			for range 4 {
				got, err := runText(t, i.c, test.sql, test.args...)
				is.NotError(t, err, test.sql)
				is.EqualSlice(t, expected, got, test.sql)
				is.NotError(t, i.e.CheckTexts(), test.sql)
			}
			is.Equal(t, test.direct, i.e.DirectPlanOf(test.sql, values(test.args)) != nil, test.sql)
		}
	})

	t.Run("should give SQLite's answer, or that of the text read anew, for the arguments and the schema of each run", func(t *testing.T) {
		reached := map[string]int{}
		for seed := range simSeeds(t, 40) {
			if violation := runDirect(t, seed, engine.Options{}, reached); violation != "" {
				t.Fatalf("seed %v: %v", seed, violation)
			}
		}
		t.Log(reached)
		for _, what := range []string{"direct", "direct join", "rows", "refused", "too big", "schema", "schema that fails", "schema that is rolled back"} {
			is.True(t, reached[what] >= 20, fmt.Sprint(what, ": ", reached[what]))
		}
	})
}

// runDirect runs one seed of [TestEngine_direct]: reads by a key and of short ranges, on several connections, with arguments of
// every type and of lengths about the limit, between changes of the schema, half of them in a transaction that is rolled back. It counts
// in reached what it reached, and gives the first answer that is wrong, after its kind, or an empty text.
func runDirect(t *testing.T, seed uint64, options engine.Options, reached map[string]int) string {
	t.Helper()
	const limit = 1000
	reads := []string{
		"select * from t1 where v1 = ?1",
		"select v4, v1 from t1 where v1 = ?1 and v4 = ?2",
		"select v2 from t1 where v1 = ?1 and v2 is not null",
		"select v1, v3 from t1 where v2 = ?1",
		"select v1, v3 from t1 where v2 = ?1 order by v1",
		"select v1, v2 from t1 where v2 > ?1 order by v2 limit 3",
		"select v1, v2 from t1 where v1 >= ?1 and v1 < ?2 order by v1",
		"select v4, v5 from t1 where v4 >= ?1 order by v4, v1 limit ?2",
		"select v1 from t1 where v1 > ?1 order by v1 limit ?2",
		"select v1 from t1 where v1 <= ?1 order by v1 desc limit ?2",
		"select v3 from t1 where v3 >= ?1 and v5 <> ?2 order by v3, v1",
		"select v1, v5 from t1 where v5 = ?1 and v1 <> 3 order by v1",
		"select * from t1 where v4 = 'a' and v2 <= ?1 order by v2, v1",
		"select a.v3 as v9, a.v1 from t1 as a where a.v1 = ?1",
		"select v3 as v9, v1 as v2 from t1 where v1 > ?1 order by v9, v1 limit ?2",
		"select a.v1, b.v3 from t1 as a join t1 as b on b.v1 = a.v2 where a.v1 = ?1 order by a.v1",
		"select a.v4, b.v1, b.v2 from t1 as a join t1 as b on b.v2 = a.v2 where a.v1 >= ?1 and b.v4 = ?2 order by a.v1, b.v1",
		"select a.v1, b.v1 from t1 as a join t1 as b on a.v4 = b.v4 where b.v3 < ?1 order by b.v3, a.v1, b.v1 limit ?2",
		"select a.v1, b.v4 from t1 as a left join t1 as b on b.v1 = a.v2 and b.v4 = ?1 where a.v1 < ?2 order by a.v1 desc",
		"select * from t1 as a left join t1 as b on b.v2 = a.v1 where a.v1 > ?1 order by a.v1, b.v1 limit ?2",
		"select a.v1, c.v5 from t1 as a join t1 as b on b.v1 = a.v2 left join t1 as c on c.v2 = b.v1 and c.v3 is not null where a.v2 = ?1 order by a.v1, c.v1",
	}
	schema := []string{
		"create unique index i1 on t1 (v2)", "create index i1 on t1 (v4, v2 desc)", "create index i1 on t1 (v3)", "drop index i1", "drop index i1",
		"alter table t1 add column v6 int not null default 7", "alter table t1 drop column v6", "alter table t1 rename column v6 to v7", "alter table t1 rename column v7 to v6",
		"alter table t1 rename column v4 to v8", "alter table t1 rename column v8 to v4", "alter table t1 rename to t2", "alter table t2 rename to t1", "drop table t1",
		"create table t1 (v2 int, v1 int primary key, v4 text, v3 real, v5 blob) strict, without rowid",
	}
	i := newInstanceBuffered(t, options, limit, seed+1)
	i.asWritten, i.planted = true, options != engine.Options{}
	o := newOracle(t)
	o.lengthLimit(t, limit)
	conns := []*engine.Conn{i.c, i.e.Conn()}
	defer func() {
		i.c = conns[0]
		is.NotError(t, conns[1].Close(t.Context()))
		i.end()
		o.close()
	}()
	r := rand.New(rand.NewPCG(seed, 2))
	texts := []any{"", "a", "b", "ab", strings.Repeat("a", limit-900), strings.Repeat("a", limit), strings.Repeat("a", limit+1), strings.Repeat("b", 3*limit)}
	integer := func() any { return r.Int64N(12) - 1 }
	value := func() any {
		switch r.IntN(12) {
		case 0:
			return nil
		case 1:
			return []any{0.5, 2.0, 1e300, -3.5, math.Copysign(0, -1)}[r.IntN(5)]
		case 2, 3:
			return texts[r.IntN(len(texts))]
		case 4:
			return []byte(texts[r.IntN(len(texts))].(string))
		case 5:
			return []any{int64(math.MinInt64), int64(math.MaxInt64)}[r.IntN(2)]
		}
		return integer()
	}
	// write runs src in both, and gives the error that they agree on.
	write := func(src string, args ...any) (string, string) {
		got, expected := i.execValues(src, values(args)), o.run(t, src, args...)
		if got.err != expected.err && (got.err != "not supported" || expected.err == "") {
			return "", fmt.Sprintf("a write: %v gives %q (%v), and SQLite %q", src, got.err, got.message, expected.err)
		}
		return got.err, ""
	}
	fill := func() string {
		for key := range int64(9) {
			if r.IntN(5) == 0 {
				continue
			}
			args := []any{key, integer(), float64(r.IntN(8)) / 2, texts[r.IntN(4)], []byte(texts[r.IntN(4)].(string))}
			for n := range args[1:] {
				if r.IntN(8) == 0 {
					args[n+1] = nil
				}
			}
			if _, violation := write("insert into t1 (v1, v2, v3, v4, v5) values (?, ?, ?, ?, ?)", args...); violation != "" {
				return violation
			}
		}
		return ""
	}
	// change runs a change of the schema.
	change := func() (string, string) {
		src := schema[r.IntN(len(schema))]
		err, violation := write(src)
		if err == "" && strings.HasPrefix(src, "create table ") && violation == "" {
			violation = fill()
		}
		return err, violation
	}
	// read runs so many reads, each of which has to give the answer of its text read anew, and SQLite's unless that is refused.
	again := 0
	read := func(n int) string {
		for range n {
			src := reads[r.IntN(len(reads))]
			args := []any{value()}
			if strings.Contains(src, "?2") {
				args = append(args, value())
			}
			if strings.Contains(src, "limit ?") && r.IntN(4) > 0 {
				args[1] = integer()
			}
			reached["reads"]++
			plan := i.e.DirectPlanOf(src, values(args))
			got, expected := i.queryValues(src, values(args)), o.run(t, src, args...)
			if plan != nil && plan == i.e.DirectPlanOf(src, values(args)) {
				reached["direct"]++
				if strings.Contains(src, " join ") {
					reached["direct join"]++
				}
			}
			// Where s4ql is stricter than SQLite, only the text read anew shows what a run has to refuse.
			again++
			if anew := i.queryValues(fmt.Sprint(src, " -- ", again), values(args)); got.String() != anew.String() || got.message != anew.message {
				kind := "another error"
				switch {
				case got.err == "" && anew.err == "":
					kind = "other rows"
				case got.err == "":
					kind = "no error"
				case anew.err == "":
					kind = "an error"
				}
				return fmt.Sprintf("%v: %v with %.60v gives %v (%v), and its text read anew %v (%v)", kind, src, args, got, got.message, anew, anew.message)
			}
			if got.err == "not supported" {
				reached["refused"]++
				continue
			}
			if got.String() != expected.String() {
				return fmt.Sprintf("other than SQLite: %v with %.60v gives %v (%v), and SQLite %v (%v)", src, args, got, got.message, expected, expected.message)
			}
			switch {
			case strings.Contains(got.message, "too big"):
				reached["too big"]++
			case got.err == "" && len(got.rows) > 0:
				reached["rows"]++
			}
		}
		return ""
	}
	if _, violation := write(schema[len(schema)-1]); violation != "" {
		return violation
	}
	if violation := fill(); violation != "" {
		return violation
	}
	for range 12 {
		if o.run(t, "select v1 from t1 limit 0").err != "" {
			// Most of the reads have a table.
			i.c = conns[0]
			if err, violation := write("alter table t2 rename to t1"); violation != "" {
				return violation
			} else if err != "" {
				if _, violation := write(schema[len(schema)-1]); violation != "" {
					return violation
				}
				if violation := fill(); violation != "" {
					return violation
				}
			}
		}
		i.c = conns[r.IntN(len(conns))]
		if violation := read(25); violation != "" {
			return violation
		}
		i.c = conns[0]
		undone := r.IntN(2) == 0
		if undone {
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", o.run(t, "begin").err)
		}
		err, violation := change()
		if violation == "" && undone {
			violation = read(10)
		}
		if undone {
			is.NotError(t, i.c.Rollback(t.Context()))
			is.Equal(t, "", o.run(t, "rollback").err)
			is.Equal(t, "", o.run(t, "select count(*) from sqlite_schema").err)
		}
		switch {
		case violation != "":
			return violation
		case err != "":
			reached["schema that fails"]++
		case undone:
			reached["schema that is rolled back"]++
		default:
			reached["schema"]++
		}
	}
	return ""
}

// TestEngine_direct_plantedBugs runs the seeds of [TestEngine_direct] with each planted bug of what the runs of a select that is
// kept whole share, until two of them have found it by its own violation. With S4QL_ENGINE_SIM_SEEDS, it runs that many seeds of each, and logs how
// many find it and the fewest that do of 100 in a row.
func TestEngine_direct_plantedBugs(t *testing.T) {
	seeds, night := simSeeds(t, 100), os.Getenv("S4QL_ENGINE_SIM_SEEDS") != ""
	for _, test := range []struct {
		bug string
		// own are the kinds of the violations that show the bug.
		own []string
	}{
		{"resolvedValues", []string{"other rows"}},
		{"resolvedLimit", []string{"other rows"}},
		{"resolvedLengths", []string{"no error", "another error"}},
		{"resolvedTypes", []string{"no error", "an error", "another error", "other rows"}},
		{"resolvedIndexKept", []string{"no error", "an error", "another error"}},
		{"resolvedTableKept", []string{"other rows"}},
		{"resolvedRolledBack", []string{"no error", "another error", "an error", "other rows"}},
	} {
		t.Run(test.bug, func(t *testing.T) {
			var found []int
			kinds, first := map[string]int{}, map[string]string{}
			other, joins := 0, 0
			for seed := range seeds {
				var options engine.Options
				options.Plant(test.bug)
				violation := runDirect(t, seed, options, map[string]int{})
				if violation == "" {
					continue
				}
				kind, _, _ := strings.Cut(violation, ":")
				if kinds[kind]++; first[kind] == "" {
					first[kind] = fmt.Sprint("seed ", seed, ": ", violation)
				}
				if !slices.Contains(test.own, kind) {
					other++
					continue
				}
				if strings.Contains(violation, " join ") {
					joins++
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
			t.Logf("%v of %v seeds find %v, at least %v of any 100 in a row, %v of them in a join, and %v by another violation: %v", len(found), seeds, test.bug, fewest, joins, other, kinds)
			for _, kind := range slices.Sorted(maps.Keys(first)) {
				t.Logf("%.700v", first[kind])
			}
			is.True(t, len(found) >= 2, test.bug)
			is.True(t, other <= len(found), test.bug)
		})
	}
}
