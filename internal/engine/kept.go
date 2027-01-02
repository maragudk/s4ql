package engine

import (
	"context"
	"maps"
	"reflect"
	"slices"

	"google.golang.org/protobuf/reflect/protoreflect"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// What the runs of a text share beside its plan.
//
// A statement resolves its names, tests whether its order is total, and chooses its access from its text and the
// schema, and from its arguments only in part. The engine keeps the first two and the choice with the plan of the
// text, as a [resolution], and a run takes a copy of what it changes. The second run of a text leaves the first one.
//
// Nothing of it can be stale. A resolution holds the message of each table that it was made from and those of its
// indexes, and every run looks its tables up in its own transaction and takes the resolution only if it gets the
// same messages. The storage gives one message for one definition, and never changes it, as [core.ReadTx.Table]
// says. So a change of the schema by this connection, by another, or by another instance, one inside the
// transaction, and its rollback each give the run other messages, or those of before, and what was kept then holds
// again. A resolution of other messages takes the place of the one that is kept.
//
// What depends on the arguments is computed by each run, or kept by the types of all arguments, with NULL as a
// type, as a [choice]: which index serves the statement, for a run whose comparisons have no NULL, and whether its
// order is total. The values that the scan looks up are those of the run. A run that is refused keeps nothing, so
// the next one is refused by the schema of its own.

// The most choices that a text keeps, one for each combination of the types of its arguments. Those after them are made at
// each run.
const maxChoices = 4

// resolution of a statement by a schema. Many runs use it, also at the same time, so nothing changes it.
type resolution struct {
	// tables that the statement names, each as often as it does.
	tables []resolvedTable
	// sel is the select of a single level. An insert of a select also has query and levels.
	sel    *namedSelect
	change *namedChange
	insert *namedInsert
	// columns of the tables whose expressions the statement binds.
	columns []tableColumnsAt
	choices []*choice
	// query and levels have the names of the bodies before their types are known.
	query  *Query
	levels []preparedLevel
	subs   *subqueries
}

// tableColumnsAt has the positions of the columns of a table, as [columnPositions] gives them.
type tableColumnsAt struct {
	table *s4qlpb.CreateTable
	of    map[string]int
}

// resolvedTable is what a name of a table stood for.
type resolvedTable struct {
	name    string
	table   *s4qlpb.CreateTable
	indexes []*s4qlpb.CreateIndex
	// indexed is whether the statement depends on the indexes too.
	indexed bool
}

// choice of a statement for arguments of the types.
type choice struct {
	types []byte
	// ordered is whether the order of the statement is known to be total, and needs the unique indexes that make
	// it so, for the event.
	ordered bool
	needs   []string
	// places are those of the conditions of a join, and loops how each loop finds its rows, or nil.
	places []place
	loops  []lookupPlan
	// access is that of the first table, or nil.
	access *accessPlan
	// parts are the separate builds of this query. The types of an enclosing
	// query's arguments decide the types of the columns of a body.
	parts    map[part]*choice
	sel      *namedSelect
	subs     *subqueries
	programs []checkedExpression
	// direct is the whole plan of the statement, or nil.
	direct *directPlan
}

// lookupPlan is what [nestedLoop.plan] gives a loop.
type lookupPlan struct {
	// by is the lookup key of a materialized body.
	by            []int
	probes        []probe
	constraints   []condition
	key           []int
	primarySuffix bool
	access        access
}

// accessPlan is an access without its values.
type accessPlan struct {
	// point is whether the access is the one row of a primary key.
	point bool
	// chosen has no values, and key is that of its index, or the primary key.
	chosen access
	key    []core.KeyColumn
}

// keptRun is what one run takes from the resolution of its text and leaves in it. A nil run keeps nothing.
type keptRun struct {
	e       *Engine
	planned *planned
	// from is the resolution that holds in the transaction of the run, or nil, and named the one that the run made
	// in its place.
	from, named *resolution
	// types of the arguments, of the choice for them in from, or nil, and made the one that the run made or added to.
	types []byte
	of    *choice
	made  *choice
	// parts collect their choices separately until publication.
	parts map[part]*keptRun
	// ready is set once the statement has been built successfully.
	ready bool
}

// keptRunOf a run of p in the transaction of r, with the arguments args.
func (e *Engine) keptRunOf(ctx context.Context, p *planned, r reader, args []*s4qlpb.Value) *keptRun {
	if p == nil || e.path != (path{}) || !p.again.Load() || p.unkept.Load() {
		return nil
	}
	k := &keptRun{e: e, planned: p, types: typesOf(args)}
	if from := p.resolution.Load(); from != nil && e.taken(ctx, from, r) {
		k.from = from
		if i := slices.IndexFunc(from.choices, k.same); i >= 0 {
			k.of = from.choices[i]
		} else if e.bugs.resolvedTypes && len(from.choices) > 0 {
			k.of = from.choices[0]
		}
	}
	return k
}

// typesOf the arguments, a byte for each.
func typesOf(args []*s4qlpb.Value) []byte {
	types := make([]byte, len(args))
	for i, v := range args {
		types[i] = byte(v.WhichKind())
	}
	return types
}

// holds reports whether the names of the tables stand for the same in the transaction of r.
func (res *resolution) holds(ctx context.Context, r reader) bool {
	for _, t := range res.tables {
		table, err := r.table(ctx, t.name)
		if err != nil || table != t.table {
			return false
		}
		if !t.indexed {
			continue
		}
		indexes, err := r.indexes(ctx, t.name)
		if err != nil || !slices.Equal(indexes, t.indexes) {
			return false
		}
	}
	return true
}

// same reports whether c is the choice of the run.
func (k *keptRun) same(c *choice) bool {
	return slices.Equal(c.types, k.types)
}

// taken is the resolution that the run takes, or an empty one.
func (k *keptRun) taken() resolution {
	if k == nil || k.from == nil {
		return resolution{}
	}
	return *k.from
}

// name the resolution res, which the run made, by its tables, whose messages it looks up in the transaction of r where
// they are not known.
func (k *keptRun) name(ctx context.Context, r reader, res resolution, tables ...resolvedTable) error {
	if k == nil {
		return nil
	}
	for _, t := range tables {
		var err error
		if t.table == nil {
			if t.table, err = r.table(ctx, t.name); err != nil {
				return err
			}
		}
		if t.indexed {
			if t.indexes, err = r.indexes(ctx, t.name); err != nil {
				return err
			}
			t.indexes = slices.Clone(t.indexes)
		}
		res.tables = append(res.tables, t)
	}
	add := func(t *s4qlpb.CreateTable) {
		if t != nil && !slices.ContainsFunc(res.columns, func(c tableColumnsAt) bool { return c.table == t }) {
			res.columns = append(res.columns, tableColumnsAt{t, columnPositions(t)})
		}
	}
	switch {
	case res.sel != nil:
		add(res.sel.scan.table)
	case res.change != nil:
		add(res.change.scan.table)
		add(res.change.ret.of())
	case res.insert != nil:
		add(res.insert.table)
		add(res.insert.ret.of())
		if c := res.insert.conflict; c != nil {
			add(c.both)
		}
	}
	k.named = &res
	return nil
}

// positions is [columnPositions] of the table t, which the runs of a text compute once. Nobody changes it.
func (b build) positions(t *s4qlpb.CreateTable) map[string]int {
	if k := b.how.kept; k != nil {
		res := k.from
		if res == nil {
			res = k.named
		}
		if res != nil {
			for _, c := range res.columns {
				if c.table == t {
					return c.of
				}
			}
		}
	}
	return columnPositions(t)
}

// chosen is the choice for the types of the arguments, or an empty one.
func (k *keptRun) chosen() choice {
	if k == nil || k.of == nil {
		return choice{}
	}
	return *k.of
}

// add to the choice that the run leaves.
func (k *keptRun) add(set func(*choice)) {
	if k == nil {
		return
	}
	if k.made == nil {
		c := k.chosen()
		c.types = k.types
		k.made = &c
	}
	set(k.made)
}

// part identifies a subquery by its number or a level by its position in
// the traversal of the original or merged levels. These are separate builds.
type part struct {
	stage               stage
	level, sub, lateral int
}

func (k *keptRun) part(id part) *keptRun {
	if k == nil {
		return nil
	}
	if p := k.parts[id]; p != nil {
		return p
	}
	if k.parts == nil {
		k.parts = make(map[part]*keptRun)
	}
	p := &keptRun{e: k.e, types: k.types, of: k.chosen().parts[id]}
	k.parts[id] = p
	return p
}

// finish collects the changes of the parts without changing a published map.
func (k *keptRun) finish() *choice {
	var parts map[part]*choice
	for id, p := range k.parts {
		if c := p.finish(); c != nil {
			if parts == nil {
				parts = maps.Clone(k.chosen().parts)
				if parts == nil {
					parts = make(map[part]*choice)
				}
			}
			parts[id] = c
		}
	}
	if parts != nil {
		k.add(func(c *choice) { c.parts = parts })
	}
	return k.made
}

// keep marks a successful build. A body can first choose its access while
// reading rows. Publish once, after the last such choice.
func (k *keptRun) keep() {
	if k != nil {
		k.ready = true
	}
}

func (k *keptRun) publish() {
	if k == nil || !k.ready {
		return
	}
	k.finish()
	res := k.from
	if k.named != nil {
		res = k.named
	}
	if res == nil || res == k.from && k.made == nil {
		return
	}
	if k.made != nil {
		more := *res
		more.choices = slices.DeleteFunc(slices.Clone(res.choices), k.same)
		if len(more.choices) == maxChoices {
			return
		}
		more.choices = append(more.choices, k.made)
		res = &more
	}
	if k.e.bugs.resolvedRolledBack {
		k.e.kept.Store(keptResolution{res}, k.e.changes())
	}
	k.e.texts.resolve(k.planned, res)
}

// planOfAccess a of a filter of the conditions on the table t, without its values, or nil for one of no row, which only
// the values of the run decide.
func planOfAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, a access) *accessPlan {
	if a.none {
		return nil
	}
	p := &accessPlan{point: a.point != nil, chosen: a, key: core.IndexKey(t, nil)}
	for _, ix := range indexes {
		if ix.GetIndex() == a.index {
			p.key = core.IndexKey(t, ix)
		}
	}
	c := &p.chosen
	c.point, c.equal, c.points, c.after, c.lower, c.upper, c.ranges = nil, nil, nil, nil, bound{}, bound{}, nil
	return p
}

// access of the plan with the values of the conditions, of which none is never true.
func (p *accessPlan) access(t *s4qlpb.CreateTable, conditions []condition) (access, error) {
	a := p.chosen
	if p.point {
		a.point = pointOf(t, conditions)
		return a, nil
	}
	fitted, err := fit(t, a.index, placesOf(p.key), conditions, bugs{})
	if err != nil {
		return access{}, err
	}
	if fitted, err = fitted.directed(p.key); err != nil {
		return access{}, err
	}
	a.equal, a.points, a.after, a.lower, a.upper, a.ranges, a.planted = fitted.equal, fitted.points, fitted.after, fitted.lower, fitted.upper, fitted.ranges, fitted.planted
	return a, nil
}

// planOfLookups gives how each loop of the chain up to j finds its rows, once [nestedLoop.plan] has planned them.
func planOfLookups(j *nestedLoop) []lookupPlan {
	var all []lookupPlan
	for _, l := range j.loops() {
		all = append(all, lookupPlan{by: l.inner.by, probes: slices.Clone(l.probes), constraints: slices.Clone(l.constraints), key: l.key, primarySuffix: l.primarySuffix, access: l.inner.access})
	}
	return all
}

// lookUpBy the plans in the loops of the chain up to j.
func (j *nestedLoop) lookUpBy(plans []lookupPlan) {
	for i, l := range j.loops() {
		p := plans[i]
		l.inner.by = p.by
		l.probes, l.constraints = p.probes, slices.Clone(p.constraints)
		l.key, l.primarySuffix, l.inner.access = p.key, p.primarySuffix, p.access
	}
}

// messageBytes is about how many bytes the message m takes with all that it holds. It counts no less than there are.
func messageBytes(m protoreflect.Message) int {
	n := int(reflect.TypeOf(m.Interface()).Elem().Size())
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		one := func(v protoreflect.Value) {
			switch f.Kind() {
			case protoreflect.MessageKind:
				n += messageBytes(v.Message())
			case protoreflect.StringKind:
				n += len(v.String())
			case protoreflect.BytesKind:
				n += len(v.Bytes())
			}
		}
		// The field, or the slice of a list.
		n += 24
		if !f.IsList() {
			one(v)
			return true
		}
		for i := range v.List().Len() {
			// A slice has room for at most about twice as many.
			n += 2 * 16
			one(v.List().Get(i))
		}
		return true
	})
	return n + 2*len(m.GetUnknown())
}

// readTables adds every real table of the select, including those of a
// shadowing CTE, a join, and the arms of a compound.
func readTables(tables []resolvedTable, s *stmt.Select) []resolvedTable {
	for _, name := range s.Tables() {
		tables = append(tables, resolvedTable{name: name.Value, indexed: true})
	}
	return tables
}

func (s *subqueries) dependencies(tables []resolvedTable) []resolvedTable {
	for _, in := range s.all() {
		tables = readTables(tables, in.query.Select)
	}
	return tables
}
