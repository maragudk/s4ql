package engine

import (
	"context"
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// directPlan is a select of columns of one table, whose every condition compares a column with a literal or an
// argument, or tests it for NULL, with or without an ORDER BY and a LIMIT, as a [choice] keeps it for arguments of its
// types; or such a select of tables that it joins, whose conditions also compare a column with a column. Of what [buildQuery] checks and computes for such a select, only the lengths of the values and the count of the
// LIMIT depend on more than the types of the arguments, so a run checks these, in the same order, and puts the values in
// the access and the conditions.
//
// Many runs use it, also at the same time, so nothing changes it.
type directPlan struct {
	scan       *scan
	filter     *Filter
	limit      *Limit
	conditions []condition
	// positions are those of the columns of the select list in the rows of the table, and named the columns that it gives.
	positions []int
	named     []Column
	// unread are the parameters of [Query.Unread].
	unread []int
	access *accessPlan
	needs  []string
	// sel is the select of a join, with the places and the loops of its [choice], or nil for that of one table.
	sel    *namedSelect
	places []place
	loops  []lookupPlan
}

// directly builds the rows of the select that the plan of the run says, in the transaction of r, by the reading how, or gives nil where
// the run has no [directPlan]. Its errors are those of [buildQuery].
func (k *keptRun) directly(ctx context.Context, r reader, args []*s4qlpb.Value, max int, how reading) (source, error) {
	if k == nil || k.of == nil || k.of.direct == nil {
		return nil, nil
	}
	p := k.of.direct
	if k.e.bugs.resolvedLengths {
		// The planted bug.
		max = math.MaxInt32
	}
	if err := unreadLengths(p.unread, args, max); err != nil {
		return nil, err
	}
	conditions := slices.Clone(p.conditions)
	for i, c := range p.filter.Conditions {
		if c.Value == nil || conditions[i].paired {
			continue
		}
		v, err := eval(c.Value, args)
		if err != nil {
			return nil, err
		}
		if err := checkValueLength(c.Value, v, args, max); err != nil {
			return nil, err
		}
		conditions[i].value = v
	}
	if k.e.bugs.resolvedValues {
		// The planted bug.
		first, _ := k.e.kept.LoadOrStore(keptValues{p}, conditions)
		conditions = first.([]condition)
	}
	var n int64
	if l := p.limit; l != nil {
		count, err := eval(l.Count, args)
		if err != nil {
			return nil, err
		}
		if err := checkLength(count, max); err != nil {
			return nil, err
		}
		if n, err = limitCount(l.Count, count); err != nil {
			return nil, err
		}
		if k.e.bugs.resolvedLimit {
			// The planted bug.
			first, _ := k.e.kept.LoadOrStore(keptLimit{p}, n)
			n = first.(int64)
		}
	}
	if len(p.needs) > 0 {
		how.needs(p.needs)
	}
	if p.sel != nil {
		return build{r: r, args: args, limit: max, how: how}.joinedAgain(ctx, p, conditions, n)
	}
	d := &directRows{scan: *p.scan, conditions: conditions, positions: p.positions, named: p.named, limit: max}
	d.scan.r = r
	// The planted bug.
	d.scan.reuse = k.e.bugs.resolvedLent
	var err error
	if d.scan.access, err = p.access.access(d.scan.table, conditions); err != nil {
		return nil, err
	}
	if p.limit != nil {
		return &limit{src: d, n: n}, nil
	}
	return d, nil
}

// joinedAgain gives the rows of the plan p of a join for the conditions with the values of the run, and the count n of its LIMIT.
func (b build) joinedAgain(ctx context.Context, p *directPlan, conditions []condition, n int64) (source, error) {
	s := p.scan.clone(b.r)
	s.join.lookUpBy(p.loops)
	b.list, b.order, b.joined = p.sel.list.clone(), p.sel.by, p.sel.joined
	rows, err := b.joinRows(ctx, s, conditions, p.places, nil, n)
	if err != nil {
		return nil, err
	}
	if p.limit != nil {
		rows = &limit{src: rows, n: n}
	}
	return b.withList(rows, s), nil
}

// keepDirect keeps the select of q that the run built as src as a [directPlan], if it is one.
func (b build) keepDirect(q *Query, src source) {
	k := b.how.kept
	if k == nil || k.planned == nil || q.Random || q.bodies() != nil {
		return
	}
	res, c := k.named, k.made
	if res == nil {
		res = k.from
	}
	if c == nil {
		c = k.of
	}
	if res == nil || c == nil || c.direct != nil || !c.ordered || c.access == nil || res.subs != nil {
		return
	}
	sel := res.sel
	if sel == nil || sel.one || sel.filter == nil || sel.drawn != nil || sel.agg != nil || sel.by.distinct != nil || sel.by.end != nil || sel.keys != nil ||
		sel.scan.streams || sel.scan.shuffled {
		return
	}
	plan := &directPlan{scan: sel.scan, filter: sel.filter, limit: sel.limit, conditions: sel.conditions, unread: q.Unread, access: c.access, needs: c.needs}
	if sel.scan.join != nil {
		if plan.conditions = b.joinConditions(sel); plan.conditions == nil || c.loops == nil || sel.list.stored() == nil || !ofLoops(src) {
			return
		}
		plan.sel, plan.places, plan.loops = sel, c.places, c.loops
		k.add(func(c *choice) { c.direct = plan })
		return
	}
	if !slices.EqualFunc(sel.conditions, sel.filter.Conditions, direct) {
		return
	}
	// What the run built is the work of the plan, and nothing else.
	var rows source
	switch src := src.(type) {
	case *project:
		rows, plan.positions, plan.named = src.src, sel.shown, sel.columns
	case *resultRows:
		rows, plan.positions, plan.named = src.src, sel.list.stored(), sel.list.columns
	}
	if plan.positions == nil {
		return
	}
	if l, ok := rows.(*limit); ok && sel.limit != nil {
		rows = l.src
	}
	f, ok := rows.(*filter)
	if !ok || f.src != source(f.scanned()) {
		return
	}
	k.add(func(c *choice) { c.direct = plan })
}

// joinConditions gives the conditions of the select sel of a join as a run has them once [build.types] has passed, but for their values,
// or nil where one is not of a [directPlan] or a table is a body.
func (b build) joinConditions(sel *namedSelect) []condition {
	loops := sel.scan.join.loops()
	if slices.ContainsFunc(loops, func(l *nestedLoop) bool { return l.outer.streams || l.inner.streams }) {
		return nil
	}
	conditions := slices.Clone(sel.conditions)
	for i, fc := range sel.filter.Conditions {
		c := &conditions[i]
		if fc.On {
			c.on, c.match = fc.Join, loops[fc.Join-1].leftJoin
			fc.On = false
		}
		if a, ok := fc.Value.(*Arithmetic); ok && a.Expression.Kind == stmt.ExprColumn && !fc.Expression.Present() {
			pair, ok := b.positions(sel.scan.table)[a.Expression.Column.Fold()]
			if !ok {
				return nil
			}
			c.paired, c.pair, c.nullCompares = true, pair, b.how.bugs.nullCompares
			fc.Value = &Integer{}
		}
		if !direct(*c, fc) {
			return nil
		}
	}
	return conditions
}

// ofLoops reports whether the rows of src are those of a join, with or without a sort, a list, and a LIMIT, and nothing else.
func ofLoops(src source) bool {
	if r, ok := src.(*resultRows); ok {
		src = r.src
	}
	if l, ok := src.(*limit); ok {
		src = l.src
	}
	if s, ok := src.(*spooledGroups); ok && s.ties == nil {
		src = s.source
	}
	_, ok := src.(*nestedLoop)
	return ok
}

// stored gives the positions of the columns of the table that the list shows, or nil if it shows anything else.
func (r *resultList) stored() []int {
	if r == nil || r.aliasRefusal != nil || r.outside != nil || r.record != nil || r.windows != nil || r.predicates != nil || r.aggTerms != nil {
		return nil
	}
	var positions []int
	for _, it := range r.items {
		if it.position < 0 || it.key >= 0 || it.tied > 0 || it.carried || it.plain != nil || it.value != nil || it.arithmetic != nil || it.bound != nil || it.subquery != nil || it.window != nil {
			return nil
		}
		positions = append(positions, it.position)
	}
	return positions
}

// direct reports whether the condition c of fc is one of a [directPlan].
func direct(c condition, fc Condition) bool {
	if fc.On || fc.Sides != nil || fc.Tested != nil || fc.List != nil || fc.Expression.Present() || c.position < 0 || c.set != nil || c.lateral != nil || c.testedLateral != nil {
		return false
	}
	switch fc.Operator {
	case stmt.OpIsNull, stmt.OpIsNotNull:
		return fc.Value == nil
	case stmt.OpEqual, stmt.OpNotEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
	default:
		return false
	}
	switch fc.Value.(type) {
	case *Integer, *Real, *Text, *Blob, *Parameter:
		return true
	}
	return false
}

// directRows gives the rows of a [directPlan]: the columns at the positions of the rows of the scan for which every condition is
// true. It is a [project] of a [filter] of a [scan] in one.
type directRows struct {
	scan       scan
	conditions []condition
	positions  []int
	named      []Column
	limit      int
}

func (d *directRows) scanned() *scan { return &d.scan }

func (d *directRows) columns() []Column { return d.named }

func (d *directRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return cursorRows(d.cursor(ctx))
}

func (d *directRows) cursor(ctx context.Context) cursor {
	return &directCursor{scanCursor: scanCursor{ctx: ctx, s: &d.scan}, d: d}
}

// directCursor is the cursor of [directRows], over that of their scan.
type directCursor struct {
	scanCursor
	d *directRows
	// lent is the slice of the row that it gave last, where the scan lends its rows.
	lent []*s4qlpb.Value
}

func (c *directCursor) next() ([]*s4qlpb.Value, error) {
	for {
		row, err := c.scanCursor.next()
		if row == nil || err != nil {
			return nil, err
		}
		ok, err := all(c.d.conditions, row, c.d.limit)
		if err != nil {
			return nil, err
		}
		if ok {
			out, err := picked(c.lent, row, c.d.positions)
			if c.s.reuse {
				c.lent = out
			}
			return out, err
		}
		if c.s.access.point != nil {
			return nil, nil
		}
	}
}
