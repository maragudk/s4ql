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
		s.join = &nestedLoop{before: s.join, number: s.join.count() + 1, outer: scan{r: b.r, table: outer, streams: first.streams, body: first.body, held: first.held}, inner: *inner, offset: in.Table.Offset, leftJoin: in.Left, bugs: b.how.bugs}
		if b.level != nil && b.level.items != nil {
			s.join.one, s.join.alike = b.level.items[b.item].one, b.level.items[b.item].alike
			s.join.written = b.written
			if in := b.level.query.Items[b.item]; in != nil && in.Merged {
				s.join.merged = b.level.in[slices.IndexFunc(b.level.in, func(in *level) bool { return in.item == b.item })]
			}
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
	outer, inner         scan
	offset               int
	probes               []probe
	constraints          []condition
	key                  []int
	primarySuffix, drawn bool
	lookups              int64
	left, right          filter

	leftJoin bool
	// one is whether the inner table is a body of at most one row.
	one bool
	// alike is whether two rows of that body can have the same key, where it has one.
	alike bool
	// written are the levels of the statement as the text has them, for the advice on how to write the join.
	written []*level
	// merged is the level of the body that is the inner table, where the select becomes one with it once the conditions
	// are checked, so that the keys and the indexes of its table find the rows; nil for any other.
	merged *level
	// match holds the conditions of ON of a left join. left holds those of the outer row alone, which only
	// the first loop has, and right the others.
	match filter
	// unmatched counts the outer rows of a left join that had no match.
	unmatched int64
	// star is set on the last loop of a select list with a * without a table, whose columns follow the
	// order of the tables.
	star bool
	// chain holds every loop, which the first one has where the statement joins a body, and empty is whether a condition between
	// values leaves the join no row, whatever the rows are.
	chain []*nestedLoop
	empty bool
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
func (j *nestedLoop) checkOn(ctx context.Context, together *s4qlpb.CreateTable, fcs []Condition, cs []condition) error {
	of := columnPositions(together)
	loops := j.loops()
	for i, c := range cs {
		last := j.lastTable(fcs[i], of, c)
		if !fcs[i].On || last <= fcs[i].Join {
			continue
		}
		advice, err := j.adviceOn(ctx, together, of, fcs, cs, fcs[i].Join, last)
		if err != nil {
			return err
		}
		kind, at := "ON", loops[fcs[i].Join-1]
		if at.leftJoin {
			kind = "ON of a left join"
		}
		return &stmt.NotSupportedError{What: fmt.Sprintf("%s that names %s, a table after its join; %s", kind, loops[last-1].name(together), advice), Offset: at.offset}
	}
	return nil
}

// adviceOn says what to write instead of an ON of the join at that names the table of the later join last.
// It prefers a rewrite after which the keys and indexes find the rows of both tables, then one that also needs
// an index, which it names. An ON of a left join decides something else once a condition has left it, so that
// comes last. Where no equality finds the rows of the later table, the advice to move a condition asks for one too,
// unless the next refusal names one that its left join does not use.
//
// WHERE takes a condition of an inner ON for the same rows, so an inner join can keep its place. Otherwise
// the later table comes first. The tables between the two lose nothing by that, because each has at least the
// tables before it that it had.
func (j *nestedLoop) adviceOn(ctx context.Context, together *s4qlpb.CreateTable, of map[string]int, fcs []Condition, cs []condition, at, last int) (string, error) {
	loops := j.loops()
	l, later := loops[at-1], loops[last-1]
	name, laterName := l.name(together), later.name(together)
	inTable := func(l *nestedLoop) func(int) bool {
		return func(position int) bool {
			return position >= l.width() && position < l.width()+len(l.inner.table.GetColumns())
		}
	}
	before := func(position int) bool { return position < l.width() }
	beforeOrLater := func(position int) bool { return before(position) || inTable(later)(position) }
	// finds gives the index that a lookup of the table by an equality with a column of others lacks, or "", and
	// whether there is such an equality. The conditions in the ON of the join moved count for the table too.
	finds := func(l *nestedLoop, others func(int) bool, moved int) (index string, ok bool, err error) {
		for i, c := range cs {
			fc := fcs[i]
			if own := fc.On && (fc.Join == l.number || fc.Join == moved); !own && (l.leftJoin || fc.On && loops[fc.Join-1].leftJoin) {
				continue
			}
			position, pins := l.pins(fc, of, c, others)
			if !pins {
				continue
			}
			s, column := l.source(position)
			if s == nil {
				continue
			}
			indexes, err := s.indexes(ctx)
			switch {
			case err != nil:
				return "", false, err
			case s.leads(indexes, column):
				return "", true, nil
			case !ok:
				index, ok = fmt.Sprintf("%v(%v)", identifier(s.table.GetTable()), identifier(displayName(s.table.GetColumns()[column].GetName()))), true
			}
		}
		return index, ok, nil
	}
	inPlace, foundInPlace, err := finds(l, before, 0)
	if err != nil {
		return "", err
	}
	after, foundAfter, err := finds(l, beforeOrLater, 0)
	if err != nil {
		return "", err
	}
	first, foundFirst, err := finds(later, before, 0)
	if err != nil {
		return "", err
	}
	moved := 0
	if l.leftJoin {
		moved = at
	}
	inLast, foundLast, err := finds(later, func(position int) bool { return position < later.width() }, moved)
	if err != nil {
		return "", err
	}

	// stays is that the ON keeps a condition, and needs that the ON of the later table names one that it would
	// pass. alone is that one of the two ONs has a condition on the later table and not on the other.
	var stays, needs, alone bool
	for i, c := range cs {
		fc := fcs[i]
		own, others := fc.On && fc.Join == at, fc.On && fc.Join == last
		stays = stays || own && j.lastTable(fc, of, c) <= at
		needs = needs || others && uses(fc, of, c, func(position int) bool { return position >= l.width() && position < later.width() })
		alone = alone || (own || others) && uses(fc, of, c, inTable(later)) && !uses(fc, of, c, inTable(l))
	}

	// named is that [nestedLoop.withoutLookup] names an equality that the left join of the later table does not use.
	named := false
	if !foundLast && later.leftJoin {
		for i, c := range cs {
			fc := fcs[i]
			position, pins := later.pins(fc, of, c, func(position int) bool { return position < later.width() })
			if !pins || c.op != stmt.OpEqual || fc.On && loops[fc.Join-1].leftJoin {
				continue
			}
			s, column := later.source(position)
			if s == nil {
				continue
			}
			indexes, err := s.indexes(ctx)
			if err != nil {
				return "", err
			}
			named = named || s.leads(indexes, column)
		}
	}

	type rewrite struct {
		advice  string
		indexes []string
		// rank of the rewrite: 0 for one that runs, 1 for one that needs an index, and 2 for one that comes last.
		rank int
	}
	var rewrites []rewrite
	add := func(ok bool, rank int, advice string, indexes ...string) {
		if !ok {
			return
		}
		indexes = slices.DeleteFunc(slices.Compact(indexes), func(ix string) bool { return ix == "" })
		rewrites = append(rewrites, rewrite{advice, indexes, max(rank, min(len(indexes), 1))})
	}
	find := func(l *nestedLoop, in string) string {
		column, constant := "the first column of a key or index", ""
		if l.inner.streams && l.merged == nil {
			// Every column of a body that is not merged finds its rows.
			column, constant = "one of its columns", ", and where none holds for every pair, by "+j.constant(l.name(together))
		}
		return fmt.Sprintf("find the rows of %s by an equality%s of %s with a column of an earlier table or a constant, which can give other rows%s", l.name(together), in, column, constant)
	}
	rest := func(found string) string {
		if foundLast || named {
			return found
		}
		return ", and " + find(later, " in its ON")
	}
	// An equality that is repeated stays where it is as well, since it can be all that another ON has.
	repeat := func(name string) string {
		return fmt.Sprintf("repeat the equality that finds the rows of %s in its ON", name)
	}
	ordered := fmt.Sprintf("join %s before %s%s", laterName, name, j.unstarred(together))
	add(!l.leftJoin && foundInPlace && stays, 0, "move the condition into WHERE"+rest(" for the same rows"), inPlace, inLast)
	add(!l.leftJoin && foundInPlace && !stays, 0, "move the condition into WHERE, and "+repeat(name)+rest(", for the same rows"), inPlace, inLast)
	add(foundFirst && foundAfter && !needs, 0, ordered, first, after)
	sorted := ordered
	if !alone {
		sorted += "; " + repeat(laterName)
	}
	sorted += fmt.Sprintf("; of the conditions in their two ONs, write each that names %[2]s in the ON of %[2]s, each other that names %[1]s in the ON of %[1]s, and the rest in WHERE", laterName, name)
	add(foundFirst && foundAfter && last == at+1 && !l.leftJoin && !later.leftJoin, 0, sorted, first, after)
	add(l.leftJoin && foundInPlace && stays, 2, fmt.Sprintf("move the condition into the ON of %s, where it decides which rows of %[1]s match", laterName)+rest(""), inPlace, inLast)

	if len(rewrites) == 0 {
		in := ""
		if l.leftJoin {
			in = " in its ON"
		}
		return find(l, in), nil
	}
	best := slices.MinFunc(rewrites, func(a, b rewrite) int { return a.rank - b.rank })
	if len(best.indexes) == 0 {
		return best.advice, nil
	}
	return "create an index on " + strings.Join(best.indexes, " and one on ") + ", and " + best.advice, nil
}

// unstarred says how a statement with a * gives the same columns with its tables in another order.
func (j *nestedLoop) unstarred(together *s4qlpb.CreateTable) string {
	if !j.star {
		return ""
	}
	first, _, _ := strings.Cut(together.GetColumns()[0].GetName(), "\x00")
	names := []string{identifier(first)}
	for _, l := range j.loops() {
		names = append(names, l.name(together))
	}
	var stars []string
	for i, name := range names {
		// A star of a name that two tables have gives the columns of both.
		if slices.ContainsFunc(names[:i], func(other string) bool { return fold(other) == fold(name) }) {
			return ", and write the columns in the order that they have now in place of *"
		}
		stars = append(stars, name+".*")
	}
	return ", and write " + strings.Join(stars, ", ") + " in place of *"
}

// source gives the scan that finds the rows of the inner table by an equality of its column at the position, and the
// position of that column there: for a body that is merged, one of the table that the column comes from, or nil for a
// value that the body computes.
func (j *nestedLoop) source(position int) (*scan, int) {
	if j.merged == nil {
		return &j.inner, position
	}
	l := j.merged
	for {
		if position = l.list.items[position].position; position < 0 {
			return nil, 0
		}
		if l.in == nil {
			return &scan{r: j.inner.r, table: l.table}, position
		}
		l = l.in[0]
	}
}

// pins gives the column of the inner table that the condition compares by an equality with a constant or a
// column that others accepts. It asks before the types are checked, which [nestedLoop.lookupBy] needs.
func (j *nestedLoop) pins(fc Condition, of map[string]int, c condition, others func(position int) bool) (int, bool) {
	if c.op != stmt.OpEqual && c.op != stmt.OpIsNull || c.fixed || c.correlated() || fc.List != nil || fc.Expression.Present() {
		return 0, false
	}
	inner := func(position int) bool {
		return position >= j.width() && position < j.width()+len(j.inner.table.GetColumns())
	}
	value, computed := fc.Value.(*Arithmetic)
	if computed && value.Expression.Kind == stmt.ExprColumn {
		// An alias of the select list is no column, and is refused later.
		pair, ok := of[value.Expression.Column.Fold()]
		switch {
		case !ok || c.position < 0:
			return 0, false
		case inner(c.position) && others(pair):
			return c.position - j.width(), true
		}
		return pair - j.width(), inner(pair) && others(c.position)
	}
	if computed && value.Expression.PerRow() || !inner(c.position) {
		return 0, false
	}
	position := c.position - j.width()
	if c.op == stmt.OpEqual {
		return position, true
	}
	// A test for NULL finds no row of a body that is held.
	s, column := j.source(position)
	return position, s != nil && !s.streams && s.table.GetColumns()[column].GetNullable()
}

// name of the inner table as the statement can write it.
func (j *nestedLoop) name(together *s4qlpb.CreateTable) string {
	table, _, _ := strings.Cut(together.GetColumns()[j.width()].GetName(), "\x00")
	return identifier(table)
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
		if err := l.planLookup(ctx, together, of, f.Conditions, cs, places); err != nil {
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
func (j *nestedLoop) planLookup(ctx context.Context, together *s4qlpb.CreateTable, of map[string]int, fcs []Condition, cs []condition, places []place) error {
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
		return j.planHeld(ctx, together, fcs, cs, places, of)
	}
	indexes, err := j.inner.indexes(ctx)
	if err != nil {
		return err
	}
	a, err := chooseAccess(t, indexes, j.constraints, orderBy{}, bugs{})
	if err != nil {
		return err
	}
	if a.point == nil && len(a.equal) == 0 {
		return j.withoutLookup(ctx, together, fcs, cs, places, of, indexes)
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

// withoutLookup refuses a join that no key of the inner table serves. Its
// advice names only changes that give the statement a lookup. For a left join
// the other order of the tables would be another question.
func (j *nestedLoop) withoutLookup(ctx context.Context, together *s4qlpb.CreateTable, fcs []Condition, cs []condition, places []place, of map[string]int, indexes []*s4qlpb.CreateIndex) error {
	t := j.inner.table
	kind, in, outerName := "join", "", "the outer"
	if j.leftJoin {
		kind, in, outerName = "left join", " in ON", "the left"
	}
	if j.before != nil {
		outerName = "an earlier"
	}
	refuse := func(advice string) error {
		return &stmt.NotSupportedError{What: fmt.Sprintf("%s without a lookup on %s; %s", kind, t.GetTable(), advice), Offset: j.offset}
	}
	width := j.width()
	name := func(position int) string {
		table, column, _ := strings.Cut(together.GetColumns()[position].GetName(), "\x00")
		return identifier(table) + "." + identifier(column)
	}
	if j.leftJoin {
		for i, c := range cs {
			if places[i] != (place{loop: j.number}) {
				continue
			}
			// An equality is not true of NULL, so the inner join gives the same rows.
			if by, _, ok := j.lookupBy(c); ok && by.op == stmt.OpEqual && j.inner.leads(indexes, by.position) {
				clause, into := "WHERE", "ON"
				if fcs[i].On {
					clause, into = "the ON of a later join", "its own ON"
					if !slices.ContainsFunc(slices.Delete(slices.Clone(fcs), i, i+1), func(fc Condition) bool { return fc.On && fc.Join == fcs[i].Join }) {
						// The later join would be left without an ON.
						return refuse(clause + " does not find rows of the right table; write JOIN for the same rows")
					}
				}
				return refuse(fmt.Sprintf("%s does not find rows of the right table; move the equality on %s into %s, where it decides which rows match, or write JOIN for the same rows", clause, name(width+by.position), into))
			}
		}
	}
	var outerIndexes []*s4qlpb.CreateIndex
	// Two tables can change places. A later one can not, where the tables between them find their rows by the first.
	swaps := !j.leftJoin && j.before == nil
	if swaps {
		var err error
		if outerIndexes, err = j.outer.indexes(ctx); err != nil {
			return err
		}
	}
	advice, swap := "", " or write the tables in the other order"
	if len(together.GetColumns()) > width+len(t.GetColumns()) {
		swap = " or write the first two tables in the other order"
	}
	for i, c := range j.constraints {
		if c.op != stmt.OpEqual && c.op != stmt.OpIsNull {
			continue
		}
		if advice == "" && !j.inner.streams {
			advice = fmt.Sprintf("create an index on %s(%s)", identifier(t.GetTable()), identifier(t.GetColumns()[c.position].GetName()))
		}
		if swaps && advice != "" && j.outer.leads(outerIndexes, j.probes[i].outer) {
			return refuse(advice + swap)
		}
	}
	if advice != "" {
		return refuse(advice)
	}
	for i, c := range cs {
		value, ok := fcs[i].Value.(*Arithmetic)
		// A column of the outer table gives a negative position, which leads no key.
		if !ok || c.op != stmt.OpEqual || !j.inner.leads(indexes, c.position-width) || places[i] != (place{loop: j.number, match: j.leftJoin}) {
			continue
		}
		outer := func(position int) bool { return position < width }
		inner := func(position int) bool { return position >= width }
		// The advice for a body, below, gives a rewrite with the same rows.
		if !j.inner.streams && mentions(value.Expression, of, outer) && !mentions(value.Expression, of, inner) {
			return refuse(fmt.Sprintf("an expression of %[1]s row cannot supply the key; compare %[2]s with a column of %[1]s table alone or a constant", outerName, name(c.position)))
		}
	}
	for i, c := range cs {
		if c.sides == nil || places[i].match != j.leftJoin || j.leftJoin && places[i].loop != j.number || slices.ContainsFunc(c.sides, func(side []condition) bool { return !j.finds(side, indexes) }) {
			continue
		}
		if j.leftJoin {
			return refuse("an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own")
		}
		return refuse("an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once")
	}
	if j.inner.streams {
		item, _, _ := strings.Cut(together.GetColumns()[width].GetName(), "\x00")
		return refuse(fmt.Sprintf("a CTE or a subquery in FROM of more than one row needs an equality%[1]s of one of its columns with a column of %[2]s table or a constant, and where none holds for every pair, %[3]s", in, outerName, j.constant(identifier(item))))
	}
	return refuse(fmt.Sprintf("pin the first column of a key or index by equality%s with a column of %s table or a constant", in, outerName))
}

// constant says how every row of the body that the statement calls item is found, by a column that has the same value in
// each.
func (j *nestedLoop) constant(item string) string {
	// GROUP BY and ORDER BY can take the name for another column than before where the statement has it.
	one := "one"
	for i := 1; slices.ContainsFunc(j.written, func(l *level) bool { return l.names(one) }); i++ {
		one = fmt.Sprint("one", i)
	}
	named := ""
	if slices.ContainsFunc(j.written, (*level).starsBody) {
		named = ", with every column under its name, such as x.k AS k, in place of a * that would show it"
	}
	return fmt.Sprintf("a result column %[1]s of the value 1, and %[2]s.%[1]s = 1 in the ON%[3]s", one, item, named)
}

// finds reports whether the conditions of a side of an OR would give a join of their own its lookup.
func (j *nestedLoop) finds(side []condition, indexes []*s4qlpb.CreateIndex) bool {
	return slices.ContainsFunc(side, func(c condition) bool {
		by, _, ok := j.lookupBy(c)
		return ok && (by.op == stmt.OpEqual || by.op == stmt.OpIsNull && !j.inner.streams) && j.inner.leads(indexes, by.position)
	})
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

// leadsKey reports whether the column at the position is the first of the
// primary key or of an index of the table t, so that an equality alone
// gives a lookup by it. A negative position leads none.
func leadsKey(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, position int) bool {
	return primaryKey(t)[0] == position || slices.ContainsFunc(indexes, func(ix *s4qlpb.CreateIndex) bool {
		return indexKey(t, ix)[0] == position
	})
}

// indexes of the table of the scan. A body has none.
func (s *scan) indexes(ctx context.Context) ([]*s4qlpb.CreateIndex, error) {
	if s.streams {
		return nil, nil
	}
	return s.r.indexes(ctx, s.table.GetTable())
}

// leads reports whether an equality of the column at the position alone gives a lookup of the scan: one that
// [leadsKey] accepts, or any column of a body, whose rows are held.
func (s *scan) leads(indexes []*s4qlpb.CreateIndex, position int) bool {
	if s.streams {
		return position >= 0 && position < len(s.table.GetColumns())
	}
	return leadsKey(s.table, indexes, position)
}

// planHeld is the lookup of a loop whose inner table is a body: by the columns that a condition compares with =. A body of at most one row needs
// none.
func (j *nestedLoop) planHeld(ctx context.Context, together *s4qlpb.CreateTable, fcs []Condition, cs []condition, places []place, of map[string]int) error {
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
		return j.withoutLookup(ctx, together, fcs, cs, places, of, nil)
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

func (j *nestedLoop) lookup(row []*s4qlpb.Value) (access, error) {
	for i, p := range j.probes {
		if p.outer >= 0 {
			j.constraints[i].value = row[j.bugs.shifted(j, p.outer)]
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
		return access{point: pointOf(t, j.constraints)}, nil
	}
	scan, err := fit(t, a.index, j.key, j.constraints, bugs{})
	scan.backward = a.backward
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
	return func(yield func([]*s4qlpb.Value, error) bool) {
		matched := false
		// before is the scan of the table before the inner one.
		rows, before := j.outer.rows, &j.outer
		if j.before != nil {
			rows, before = j.before.rows, &j.before.inner
		}
		if j.bugs.chainMiddleBackward && j.before != nil {
			// Its direction in the event stays as it was.
			before.access.backward = !before.access.backward
			defer func() { before.access.backward = !before.access.backward }()
		}
		if j.before == nil {
			if err := j.fill(ctx, !j.empty); err != nil {
				yield(nil, err)
				return
			}
		}
		var last []*s4qlpb.Value
		for outer, err := range rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			tested := outer
			if j.bugs.orOuterLoop {
				// The planted bug reads the columns of the inner table as NULL.
				tested = slices.Clip(outer)
				for range j.inner.table.GetColumns() {
					tested = append(tested, null())
				}
			}
			ok, err := j.left.holds(tested)
			if err != nil {
				yield(nil, err)
				return
			}
			if !ok {
				continue
			}
			if err := j.open(ctx); err != nil {
				yield(nil, err)
				return
			}
			inner := j.inner
			inner.access, err = j.lookup(outer)
			if err != nil {
				yield(nil, err)
				return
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
			if inner.access.none && skips {
				continue
			}
			if !inner.access.none {
				j.lookups++
			}
			switch {
			case j.bugs.joinInnerBackward:
				inner.access.backward = !inner.access.backward
			case j.bugs.joinOuterDirection:
				inner.access.backward = before.access.backward
			}
			if !j.bugs.joinMatchKept {
				matched = j.bugs.chainMatchShared && j.before != nil && j.before.leftJoin && !j.nullsBefore(outer)
			}
			tested = outer
			if j.bugs.chainEarlierRow && j.before != nil && last != nil {
				tested = last
			}
			last = outer
			pairs, read := 0, 0
			for right, err := range inner.rows(ctx) {
				if err != nil {
					yield(nil, err)
					return
				}
				if read++; read == 2 && j.bugs.keyLookupUnique && partOfKey(inner.table, inner.access) {
					// The planted bug.
					break
				}
				row := append(slices.Clip(tested), right...)
				if j.bugs.joinedNullsMatch && j.inner.held != nil {
					j.equalNulls(row, len(tested))
				}
				if j.bugs.joinWhereFirst {
					// The planted bug lets an error of WHERE come before ON.
					if _, err := j.right.holds(row); err != nil {
						yield(nil, err)
						return
					}
				}
				if j.leftJoin {
					ok, err := j.holds(&j.match, row)
					if err != nil {
						yield(nil, err)
						return
					}
					if !ok {
						continue
					}
					matched = matched || !j.bugs.joinWhereMatches
				}
				ok, err := j.holds(&j.right, row)
				if err != nil {
					yield(nil, err)
					return
				}
				if !ok {
					continue
				}
				matched = true
				if j.bugs.chainEarlierRow || j.bugs.joinedNullsMatch {
					// The planted bug tests the conditions on another row than the one it gives.
					row = append(slices.Clip(outer), right...)
				}
				if pairs++; pairs == 2 && j.bugs.joinSecondMatch {
					continue
				}
				if !yield(row, nil) {
					return
				}
			}
			if !j.leftJoin && (matched || !j.bugs.chainNullsSurvive || !j.nullsBefore(outer)) || j.leftJoin && matched && !j.bugs.joinNullsAlways {
				continue
			}
			if j.leftJoin {
				j.unmatched++
			}
			if j.bugs.joinUnmatchedLost || j.bugs.joinedUnmatchedLost && j.inner.held != nil {
				continue
			}
			row := slices.Clip(outer)
			for range j.inner.table.GetColumns() {
				row = append(row, null())
			}
			ok, err = j.right.holds(row)
			if err != nil {
				yield(nil, err)
				return
			}
			// With the planted bug joinWhereMatches, WHERE has made its choice on the pairs. The other one
			// keeps the row of NULLs that the ON of the inner join removes.
			if (ok || j.bugs.joinWhereMatches || !j.leftJoin && j.bugs.chainNullsSurvive) && !yield(row, nil) {
				return
			}
			if ok && j.leftJoin && j.bugs.joinedUnmatchedTwice && j.inner.held != nil && !yield(row, nil) {
				return
			}
			if ok && j.bugs.chainUnmatchedTwice && j.nullsBefore(outer) && !yield(row, nil) {
				return
			}
		}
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
	outer.access.backward = b.how.backward
	for i, l := range loops {
		if l.inner.streams {
			continue
		}
		l.drawn = b.how.drawn
		l.inner.access.backward = i < len(b.how.innerBackward) && b.how.innerBackward[i]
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
		loops[i].drawn = false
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
			what := "column named twice in GROUP BY; leave out the later one"
			if key.HasSpelledLiteral() {
				// The statement can have it in two ways, such as 1.0 and 1.00, and a result column is a term only in its own.
				what += ", and write its literals everywhere as the first one does"
			}
			return &stmt.NotSupportedError{What: what, Offset: a.GroupOffsets[i]}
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
				return &stmt.NotSupportedError{What: "column named twice in ORDER BY; leave out the later one", Offset: at}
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
