package engine

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// scope gives the expression and projection operators a single row layout.
// Names in this private schema use the separator of [stmt.Name.Fold].
// The scans still use the original tables, including for self-joins.
func (b build) scope(ctx context.Context, n *Scan, s *scan) error {
	schema := s4qlpb.CreateTable_builder{Table: new(s.table.GetTable())}
	add := func(node *Scan, t *s4qlpb.CreateTable) {
		name := t.GetTable()
		if node.Alias.Raw != "" {
			name = node.Alias.Value
		}
		for _, k := range t.GetPrimaryKey() {
			schema.PrimaryKey = append(schema.PrimaryKey, k+uint32(len(schema.Columns)))
		}
		for _, c := range t.GetColumns() {
			schema.Columns = append(schema.Columns, s4qlpb.Column_builder{Name: new(name + "\x00" + c.GetName()), Type: new(c.GetType()), Nullable: new(c.GetNullable())}.Build())
		}
	}
	add(n, s.table)
	outer, first := s.table, *s
	if n.Inner != nil {
		// The rows of a body are those of the first scan of the loops.
		s.streams, s.body, s.held = false, nil, nil
	}
	for in := n.Inner; in != nil; in = in.Inner {
		b.item++
		alone := *in
		alone.Inner = nil
		src, err := b.node(ctx, &alone)
		if err != nil {
			return err
		}
		inner := src.(*scan)
		s.join = &nestedLoop{before: s.join, number: s.join.count() + 1, outer: scan{r: b.r, table: outer, streams: first.streams, body: first.body, held: first.held}, inner: *inner, offset: in.Table.Offset, leftJoin: in.Left, names: b.how.names, bugs: b.how.bugs}
		if b.level != nil && b.level.items != nil {
			s.join.one, s.join.alike = b.level.items[b.item].one, b.level.items[b.item].alike
			if in.Table.Raw == "" && s.join.inner.streams {
				s.join.offset = b.level.query.Items[b.item].Offset
			}
		}
		add(in, inner.table)
		outer, first = schema.Build(), scan{}
	}
	s.table = schema.Build()
	return nil
}

func displayName(name string) string {
	if _, col, ok := strings.Cut(name, "\x00"); ok {
		return col
	}
	return name
}

// scopedPositions indexes both spellings of a column. A duplicate
// spelling resolves to neither column and carries its own diagnostic.
func scopedPositions(t *s4qlpb.CreateTable) map[string]int {
	of := map[string]int{}
	for i, c := range t.GetColumns() {
		for _, name := range []string{c.GetName(), displayName(c.GetName())} {
			key := fold(name)
			if _, ok := of["\x00"+key]; ok {
				continue
			}
			if _, ok := of[key]; ok {
				delete(of, key)
				of["\x00"+key] = i
			} else {
				of[key] = i
			}
		}
	}
	return of
}

func ambiguousColumn(of map[string]int, n stmt.Name) bool {
	_, ambiguous := of["\x00"+n.Fold()]
	return ambiguous
}

func missingScopedColumn(of map[string]int, outer *s4qlpb.CreateTable, n stmt.Name) error {
	if outer != nil {
		if columns := columnPositions(outer); ambiguousColumn(columns, n) {
			return missingColumn(columns, n)
		}
	}
	return missingColumn(of, n)
}

func missingColumn(of map[string]int, n stmt.Name) error {
	text := n.Value
	if n.Qualifier != "" {
		text = n.Qualifier + "." + text
	}
	if ambiguousColumn(of, n) {
		return ambiguity(text, n.Offset)
	}
	if n.Qualifier != "" {
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "no such column: " + text, Offset: n.Offset}
	}
	return noSuchResultColumn(n)
}

func ambiguity(text string, offset int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "ambiguous column name: " + text, Offset: offset}
}

// expandStars writes the columns of each star into the select list. They also act as aliases in ORDER
// BY. missing is SQLite's error for the last star of a table that the statement does not have. SQLite
// goes on after it, so the count of the columns and the table of [build.firstSubqueryTable] come first.
func expandStars(p *Project, t *s4qlpb.CreateTable) (_ *Project, missing error) {
	results := p.Results
	if p.Star {
		results = []ResultColumn{{Star: true}}
	}
	if p.Columns != nil {
		// Give sorted joins the same projection as the result spool.
		project := *p
		project.Columns = nil
		for _, name := range p.Columns {
			project.Results = append(project.Results, ResultColumn{Column: name})
		}
		return &project, nil
	}
	if !slices.ContainsFunc(results, func(c ResultColumn) bool { return c.Star }) {
		return p, nil
	}
	stars := p.Stars
	project := *p
	project.Star = false
	project.Results = nil
	for _, c := range results {
		if !c.Star {
			project.Results = append(project.Results, c)
			continue
		}
		offset := -1
		if len(stars) > 0 {
			offset, stars = stars[0], stars[1:]
		}
		start := len(project.Results)
		for _, col := range t.GetColumns() {
			table, name, _ := strings.Cut(col.GetName(), "\x00")
			if c.StarTable.Raw != "" && c.StarTable.Fold() != fold(table) {
				continue
			}
			ref := stmt.Name{Qualifier: table, Value: name, Raw: name, Offset: offset}
			project.Results = append(project.Results, ResultColumn{Column: ref, FromStar: true})
		}
		if len(project.Results) == start {
			missing = noSuchTable(c.StarTable.Value)
		}
		if len(project.Results) > maxResultColumns {
			// The caller counts them, and needs no more of them.
			break
		}
	}
	return &project, missing
}

// nestedLoop keeps one outer row while the inner cursor yields every
// match. A join of more tables is a chain: the rows of each loop are the outer
// rows of the next, and the last loop gives the rows of the join.
//
// Probes refer to bound conditions by position so that constants and scalar
// subqueries need not run until the lookup has been checked.
//
// A left join has the conditions of its ON apart. They run on each pair, and
// a pair that passes them all is a match. Only then do the conditions of WHERE
// on the inner table filter it. An outer row without a match is paired with
// NULL for every inner column, and WHERE filters that row too. No condition of
// WHERE serves the lookup, because a pair that the lookup hides cannot match.
// A condition between values in ON holds for every pair or for none, and stays
// among the others, because one before it can fail and no left row is lost by it.
//
// Every other condition, of WHERE or of the ON of an inner join, filters the rows of
// the first loop that has all its columns, whichever clause it is in.
type nestedLoop struct {
	// before is the loop whose rows are the outer rows of this one, or nil for the first.
	before *nestedLoop
	// number of the join in the text, from 1.
	number int
	// outer is the scan of the first table. After the first loop it has the row layout of the
	// tables before inner, and is not read.
	outer, inner  scan
	offset        int
	probes        []probe
	constraints   []condition
	key           []int
	primarySuffix bool
	lookups       int64
	left, right   filter

	// reuse lets the loop overwrite the pair that it gave last, as [lend] says.
	reuse bool

	leftJoin bool
	// one is whether the inner table is a body of at most one row.
	one bool
	// alike is whether two rows of that body can have the same key, where it has one.
	alike bool
	// match holds the conditions of ON of a left join. left holds those of the outer row alone, which only
	// the first loop has, and right the others.
	match filter
	// unmatched counts the outer rows of a left join that had no match.
	unmatched int64
	// chain holds every loop, which the first one has, and empty is whether a condition between values leaves the join no row,
	// whatever the rows are.
	chain []*nestedLoop
	empty bool
	// names are those of the text of the statement, or nil.
	names *textNames
	// bugs planted in the loops, for the tests of this package.
	bugs bugs
}

// count of the loops of the chain up to this one.
func (j *nestedLoop) count() int {
	if j == nil {
		return 0
	}
	return j.number
}

// loops of the chain, the first one first.
func (j *nestedLoop) loops() []*nestedLoop {
	all := make([]*nestedLoop, j.count())
	for ; j != nil; j = j.before {
		all[j.number-1] = j
	}
	return all
}

// extended gives the columns of each body that the loops read as the right of a left join, with the number of the columns before those
// of the body, or nil. A row without a match has NULL in all of them, as a row of the body can have in its key.
func (j *nestedLoop) extended() map[int]int {
	var all map[int]int
	for _, l := range j.loops() {
		if !l.leftJoin || !l.inner.streams {
			continue
		}
		if all == nil {
			all = map[int]int{}
		}
		for i := range l.inner.table.GetColumns() {
			all[l.width()+i] = l.width()
		}
	}
	return all
}

// first loop of the chain, whose outer scan is the only one that is read.
func (j *nestedLoop) first() *nestedLoop {
	for j.before != nil {
		j = j.before
	}
	return j
}

// width is the number of the columns before those of the inner table.
func (j *nestedLoop) width() int { return len(j.outer.table.GetColumns()) }

type probe struct {
	condition int
	outer     int // -1 for a constant
}

// place of a condition in the loops: the number of its loop, or 0 for the rows of the first table, and
// whether it is one of ON of a left join, which decides there what matches.
type place struct {
	loop  int
	match bool
}

// lastTable gives the number of the last table that the condition names, from 0 for the first, and 0
// also for one that names none.
func (j *nestedLoop) lastTable(fc Condition, of map[string]int, c condition) int {
	for ; j != nil; j = j.before {
		if usesInner(fc, of, j.width(), c) {
			return j.number
		}
	}
	return 0
}

// checkOn refuses an ON that names a table after its join. SQLite gives an error for one of a left join,
// and takes one of an inner join for a condition of WHERE.
func (j *nestedLoop) checkOn(together *s4qlpb.CreateTable, fcs []Condition, cs []condition) error {
	of := columnPositions(together)
	loops := j.loops()
	for i, c := range cs {
		last := j.lastTable(fcs[i], of, c)
		if !fcs[i].On || last <= fcs[i].Join {
			continue
		}
		kind, at := "ON", loops[fcs[i].Join-1]
		if at.leftJoin {
			kind = "ON of a left join"
		}
		return &stmt.NotSupportedError{What: fmt.Sprintf("%s that names %s, a table after its join", kind, loops[last-1].name(together)), Offset: at.offset}
	}
	return nil
}

// name of the inner table as the statement can write it.
func (j *nestedLoop) name(together *s4qlpb.CreateTable) string {
	table, _, _ := strings.Cut(together.GetColumns()[j.width()].GetName(), "\x00")
	return itemInMessage(identifier(table))
}

// itemInMessage is the name of an item of FROM in a message, which says what the item is for a subquery without an alias.
func itemInMessage(name string) string {
	if strings.HasPrefix(name, unnamed) {
		return "a subquery"
	}
	return name
}

// plan gives each condition its place and each loop its lookup, in the order of the tables, and refuses
// the first loop without one.
func (j *nestedLoop) plan(ctx context.Context, together *s4qlpb.CreateTable, f *Filter, cs []condition, order orderBy, keys []sortKey) ([]place, error) {
	loops := j.loops()
	if !order.grouped && max(len(keys), len(order.columns)) > core.MaxSpoolKeys {
		return nil, &stmt.NotSupportedError{What: "more than 999 join sort keys", Offset: loops[0].offset}
	}
	of := columnPositions(together)
	places := make([]place, len(cs))
	for i, c := range cs {
		fc := f.Conditions[i]
		last := j.lastTable(fc, of, c)
		places[i] = place{loop: last}
		// With the planted bug joinOnFilters, a condition of ON on the outer row alone filters it.
		if fc.On && loops[fc.Join-1].leftJoin && (!j.bugs.joinOnFilters || c.fixed || last == fc.Join) {
			places[i] = place{loop: fc.Join, match: true}
		}
	}
	for _, l := range loops {
		if err := l.planLookup(ctx, cs, places); err != nil {
			return nil, err
		}
	}
	for i, c := range cs {
		// The planted bugs move a condition of a later ON on an inner table before it.
		if p, fc := &places[i], f.Conditions[i]; (j.bugs.chainOnFilters || j.bugs.chainOnMatches) && fc.On && !c.fixed {
			switch last := j.lastTable(fc, of, c); {
			case last == 0 || last == fc.Join:
			case p.match && j.bugs.chainOnFilters:
				*p = place{loop: last}
			case !p.match && j.bugs.chainOnMatches:
				p.match = loops[last-1].leftJoin
			}
		}
	}
	return places, nil
}

// planLookup of the loop by the conditions that have their place in it, for a left join by those of its ON alone.
func (j *nestedLoop) planLookup(ctx context.Context, cs []condition, places []place) error {
	for i, c := range cs {
		if places[i] != (place{loop: j.number, match: j.leftJoin}) {
			continue
		}
		if by, outer, ok := j.lookupBy(c); ok {
			j.probes = append(j.probes, probe{condition: i, outer: outer})
			j.constraints = append(j.constraints, by)
		}
	}
	t := j.inner.table
	if j.inner.streams {
		return j.planHeld()
	}
	indexes, err := j.inner.indexes(ctx)
	if err != nil {
		return err
	}
	a, err := chooseAccess(t, indexes, j.constraints, orderBy{used: j.names.of(t)}, bugs{})
	if err != nil {
		return err
	}
	if a.point == nil && len(a.equal) == 0 {
		return j.withoutLookup()
	}
	j.inner.access = a
	j.key = primaryKey(t)
	for _, ix := range indexes {
		if ix.GetIndex() == a.index {
			j.key = indexKey(t, ix)
			j.primarySuffix = !slices.ContainsFunc(core.IndexKey(t, ix)[len(a.equal):], func(c core.KeyColumn) bool { return c.Descending })
			break
		}
	}
	j.keepBounds()
	return nil
}

// lookupBy gives the condition on the inner table alone by which c could
// serve the lookup, and the position of the outer column that supplies its
// value, or -1 for a constant. The access choice needs only the column and the
// operator, so every comparison has the same non-NULL value until a row
// supplies it.
func (j *nestedLoop) lookupBy(c condition) (by condition, outer int, ok bool) {
	width := j.width()
	by = condition{position: c.position - width, op: c.op, value: s4qlpb.Value_builder{Integer: new(int64(0))}.Build()}
	switch {
	case c.paired && c.position >= width && c.pair < width:
		return by, c.pair, true
	case c.paired && c.position < width && c.pair >= width:
		by.position, by.op = c.pair-width, c.op.Swapped()
		return by, c.position, true
	case c.perRow() || c.position < width || by.position >= len(j.inner.table.GetColumns()):
		// A side of an OR can also name a table after this one.
		return condition{}, 0, false
	}
	// A test for NULL of a column that is NOT NULL cannot pin a key. Leave it to the filter.
	return by, -1, c.op != stmt.OpIsNull || j.inner.table.GetColumns()[by.position].GetNullable()
}

// withoutLookup refuses a join that no key of the inner table serves.
func (j *nestedLoop) withoutLookup() error {
	kind := "join"
	if j.leftJoin {
		kind = "left join"
	}
	return &stmt.NotSupportedError{What: fmt.Sprintf("%s without a lookup on %s", kind, itemInMessage(j.inner.table.GetTable())), Offset: j.offset}
}

// identifier gives the name of a table or a column as a statement can write it: in quotes where the
// bare name is a keyword, TRUE or FALSE, or not one word. The tokenizer also takes a name with quotes
// or brackets of its own for one word.
func identifier(name string) string {
	kind, n := token.Next(name)
	if kind == token.ID && n == len(name) && !strings.ContainsAny(name[:1], "\"`[") && fold(name) != "true" && fold(name) != "false" {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// indexes of the table of the scan. A body has none.
func (s *scan) indexes(ctx context.Context) ([]*s4qlpb.CreateIndex, error) {
	if s.streams {
		return nil, nil
	}
	return s.r.indexes(ctx, s.table.GetTable())
}

// planHeld is the lookup of a loop whose inner table is a body: by the columns that a condition compares with =. A body of at most one row needs
// none.
func (j *nestedLoop) planHeld() error {
	j.inner.by = nil
	var constraints []condition
	var probes []probe
	for i, c := range j.constraints {
		if c.op == stmt.OpEqual && !slices.Contains(j.inner.by, c.position) {
			j.inner.by = append(j.inner.by, c.position)
			constraints, probes = append(constraints, c), append(probes, j.probes[i])
		}
	}
	j.constraints, j.probes = constraints, probes
	if probes == nil && !j.one {
		return j.withoutLookup()
	}
	return nil
}

// keepBounds keeps only the first pin of each leading key column
// and bounds on the following one. A NULL in any other comparison
// must wait its turn in the filter, after earlier errors.
func (j *nestedLoop) keepBounds() {
	pins := max(len(j.inner.access.point), len(j.inner.access.equal))
	next := -1
	if pins < len(j.key) {
		next = j.key[pins]
	}
	pin := map[int]bool{}
	for _, pos := range j.key[:pins] {
		pin[pos] = true
	}
	n := 0
	for i, c := range j.constraints {
		switch c.op {
		case stmt.OpEqual, stmt.OpIsNull:
			if !pin[c.position] {
				continue
			}
			delete(pin, c.position)
		case stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
			if c.position != next {
				continue
			}
		default:
			continue
		}
		j.constraints[n], j.probes[n] = c, j.probes[i]
		n++
	}
	j.constraints, j.probes = j.constraints[:n], j.probes[:n]
}

// usesInner reports whether the condition has a column of a table after the first width columns.
func usesInner(fc Condition, of map[string]int, width int, c condition) bool {
	return uses(fc, of, c, func(position int) bool { return position >= width })
}

// uses reports whether the condition has a column at a position that in accepts. It walks the expression
// operands too, including IN elements, and the sides of an OR.
func uses(fc Condition, of map[string]int, c condition, in func(int) bool) bool {
	for i, side := range fc.Sides {
		if i > 0 && c.bugs != nil && c.bugs.orOuterLoop {
			// The planted bug.
			break
		}
		for j, inside := range side {
			if uses(inside, of, c.sides[i][j], in) {
				return true
			}
		}
	}
	if in(c.position) || c.paired && in(c.pair) {
		return true
	}
	if c.set != nil && c.set.lateral.uses(in) || c.lateral.uses(in) || c.testedLateral.uses(in) {
		return true
	}
	uses := func(v Expr) bool { a, ok := v.(*Arithmetic); return ok && mentions(a.Expression, of, in) }
	return mentions(fc.Expression, of, in) || uses(fc.Value) || slices.ContainsFunc(fc.List, uses)
}

// mentions reports whether e has a column at a position that in accepts.
func mentions(e stmt.Expression, of map[string]int, in func(int) bool) bool {
	if e.Kind == stmt.ExprColumn {
		return in(of[e.Column.Fold()])
	}
	return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return mentions(o, of, in) })
}

// lookup gives the access of the inner table for the outer row, with its values in the memory of pinned.
func (j *nestedLoop) lookup(row, pinned []*s4qlpb.Value) (access, error) {
	for i, p := range j.probes {
		if p.outer >= 0 {
			j.constraints[i].value = row[j.bugs.shifted(j, p.outer)]
			if err := asked(j.constraints[i].value, p.outer); err != nil {
				return access{}, err
			}
			if op := &j.constraints[i].op; j.bugs.joinNullEquals && j.inner.access.point == nil && (*op == stmt.OpEqual || *op == stmt.OpIsNull) {
				// The planted bug looks NULL up as IS NULL does.
				*op = map[bool]stmt.Operator{true: stmt.OpIsNull, false: stmt.OpEqual}[row[p.outer].HasNull()]
			}
		}
		if j.constraints[i].value.HasNull() && j.constraints[i].op != stmt.OpIsNull && (!j.bugs.joinedNullsMatch || j.inner.held == nil) {
			return access{none: true}, nil
		}
	}
	if j.bugs.joinKeyKept {
		// The planted bug looks every outer row up by the values of the first.
		for i := range j.probes {
			j.probes[i].outer = -1
		}
	}
	t, a := j.inner.table, j.inner.access
	if j.inner.streams {
		a.equal = nil
		for _, c := range j.constraints {
			a.equal = append(a.equal, c.value)
		}
		return a, nil
	}
	if a.point != nil {
		return access{point: pointIn(pinned, t, j.constraints), columns: a.columns}, nil
	}
	scan, err := fitIn(pinned, t, a.index, j.key, j.constraints, bugs{})
	scan.backward, scan.columns, scan.covering = a.backward, a.columns, a.covering
	return scan, err
}

// fill computes the bodies that the loops hold, in the order of the text, before the first row of any of them. Of a join
// that needs no row, it computes only those that another place reads too, as SQLite does.
func (j *nestedLoop) fill(ctx context.Context, needed bool) error {
	held := []*heldBody{j.outer.held}
	for _, l := range j.chain {
		held = append(held, l.inner.held)
	}
	for i, h := range held {
		if j.bugs.joinedLazy && i > 0 {
			break
		}
		if h != nil && (needed || h.shared) {
			if err := h.fill(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// open the reader of the held rows of the inner table, if it is a body.
func (j *nestedLoop) open(ctx context.Context) error {
	if h := j.inner.held; h != nil && j.inner.found == nil {
		var err error
		if j.bugs.joinedLazy {
			if err := h.fill(ctx); err != nil {
				return err
			}
		}
		if j.inner.found, err = h.table.Reader(ctx, j.inner.by); err != nil {
			return fromCore(err)
		}
	} else if h != nil && j.bugs.joinedPerRow {
		return h.again(ctx)
	}
	return nil
}

func (j *nestedLoop) scanned() *scan { return &j.first().outer }

func (j *nestedLoop) columns() []Column {
	outer := j.outer.columns
	if j.before != nil {
		outer = j.before.columns
	}
	return append(outer(), j.inner.columns()...)
}

func (j *nestedLoop) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return passRows(ctx, j)
}

func (j *nestedLoop) below() source {
	if j.before != nil {
		return j.before
	}
	return &j.outer
}

func (j *nestedLoop) pass(ctx context.Context) (passing, error) {
	if j.before == nil {
		if err := j.fill(ctx, !j.empty); err != nil {
			return nil, err
		}
	}
	w := &joining{ctx: ctx, j: j}
	if j.bugs.chainMiddleBackward && j.before != nil {
		// Its direction in the event stays as it was.
		w.turned = &j.scanBefore().access
		w.turned.backward = !w.turned.backward
	}
	return w, nil
}

// scanBefore is the scan of the table before the inner one.
func (j *nestedLoop) scanBefore() *scan {
	if j.before != nil {
		return &j.before.inner
	}
	return &j.outer
}

// joining is the work of a [nestedLoop] in one run: it looks up the rows of the inner table for each outer row. It is an
// [opener], because the cursor over those rows is open from one row of the join to the next.
type joining struct {
	ctx context.Context
	j   *nestedLoop
	// inner is the scan of the inner table for the last outer row, and rows its cursor, or nil once it has ended.
	inner scan
	rows  cursor
	// held is the cursor of the lookups that start over from one outer row to the next, or nil, and holds whether there is one.
	// pinned is the memory of the values of a lookup.
	held   *heldLookups
	holds  bool
	pinned []*s4qlpb.Value
	// matched is whether the last outer row had a match.
	matched bool
	// more is how often the row of the last outer row without a match comes again, for the planted bugs.
	more int
	// tested is the outer row that the conditions see, which only the planted bug chainEarlierRow makes another one than the
	// last, and read and pairs count the inner rows of the last that were read and given, for the planted bugs.
	tested, last []*s4qlpb.Value
	read, pairs  int
	// lent is the last pair of a loop with reuse.
	lent []*s4qlpb.Value
	// turned is the access whose direction the planted bug chainMiddleBackward has changed, or nil.
	turned *access
}

func (w *joining) row(outer []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	if w.more > 0 {
		w.more--
		return w.j.nulls(outer), w.then(), nil
	}
	if w.rows == nil {
		if found, err := w.lookup(outer); err != nil || !found {
			return nil, goOn, err
		}
	}
	for {
		right, err := w.rows.next()
		if err != nil {
			return nil, goOn, err
		}
		if w.read++; right == nil || w.read == 2 && w.j.bugs.keyLookupUnique && partOfKey(w.inner.table, w.inner.access) {
			// (With keyLookupUnique, the planted bug.)
			break
		}
		if row, err := w.pair(outer, right); row != nil || err != nil {
			return row, again, err
		}
	}
	w.leave(false)
	return w.alone(outer)
}

// lookup opens the inner scan for the outer row, or reports false for an outer row that no row of the join comes from.
func (w *joining) lookup(outer []*s4qlpb.Value) (bool, error) {
	j := w.j
	tested := outer
	if j.bugs.orOuterLoop {
		// The planted bug reads the columns of the inner table as NULL.
		tested = slices.Clip(outer)
		for range j.inner.table.GetColumns() {
			tested = append(tested, null())
		}
	}
	if ok, err := j.left.holds(tested); err != nil || !ok {
		return false, err
	}
	if err := j.open(w.ctx); err != nil {
		return false, err
	}
	w.inner = j.inner
	var err error
	if w.inner.access, err = j.lookup(outer, w.pinned); err != nil {
		return false, err
	}
	skips := !j.leftJoin
	switch {
	case j.bugs.joinNullKeySkips:
		// The planted bug skips the outer row of a left join too.
		skips = true
	case j.bugs.chainNullsSurvive && j.nullsBefore(outer):
		// The planted bug gives an outer row of NULLs of an inner join a row of NULLs below.
		skips = false
	}
	if w.inner.access.none && skips {
		return false, nil
	}
	if !w.inner.access.none {
		j.lookups++
	}
	switch {
	case j.bugs.joinInnerBackward:
		w.inner.access.backward = !w.inner.access.backward
	case j.bugs.joinOuterDirection:
		w.inner.access.backward = j.scanBefore().access.backward
	}
	if !j.bugs.joinMatchKept {
		w.matched = j.bugs.chainMatchShared && j.before != nil && j.before.leftJoin && !j.nullsBefore(outer)
	}
	w.tested = outer
	if j.bugs.chainEarlierRow && j.before != nil && w.last != nil {
		w.tested = w.last
	}
	w.last = outer
	w.read, w.pairs = 0, 0
	w.rows = w.scan()
	return true, nil
}

// scan gives the cursor over the rows of the inner scan for the last outer row.
func (w *joining) scan() cursor {
	s := &w.inner
	if !s.reuse || s.access.none || s.streams {
		return s.cursor(w.ctx)
	}
	if !w.holds {
		// The values of a lookup are used until the next one, which takes their memory.
		w.holds = true
		if r, ok := s.r.(interface {
			lookups(ctx context.Context, name string) lookups
		}); ok {
			if rows := r.lookups(w.ctx, s.table.GetTable()); rows != nil {
				rows.lend(s.ahead)
				w.held = &heldLookups{ctx: w.ctx, rows: rows}
			}
		}
	}
	if w.held == nil {
		return s.cursor(w.ctx)
	}
	w.pinned = s.access.equal
	scan := core.IndexScan{Index: s.access.index, Equal: s.access.equal, Lower: s.access.lower.core(), Upper: s.access.upper.core(), Backward: s.access.backward, Columns: s.access.columns}
	if s.access.point != nil {
		// A scan for the whole primary key gives the row that a get does.
		w.pinned = s.access.point
		scan.Equal = s.access.point
	}
	if w.j.bugs.joinLookupKept && w.held.repeats(scan.Equal) {
		return w.held
	}
	w.held.started = false
	w.held.rows.again(scan)
	return w.held
}

// heldLookups is the cursor over the rows of the lookups of a [joining], one after the other, as [scanCursor] gives those of one.
type heldLookups struct {
	ctx  context.Context
	rows lookups
	// started is whether the rows of the last lookup have begun.
	started bool
	// last are the values of the last lookup, for a planted bug.
	last []*s4qlpb.Value
}

func (h *heldLookups) next() ([]*s4qlpb.Value, error) {
	if !h.started {
		h.started = true
		if err := h.ctx.Err(); err != nil {
			return nil, err
		}
	}
	row, err := h.rows.next()
	if err == nil && row != nil && h.ctx.Done() != nil {
		err = h.ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// close does nothing between two lookups, whose rows the next one ends. [joining.close] closes the cursor.
func (h *heldLookups) close(panicked bool) {
	if panicked {
		h.rows.close(true)
	}
}

// pair gives the outer row with the row right of the inner table, or nil if they are no row of the join.
func (w *joining) pair(outer, right []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	j := w.j
	row := w.with(w.tested, right)
	if j.bugs.joinedNullsMatch && j.inner.held != nil {
		j.equalNulls(row, len(w.tested))
	}
	if j.bugs.joinWhereFirst {
		// The planted bug lets an error of WHERE come before ON.
		if _, err := j.right.holds(row); err != nil {
			return nil, err
		}
	}
	if j.leftJoin {
		if ok, err := j.holds(&j.match, row); err != nil || !ok {
			return nil, err
		}
		w.matched = w.matched || !j.bugs.joinWhereMatches
	}
	if ok, err := j.holds(&j.right, row); err != nil || !ok {
		return nil, err
	}
	w.matched = true
	if j.bugs.chainEarlierRow || j.bugs.joinedNullsMatch {
		// The planted bug tests the conditions on another row than the one it gives.
		row = append(slices.Clip(outer), right...)
	}
	if w.pairs++; w.pairs == 2 && j.bugs.joinSecondMatch {
		return nil, nil
	}
	return row, nil
}

// with gives the outer row with the row right of the inner table behind it.
func (w *joining) with(outer, right []*s4qlpb.Value) []*s4qlpb.Value {
	if !w.j.reuse {
		return append(slices.Clip(outer), right...)
	}
	w.lent = append(append(w.lent[:0], outer...), right...)
	return w.lent
}

// alone gives the outer row with NULL for every inner column, once its lookup has ended, if a left join gives it so.
func (w *joining) alone(outer []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	j := w.j
	if !j.leftJoin && (w.matched || !j.bugs.chainNullsSurvive || !j.nullsBefore(outer)) || j.leftJoin && w.matched && !j.bugs.joinNullsAlways {
		return nil, goOn, nil
	}
	if j.leftJoin {
		j.unmatched++
	}
	if j.bugs.joinUnmatchedLost || j.bugs.joinedUnmatchedLost && j.inner.held != nil {
		return nil, goOn, nil
	}
	row := j.nulls(outer)
	ok, err := j.right.holds(row)
	if err != nil {
		return nil, goOn, err
	}
	// The planted bugs give the row again.
	if ok && j.leftJoin && j.bugs.joinedUnmatchedTwice && j.inner.held != nil {
		w.more++
	}
	if ok && j.bugs.chainUnmatchedTwice && j.nullsBefore(outer) {
		w.more++
	}
	// With the planted bug joinWhereMatches, WHERE has made its choice on the pairs. The other one
	// keeps the row of NULLs that the ON of the inner join removes.
	if !ok && !j.bugs.joinWhereMatches && (j.leftJoin || !j.bugs.chainNullsSurvive) {
		return nil, goOn, nil
	}
	return row, w.then(), nil
}

// then is what the work needs after an outer row without a match.
func (w *joining) then() verdict {
	if w.more > 0 {
		return again
	}
	return goOn
}

// nulls gives the outer row with NULL for every inner column.
func (j *nestedLoop) nulls(outer []*s4qlpb.Value) []*s4qlpb.Value {
	row := slices.Clip(outer)
	for range j.inner.table.GetColumns() {
		row = append(row, null())
	}
	return row
}

func (w *joining) end(err error) ([]*s4qlpb.Value, verdict, error) { return nil, goOn, err }

func (w *joining) leave(panicked bool) {
	if rows := w.rows; rows != nil {
		w.rows = nil
		rows.close(panicked)
	}
}

func (w *joining) close() {
	if w.held != nil {
		w.held.rows.close(false)
	}
	if w.turned != nil {
		w.turned.backward = !w.turned.backward
	}
}

// joinRows puts each condition in its place: at the first loop with all its columns, except
// those of ON of a left join, which stay together on the pair.
// The physical scans never see a sort or a limit on the combined rows.
func (b build) joinRows(ctx context.Context, s *scan, cs []condition, places []place, keys []sortKey, n int64) (source, error) {
	j := s.join
	loops := j.loops()
	outer := &loops[0].outer
	outer.join = j
	outer.subqueries = s.subqueries
	for _, l := range loops {
		l.left.limit, l.match.limit, l.right.limit = b.limit, b.limit, b.limit
		for i, p := range l.probes {
			if p.outer < 0 {
				l.constraints[i].value = cs[p.condition].value
			}
		}
	}
	empty := false
	for i, c := range cs {
		at := &loops[0].left
		if p := places[i]; p.match {
			at = &loops[p.loop-1].match
			if j.bugs.orOnWhere && c.sides != nil {
				// The planted bug leaves an OR of ON to the conditions of WHERE.
				at = &loops[p.loop-1].right
			}
			// The planted bug takes a condition between values of ON for one of WHERE.
			empty = empty || b.how.bugs.joinFalseEmpties && c.once && !c.outcome
		} else if p.loop > 0 {
			at = &loops[p.loop-1].right
			if j.bugs.chainConditionLate {
				at = &j.right
			}
		}
		at.conditions = append(at.conditions, c)
	}
	loops[0].chain = loops
	loops[0].empty = slices.ContainsFunc(loops[0].left.conditions, func(c condition) bool { return c.once && !c.outcome && !c.inLoop })
	a := access{none: loops[0].empty}
	if !outer.streams {
		physical := b
		physical.order = orderBy{}
		var err error
		if a, err = physical.access(ctx, outer.table, loops[0].left.conditions); err != nil {
			return nil, err
		}
	}
	if empty {
		a = access{none: true}
	}
	outer.access = a
	if b.agg != nil {
		return j, nil
	}
	if d := b.order.distinct; d != nil {
		if outer.access.order = sorted; len(d.keys) == 0 {
			outer.access.order = delivered
		}
		return j, nil
	}
	if keys == nil {
		if len(b.order.columns) == 0 {
			return j, nil
		}
		if j.delivers(b.order.columns) {
			outer.access.order = delivered
			return j, nil
		}
		for _, c := range b.order.columns {
			keys = append(keys, sortKey{position: c.Position, descending: c.Descending})
		}
	}
	outer.access.order = sorted
	// The sort copies what it keeps of a pair.
	lend(j, core.MaxReadAhead)
	// A sort of joined rows needs the same projection, candidate test
	// and SQLite record-length check as a sort of finished groups.
	// Equal keys stay in the arrival order of the loops.
	r := b.list
	r.keyBy(keys)
	var src source = j
	if b.how.bugs.joinLimitFirst && b.order.limited {
		// The planted bug sorts the first pairs of the loops.
		src = &limit{src: j, n: n}
	}
	sorted := &spooledGroups{source: src, list: r, engine: b.how.e, usage: b.how.usage, explicit: len(keys), limit: b.limit, limited: b.order.limited, n: n}
	if b.how.bugs.joinUncharged {
		// The planted bug leaves the rows out of the budget of the statement.
		return &uncharged{spooledGroups: sorted, usage: b.how.usage}, nil
	}
	return sorted, nil
}

// keyBy makes the keys those of a sort that computes the select list too.
func (r *resultList) keyBy(keys []sortKey) {
	r.keyed = make([]bool, len(r.items))
	for _, k := range keys {
		key := groupKey{position: k.position, descending: k.descending}
		for i := range r.items {
			if &r.items[i] == k.item || r.items[i].position == k.position {
				key.result = i + 1
				r.keyed[i] = true
				break
			}
		}
		r.keys = append(r.keys, key)
	}
}

// delivers recognizes the outer primary key, optionally followed by
// the primary keys of the inner tables, in the order of the loops and up to
// any of them. An equality prefix of an inner index is
// constant within each outer row, so its remaining key can serve too.
func (j *nestedLoop) delivers(by []core.KeyColumn) bool {
	loops := j.loops()
	first := &loops[0].outer.access
	if first.index != "" || loops[0].outer.streams {
		// A body gives its rows in an order of its own.
		return false
	}
	outer := primaryKey(loops[0].outer.table)
	if len(by) < len(outer) {
		return false
	}
	for i, k := range outer {
		if by[i].Position != k || by[i].Descending != by[0].Descending {
			return false
		}
	}
	rest := by[len(outer):]
	var backward []bool
	for _, l := range loops {
		if len(rest) == 0 {
			break
		}
		key := primaryKey(l.inner.table)
		if l.inner.streams {
			if !l.one && (len(key) == 0 || slices.ContainsFunc(key, func(k int) bool { return !slices.Contains(l.inner.by, k) })) {
				return false
			}
			// It has at most one row for each outer row, whose columns order nothing.
			for len(rest) > 0 && rest[0].Position >= l.width() && rest[0].Position < l.width()+len(l.inner.table.GetColumns()) {
				rest = rest[1:]
			}
			if l.alike && !l.one && len(rest) > 0 {
				// The loops after it run once for each of two equal rows.
				return false
			}
			backward = append(backward, false)
			continue
		}
		if len(rest) < len(key) {
			return false
		}
		for i, k := range key {
			if rest[i].Position != l.width()+k || rest[i].Descending != rest[0].Descending {
				return false
			}
		}
		// A secondary index may store key columns in reverse order.
		if l.inner.access.index != "" && (!slices.Equal(l.key[len(l.inner.access.equal):], key) || !l.primarySuffix) {
			return false
		}
		backward = append(backward, rest[0].Descending)
		rest = rest[len(key):]
	}
	if len(rest) > 0 {
		return false
	}
	if j.bugs.chainOrderCrossed {
		slices.Reverse(backward)
	}
	for i, b := range backward {
		loops[i].inner.access.backward = b
	}
	first.backward = by[0].Descending
	return true
}

// resolvedExpression gives two references to the same column a single
// spelling. Only comparison uses the copy. The plan retains the SQL text.
func resolvedExpression(e stmt.Expression, of map[string]int) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		if pos, ok := of[e.Column.Fold()]; ok {
			e.Column = stmt.Name{Value: fmt.Sprint(pos)}
		}
	}
	e.Operands = slices.Clone(e.Operands)
	for i, child := range e.Operands {
		e.Operands[i] = resolvedExpression(child, of)
	}
	return e
}

// checkResolvedKeys repeats the statement pass's duplicate checks when
// both qualified and bare names can describe one column, for the grouping
// terms, the terms of the ORDER BY o, or nil, and the aggregates. SQLite shares
// one accumulator for identical aggregate calls, including random draws.
func checkResolvedKeys(t *s4qlpb.CreateTable, a *Aggregate, o *Order) error {
	if len(t.GetColumns()) == 0 || !strings.ContainsRune(t.GetColumns()[0].GetName(), 0) {
		return nil
	}
	if a == nil {
		return nil
	}
	of := columnPositions(t)
	var groups []stmt.Expression
	for i, e := range a.GroupBy {
		key := resolvedExpression(e, of)
		if slices.ContainsFunc(groups, key.Equal) {
			return &stmt.NotSupportedError{What: "column named twice in GROUP BY", Offset: a.GroupOffsets[i]}
		}
		groups = append(groups, key)
	}
	if o != nil {
		ordered := map[int]bool{}
		for _, c := range o.Columns {
			if c.Group == 0 {
				continue
			}
			if ordered[c.Group] {
				at := c.Column.Offset
				if c.Expression.Present() {
					at = c.Expression.Span.Start
				}
				return &stmt.NotSupportedError{What: "column named twice in ORDER BY", Offset: at}
			}
			ordered[c.Group] = true
		}
	}
	var random []AggregateTerm
	for _, term := range a.Aggregates {
		if term.Argument.Random() {
			term.Argument = resolvedExpression(term.Argument, of)
			if aggregateTermIndex(random, term) >= 0 {
				return &stmt.NotSupportedError{What: "duplicate aggregate with randomblob", Offset: term.Span.Start}
			}
			random = append(random, term)
		}
	}
	return nil
}
