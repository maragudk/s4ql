package engine_test

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func (p *pair) groupPlan(q *stmt.Select, args []any, path engine.Path) (stmttest.GroupPlan, []stmttest.TableColumn) {
	t, o := p.t, p.o
	t.Helper()
	table, cols := o.columns(t, q.Table.Value)
	_, ix := o.tableIndexes(t, table, cols)
	var forced *stmttest.Access
	switch {
	case path.Full:
		forced = &stmttest.Access{Full: true}
	case path.Primary || path.Index != "" && slices.ContainsFunc(ix, func(i stmttest.TableIndex) bool { return i.Name == path.Index }):
		if q.Where == nil {
			forced = &stmttest.Access{Full: path.Primary, Index: path.Index}
		} else {
			a, ok := p.forcedAccess(&stmt.Select{Table: q.Table, Where: q.Where}, args, path)
			is.True(t, ok)
			forced = &a.Access
		}
	}
	plan, err := stmttest.PlanGroups(q, args, cols, ix, forced, path.Sort)
	is.NotError(t, err)
	return plan, cols
}

// groupAccess checks the physical reversal separately from the rows it
// produced. A backward draw may reverse only a slice of the index key.
func groupAccess(plan stmttest.GroupPlan, a engine.Access, back bool) bool {
	want := plan.Access
	if plan.Computed || plan.Ranked {
		back = false
	}
	lo, hi := 0, 0
	if want.Sorted {
		if len(a.By) != len(plan.By) || a.Backward {
			return false
		}
		for i, b := range plan.By {
			if a.By[i].Position != b.Position || a.By[i].Descending != (b.Descending != (back && i >= plan.Explicit)) {
				return false
			}
		}
	} else if back && !plan.AtMostOne && len(want.Pins) < len(plan.By) {
		if plan.HasPrimary && plan.Explicit <= len(want.Pins) {
			want.Backward = true
		} else {
			lo, hi = plan.Explicit, len(plan.By)
		}
	}
	return want.Same(accessOf(a)) && a.ReverseFrom == lo && a.ReverseTo == hi
}

// groupDirection explains which part of the key disagrees with a
// backward draw. An explicit prefix can be pinned or still vary.
func groupDirection(p stmttest.GroupPlan, a engine.Access) string {
	if groupAccess(p, a, false) {
		switch {
		case p.Explicit == 0:
			return "ignored unordered draw"
		case p.Access.Sorted:
			return "forward suffix under sort"
		case len(p.Access.Pins) < p.Explicit:
			return "forward suffix under distinct prefix"
		default:
			return "forward suffix after pin"
		}
	}
	if p.Explicit > 0 {
		all := p
		all.Explicit = 0
		if groupAccess(all, a, true) {
			return "reversed explicit order"
		}
	}
	if a.Backward && !p.HasPrimary {
		p.HasPrimary = true
		if groupAccess(p, a, true) {
			return "reversed inputs within groups"
		}
	}
	return "unexpected grouped access"
}

func (p *pair) grouped(c stmttest.Call, q *stmt.Select, args []any, a answer, other bool) string {
	t := p.t
	t.Helper()
	path := p.i.e.ForcedPath()
	plan, cols := p.groupPlan(q, args, path)
	if c.Query && a.access == nil {
		return "grouped query reported no access"
	}
	// Exec does not expose Rows. Query records the draw independently
	// of the physical access, even if a point lookup needs no reversal.
	if c.Query && plan.Explicit < len(plan.By) && !path.Forward && !path.Backward && a.direction == "" {
		return "grouped query reported no direction"
	}
	var reasons []string
	for _, back := range []bool{false, true} {
		if plan.Explicit == len(plan.By) {
			if back {
				continue
			}
		} else if (path.Forward || a.direction == "forward") && back || (path.Backward || a.direction == "backward") && !back {
			continue
		}
		if a.access != nil && !groupAccess(plan, *a.access, back) {
			reason := fmt.Sprintf("backward %v: got access %+v, want %+v", back, *a.access, plan)
			if back {
				reason += ", " + groupDirection(plan, *a.access)
			}
			reasons = append(reasons, reason)
			continue
		}
		result, err := plan.Groups(c.Src, q, args, cols, back, math.MaxInt, p.walkQuery(nil))
		is.NotError(t, err, c.Src)
		var rows []string
		for _, row := range result.Queries {
			got := p.o.unlimited(t, row.SQL, row.Args...)
			is.Equal(t, "", got.err, row.SQL)
			rows = append(rows, got.rows...)
		}
		if len(rows) != result.Rows {
			t.Fatalf("%s: expected %d reference rows, got %v", c.Src, result.Rows, rows)
		}
		if f := result.Failure; f != nil {
			failure := a
			failure.before = nil
			if !gaveListed(failure, *f) {
				what := "by the rules of order the first failure is"
				if f.Op == stmt.ExprAggregate {
					what = "aggregate finalization requires"
				}
				reasons = append(reasons, fmt.Sprintf("backward %v: %s %v after %v, got %v after %v", back, what, f, rows, a.message, a.before))
				continue
			}
			if c.Query && !slices.Equal(a.before, rows) {
				reasons = append(reasons, fmt.Sprintf("backward %v: before %v got %v, and the rules, in their order, %v", back, f, a.before, rows))
				continue
			}
		} else if a.err != "" || c.Query && !slices.Equal(rows, a.rows) {
			reasons = append(reasons, fmt.Sprintf("backward %v: got %v (%v), and the rules, in their order, %v", back, a.rows, a.err, rows))
			continue
		}
		if !other && result.Failure != nil && a.err == "1/1: integer overflow" {
			p.aggOverflow = true
		}
		if why := p.listedColumns(c, a); why != "" {
			return why
		}
		if c.Query && !other {
			plan.GroupKinds(q, result, back, p.inTx && !p.readOnly && p.wrote, p.count)
		}
		return ""
	}
	return fmt.Sprintf("no matching group order: %v", reasons)
}

func (p *pair) groupedScalar(src string, s stmt.Statement, j int, q stmt.Select, args []any, other bool) ([]string, []stmttest.Failure, string, bool) {
	p.t.Helper()
	q = stmttest.ScalarGroups(src, q)
	e := p.i.e
	if other {
		e = p.other.e
	}
	plan, cols := p.groupPlan(&q, args, e.ForcedPath())
	result, err := plan.Groups(src, &q, args, cols, false, 2, p.walkQuery(nil))
	is.NotError(p.t, err)
	if result.Failure != nil {
		return nil, []stmttest.Failure{*result.Failure}, "final", false
	}
	switch result.Rows {
	case 0:
		return []string{"null"}, nil, "", true
	case 1:
		if !other {
			plan.RankedScalarKind(s, q, result, p.count)
		}
		row := result.Queries[0]
		got := p.o.unlimited(p.t, row.SQL, row.Args...)
		is.Equal(p.t, "", got.err, row.SQL)
		is.Equal(p.t, 1, len(got.rows))
		return []string{splitValues(p.t, got.rows[0])[0]}, nil, "", false
	default:
		return nil, []stmttest.Failure{stmttest.GroupCardinalityError(s, j)}, "", false
	}
}

func TestPair_groups(t *testing.T) {
	t.Run("should distinguish empty key-only scalars from single groups and reject an ignored draw", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{"create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for i, tail := range []string{" having count(*) > 1", " order by g limit 1"} {
			c := stmttest.Call{Src: "select k from t where k=(select g from t group by g" + tail + ")", Supported: true, Query: true}
			is.Equal(t, "", p.step(c), c.Src)
			is.Equal(t, i, y["reached: groups: scalar in SELECT one group"])
		}
		c := stmttest.Call{Src: "select g,count(*) from t group by g", Supported: true, Query: true}
		is.Equal(t, "", p.step(c))
		s, err := stmt.Check(c.Src)
		is.NotError(t, err)
		wrong := p.last
		wrong.direction = map[string]string{"forward": "backward", "backward": "forward"}[wrong.direction]
		is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "")
	})

	t.Run("should count only the groups and comparisons that the query reaches", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"create table t(k int primary key, s text) strict, without rowid",
			"insert into t values(1, 'A')",
			"insert into t values(2, 'a')",
			"insert into t values(3, null)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, tc := range []struct {
			src                           string
			pairs, nulls, misses, skipped int
		}{
			{"select s from t group by s order by s limit 2", 0, 0, 0, 0},
			{"select s from t group by s having s = 'other'", 0, 1, 0, 0},
			{"select s as part from t group by s order by part", 1, 1, 0, 0},
			{"select s from t where k=1 and s='other' group by s", 1, 1, 0, 0},
			{"select s from t where k=4 group by s", 1, 1, 1, 0},
			{"select s from t group by s having 1 = 0 order by s limit 0", 1, 1, 1, 0},
			{"select s from t group by s having 1 / (2 - 2) = 0 order by s limit 0", 1, 1, 1, 1},
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: tc.src, Supported: true, Query: true}), tc.src)
			is.Equal(t, tc.pairs, y["reached: groups: text keys differing only in case"], tc.src)
			is.Equal(t, tc.nulls, y["reached: groups: NULL HAVING comparison"], tc.src)
			is.Equal(t, tc.misses, y["reached: groups: point miss"], tc.src)
			is.Equal(t, tc.skipped, y["reached: groups: LIMIT 0 skips failing HAVING"], tc.src)
		}
	})

	t.Run("should credit filters and sort terms only when they decide an outcome", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"create table t(k int primary key,g int) strict, without rowid",
			"insert into t values(1,1)", "insert into t values(2,2)", "insert into t values(3,null)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		check := func(tail string, rejected, nulls, filtered, cut, desc, both int) {
			t.Helper()
			src := "select g+1, count(*) as n from t " + tail
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			for kind, want := range map[string]int{
				"aggregate HAVING rejects a group": rejected, "NULL aggregate HAVING rejects a group": nulls,
				"WHERE rejects an input": filtered, "aggregate LIMIT cuts groups": cut,
				"aggregate descending": desc, "aggregate and key order": both,
			} {
				is.Equal(t, want, y["reached: groups: "+kind], kind)
			}
		}
		check("where k >= 1 group by g+1 having count(*) > 0 order by n desc, g+1 limit 3", 0, 0, 0, 0, 0, 0)
		check("group by g+1 having g+1 is not null and count(*) > 0 order by g+1, n desc limit 1", 0, 0, 0, 1, 0, 0)
		check("group by g+1 having max(g) > 0 order by max(k) desc, g+1 limit 1", 1, 1, 0, 2, 1, 0)
		check("where k > 1 group by g+1 having max(k) > 2", 2, 1, 1, 2, 1, 0)
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t values(4,2)", Supported: true}))
		check("group by g+1 order by n desc, g+1", 2, 1, 1, 2, 2, 1)
		for i, key := range []string{"1 / (k - 5)", "1 / (k - 1)"} {
			src := "select count(*) from t group by " + key + " order by count(*), " + key + " limit 0"
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			is.Equal(t, i, y["reached: groups: aggregate LIMIT 0"], src)
		}
	})

	t.Run("should count NULL only in the computed part of a mixed key", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{"create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,null)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for i, term := range []string{"g is null", "g + 1"} {
			src := "select count(*) from t group by g, " + term
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			is.Equal(t, i, y["reached: groups: NULL expression key"])
		}
	})
	t.Run("should compare rows before the first error in each direction", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{"create table t(k int primary key,g int,v int) strict, without rowid", "create index ix on t(g desc)", "insert into t values(1,1,1)", "insert into t values(2,2,0)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, back := range []bool{false, true} {
			p.i.e.SetPath(engine.Path{Backward: back, Forward: !back})
			for _, src := range []string{
				"select g from t group by g",
				"select g as part, g + sum(g) as total from t group by g order by part",
				"select g,count(*) from t group by g having g not in (2,3)",
				"select g,count(*) from t group by g",
				"select g,count(*) from t group by g having 1 / min(v) > 0",
				"select g,count(*) as n from t group by g order by n desc",
				"select g+1 as a,count(*) from t group by g+1 order by a desc limit 1",
				"select g+1,count(*) from t group by g+1 order by count(*)",
				"select v*0.0,v*0.0,min(k) from t group by v*0.0",
				"select count(*) from t group by 1/v",
				"select k from t where k=(select max(k) from t group by g+1 order by count(*),g+1 limit 1)",
				"select k from t where k=(select max(k) from t group by g+1 order by g+1)",
				"select k from t where k=(select max(k) from t group by g)",
				"select k from t where k=(select g from t group by g)",
				"select g,count(*) from t where k=1 group by g",
				"select g,count(*) from t where k is null group by g",
			} {
				c := stmttest.Call{Src: src, Query: true, Supported: true}
				is.Equal(t, "", p.step(c), src)
				s, err := stmt.Check(src)
				is.NotError(t, err)
				if q := s.(*stmt.Select); len(p.last.rows) > 1 && stmttest.OmitsGroup(q) {
					// Judge the reported direction without forcing the scan.
					p.i.e.SetPath(engine.Path{})
					wrong := p.last
					wrong.direction = map[bool]string{true: "forward", false: "backward"}[back]
					is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "", src)
					p.i.e.SetPath(engine.Path{Backward: back, Forward: !back})
				}
				wrong := p.last
				if wrong.err == "" {
					wrong.rows = []string{"wrong"}
				} else {
					wrong.before = []string{"wrong"}
				}
				is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "", src)
			}
		}
	})
}
