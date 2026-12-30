package engine_test

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
)

func (p *pair) groupPlan(q *stmt.Select, args []any, path engine.Path) (stmttest.GroupPlan, []stmttest.TableColumn) {
	t, o := p.t, p.o
	t.Helper()
	table, cols := o.columns(t, q.Table.Value)
	_, ix := o.tableIndexes(t, table, cols)
	var forced *stmttest.Access
	at := slices.IndexFunc(ix, func(i stmttest.TableIndex) bool { return path.Index != "" && fold(i.Name) == fold(path.Index) })
	if at >= 0 {
		// The path can name the index in another case than the statement that made it.
		path.Index = ix[at].Name
	}
	switch {
	case path.Full:
		forced = &stmttest.Access{Full: true}
	case path.Primary || at >= 0:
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

// groupAccess checks the physical access of a grouped query, which reads forward.
func groupAccess(plan stmttest.GroupPlan, a engine.Access) bool {
	want := plan.Access
	if want.Sorted {
		if len(a.By) != len(plan.By) || a.Backward {
			return false
		}
		for i, b := range plan.By {
			if a.By[i].Position != b.Position || a.By[i].Descending != b.Descending {
				return false
			}
		}
	}
	return want.Same(accessOf(a))
}

// computedWhere reports whether a condition of WHERE computes a value. [stmttest.PlanGroups] does not hold
// such a select, since neither its access nor its first error follows from the columns alone.
func computedWhere(q *stmt.Select) bool {
	return stmttest.HasExpression(&stmt.Select{Table: q.Table, Where: q.Where})
}

func (p *pair) grouped(c stmttest.Call, q *stmt.Select, args []any, a answer, other bool) string {
	t := p.t
	t.Helper()
	if computedWhere(q) {
		if c.Query && a.err == "" && a.access == nil {
			return "grouped query reported no access"
		}
		return p.unmodelled(c, a)
	}
	path := p.i.e.ForcedPath()
	q = p.o.named(t, q)
	plan, cols := p.groupPlan(q, args, path)
	if c.Query && a.access == nil {
		return "grouped query reported no access"
	}
	if a.access != nil && !groupAccess(plan, *a.access) {
		return fmt.Sprintf("no matching group order: got access %+v, want %+v", *a.access, plan)
	}
	result, err := plan.Groups(c.Src, q, args, cols, math.MaxInt, p.walkQuery(nil))
	if err != nil && strings.HasSuffix(err.Error(), groupsOverflow) && p.o.unlimited(t, c.Src, args...).err == groupsOverflow {
		// The argument of an aggregate, or a sum, overflows in SQLite, which gives no row then to look at.
		return p.unmodelled(c, a)
	}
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
			return fmt.Sprintf("no matching group order: %s %v after %v, got %v after %v", what, f, rows, a.message, a.before)
		}
		if c.Query && !slices.Equal(a.before, rows) {
			return fmt.Sprintf("no matching group order: before %v got %v, and the rules, in their order, %v", f, a.before, rows)
		}
	} else if a.err != "" || c.Query && !slices.Equal(rows, a.rows) {
		reason := fmt.Sprintf("no matching group order: got %v (%v), and the rules, in their order, %v", a.rows, a.err, rows)
		if a.err == "" {
			reason += p.spoolDiagnostics(c.Src, q, plan, cols, false, a.rows, rows)
		}
		return reason
	}
	if !other && result.Failure != nil && a.err == "1/1: integer overflow" {
		p.aggOverflow = true
	}
	if why := p.listedColumns(c, a); why != "" {
		return why
	}
	if c.Query && !other {
		plan.GroupKinds(q, result, p.inTx && !p.readOnly && p.wrote, p.count)
	}
	return ""
}

// groupsOverflow is SQLite's error for the argument of an aggregate or a sum that overflows, which the queries of
// [stmttest.GroupPlan.Groups] give too.
const groupsOverflow = "1/1: integer overflow"

func (p *pair) groupedScalar(src string, s stmt.Statement, j int, q stmt.Select, args []any, other bool) ([]string, []stmttest.Failure, string, bool) {
	p.t.Helper()
	q = stmttest.ScalarGroups(src, q)
	e := p.i.e
	if other {
		e = p.other.e
	}
	if computedWhere(&q) {
		return nil, nil, "", false
	}
	q = *p.o.named(p.t, &q)
	plan, cols := p.groupPlan(&q, args, e.ForcedPath())
	result, err := plan.Groups(src, &q, args, cols, 2, p.walkQuery(nil))
	if err != nil && strings.HasSuffix(err.Error(), groupsOverflow) {
		return nil, nil, "", false
	}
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
	t.Run("should distinguish empty key-only scalars from single groups", func(t *testing.T) {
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
		c := stmttest.Call{Src: "select g,count(*) from t group by g order by g", Supported: true, Query: true}
		is.Equal(t, "", p.step(c))
	})

	t.Run("should judge groups by names with their table, and beside a condition that computes", func(t *testing.T) {
		p := newPair(t, newMemoryInstance(t), nil)
		for _, src := range []string{
			"create table t(k int primary key, s text) strict, without rowid", "insert into t values(1, 'a')", "insert into t values(2, 'a')", "insert into t values(3, null)",
			"select count(*) from t a group by a.k order by a.k",
			"select a.k as n from t a where a.k > 1 group by a.k order by n desc limit 1",
			"select t.s, count(*) from t group by t.s having count(t.k) > 0 order by count(t.k), t.s",
			"select count(*) from t a group by a.k + 1 order by a.k + 1",
			"select s, count(*) from t where k = k and k + 1 > 2 group by s order by s",
			"select count(*) from t a where a.k = a.k group by a.s order by a.s",
			"select k from t where k = (select count(*) from t where k = k group by s order by s limit 1)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: strings.HasPrefix(src, "select")}), src)
		}
		c := stmttest.Call{Src: "select k from t where k = k group by k order by k", Query: true}
		is.Equal(t, "", p.step(c))
		s, err := stmt.Check(c.Src)
		is.NotError(t, err)
		wrong := p.last
		wrong.rows = wrong.rows[1:]
		is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "")

		// So must the order of groups that ORDER BY names, the access, and an error that the text can give.
		c.Src = "select k from t where k = k group by k order by k desc"
		is.Equal(t, "", p.step(c))
		s, err = stmt.Check(c.Src)
		is.NotError(t, err)
		wrong = p.last
		wrong.rows = slices.Clone(wrong.rows)
		slices.Reverse(wrong.rows)
		is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "")
		wrong = p.last
		wrong.access = nil
		is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "")
		is.True(t, p.listedOutcome(c, s, nil, answer{err: "1/1: integer overflow"}, nil, false) != "")

		// An error of WHERE must be one that a row gives.
		c.Src = "select count(*) from t where 1 / (k - 2) >= 0 group by s order by s"
		is.Equal(t, "", p.step(c))
		failed := p.last
		is.Equal(t, evaluationError, failed.err)
		c.Src = "select count(*) from t where 1 / (k - 9) >= 0 group by s order by s"
		is.Equal(t, "", p.step(c))
		s, err = stmt.Check(c.Src)
		is.NotError(t, err)
		is.True(t, p.listedOutcome(c, s, nil, failed, nil, false) != "")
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
			{"select s from t group by s having s = 'other' order by s", 0, 1, 0, 0},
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
		check("where k > 1 group by g+1 having max(k) > 2 order by g+1", 2, 1, 1, 2, 1, 0)
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into t values(4,2)", Supported: true}))
		check("group by g+1 order by n desc, g+1", 2, 1, 1, 2, 2, 1)
		for i, key := range []string{"1 / (k - 5)", "1 / (k - 1)"} {
			src := "select count(*) from t group by " + key + " order by count(*), " + key + " limit 0"
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			is.Equal(t, i, y["reached: groups: aggregate LIMIT 0"], src)
		}
	})

	t.Run("should credit displacement only when a later group makes the cut", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{"create table t(k int primary key) strict, without rowid", "insert into t values(1)", "insert into t values(2)", "insert into t values(3)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for i, order := range []string{"max(k), k", "max(k) desc, k", "max(k), k desc"} {
			src := "select k from t group by k order by " + order + " limit 2"
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			is.Equal(t, i, y["reached: groups: later group enters top N"], src)
		}
	})

	t.Run("should credit a later term only when it displaces a group that ties on the first", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{"create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,null)", "insert into t values(2,null)", "insert into t values(3,1)", "insert into t values(4,1)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, tc := range []struct {
			order string
			want  int
		}{
			// The groups arrive by k. Groups 3 and 4 win in the first term.
			{"count(g) desc, max(k) desc, k limit 2", 0},
			{"count(*), max(k), k limit 2", 0},
			// Only 4 displaces 3 in the second term.
			{"count(g) desc, max(k) desc, k limit 1", 1},
			// Group 2 displaces 1, and 3 and 4 displace nothing.
			{"count(g), max(k) desc, k limit 1", 2},
			{"count(*), max(k) desc, k limit 2", 3},
			// The groups arrive by k descending, so 4 and 3 are there first.
			{"count(*), max(k) desc, k desc limit 2", 3},
		} {
			src := "select k from t group by k order by " + tc.order
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
			is.Equal(t, tc.want, y["reached: groups: later term displaces a group"], src)
		}
	})

	t.Run("should count NULL only in the computed part of a mixed key", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{"create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,null)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for i, term := range []string{"g is null", "g + 1"} {
			src := "select count(*) from t group by g, " + term + " order by g, " + term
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
				"select g from t group by g order by g",
				"select g as part, g + sum(g) as total from t group by g order by part",
				"select g,count(*) from t group by g having g not in (2,3) order by g",
				"select g,count(*) from t group by g order by g",
				"select g,count(*) from t group by g having 1 / min(v) > 0 order by g",
				"select g,count(*) as n from t group by g order by n desc, g",
				"select g+1 as a,count(*) from t group by g+1 order by a desc limit 1",
				"select g+1,count(*) from t group by g+1 order by count(*), g+1",
				"select v*0.0,v*0.0,min(k) from t group by v*0.0 order by v*0.0",
				"select count(*) from t group by 1/v order by 1/v",
				"select k from t where k=(select max(k) from t group by g+1 order by count(*),g+1 limit 1)",
				"select k from t where k=(select max(k) from t group by g+1 order by g+1)",
				"select k from t where k=(select max(k) from t group by g)",
				"select k from t where k=(select g from t group by g)",
				"select g,count(*) from t where k=1 group by g",
				"select g,count(*) from t where k is null group by g",
			} {
				c := stmttest.Call{Src: withOrder(src, "g"), Query: true, Supported: true}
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

func TestGroupDiagnostics(t *testing.T) {
	p := newPair(t, newInstance(t, engine.Options{}), tally{})
	for _, src := range []string{
		"create table t(k int primary key,g int,v int) strict, without rowid",
		"insert into t values(1,1,-1)", "insert into t values(2,1,1)",
		"insert into t values(3,2,1)", "insert into t values(4,3,1)",
	} {
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}))
	}
	p.i.e.SetPath(engine.Path{Backward: true})
	for _, tc := range []struct {
		src          string
		rows         []string
		want, reject string
	}{
		{"select g,count(*) from t group by g order by count(*) desc, g", []string{"3,1", "2,1", "1,2"}, "and the rules", "matches"},
		{"select v*0.0+0.0,v*0.0=0.0,max(k),sum(k) from t group by v*0.0 order by v*0.0", []string{"real 0,1,1,1", "real 0,1,4,9"}, "split signed zero", "last key sign"},
		{"select v*0.0+0.0,v*0.0=0.0,max(k),sum(k) from t group by v*0.0 order by v*0.0", []string{"real 0,1,4,11"}, "and the rules", "split signed zero"},
		{"select g,count(*) from t group by g order by count(*) desc, g", []string{"1,42"}, "and the rules", "reversed"},
		// Of 3 and 4, which win in the second term, only a comparison of
		// both terms lets either in. In the last one v lets 3 displace 1.
		{"select k,max(k) from t group by k order by count(*),max(k) desc,k limit 2", []string{"2,2", "1,1"}, "rows ranked by the first term alone", "evicted best"},
		{"select k,max(k) from t group by k order by count(*),max(k) desc,k limit 2", []string{"4,4", "1,1"}, "rows evicted best candidate", "first term alone"},
		{"select k,max(k) as n from t group by k order by max(v) desc,n desc,k limit 2", []string{"3,3", "2,2"}, "rows ranked by the first term alone", "limited before ranking"},
		{"select v as part,k from t group by k,v order by part,max(k) desc,k limit 2", []string{"-1,1", "1,2"}, "rows ranked by the first term alone", "short ranked limit"},
		// Columns that name their table, and positions.
		{"select max(0 - k),max(v),k from t group by k order by 2 desc,1,3 limit 2", []string{"-3,1,3", "-2,1,2"}, "rows ranked by the first term alone", "short ranked limit"},
	} {
		c := stmttest.Call{Src: tc.src, Query: true, Supported: true}
		is.Equal(t, "", p.step(c), c.Src)
		s, err := stmt.Check(c.Src)
		is.NotError(t, err)
		a := p.last
		a.rows = tc.rows
		why := p.listedOutcome(c, s, nil, a, nil, false)
		is.True(t, strings.Contains(why, tc.want) && !strings.Contains(why, tc.reject), why)
	}
}

// spoolDiagnostics runs only after a mismatch. A proposed order must reproduce
// the whole observed answer. Several can coincide, for example when the only
// explicit term is an aggregate.
func (p *pair) spoolDiagnostics(src string, q *stmt.Select, plan stmttest.GroupPlan, cols []stmttest.TableColumn, scalar bool, got, want []string) string {
	if !plan.Computed && !plan.Ranked {
		return ""
	}
	var reasons []string
	match := func(reason string, rows []string) {
		if slices.Equal(got, rows) {
			if scalar {
				reason = "scalar " + reason
			} else {
				reason = "rows " + reason
			}
			reasons = append(reasons, reason)
		}
	}
	// Rebuild the generated SELECT up to ORDER BY. Keep the access
	// order explicit so SQLite reads each group's inputs in that order.
	tail := src[q.Table.Offset+len(q.Table.Raw) : q.Span.End]
	for _, t := range token.Tokens(tail) {
		if t.Kind == token.Order || t.Kind == token.Limit {
			tail = tail[:t.Offset]
			break
		}
	}
	base := func(reverse bool) string {
		var read []spoolTerm
		for _, k := range plan.Key {
			read = append(read, spoolTerm{sql: stmttest.Quote(cols[k.Position].Name), desc: k.Descending != reverse})
		}
		from := "(select * from " + q.Table.Raw + spoolOrder(read) + " limit -1)"
		if q.Alias.Raw == "" {
			// A column can name its table.
			from += " as " + q.Table.Raw
		}
		return src[q.Span.Start:q.Table.Offset] + from + tail
	}
	var by, arrival []spoolTerm
	for _, o := range q.OrderBy {
		s := o.Name.Raw
		if e := o.Expression; e.Present() {
			s = src[e.Span.Start:e.Span.End]
		}
		by = append(by, spoolTerm{sql: s, desc: o.Descending})
	}
	for i, k := range plan.By {
		var s string
		if plan.Computed {
			e := q.GroupBy[k.Position]
			s = src[e.Span.Start:e.Span.End]
		} else {
			s = stmttest.Quote(cols[k.Position].Name)
		}
		key := spoolTerm{sql: "+(" + s + ")", desc: k.Descending}
		arrival = append(arrival, key)
		if i >= plan.Explicit {
			by = append(by, key)
		}
	}
	n := math.MaxInt
	if q.Limited() {
		n = int(stmttest.BoundValue(q.Limit, nil).(int64))
	}
	sql := base(false)
	probe := func(reason, head string, keys []spoolTerm) {
		a := p.o.unlimited(p.t, head+spoolOrder(keys))
		if a.err == "" {
			match(reason, a.rows[:min(n, len(a.rows))])
		}
	}
	if plan.Computed {
		reverse := p.o.unlimited(p.t, base(true)+spoolOrder(by))
		if reverse.err == "" {
			match("reversed inputs within computed groups", reverse.rows[:min(n, len(reverse.rows))])
			if splitZero(p.t, q, got, want) {
				reasons = append(reasons, "rows split signed zero")
			}
		}
		var early []string
		for _, e := range q.Having {
			if !e.HasAggregate() {
				early = append(early, src[e.Span.Start:e.Span.End])
			}
		}
		if len(early) < len(q.Having) {
			head, _, _ := strings.Cut(sql, " having ")
			if len(early) > 0 {
				head += " having " + strings.Join(early, " and ")
			}
			probe("ignored aggregate HAVING", head, by)
		}
	}
	change := func(reason string, alter func(int, *spoolTerm)) {
		keys := slices.Clone(by)
		for i := range keys {
			alter(i, &keys[i])
		}
		if !slices.Equal(keys, by) {
			probe(reason, sql, keys)
		}
	}
	change("ascending spool suffix", func(i int, k *spoolTerm) {
		if i > 0 {
			k.desc = false
		}
	})
	if plan.Ranked {
		change("reversed aggregate direction", func(i int, k *spoolTerm) {
			if i < len(q.OrderBy) && q.OrderBy[i].Group == 0 {
				k.desc = !k.desc
			}
		})
		change("high NULL score", func(i int, k *spoolTerm) {
			k.nullHigh = i < len(q.OrderBy) && q.OrderBy[i].Group == 0
		})
		change("ascending second rank term", func(i int, k *spoolTerm) {
			if i == 1 && i < len(q.OrderBy) {
				k.desc = false
			}
		})
		change("first result for aggregate alias", func(i int, k *spoolTerm) {
			if i < len(q.OrderBy) && q.OrderBy[i].Group == 0 && !q.OrderBy[i].Expression.Present() {
				k.sql = "1"
			}
		})
		change("first aggregate for expression", func(i int, k *spoolTerm) {
			if i < len(q.OrderBy) && q.OrderBy[i].Group == 0 && q.OrderBy[i].Expression.Kind == stmt.ExprAdd {
				// The generated expression query projects sum(k) second.
				k.sql = "2"
			}
		})
		if q.Limited() && n > 0 {
			all := p.o.unlimited(p.t, sql+spoolOrder(by))
			if all.err == "" && len(all.rows) > n && scalar {
				match("last ranked group", all.rows[len(all.rows)-1:])
			}
			if !scalar {
				if n > 1 && len(want) == n {
					match("short ranked limit", want[:n-1])
				}
				if all.err == "" && len(all.rows) > n {
					first := p.o.unlimited(p.t, sql+spoolOrder(arrival))
					if first.err == "" && len(first.rows) > n {
						diagnoseCandidates(first.rows[:n], all.rows, match)
						// Ask for the ranks in the first term on their own: a
						// window can change the row behind a bare column.
						term := by[0].sql
						if o := q.OrderBy[0]; !o.Expression.Present() && o.Result > 0 {
							e := q.Results[o.Result-1].Value.Expression
							if !e.Present() {
								e = q.GroupBy[o.Group-1]
							}
							term = src[e.Span.Start:e.Span.End]
						}
						// The rank comes first, so each position is one higher.
						shifted := slices.Clone(by)
						for i, o := range q.OrderBy {
							if at, err := strconv.Atoi(o.Name.Raw); err == nil {
								shifted[i].sql = fmt.Sprint(at + 1)
							}
						}
						ranks := p.o.unlimited(p.t, "select dense_rank() over (order by "+term+"),"+strings.TrimPrefix(sql, "select")+spoolOrder(shifted))
						if ranks.err == "" && len(ranks.rows) == len(all.rows) {
							diagnoseFirstTerm(first.rows, all.rows, ranks.rows, n, match)
						}
					}
				}
			}
		}
	}
	if len(reasons) == 0 {
		return ""
	}
	return ", matches " + strings.Join(reasons, ", ")
}

type spoolTerm struct {
	sql      string
	desc     bool
	nullHigh bool
}

func spoolOrder(terms []spoolTerm) string {
	var parts []string
	for _, k := range terms {
		s := k.sql
		if k.desc {
			s += " desc"
		}
		if k.nullHigh {
			if k.desc {
				s += " nulls first"
			} else {
				s += " nulls last"
			}
		}
		parts = append(parts, s)
	}
	return " order by " + strings.Join(parts, ", ")
}

// splitZero reports whether the rows got are those of a group by a zero, the row want, in parts: one for each run of rows with
// one sign. The select shows the zero as 0.0.
func splitZero(t testing.TB, q *stmt.Select, got, want []string) bool {
	t.Helper()
	if len(q.GroupBy) != 1 || q.GroupBy[0].Kind != stmt.ExprMultiply || len(q.Results) != 4 || len(want) != 1 || len(got) < 2 {
		return false
	}
	shown := splitValues(t, want[0])[:2]
	return shown[0] == "real 0" && !slices.ContainsFunc(got, func(row string) bool { return !slices.Equal(splitValues(t, row)[:2], shown) })
}

// diagnoseCandidates compares two ways to keep the wrong top N. Each
// generated row projects all grouping keys, so its text identifies it.
func diagnoseCandidates(first, ranked []string, match func(string, []string)) {
	var kept []string
	for _, row := range ranked {
		if slices.Contains(first, row) {
			kept = append(kept, row)
		}
	}
	if len(kept) != len(first) {
		return
	}
	match("limited before ranking", slices.Clone(kept))
	if len(kept) > 1 {
		// If only the best can be displaced, the other N-1 original
		// rows survive alongside the overall winner.
		kept[0] = ranked[0]
		match("evicted best candidate", kept)
	}
}

// diagnoseFirstTerm replays a top N over the groups in the order of their
// arrival, where a group displaces the last retained one only if it is better
// in the first term. Each of ranks starts with the rank of the group at the
// same place of ranked in that term.
func diagnoseFirstTerm(arrival, ranked, ranks []string, n int, match func(string, []string)) {
	first := func(i int) string {
		rank, _, _ := strings.Cut(ranks[i], ",")
		return rank
	}
	var kept []int // places in ranked, in order
	for _, row := range arrival {
		i := slices.Index(ranked, row)
		if i < 0 {
			return
		}
		if len(kept) == n {
			if last := kept[n-1]; i > last || first(i) == first(last) {
				continue
			}
			kept = kept[:n-1]
		}
		at, _ := slices.BinarySearch(kept, i)
		kept = slices.Insert(kept, at, i)
	}
	var rows []string
	for _, i := range kept {
		rows = append(rows, ranked[i])
	}
	match("ranked by the first term alone", rows)
}

// TestEngine_groupZeros groups by a value that has both zeros in one group and one in another, beside what SQLite takes the zero
// of the group from.
func TestEngine_groupZeros(t *testing.T) {
	tables := []string{"create table z (k int primary key, r real, by int, w int, s text) strict, without rowid", "create table u (k int primary key, w int) strict, without rowid",
		"insert into z values (1, 0.0, 1, null, 'a'), (2, 0.0, -1, 2, 'a'), (3, 0.0, 1, 5, 'a'), (4, 0.0, -1, 5, 'b'), (5, -1.5, 1, 1, 'b'), (6, null, 1, 3, 'b'), (7, null, 1, 1, 'b')", "insert into u values (1, 3), (2, 2), (3, 7), (4, 7), (5, 1)"}
	const t0 = "(select k, r * by as r, w, s from z)"
	for _, indexes := range [][]string{nil, {"create index zr on z (r)"}, {"create index zrw on z (r, w desc)"}} {
		d := newDuo(t, 0, append(slices.Clone(tables), indexes...)...)
		for _, src := range []string{
			"select r, min(w) from t group by r order by r",
			"select r, max(w) from t group by r order by r",
			"select r, r, min(w) from t group by 1 order by 1",
			"select r as x, r, min(w) from t group by x order by x desc",
			"select r, max(w) + min(w) from t group by r order by r",
			"select r * 1.0, min(w), count(*) from t group by r order by r",
			"select r + 0.0, min(w), count(*) from t group by r order by r",
			"select r, count(*) from t group by r having min(w) = 2 order by r",
			"select r, count(*) from t group by r having r <> 0.0 order by r",
			"select r, count(*) from t group by r order by min(w), r",
			"select r, count(distinct w) from t group by r order by max(w) desc, r limit 1",
			"select r, count(distinct w) from t group by r order by r limit 1",
			"select r, w is null, min(k) from t group by r, w is null order by r, w is null",
			"select r, max(k) from t group by r, k order by r, k",
			"select r, min(w) from t where w is null group by r order by r",
			"select r, min(r) from t group by r order by r",
			"select r, sum(w) from t group by r order by r",
			"select t.r, min(u.w) from t join u on u.k = t.k group by t.r order by t.r",
			"select t.r, max(u.w) from t left join u on u.k = t.k group by t.r order by t.r",
			"select k, (select z.r * by from z group by z.r * by order by max(z.w) desc, 1 limit 1) from u where k = 1",
			"select k, (select z.r * by from z group by z.r * by order by 1 limit 1) from u where k = 1",
			"select r, w, count(*) over () from t group by r, w order by r, w",
			"select r * 1.0, min(w), count(*) over () from t group by r * 1.0 order by r * 1.0",
			"select s || s, min(k), max(k) from t group by s || s order by s || s",
		} {
			d.paths("with t as " + t0 + " " + src)
		}
		for _, body := range []string{
			"select r, k, k + 1 as a, k + 1 as b, w from t0", "select r, k, k as a, k as b, w, 1 as c from t0", "select distinct r, k, k + 1 as a, k + 1 as b, w from t0",
			"select * from (select r, k, k + 1 as a, k + 1 as b, w, 1 as c from t0)", "select r, k, w, (select y.w from z as y where y.k = t0.k) as a, 0 as b from t0",
			"select r * 1.0 as r, k, w, k as a, k as b from t0 union all select 0.5, 9, 9, 9, 9", "select r, k, w, k as a, k as b from t0 union select 0.0, 9, 9, 9, 9",
		} {
			for _, src := range []string{
				"select r, min(a), max(k), min(b) from x group by r order by r", "select r, min(a + 1.0), max(w) from x group by r order by min(a + 1.0), r",
				"select r, min(a) from x group by r having min(a) > 0 and r > -1.0 order by r", "select r + 0.0, min(a), max(k) from x group by r + 0.0 order by r + 0.0",
				"select max(k), count(*) from x group by r order by r",
			} {
				d.paths("with t0 as " + t0 + ", x as (" + body + ") " + src)
			}
		}
	}

	// The row of a group with a window function counts towards the length limit.
	d := newDuo(t, 1000, "create table t (k int primary key, r real, s text, w int) strict, without rowid")
	for k, r := range []string{"0.0", "0.0", "1.5"} {
		src := fmt.Sprintf("insert into t values (%v, %v, '%v', %v)", k, r, strings.Repeat("s", 200), -k)
		d.run(src).ok()
	}
	d.run("select r, s, min(w), count(*) over () from t group by r, s order by r, s").ok()
}

func TestPair_grouped(t *testing.T) {
	for _, src := range []string{
		"select octet_length(b), min(abs(cast(s as integer))) as x from texts group by octet_length(b) order by octet_length(b)",
		"select octet_length(b), min(abs(cast(s as integer))) as x from texts group by octet_length(b) order by x, octet_length(b)",
		"select octet_length(b), sum(k) as x from texts group by octet_length(b) order by octet_length(b)",
	} {
		t.Run("should judge groups of which SQLite gives none, since an aggregate overflows: "+src, func(t *testing.T) {
			p := newPair(t, newInstance(t, engine.Options{}), nil)
			for _, s := range []string{
				"create table texts (k int primary key, s text, b blob) strict, without rowid",
				"insert into texts values (1, '5', x'01'), (9223372036854775807, '-9223372036854775808', x'02')",
			} {
				is.Equal(t, "", p.step(stmttest.Call{Src: s, Supported: true}))
			}

			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true, Supported: true}))
			is.Equal(t, "1/1: integer overflow", p.last.err)

			s, err := stmt.Check(src)
			is.NotError(t, err)
			got := p.last
			got.err, got.message, got.rows = "", "", []string{"1,5", "2,7"}
			failure := p.grouped(stmttest.Call{Src: src, Query: true, Supported: true}, s.(*stmt.Select), nil, got, false)
			is.True(t, strings.Contains(failure, "the engine gives columns") || strings.Contains(failure, "the engine gives rows"), failure)
		})
	}
}
