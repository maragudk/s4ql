package engine

import (
	"context"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// namedSelect is a select over a scan once its names are resolved, as [build.named] gives it: all that its run
// needs of its text and of the schema alone, before its arguments are looked at. A run changes the scan, the
// list, the conditions, and the keys, and only reads the rest.
type namedSelect struct {
	// one marks a select without FROM.
	one    bool
	scan   *scan
	filter *Filter
	order  *Order
	limit  *Limit
	// drawn is the LIMIT of a random order, in place of limit.
	drawn *Limit
	agg   *Aggregate
	// list is nil for a select of columns alone, whose positions are then shown and whose names columns.
	list    *resultList
	shown   []int
	columns []Column
	// by is the order that the access is chosen for, total holds the columns of the ORDER BY that decide whether
	// its order is total, and keys those of an ORDER BY of an expression, which [spooledRows] sorts by.
	by    orderBy
	total []core.KeyColumn
	keys  []sortKey
	// joined is [build.joined].
	joined     bool
	conditions []condition
}

// selected rows of the select sel.
func (b build) selected(ctx context.Context, sel *namedSelect) (source, error) {
	b.agg, b.list, b.shown, b.order, b.joined = sel.agg, sel.list, sel.shown, sel.by, sel.joined
	rows, err := b.ordered(ctx, sel)
	if err != nil {
		return nil, err
	}
	if sel.list == nil {
		return &project{src: rows, positions: sel.shown, named: sel.columns}, nil
	}
	return b.withList(rows, sel.scan), nil
}

// withList gives the rows of the select list, from the rows of the scan s in the order of the select, which have the list already where
// their sort computes it.
func (b build) withList(rows source, s *scan) source {
	if b.order.distinct == nil && (b.agg != nil || !b.list.windowed()) && (b.list.spooling() || s.join != nil && s.join.first().outer.access.order == sorted || s.streams && s.access.order == sorted) {
		return rows
	}
	return &resultRows{src: rows, list: b.list}
}

// keepNames saves a separate template for each part of the statement.
// Its enclosing query already has the dependencies of all its parts.
func (b build) keepNames(ctx context.Context, n *Scan, sel *namedSelect) error {
	k := b.how.kept
	if k == nil {
		return nil
	}
	saved := sel.clone(nil)
	subs := b.subs.clone(nil, saved.list, saved.conditions)
	if k.planned == nil {
		k.add(func(c *choice) { c.sel, c.subs = saved, subs })
		return nil
	}
	if n == nil {
		return k.name(ctx, b.r, resolution{sel: saved, subs: subs}, b.subs.dependencies(nil)...)
	}
	tables := []resolvedTable{{name: n.Table.Value, indexed: true}}
	if n.Inner == nil && !n.Qualified {
		tables[0].table = sel.scan.table
	}
	for n = n.Inner; n != nil; n = n.Inner {
		tables = append(tables, resolvedTable{name: n.Table.Value, indexed: true})
	}
	return k.name(ctx, b.r, resolution{sel: saved, subs: subs}, b.subs.dependencies(tables)...)
}

// selectAgain binds the names to this run's reader, subqueries, and bodies.
func (b build) selectAgain(ctx context.Context, saved *namedSelect, subs *subqueries) (source, error) {
	sel := saved.clone(b.r)
	if b.how.bugs.resolvedItems && saved.list != nil {
		sel.list.items = saved.list.items
	}
	b.subs = subs.clone(b.r, sel.list, sel.conditions)
	b.bindSets()
	if err := b.subs.rebuild(ctx, b); err != nil {
		return nil, err
	}
	s := sel.scan
	if sel.one {
		return b.oneRow(ctx, s.table, sel.list)
	}
	if b.level != nil {
		if s.streams {
			s.body, s.held = b.level.body, b.level.bodyRead.held
		}
		for _, j := range s.join.loops() {
			if j.outer.streams {
				at := b.level.reading(0)
				j.outer.body, j.outer.held = at.body, at.held
			}
			if j.inner.streams {
				at := b.level.reading(j.number)
				j.inner.body, j.inner.held = at.body, at.held
			}
		}
	}
	if sel.list == nil {
		b.typed(s.table, nil, sel.shown)
	}
	return b.selected(ctx, sel)
}

// statedOnce is [build.stated], unless a run on the same tables with arguments of the same types has passed it.
func (b build) statedOnce(ctx context.Context, s *scan, conditions []condition, d *distinct, o *Order, total []core.KeyColumn, l *Limit) error {
	kept := b.how.kept
	if c := kept.chosen(); c.ordered {
		b.how.needs(c.needs)
		return nil
	}
	if kept == nil {
		return b.stated(ctx, s, conditions, d, o, total, l)
	}
	var needs []string
	outer := b.how.ordered
	b.how.ordered = &needs
	if err := b.stated(ctx, s, conditions, d, o, total, l); err != nil {
		return err
	}
	b.how.ordered = outer
	b.how.needs(needs)
	kept.add(func(c *choice) { c.ordered, c.needs = true, needs })
	return nil
}

// planOnce is [nestedLoop.plan] of the join of the scan s, unless a run on the same tables with arguments of the same
// types has planned it.
func (b build) planOnce(ctx context.Context, s *scan, f *Filter, conditions []condition, keys []sortKey) ([]place, error) {
	if c := b.how.kept.chosen(); c.loops != nil {
		s.join.lookUpBy(c.loops)
		return c.places, nil
	}
	places, err := s.join.plan(ctx, s.table, f, conditions, b.order, keys)
	if err == nil {
		b.how.kept.add(func(c *choice) { c.places, c.loops = places, planOfLookups(s.join) })
	}
	return places, err
}

// keepAccess a to the table t, which has the indexes, that the rules chose.
func (b build) keepAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, a access) {
	if p := planOfAccess(t, indexes, a); p != nil {
		b.how.kept.add(func(c *choice) { c.access = p })
	}
}

// namedChange is an update or a delete once its names are resolved, as [build.namedChange] gives it. A run changes the
// scan, the conditions, and the RETURNING.
type namedChange struct {
	scan *scan
	// key of the table, of the positions of its columns, positions those of the columns of SET, and unique its unique
	// sets, for an update.
	key        []int
	of         map[string]int
	positions  []int
	unique     []uniqueSet
	conditions []condition
	ret        *returning
}

// clone of c for a run that reads with r, or nil for none.
func (c *namedChange) clone(r reader) *namedChange {
	if c == nil {
		return nil
	}
	n := *c
	n.scan, n.conditions, n.ret = c.scan.clone(r), cloneConditions(c.conditions), c.ret.clone()
	return &n
}

// namedInsert holds the resolved target of an insert of VALUES or a select. A run changes the conflict and the RETURNING.
type namedInsert struct {
	// table to insert into, and what [insertTarget] gives with it.
	table          *s4qlpb.CreateTable
	key, positions []int
	named          []bool
	missing        error
	conflict       *namedConflict
	ret            *returning
	// done is whether the conflict and the RETURNING are resolved too.
	done bool
}

// clone of i for a run, or nil for none.
func (i *namedInsert) clone() *namedInsert {
	if i == nil {
		return nil
	}
	n := *i
	n.ret = i.ret.clone()
	if i.conflict != nil {
		c := *i.conflict
		c.conditions = cloneConditions(c.conditions)
		n.conflict = &c
	}
	return &n
}

// namedConflict is the ON CONFLICT of an insert once its names are resolved, as [build.namedConflict] gives it.
type namedConflict struct {
	// positions of the columns of SET, and target the unique columns that the clause names.
	positions []int
	target    uniqueSet
	// both is the table of the rows that DO UPDATE reads, as [combinedTable] gives it, with the positions of its
	// columns, and the others are the assignments and the conditions on it.
	both       *s4qlpb.CreateTable
	of         map[string]int
	set        []Assignment
	filter     *Filter
	conditions []condition
}

// of gives the table that the names of r are of, or nil without a RETURNING.
func (r *returning) of() *s4qlpb.CreateTable {
	if r == nil {
		return nil
	}
	return r.table
}

// clone of r for a run, or nil for none.
func (r *returning) clone() *returning {
	if r == nil {
		return nil
	}
	n := *r
	n.list = r.list.clone()
	return &n
}

// clone of r for a run, or nil for none. The original and every clone share what a run only reads.
func (r *resultList) clone() *resultList {
	if r == nil {
		return nil
	}
	n := *r
	n.items, n.keys = slices.Clone(r.items), slices.Clone(r.keys)
	n.windows = slices.Clone(r.windows)
	for i, w := range r.windows {
		n.windows[i] = new(*w)
	}
	n.carried = slices.Clone(r.carried)
	for i := range r.items {
		if w := r.items[i].window; w != nil {
			n.items[i].window = n.windows[slices.Index(r.windows, w)]
		}
		for j, c := range r.carried {
			if c.item == &r.items[i] {
				n.carried[j].item = &n.items[i]
			}
			if c.constant == &r.items[i] {
				n.carried[j].constant = &n.items[i]
			}
		}
	}
	if r.inputs != nil {
		inputs := *r.inputs
		inputs.sortKeys = slices.Clone(inputs.sortKeys)
		n.inputs = &inputs
	}
	return &n
}

// clone of sel for a run that reads with r. The original and every clone share what a run only reads.
func (sel *namedSelect) clone(r reader) *namedSelect {
	c := *sel
	c.scan = sel.scan.clone(r)
	c.conditions = cloneConditions(sel.conditions)
	c.keys = slices.Clone(sel.keys)
	c.list = sel.list.clone()
	if d := sel.by.distinct; d != nil {
		c.by.distinct = new(*d)
		c.by.distinct.items = c.list.items
	}
	for i, k := range sel.keys {
		for j := range c.list.items {
			if k.item == &sel.list.items[j] {
				c.keys[i].item = &c.list.items[j]
			}
		}
	}
	return &c
}

// clone of the scan s for a run that reads with r, with the loops of its join.
func (s *scan) clone(r reader) *scan {
	c := *s
	c.r = r
	c.body, c.held = nil, nil
	c.join = s.join.clone(r)
	return &c
}

// clone of the loops up to j for a run that reads with r.
func (j *nestedLoop) clone(r reader) *nestedLoop {
	if j == nil {
		return nil
	}
	c := *j
	c.before = j.before.clone(r)
	c.outer.r, c.inner.r = r, r
	c.outer.body, c.outer.held, c.inner.body, c.inner.held = nil, nil, nil, nil
	return &c
}

// cloneConditions with those of their lists and their sides.
func cloneConditions(conditions []condition) []condition {
	conditions = slices.Clone(conditions)
	for i := range conditions {
		c := &conditions[i]
		c.list = cloneConditions(c.list)
		if c.sides != nil {
			c.sides = slices.Clone(c.sides)
			for j, side := range c.sides {
				c.sides[j] = cloneConditions(side)
			}
		}
	}
	return conditions
}

// clone of the names of the subqueries. Redirect every reference from a
// result or predicate to its own subquery. The rows of IN and the build of
// a correlated query belong to one run, even before the first row is read.
func (s *subqueries) clone(r reader, list *resultList, cs []condition) *subqueries {
	if s == nil {
		return nil
	}
	copy := *s
	copy.list = make([]*inner, len(s.list))
	for i, in := range s.list {
		n := new(*in)
		copy.list[i] = n
		if in.s != nil {
			n.s = in.s.clone(r)
		}
		n.list = in.list.clone()
		n.conditions = cloneConditions(in.conditions)
		if d := in.by.distinct; d != nil {
			n.by.distinct = new(*d)
		}
		if in.set != nil {
			n.set = &inSet{not: in.set.not}
		}
		if l := in.lateral; l != nil {
			n.lateral = &lateral{in: n, template: l.template, query: l.query, columns: l.columns, names: l.names, result: l.result, refused: l.refused}
		}
	}
	if list != nil {
		for i := range list.items {
			if in := list.items[i].subquery; in != nil {
				list.items[i].subquery = copy.list[in.number-1]
			}
		}
	}
	var redirect func([]condition)
	redirect = func(cs []condition) {
		for i := range cs {
			c := &cs[i]
			if c.set != nil {
				for j, in := range s.list {
					if c.set == in.set {
						c.set = copy.list[j].set
						break
					}
				}
			}
			if c.lateral != nil {
				c.lateral = copy.list[c.lateral.in.number-1].lateral
			}
			if c.testedLateral != nil {
				c.testedLateral = copy.list[c.testedLateral.in.number-1].lateral
			}
			redirect(c.list)
			for _, side := range c.sides {
				redirect(side)
			}
		}
	}
	redirect(cs)
	return &copy
}

// rebuild the parts whose preparation binds values, in the order in
// which name resolution encountered them.
func (s *subqueries) rebuild(ctx context.Context, b build) error {
	if s == nil {
		return nil
	}
	for _, number := range s.order {
		in := s.list[number-1]
		if in.lateral != nil {
			if err := s.checkLateral(ctx, b, in.lateral, nil); err != nil {
				return err
			}
		} else if in.set != nil {
			if err := s.buildSet(ctx, b, in); err != nil {
				return err
			}
		}
	}
	return nil
}
