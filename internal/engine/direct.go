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
// types. Of what [buildQuery] checks and computes for such a select, only the lengths of the values and the count of the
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
}

// directly builds the rows of the select that the plan of the run says, in the transaction of r, or gives nil where the run has no
// [directPlan]. Its errors are those of [buildQuery], and ordered is [reading.ordered].
func (k *keptRun) directly(r reader, args []*s4qlpb.Value, max int, ordered *[]string) (source, error) {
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
	d := &directRows{scan: *p.scan, positions: p.positions, named: p.named, limit: max}
	d.scan.r = r
	d.conditions = slices.Clone(p.conditions)
	for i, c := range p.filter.Conditions {
		if c.Value == nil {
			continue
		}
		v, err := eval(c.Value, args)
		if err != nil {
			return nil, err
		}
		if err := checkValueLength(c.Value, v, args, max); err != nil {
			return nil, err
		}
		d.conditions[i].value = v
	}
	if k.e.bugs.resolvedValues {
		// The planted bug.
		first, _ := k.e.kept.LoadOrStore(keptValues{p}, d.conditions)
		d.conditions = first.([]condition)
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
		reading{ordered: ordered}.needs(p.needs)
	}
	var err error
	if d.scan.access, err = p.access.access(d.scan.table, d.conditions); err != nil {
		return nil, err
	}
	if p.limit != nil {
		return &limit{src: d, n: n}, nil
	}
	return d, nil
}

// keepDirect keeps the select of q that the run built as src as a [directPlan], if it is one.
func (b build) keepDirect(ctx context.Context, q *Query, src source) error {
	k := b.how.kept
	if k == nil || k.planned == nil || q.Random {
		return nil
	}
	res, c := k.named, k.made
	if res == nil {
		res = k.from
	}
	if c == nil {
		c = k.of
	}
	if res == nil || c == nil || c.direct != nil || !c.ordered || c.access == nil || res.subs != nil {
		return nil
	}
	sel := res.sel
	if sel == nil || sel.one || sel.filter == nil || sel.drawn != nil || sel.agg != nil || sel.by.distinct != nil || sel.by.end != nil || sel.keys != nil ||
		sel.scan.join != nil || sel.scan.streams || sel.scan.shuffled {
		return nil
	}
	if !slices.EqualFunc(sel.conditions, sel.filter.Conditions, direct) {
		return nil
	}
	plan := &directPlan{scan: sel.scan, filter: sel.filter, limit: sel.limit, conditions: sel.conditions, unread: q.Unread, access: c.access, needs: c.needs}
	// What the run built is the work of the plan, and nothing else.
	var rows source
	switch src := src.(type) {
	case *project:
		rows, plan.positions, plan.named = src.src, sel.shown, sel.columns
	case *resultRows:
		rows, plan.positions, plan.named = src.src, sel.list.stored(), sel.list.columns
	}
	if plan.positions == nil {
		return nil
	}
	if l, ok := rows.(*limit); ok && sel.limit != nil {
		rows = l.src
	}
	f, ok := rows.(*filter)
	if !ok || f.src != source(f.scanned()) {
		return nil
	}
	b.shown, b.list = sel.shown, sel.list
	if !c.access.point && b.tieValues(sel.scan) != nil {
		// Whether rows tie, and can have 0.0 and -0.0 then, depends on the values, as [build.ties] says, unless the order
		// tells all rows apart.
		b.pins = b.how.bugs.pinsOf(sel.conditions)
		if _, ok, err := b.tells(ctx, sel.scan, positionsIn(sel.total)); err != nil || !ok {
			return err
		}
	}
	k.add(func(c *choice) { c.direct = plan })
	return nil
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
			return picked(row, c.d.positions)
		}
		if c.s.access.point != nil {
			return nil, nil
		}
	}
}
