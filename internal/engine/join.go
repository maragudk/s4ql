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
	if n.Inner != nil {
		src, err := b.node(ctx, n.Inner)
		if err != nil {
			return err
		}
		in := src.(*scan)
		s.join = &nestedLoop{outer: scan{r: b.r, table: s.table}, inner: *in, offset: n.Inner.Table.Offset, leftJoin: n.Inner.Left, on: len(n.Inner.On), bugs: b.how.bugs}
		add(n.Inner, in.table)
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
func expandStars(p *Project, o *Order, t *s4qlpb.CreateTable) (_ *Project, _ *Order, missing error) {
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
		return &project, o, nil
	}
	if !slices.ContainsFunc(results, func(c ResultColumn) bool { return c.Star }) {
		return p, o, nil
	}
	names := map[string]stmt.Name{}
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
			if _, ok := names[fold(name)]; !ok {
				names[fold(name)] = ref
			}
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
	if o != nil {
		order := *o
		order.Columns = slices.Clone(o.Columns)
		for i, c := range order.Columns {
			if n, ok := names[c.Column.Fold()]; ok && c.Result == 0 {
				n.Offset = c.Column.Offset
				order.Columns[i].Column = n
			}
		}
		o = &order
	}
	return &project, o, missing
}

// nestedLoop keeps one outer row while the inner cursor yields every
// match. Probes refer to bound conditions by position so that constants
// and scalar subqueries need not run until the lookup has been checked.
//
// A left join has the conditions of its ON apart. They run on each pair, and
// a pair that passes them all is a match. Only then do the conditions of WHERE
// on the inner table filter it. An outer row without a match is paired with
// NULL for every inner column, and WHERE filters that row too. No condition of
// WHERE serves the lookup, because a pair that the lookup hides cannot match.
// A condition between values in ON holds for every pair or for none, and stays
// among the others, because one before it can fail and no left row is lost by it.
type nestedLoop struct {
	outer, inner         scan
	offset               int
	probes               []probe
	outerOnly            []bool
	constraints          []condition
	key                  []int
	primarySuffix, drawn bool
	lookups              int64
	left, right          filter

	leftJoin bool
	// on is how many conditions ON of a left join has. They come after those of WHERE.
	on int
	// match holds those conditions.
	match filter
	// unmatched counts the outer rows of a left join that had no match.
	unmatched int64
	// bugs planted in the loops, for the tests of this package.
	bugs bugs
}

// matches reports whether the condition at i of n is one of ON of a left join.
func (j *nestedLoop) matches(i, n int) bool { return j.leftJoin && i >= n-j.on }

type probe struct {
	condition int
	outer     int // -1 for a constant
}

func (j *nestedLoop) plan(ctx context.Context, together *s4qlpb.CreateTable, f *Filter, cs []condition, order orderBy, keys []sortKey) error {
	if !order.grouped && max(len(keys), len(order.columns)) > core.MaxSpoolKeys {
		return &stmt.NotSupportedError{What: "more than 999 join sort keys", Offset: j.offset}
	}
	width := len(j.outer.table.GetColumns())
	of := columnPositions(together)
	for i, c := range cs {
		on := j.matches(i, len(cs))
		// With the planted bug joinOnFilters, a condition of ON on the outer row alone filters it.
		filters := !on || j.bugs.joinOnFilters && !c.fixed
		j.outerOnly = append(j.outerOnly, filters && !usesInner(f.Conditions[i], of, width, c))
		if j.leftJoin && !on {
			continue
		}
		if by, outer, ok := j.lookupBy(c); ok {
			j.probes = append(j.probes, probe{condition: i, outer: outer})
			j.constraints = append(j.constraints, by)
		}
	}
	t := j.inner.table
	indexes, err := j.inner.r.indexes(ctx, t.GetTable())
	if err != nil {
		return err
	}
	a, err := chooseAccess(t, indexes, j.constraints, orderBy{}, bugs{})
	if err != nil {
		return err
	}
	if a.point == nil && len(a.equal) == 0 {
		return j.withoutLookup(ctx, together, f.Conditions, cs, of, indexes)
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
	width := len(j.outer.table.GetColumns())
	by = condition{position: c.position - width, op: c.op, value: s4qlpb.Value_builder{Integer: new(int64(0))}.Build()}
	switch {
	case c.paired && c.position >= width && c.pair < width:
		return by, c.pair, true
	case c.paired && c.position < width && c.pair >= width:
		by.position, by.op = c.pair-width, c.op.Swapped()
		return by, c.position, true
	case c.perRow() || c.position < width:
		return condition{}, 0, false
	}
	// A test for NULL of a column that is NOT NULL cannot pin a key. Leave it to the filter.
	return by, -1, c.op != stmt.OpIsNull || j.inner.table.GetColumns()[by.position].GetNullable()
}

// withoutLookup refuses a join that no key of the inner table serves. Its
// advice names only changes that give the statement a lookup. For a left join
// the other order of the tables would be another question.
func (j *nestedLoop) withoutLookup(ctx context.Context, together *s4qlpb.CreateTable, fcs []Condition, cs []condition, of map[string]int, indexes []*s4qlpb.CreateIndex) error {
	t := j.inner.table
	kind, in, outerName := "join", "", "outer"
	if j.leftJoin {
		kind, in, outerName = "left join", " in ON", "left"
	}
	refuse := func(advice string) error {
		return &stmt.NotSupportedError{What: fmt.Sprintf("%s without a lookup on %s; %s", kind, t.GetTable(), advice), Offset: j.offset}
	}
	width := len(j.outer.table.GetColumns())
	name := func(position int) string {
		table, column, _ := strings.Cut(together.GetColumns()[position].GetName(), "\x00")
		return identifier(table) + "." + identifier(column)
	}
	if j.leftJoin {
		for _, c := range cs[:len(cs)-j.on] {
			// An equality is not true of NULL, so the inner join gives the same rows.
			if by, _, ok := j.lookupBy(c); ok && by.op == stmt.OpEqual && leadsKey(t, indexes, by.position) {
				return refuse(fmt.Sprintf("WHERE does not find rows of the right table; move the equality on %s into ON, where it decides which rows match, or write JOIN for the same rows", name(width+by.position)))
			}
		}
	}
	var outerIndexes []*s4qlpb.CreateIndex
	if !j.leftJoin {
		var err error
		if outerIndexes, err = j.outer.r.indexes(ctx, j.outer.table.GetTable()); err != nil {
			return err
		}
	}
	advice := ""
	for i, c := range j.constraints {
		if c.op != stmt.OpEqual && c.op != stmt.OpIsNull {
			continue
		}
		if advice == "" {
			advice = fmt.Sprintf("create an index on %s(%s)", identifier(t.GetTable()), identifier(t.GetColumns()[c.position].GetName()))
		}
		if !j.leftJoin && leadsKey(j.outer.table, outerIndexes, j.probes[i].outer) {
			return refuse(advice + " or write the tables in the other order")
		}
	}
	if advice != "" {
		return refuse(advice)
	}
	for i, c := range cs {
		value, ok := fcs[i].Value.(*Arithmetic)
		// A column of the outer table gives a negative position, which leads no key.
		if !ok || c.op != stmt.OpEqual || !leadsKey(t, indexes, c.position-width) || j.leftJoin && !j.matches(i, len(cs)) {
			continue
		}
		outer := func(position int) bool { return position < width }
		inner := func(position int) bool { return position >= width }
		if mentions(value.Expression, of, outer) && !mentions(value.Expression, of, inner) {
			return refuse(fmt.Sprintf("an expression of the %[1]s row cannot supply the key; compare %[2]s with a column of the %[1]s table alone or a constant", outerName, name(c.position)))
		}
	}
	for i, c := range cs {
		if c.sides == nil || j.leftJoin && !j.matches(i, len(cs)) || slices.ContainsFunc(c.sides, func(side []condition) bool { return !j.finds(side, indexes) }) {
			continue
		}
		if j.leftJoin {
			return refuse("an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own")
		}
		return refuse("an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once")
	}
	return refuse(fmt.Sprintf("pin the first column of a key or index by equality%s with a column of the %s table or a constant", in, outerName))
}

// finds reports whether the conditions of a side of an OR would give a join of their own its lookup.
func (j *nestedLoop) finds(side []condition, indexes []*s4qlpb.CreateIndex) bool {
	return slices.ContainsFunc(side, func(c condition) bool {
		by, _, ok := j.lookupBy(c)
		return ok && (by.op == stmt.OpEqual || by.op == stmt.OpIsNull) && leadsKey(j.inner.table, indexes, by.position)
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

// usesInner walks the expression operands too, including IN elements, and the sides of an OR.
func usesInner(fc Condition, of map[string]int, width int, c condition) bool {
	for i, side := range fc.Sides {
		if i > 0 && c.bugs != nil && c.bugs.orOuterLoop {
			// The planted bug.
			break
		}
		for j, inside := range side {
			if usesInner(inside, of, width, c.sides[i][j]) {
				return true
			}
		}
	}
	if c.position >= width || c.paired && c.pair >= width {
		return true
	}
	inner := func(position int) bool { return position >= width }
	uses := func(v Expr) bool { a, ok := v.(*Arithmetic); return ok && mentions(a.Expression, of, inner) }
	return mentions(fc.Expression, of, inner) || uses(fc.Value) || slices.ContainsFunc(fc.List, uses)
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
			j.constraints[i].value = row[p.outer]
			if op := &j.constraints[i].op; j.bugs.joinNullEquals && j.inner.access.point == nil && (*op == stmt.OpEqual || *op == stmt.OpIsNull) {
				// The planted bug looks NULL up as IS NULL does.
				*op = map[bool]stmt.Operator{true: stmt.OpIsNull, false: stmt.OpEqual}[row[p.outer].HasNull()]
			}
		}
		if j.constraints[i].value.HasNull() && j.constraints[i].op != stmt.OpIsNull {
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
	if a.point != nil {
		return access{point: pointOf(t, j.constraints)}, nil
	}
	scan, err := fit(t, a.index, j.key, j.constraints, bugs{})
	scan.backward = a.backward
	return scan, err
}

func (j *nestedLoop) scanned() *scan    { return &j.outer }
func (j *nestedLoop) columns() []Column { return append(j.outer.columns(), j.inner.columns()...) }
func (j *nestedLoop) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		matched := false
		for outer, err := range j.outer.rows(ctx) {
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
			inner := j.inner
			inner.access, err = j.lookup(outer)
			if err != nil {
				yield(nil, err)
				return
			}
			if inner.access.none && (!j.leftJoin || j.bugs.joinNullKeySkips) {
				// The planted bug skips the outer row of a left join too.
				continue
			}
			if !inner.access.none {
				j.lookups++
			}
			switch {
			case j.bugs.joinInnerBackward:
				inner.access.backward = !inner.access.backward
			case j.bugs.joinOuterDirection:
				inner.access.backward = j.outer.access.backward
			}
			if !j.bugs.joinMatchKept {
				matched = false
			}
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
				row := append(slices.Clip(outer), right...)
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
				if pairs++; pairs == 2 && j.bugs.joinSecondMatch {
					continue
				}
				if !yield(row, nil) {
					return
				}
			}
			if !j.leftJoin || matched && !j.bugs.joinNullsAlways {
				continue
			}
			j.unmatched++
			if j.bugs.joinUnmatchedLost {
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
			// With the planted bug joinWhereMatches, WHERE has made its choice on the pairs.
			if (ok || j.bugs.joinWhereMatches) && !yield(row, nil) {
				return
			}
		}
	}
}

// joinRows splits predicates at the first loop with all their columns, except
// those of ON of a left join, which stay together on the pair.
// The physical scans never see a sort or a limit on the combined rows.
func (b build) joinRows(ctx context.Context, s *scan, cs []condition, keys []sortKey, n int64) (source, error) {
	j := s.join
	j.outer.join = j
	j.outer.subqueries = s.subqueries
	j.left.limit, j.match.limit, j.right.limit = b.limit, b.limit, b.limit
	for i, c := range cs {
		at := &j.right
		switch {
		case j.outerOnly[i]:
			at = &j.left
		case j.matches(i, len(cs)) && (!j.bugs.orOnWhere || c.sides == nil):
			// The planted bug orOnWhere leaves an OR of ON to the conditions of WHERE.
			at = &j.match
		}
		at.conditions = append(at.conditions, c)
	}
	for i, p := range j.probes {
		if p.outer < 0 {
			j.constraints[i].value = cs[p.condition].value
		}
	}
	physical := b
	physical.order = orderBy{}
	a, err := physical.access(ctx, j.outer.table, j.left.conditions)
	if err != nil {
		return nil, err
	}
	if b.how.bugs.joinFalseEmpties && j.leftJoin && slices.ContainsFunc(cs[len(cs)-j.on:], func(c condition) bool { return c.once && !c.outcome }) {
		// The planted bug takes a condition between values of ON for one of WHERE.
		a = access{none: true}
	}
	j.outer.access = a
	if b.agg != nil {
		return j, nil
	}
	if d := b.order.distinct; d != nil {
		if j.outer.access.order = sorted; len(d.keys) == 0 {
			j.outer.access.order = delivered
		}
		return j, nil
	}
	j.outer.access.backward = b.how.backward
	j.drawn = b.how.drawn
	j.inner.access.backward = b.how.innerBackward
	if keys == nil {
		if len(b.order.columns) == 0 {
			return j, nil
		}
		if j.delivers(b.order.columns) {
			j.outer.access.order = delivered
			return j, nil
		}
		for _, c := range b.order.columns {
			keys = append(keys, sortKey{position: c.Position, descending: c.Descending})
		}
	}
	j.outer.access.order = sorted
	// A sort of joined rows needs the same projection, candidate test
	// and SQLite record-length check as a sort of finished groups.
	// Equal keys stay in the arrival order of the two loops.
	r := b.list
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

// delivers recognizes the outer primary key, optionally followed by
// the inner primary key. An equality prefix of an inner index is
// constant within each outer row, so its remaining key can serve too.
func (j *nestedLoop) delivers(by []core.KeyColumn) bool {
	if j.outer.access.index != "" {
		return false
	}
	outer := primaryKey(j.outer.table)
	if len(by) < len(outer) {
		return false
	}
	for i, k := range outer {
		if by[i].Position != k || by[i].Descending != by[0].Descending {
			return false
		}
	}
	rest := by[len(outer):]
	if len(rest) > 0 {
		width := len(j.outer.table.GetColumns())
		key := primaryKey(j.inner.table)
		if len(rest) != len(key) {
			return false
		}
		for i, k := range key {
			if rest[i].Position != width+k || rest[i].Descending != rest[0].Descending {
				return false
			}
		}
		if j.inner.access.index != "" {
			if !slices.Equal(j.key[len(j.inner.access.equal):], key) {
				return false
			}
			// A secondary index may store key columns in reverse order.
			if !j.primarySuffix {
				return false
			}
		}
		j.drawn = false
		j.inner.access.backward = rest[0].Descending
	}
	j.outer.access.backward = by[0].Descending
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
// both qualified and bare names can describe one column. SQLite shares
// one accumulator for identical aggregate calls, including random draws.
func checkResolvedKeys(t *s4qlpb.CreateTable, a *Aggregate, o *Order, order []core.KeyColumn) error {
	if len(t.GetColumns()) == 0 || !strings.ContainsRune(t.GetColumns()[0].GetName(), 0) {
		return nil
	}
	seen := map[int]bool{}
	for i, c := range order {
		if seen[c.Position] {
			return &stmt.NotSupportedError{What: "column named twice", Offset: o.Columns[i].Column.Offset}
		}
		seen[c.Position] = true
	}
	if a == nil {
		return nil
	}
	of := columnPositions(t)
	var groups []stmt.Expression
	for _, e := range a.GroupBy {
		key := resolvedExpression(e, of)
		if slices.ContainsFunc(groups, key.Equal) {
			return &stmt.NotSupportedError{What: "column named twice", Offset: e.Span.Start}
		}
		groups = append(groups, key)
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
