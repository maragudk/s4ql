package engine

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// SELECT DISTINCT groups the rows of a query by every column of its select list, with the grouping
// operator, [aggregate], and gives the first row of each group. It runs for every such query, also
// where a key in the list makes the rows differ already.
//
// Two rows are equal if their columns are, as a GROUP BY compares them: NULL equals NULL, and the two
// zeros are equal, so [distinct.signed] says which zero shows. The select list is
// computed for every row before the rows are compared, so an expression that fails on a duplicate
// fails the statement.
//
// The rows reach the operator with equal ones side by side. An access whose key holds them so, as
// [distinct.delivers] says, streams them: a LIMIT stops the scan, and the rows before an error are
// given. Otherwise a spool sorts them, and holds the first row of each group alone.
//
// The order of the rows is that of the ORDER BY, whose terms the select list must hold. The columns
// that it leaves out order the rows that tie, in the direction that the engine draws, or as the key
// of a streaming access holds them.

// distinct is the DISTINCT of a query, or of a scalar subquery.
type distinct struct {
	// offset of DISTINCT in the text.
	offset int
	// table that the positions of the keys are in, with both tables of a join.
	table *s4qlpb.CreateTable
	// firsts are the positions of the first column of each table of a join after the first, in their order.
	// Two tables can have one alias, so the names do not tell them apart.
	firsts []int
	// keys are the columns to compare: the first explicit ones are the terms of the ORDER BY, and the
	// rest the other columns of the select list, each once.
	keys     []distinctKey
	explicit int
	// items of the select list, whose values make up a row, or nil for the one column of a subquery.
	items []resultItem
	// resolved holds the expression of each item that has one, with the positions of its columns in place of
	// their names, so that `a + 1` and `p.a + 1` are one key.
	resolved map[int]stmt.Expression
	// spelled is the planted bug nestedSpellings, and ascending nestedAscending.
	spelled, ascending bool
	// starts are the indexes in items of the first item of each result column.
	starts []int
	// labels name the items of the select list that are expressions in an ORDER BY, and texts are what
	// the list has for them. aliases holds the first item of each alias, by its fold.
	labels, texts map[int]string
	aliases       map[string]int
	// starred is the first item after a *, or their number: an ORDER BY can name those that are columns alone.
	starred int
	// from is the name by which the statement can qualify the columns of its one table.
	from string
	// ungrouped is whether GROUP BY does not take the list as it stands: it has a *, a value without a
	// column, a parameter, a column that an alias hides, or one in two spellings.
	ungrouped bool
	// limited is whether a LIMIT counts the rows, scalar whether they are those of a subquery, which has one
	// column, and set whether that is one of IN.
	limited, scalar, set bool
	// union is whether the rows are those of the arms of a compound, which name no column in a message.
	union bool
	// tables are the keys of the tables of the rows, for the order under a LIMIT, or nil.
	tables rowKeys
	// unkeyed is whether the rows come from a body that does not show what tells them apart.
	unkeyed bool
	// extended are the columns of each body that is read as the right of a left join, with the number of the columns before those of
	// the body.
	extended map[int]int
	// terms of the ORDER BY as written, also those that order nothing, for the length of a record.
	terms []distinctKey
	// sources are the columns that the expressions of the list read, or none where the ORDER BY is not the
	// whole list in its order.
	sources []int
	// rows is the number of rows that were compared, for the event of the statement.
	rows int64
}

// distinctKey is a column to compare: that of the table at position, or, for a position of -1, the
// expression of the item of the select list. descending is its direction under the ORDER BY.
type distinctKey struct {
	position, item int
	descending     bool
}

// newDistinct of the select list for the DISTINCT at offset, of the scan s of from, before its ORDER BY is
// known. A value without a column is the same in every row, so it is no key.
func newDistinct(offset int, from *Scan, s *scan, list *resultList, planted bugs) *distinct {
	t := s.table
	d := &distinct{offset: offset, table: t, items: list.items, starts: list.starts, resolved: map[int]stmt.Expression{}, labels: map[int]string{}, texts: map[int]string{}, aliases: map[string]int{}, starred: len(list.items), from: from.Table.Value, spelled: planted.nestedSpellings, ascending: planted.nestedAscending}
	if from.Alias != (stmt.Name{}) {
		d.from = from.Alias.Value
	}
	for _, j := range s.join.loops() {
		d.firsts = append(d.firsts, j.width())
	}
	if planted.nestedKeysMerged {
		name := func(position int) string {
			name, _, _ := strings.Cut(t.GetColumns()[position].GetName(), "\x00")
			return name
		}
		d.firsts = slices.DeleteFunc(d.firsts, func(first int) bool { return name(first) == name(first-1) })
	}
	of := columnPositions(t)
	for i, it := range list.items {
		switch {
		case it.position >= 0:
			d.add(distinctKey{position: it.position, item: i})
		case it.arithmetic != nil && it.arithmetic.Expression.PerRow():
			d.resolved[i] = d.expression(it.arithmetic.Expression, of)
			if d.computed(d.resolved[i]) < 0 {
				d.keys = append(d.keys, distinctKey{position: -1, item: i})
			}
			for _, position := range expressionPositions(it.arithmetic.Expression, of) {
				if !slices.Contains(d.sources, position) {
					d.sources = append(d.sources, position)
				}
			}
			d.ungrouped = d.ungrouped || hasParameter(it.arithmetic.Expression)
		default:
			d.ungrouped = true
		}
	}
	at := 0
	for _, c := range list.results {
		if c.Star || c.FromStar {
			d.starred = min(d.starred, at)
		}
		if c.Star {
			at += len(t.GetColumns())
			continue
		}
		first := false
		if c.Alias != (stmt.Name{}) {
			if _, ok := d.aliases[c.Alias.Fold()]; !ok {
				d.aliases[c.Alias.Fold()], first = at, true
			}
		}
		if c.Value != nil {
			d.labels[at], d.texts[at] = c.Text, c.Text
			switch a, ok := c.Value.(*Arithmetic); {
			case c.Alias != (stmt.Name{}):
				d.texts[at] = fmt.Sprintf("result column %v", at+1)
				if d.labels[at] = identifier(c.Alias.Value); !first {
					// Of two equal aliases an ORDER BY names the first.
					d.labels[at] = "a new alias of " + d.texts[at]
				}
			case ok && hasParameter(a.Expression):
				// Two parameters are never the same expression.
				d.labels[at] = "an alias of " + c.Text
			}
		}
		at++
	}
	at = 0
	for _, c := range list.results {
		if c.Star || c.FromStar {
			d.ungrouped = true
			break
		}
		if c.Value == nil {
			d.texts[at] = identifier(c.Column.Value)
			if c.Column.Qualifier != "" {
				d.texts[at] = identifier(c.Column.Qualifier) + "." + d.texts[at]
			}
			if first := slices.IndexFunc(d.items, func(it resultItem) bool { return it.position == d.items[at].position }); first < at && d.texts[first] != d.texts[at] {
				// GROUP BY takes no column twice.
				d.ungrouped = true
			}
			if c.Column.Qualifier != "" {
				at++
				continue
			}
			if other, ok := d.aliases[c.Column.Fold()]; ok && d.items[other].position != d.items[at].position {
				d.ungrouped = true
			}
		}
		at++
	}
	return d
}

func hasParameter(e stmt.Expression) bool {
	return e.Kind == stmt.ExprParameter || slices.ContainsFunc(e.Operands, hasParameter)
}

// expressionPositions of the columns of e in the table whose columns are of.
func expressionPositions(e stmt.Expression, of map[string]int) []int {
	var positions []int
	if e.Kind == stmt.ExprColumn {
		positions = append(positions, of[e.Column.Fold()])
	}
	for _, o := range e.Operands {
		positions = append(positions, expressionPositions(o, of)...)
	}
	return positions
}

// add the key of a column, unless it is one already.
func (d *distinct) add(k distinctKey) {
	if d.find(k.position) < 0 {
		d.keys = append(d.keys, k)
	}
}

// find the key of the column at the position of the table, or -1.
func (d *distinct) find(position int) int {
	return slices.IndexFunc(d.keys, func(k distinctKey) bool { return k.position == position })
}

// expression is e with the positions of its columns, which of gives, in place of their names.
func (d *distinct) expression(e stmt.Expression, of map[string]int) stmt.Expression {
	if d.spelled {
		return e
	}
	return resolvedExpression(e, of)
}

// computed finds the key of the expression e, a resolved one, which the select list may hold several times,
// or -1.
func (d *distinct) computed(e stmt.Expression) int {
	return slices.IndexFunc(d.keys, func(k distinctKey) bool { return k.position < 0 && d.resolved[k.item].Equal(e) })
}

// outsideList refuses the first term on a column of the ORDER BY o that the select list does not hold, where the
// terms are those of [distinct.order]. The rows of a subquery of IN without a LIMIT have no order, so that
// drops them.
func (d *distinct) outsideList(o *Order, columns []core.KeyColumn, keys []sortKey) error {
	for _, c := range columns {
		keys = append(keys, sortKey{position: c.Position})
	}
	for _, k := range keys {
		if k.item == nil && d.find(k.position) < 0 {
			return d.outside(o, k.position)
		}
	}
	return nil
}

// order the keys by the ORDER BY o, whose terms, but for those of one value in every row, are the
// columns, or the keys of a sort for one with an expression, as [resultList.orderKeys] gives them.
// It refuses the first term that the select list does not hold.
func (d *distinct) order(o *Order, columns []core.KeyColumn, keys []sortKey) error {
	for _, c := range columns {
		keys = append(keys, sortKey{position: c.Position, descending: c.Descending})
	}
	of := columnPositions(d.table)
	for _, k := range keys {
		if k.item != nil && k.item.arithmetic == nil {
			// A correlated subquery, which the statement is refused for.
			continue
		}
		var at int
		if k.item != nil {
			at = d.computed(d.expression(k.item.arithmetic.Expression, of))
		} else {
			at = d.find(k.position)
		}
		switch {
		case at < 0 && k.item != nil:
			// An expression without a column orders nothing.
			continue
		case at < 0:
			return d.outside(o, k.position)
		case at < d.explicit:
			continue
		}
		key := d.keys[at]
		key.descending = k.descending && (!d.ascending || d.limited)
		d.keys = slices.Insert(slices.Delete(d.keys, at, at+1), d.explicit, key)
		d.explicit++
	}
	return nil
}

// outside refuses the first term of the ORDER BY o on the column at position, which the select list
// does not hold. SQLite takes it, and the order is then that of the row of each group that its plan
// visits first.
func (d *distinct) outside(o *Order, position int) error {
	of := columnPositions(d.table)
	for _, c := range o.Columns {
		if at, ok := of[c.Column.Fold()]; ok && at == position && c.Result == 0 {
			return &stmt.NotSupportedError{Offset: c.Column.Offset, What: d.advice(o, position)}
		}
	}
	return internalError("an ORDER BY of the column at %v without a term", position)
}

// advice for an ORDER BY o with a term on the column at position, outside the select list: the groups of
// the list, by the least value of the term in each. Under a LIMIT they need every key in their ORDER BY.
func (d *distinct) advice(o *Order, position int) string {
	name := d.name(position)
	what := "ORDER BY " + name + " outside the list of SELECT DISTINCT; "
	switch {
	case d.keys == nil:
		return what + "leave out ORDER BY, which decides nothing for one row"
	case d.scalar && !d.limited:
		return what + "leave out ORDER BY, which decides nothing in a subquery without LIMIT"
	case d.scalar:
	case d.limited:
		what += "add " + name + " to the list, leave out LIMIT, and drop the duplicates and limit the rows in the application"
	default:
		what += "add " + name + " to the list, and drop the duplicates in the application"
	}
	of := columnPositions(d.table)
	outside := 0
	for _, c := range o.Columns {
		if !slices.ContainsFunc(d.keys, func(k distinctKey) bool { return d.names(c, k, of) }) {
			outside++
		}
	}
	switch {
	case d.set:
		// The value of the row that SQLite visits first decides, which the groups do not have.
		return what + "read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	case d.scalar && outside > 1:
		return what + "read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
	case d.ungrouped || d.repeats(of) || outside > 1:
		// The least values of two terms can be of two rows.
		return what
	case !d.scalar:
		what += ", or "
	}
	// term by which the groups order by the key k: they match a column by the name that the list has for it.
	term := func(k distinctKey) string {
		at := slices.IndexFunc(d.items, func(it resultItem) bool { return k.position >= 0 && it.position == k.position })
		if at < 0 {
			return d.term(k)
		}
		return d.texts[at]
	}
	ordered := map[int]bool{}
	var by []string
	for _, c := range o.Columns {
		at := slices.IndexFunc(d.keys, func(k distinctKey) bool { return d.names(c, k, of) })
		var text string
		if at >= 0 && ordered[at] {
			// An alias and its expression name one key.
			continue
		}
		if at >= 0 {
			ordered[at] = true
			text = term(d.keys[at])
		} else {
			text = "min(" + d.name(of[c.Column.Fold()]) + ")"
		}
		if c.Descending {
			text += " desc"
		}
		by = append(by, text)
	}
	for i, k := range d.keys {
		if d.limited && !ordered[i] {
			by = append(by, term(k))
		}
	}
	return what + "write GROUP BY in place of DISTINCT and ORDER BY " + strings.Join(by, ", ")
}

// repeats reports whether two items are one expression of the table whose columns are of. GROUP BY takes
// none twice, such as `a + 1` and `p.a + 1`, also where a literal differs, as in `a + 1.0` and `a + 1.00`.
func (d *distinct) repeats(of map[string]int) bool {
	var seen []stmt.Expression
	for _, it := range d.items {
		if it.arithmetic == nil {
			continue
		}
		e := resolvedExpression(it.arithmetic.Expression, of)
		if slices.ContainsFunc(seen, e.Equal) {
			return true
		}
		seen = append(seen, e)
	}
	return false
}

// names reports whether the term c of an ORDER BY orders by the key k of the table whose columns are of.
func (d *distinct) names(c OrderColumn, k distinctKey, of map[string]int) bool {
	position, e := -1, c.Expression
	if !e.Present() {
		if c.Result == 0 {
			if at, ok := of[c.Column.Fold()]; ok {
				position = at
			}
		} else if it := d.items[d.starts[c.Result-1]]; it.arithmetic != nil {
			e = it.arithmetic.Expression
		} else {
			position = it.position
		}
	}
	if k.position >= 0 {
		return position == k.position
	}
	return e.Present() && d.resolved[k.item].Equal(d.expression(e, of))
}

// name of the column at the position of the table as an ORDER BY can write it: with its table in a join,
// and where an alias of the select list has its name. A subquery in FROM without an alias is x.
func (d *distinct) name(position int) string {
	table, column, joined := strings.Cut(d.table.GetColumns()[position].GetName(), "\x00")
	if !joined {
		if at, ok := d.aliases[fold(table)]; ok && (at >= d.starred || d.items[at].position != position) {
			if d.from == "" {
				return "x." + identifier(table)
			}
			return identifier(d.from) + "." + identifier(table)
		}
		return identifier(table)
	}
	return identifier(table) + "." + identifier(column)
}

// orderedAsListed reports whether the terms of the ORDER BY are the items of the select list, in its
// order. It takes any two items that are the same in every row for equal, since SQLite reduces some of them,
// such as `1 is null` to 0, before it compares the lists. So it misses no list that SQLite finds equal,
// and takes some for equal that SQLite does not.
func (d *distinct) orderedAsListed() bool {
	if len(d.terms) != len(d.items) {
		return false
	}
	of := columnPositions(d.table)
	constant := func(it resultItem) bool {
		return it.position < 0 && (it.arithmetic == nil || !it.arithmetic.Expression.PerRow())
	}
	for i, term := range d.terms {
		it, by := d.items[i], resultItem{position: term.position}
		if term.position < 0 {
			by = d.items[term.item]
		}
		if constant(it) && constant(by) {
			continue
		}
		if it.position != by.position || constant(it) || constant(by) {
			return false
		}
		if it.position < 0 && !resolvedExpression(it.arithmetic.Expression, of).Equal(resolvedExpression(by.arithmetic.Expression, of)) {
			return false
		}
	}
	return true
}

// place the items of the select list in the rows that the operator gives, which hold the keys.
func (d *distinct) place() {
	for i := range d.items {
		it := &d.items[i]
		switch it.key = -1; {
		case it.position >= 0:
			it.key = d.find(it.position)
		case it.arithmetic != nil:
			it.key = d.computed(d.resolved[i])
		}
	}
}

// tooMany refuses more keys than a spool can sort by.
func (d *distinct) tooMany() error {
	if len(d.keys) > core.MaxSpoolKeys {
		if d.union {
			return &stmt.NotSupportedError{What: "UNION of more than 999 columns; leave out columns that the others decide", Offset: d.offset}
		}
		return &stmt.NotSupportedError{What: "SELECT DISTINCT of more than 999 columns; leave out columns that the others decide", Offset: d.offset}
	}
	return nil
}

// totalDistinct refuses the LIMIT l of the DISTINCT d of the rows of s unless the ORDER BY leaves no two distinct
// rows tied. It does not if it holds every key, or if it holds the primary key, or the columns of a unique index
// without NULL, of each table that the keys it leaves out read, and for a body on the right of a left join also those of the
// tables before it.
func (b build) totalDistinct(ctx context.Context, s *scan, d *distinct, l *Limit) error {
	if l == nil {
		return nil
	}
	if !d.union && d.explicit < len(d.keys) {
		if s.streams {
			// What tells the rows of a body apart does so for each of its columns.
			if indexes, ok := b.level.apart(d.orders); ok {
				b.how.needs(indexes)
				return nil
			}
		}
		var err error
		if d.tables, err = b.keysOf(ctx, s); err != nil {
			return err
		}
		if b.how.bugs.nestedKeysMerged && len(d.firsts) < len(s.join.loops()) {
			// The planted bug: the keys are those of one table, whose columns are those of both.
			d.tables = nil
		}
	}
	return d.total(b.how, l)
}

// orders reports whether the ORDER BY of the DISTINCT has the column at position.
func (d *distinct) orders(position int) bool {
	at := d.find(position)
	return at >= 0 && at < d.explicit
}

// total is the rule of [build.totalDistinct], once the keys of the tables are known.
func (d *distinct) total(how reading, l *Limit) error {
	if d.union {
		var by []int
		for _, k := range d.keys[:d.explicit] {
			by = append(by, k.position)
		}
		return totalCompound(len(d.items), by, l)
	}
	of := columnPositions(d.table)
	var missing, moved []string
	add := func(name string) {
		if !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	var indexes []string
	for _, k := range d.keys[d.explicit:] {
		read := []int{k.position}
		if k.position < 0 {
			read = expressionPositions(d.items[k.item].arithmetic.Expression, of)
		}
		// A row without a match has the NULLs that the key of a body can have, or the body has no key. The rows before it
		// tell the two apart.
		apart := func(position int) bool {
			before, ok := d.extended[position]
			return !ok || !slices.ContainsFunc(primaryKey(d.table), func(k int) bool { return k < before && !d.orders(k) })
		}
		read = slices.DeleteFunc(read, func(position int) bool {
			if !apart(position) {
				return false
			}
			by, held := d.tables.at(position).apart(d.orders)
			for i := 0; how.bugs.orderDistinctAny && !held && i < len(d.tables); i++ {
				// The planted bug.
				by, held = d.tables[i : i+1].apart(d.orders)
			}
			indexes = append(indexes, by...)
			return held
		})
		var primary []int
		listed := !d.unkeyed
		for _, position := range read {
			listed = listed && apart(position)
			for _, key := range d.primaryOf(position) {
				if !d.orders(key) {
					primary, listed = append(primary, key), listed && d.find(key) >= 0
				}
			}
		}
		switch {
		case listed:
			for _, key := range primary {
				add(d.name(key))
			}
		case k.position < 0 && k.item >= d.starred:
			moved = append(moved, d.texts[k.item])
			add(d.term(k))
		default:
			add(d.term(k))
		}
	}
	if missing == nil {
		how.needs(indexes)
		return nil
	}
	what, first, rest := "LIMIT on SELECT DISTINCT without ORDER BY; ", "", "add ORDER BY "+strings.Join(missing, ", ")
	if len(d.terms) > 0 {
		what, rest = "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; ", "add "+strings.Join(missing, ", ")+" to the ORDER BY"
	}
	if moved != nil {
		first = "write " + strings.Join(moved, ", ") + " before the *, and "
	}
	if d.from == "" && !d.joined() && slices.ContainsFunc(missing, func(name string) bool { return strings.HasPrefix(name, "x.") }) {
		rest += ", with x as the alias of the subquery"
	}
	return &stmt.NotSupportedError{What: what + first + rest, Offset: l.Offset}
}

// joined reports whether the rows are those of a join, whose columns have the names of their tables before them.
func (d *distinct) joined() bool { return strings.ContainsRune(d.table.GetColumns()[0].GetName(), 0) }

// primaryOf gives the positions of the primary key of the table that has the column at position, or those of the
// first unique index without NULL that the select list holds, if it does not hold the key.
func (d *distinct) primaryOf(position int) []int {
	if tables := d.tables.at(position); len(tables) > 0 {
		var key []int
		for _, t := range tables {
			set, listed := t.held(func(position int) bool { return d.find(position) >= 0 })
			if !listed {
				set = t.sets[0]
			}
			key = append(key, set.columns...)
		}
		return key
	}
	table := func(i int) int {
		n, _ := slices.BinarySearch(d.firsts, i+1)
		return n
	}
	var key []int
	for _, k := range primaryKey(d.table) {
		if table(k) == table(position) {
			key = append(key, k)
		}
	}
	return key
}

// term by which an ORDER BY can name the key k.
func (d *distinct) term(k distinctKey) string {
	if k.position >= 0 {
		return d.name(k.position)
	}
	return d.labels[k.item]
}

// delivers reports whether a scan in the order of the key, for a filter of the conditions, gives
// equal rows side by side and in the order of the ORDER BY, and whether it reads backward for that
// order. turns is whether it can read in either direction: the ORDER BY decides none, and no LIMIT stops
// it before the last row of a group that [distinct.signed] needs. The columns that the conditions pin order
// nothing. After the terms of the ORDER BY, the key must hold the other columns of the select list, in any
// order, or the select list must hold the whole primary key, which leaves no two rows equal.
func (d *distinct) delivers(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition) (ok, backward, turns bool) {
	var by []core.KeyColumn
	left := map[int]bool{}
	computed := false
	for i, k := range d.keys {
		switch {
		case k.position >= 0 && pinOf(t, k.position, conditions) != nil:
		case k.position >= 0:
			left[k.position] = true
			if i < d.explicit {
				by = append(by, core.KeyColumn{Position: k.position, Descending: k.descending})
			}
		case i < d.explicit:
			return false, false, false
		default:
			computed = true
		}
	}
	if ok, backward = delivers(t, key, conditions, by); !ok {
		return false, false, false
	}
	unique := map[int]bool{}
	for _, position := range primaryKey(t) {
		if pinOf(t, position, conditions) == nil {
			unique[position] = true
		}
	}
	for _, c := range key {
		if len(unique) == 0 || !left[c.Position] && pinOf(t, c.Position, conditions) == nil {
			break
		}
		delete(left, c.Position)
		delete(unique, c.Position)
	}
	return len(unique) == 0 || len(left) == 0 && !computed, backward, len(by) == 0 && (!d.limited || !d.signed(t))
}

// signed reports whether equal rows can differ in a column of the table t, which they do in the sign of a
// zero of a REAL column. Where the engine draws the direction, the row that shows is then the first in the
// order of the key all the same, and where the ORDER BY decides it, the first that the scan visits.
func (d *distinct) signed(t *s4qlpb.CreateTable) bool {
	return slices.ContainsFunc(d.keys, func(k distinctKey) bool {
		return k.position >= 0 && t.GetColumns()[k.position].GetType() == s4qlpb.Type_TYPE_REAL
	})
}

// placeDistinct places the rows of the access a, a scan by the key for a filter of the conditions, as
// [orderBy.place] does for an ORDER BY.
func (o orderBy) placeDistinct(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, a access) access {
	ok, backward, turns := o.distinct.delivers(t, key, conditions)
	if !ok {
		return o.sortDistinct(t, a)
	}
	a.order, a.backward, a.turns = delivered, backward, turns
	return a
}

// sortDistinct leaves the sort of the rows of the access a to the spool of [distinctRows], as
// [orderBy.sort] does to the storage.
func (o orderBy) sortDistinct(t *s4qlpb.CreateTable, a access) access {
	a.backward = false
	if a.order = sorted; a.atMostOne(t) || len(o.distinct.keys) == 0 {
		a.order = delivered
	}
	return a
}

// distinctRows are the rows that the [aggregate] of a DISTINCT groups. Each holds the keys alone, in
// their order.
type distinctRows struct {
	source
	d     *distinct
	limit int
	// sort is whether a spool sorts the rows, by dirs, and keeps the first n of them under a LIMIT.
	sort    bool
	dirs    []bool
	limited bool
	n       int64
	engine  *Engine
	usage   *core.SpoolUsage
	// arms of a UNION, and which of them come after a UNION and not a UNION ALL. at is the one that gives the rows.
	arms   []*lazy
	unions []bool
	at     int
	// bugs planted in the engine, for the tests of this package.
	bugs bugs
}

// distinctRows groups the rows of src, whose scan has its access: the first row of each group, as the
// keys of d, in the order of the ORDER BY.
func (b build) distinctRows(ctx context.Context, src source, d *distinct, limited bool, n int64) (source, error) {
	s := src.scanned()
	s.distinct = d
	r := &distinctRows{source: src, d: d, limit: b.limit, sort: s.access.order == sorted, limited: limited, n: n, engine: b.how.e, usage: b.how.usage, bugs: b.how.bugs}
	if d.union {
		r.arms, r.unions = b.level.body.arms, []bool{false}
		for _, a := range b.level.query.Select.Body.Arms {
			r.unions = append(r.unions, a.Union)
		}
	}
	group := make([]int, len(d.keys))
	for i, k := range d.keys {
		group[i] = i
		r.dirs = append(r.dirs, k.descending || i >= d.explicit && b.how.backward && !b.how.bugs.distinctTiesForward)
	}
	if b.how.bugs.distinctUnsorted {
		// The planted bug finds only the duplicates that come side by side.
		r.sort = false
	}
	if b.how.bugs.distinctLastLeftOut && len(group) > 1 {
		// The planted bug compares the other columns alone.
		group = group[:len(group)-1]
	}
	dropped, err := b.dropsDistinct(ctx, s, d)
	if err != nil {
		return nil, err
	}
	if dropped {
		r.bugs.distinctEveryRow = true
		return r, nil
	}
	a := &aggregate{src: r, group: group, firstRow: true, bugs: b.how.bugs}
	a.shownLast = s.access.turns && s.access.backward && d.signed(s.table)
	if d.union && b.how.bugs.unionNulls {
		r.bugs.distinctNulls, a.bugs.distinctNulls = true, true
	}
	// The planted bug distinctNulls compares as groupNull does.
	a.bugs.groupNull = a.bugs.groupNull || a.bugs.distinctNulls
	return a, nil
}

// dropsDistinct reports whether a planted bug takes the rows of the scan s for distinct already, by a
// key that does not make them so.
func (b build) dropsDistinct(ctx context.Context, s *scan, d *distinct) (bool, error) {
	if b.how.bugs.distinctSubquery && d.items == nil || (b.how.bugs.unionKeeps || b.how.bugs.unionWithinArms) && d.union {
		return true, nil
	}
	if key := primaryKey(s.table); b.how.bugs.keyDistinctPart && s.join == nil && len(key) > 1 && slices.ContainsFunc(d.keys, func(k distinctKey) bool { return k.position == key[0] }) {
		return true, nil
	}
	if b.how.bugs.distinctKeyDropsJoin && s.join != nil && slices.ContainsFunc(d.keys, func(k distinctKey) bool {
		return k.position >= 0 && slices.Contains(d.primaryOf(k.position), k.position)
	}) {
		return true, nil
	}
	if b.how.bugs.distinctIndexUnique && s.join == nil {
		cis, err := b.r.indexes(ctx, s.table.GetTable())
		if err != nil {
			return false, err
		}
		for _, ix := range cis {
			if !slices.ContainsFunc(indexKey(s.table, ix)[:len(ix.GetColumns())], func(position int) bool { return d.find(position) < 0 }) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *distinctRows) columns() []Column {
	return make([]Column, len(r.d.keys))
}

func (r *distinctRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if r.sort {
		rows := readSpool(ctx, r.source, r.engine, r.usage, r.dirs, r.put)
		if r.arms == nil {
			return rows
		}
		return func(yield func([]*s4qlpb.Value, error) bool) {
			for row, err := range rows {
				if err == nil {
					// Without the number of its arm.
					row = row[:len(r.d.keys):len(r.d.keys)]
				}
				if !yield(row, err) {
					return
				}
			}
		}
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var sequence int64
		for row, err := range r.source.rows(ctx) {
			if r.bugs.distinctLimitFirst && r.limited && sequence == r.n {
				// The planted bug counts every row against the LIMIT.
				return
			}
			var key []*s4qlpb.Value
			if err == nil {
				key, err = r.key(row, sequence)
			}
			if err != nil {
				yield(nil, err)
				return
			}
			sequence++
			if !yield(key, nil) {
				return
			}
		}
	}
}

// key of the row, the number sequence of those that are compared. It computes the expressions of the
// select list in the order of the text.
func (r *distinctRows) key(row []*s4qlpb.Value, sequence int64) ([]*s4qlpb.Value, error) {
	d := r.d
	key := make([]*s4qlpb.Value, len(d.keys))
	var out []*s4qlpb.Value
	for i := range d.items {
		v, err := d.items[i].groupValue(row)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	for i, k := range d.keys {
		if k.position >= 0 {
			key[i] = row[k.position]
		} else {
			key[i] = out[k.item]
		}
	}
	if d.items == nil {
		out = key
	}
	// SQLite makes a record of the row to compare it, but not where a key or an index keeps the rows
	// apart. Where it sorts, the record is longer: it holds the columns that the expressions read, or
	// each term of the ORDER BY beside the row, and the number of the row. So a row between the
	// shortest and the longest fails by SQLite's plan alone.
	grouped, sorted := slices.Clone(out), slices.Clone(out)
	for _, position := range d.sources {
		// SQLite groups in place of a DISTINCT for such an ORDER BY, and its record has these columns.
		grouped = append(grouped, row[position])
	}
	for _, k := range d.terms {
		if k.position >= 0 {
			sorted = append(sorted, row[k.position])
		} else {
			sorted = append(sorted, out[k.item])
		}
	}
	if max(sorterLength(grouped, nil, nil, true, sequence), sorterLength(sorted, nil, nil, true, sequence)) > int64(r.limit) {
		return nil, &stmt.NotSupportedError{What: "SELECT DISTINCT of a row over the length limit; leave out a long column", Offset: d.offset}
	}
	d.rows++
	return key, nil
}

// put the row in the spool, unless it holds a row with the same key. Of the rows of a UNION that are equal, the one
// that shows is that of the last arm that holds one after a UNION, as in SQLite, and in an arm the first. Equal values are
// the same but for 0.0 and -0.0, so only a row with a zero of a real carries the number of its arm.
func (r *distinctRows) put(ctx context.Context, s *core.ReadSpool, row []*s4qlpb.Value, sequence int64) error {
	key, err := r.key(row, sequence)
	if err != nil {
		return err
	}
	by := key
	switch {
	case r.bugs.distinctLimitFirst && r.limited && sequence >= r.n:
		return nil
	case r.bugs.distinctLastLeftOut && len(key) > 1:
		by = append(slices.Clone(key[:len(key)-1]), null())
	}
	if !r.bugs.distinctEveryRow && (!r.bugs.distinctEvicts || !r.limited) && (!r.bugs.distinctNulls || !slices.ContainsFunc(key, (*s4qlpb.Value).HasNull)) {
		// The planted bugs of the condition put a duplicate in the spool.
		held, err := s.Held(ctx, by)
		if err != nil {
			return err
		}
		if r.arms != nil && slices.ContainsFunc(key, func(v *s4qlpb.Value) bool { return v.HasReal() && v.GetReal() == 0 }) {
			for i := r.at + 1; i < len(r.arms); i++ {
				if r.arms[i].given > 0 {
					r.at = i
				}
			}
			if key = append(slices.Clip(key), numbered(r.at)); held && r.unions[r.at] && !r.bugs.unionFirstArm {
				return s.Replace(ctx, by, func(row []*s4qlpb.Value) []*s4qlpb.Value {
					if int(row[len(row)-1].GetReal()) == r.at {
						return nil
					}
					return key
				})
			}
		}
		if held {
			return nil
		}
	}
	if r.limited {
		if keep, err := s.Candidate(ctx, by, r.n); err != nil || !keep {
			return err
		}
	}
	return s.Put(ctx, by, key)
}

// numbered gives the number of an arm, as a real, which takes the same bytes for every arm.
func numbered(arm int) *s4qlpb.Value { return s4qlpb.Value_builder{Real: new(float64(arm))}.Build() }

// firstRows gives the first row of each group as soon as it arrives, so that a LIMIT stops the source
// there, or, with shownLast, the last row of each once the group has ended.
func (a *aggregate) firstRows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		first, found := []*s4qlpb.Value{}, false
		for row, err := range a.src.rows(ctx) {
			same := false
			if err == nil && found {
				same, err = a.sameGroup(first, row)
			}
			if a.shownLast && found && !same && !yield(first, nil) {
				return
			}
			if same {
				// Equal rows differ in the sign of a zero alone, so the reals make the last row.
				for i, v := range row {
					if a.shownLast && v.HasReal() {
						first[i] = cloneValue(v)
					}
				}
				continue
			}
			if err != nil {
				yield(nil, err)
				return
			}
			first, found = first[:0], true
			for _, v := range row {
				first = append(first, cloneValue(v))
			}
			if !a.shownLast && !yield(row, nil) {
				return
			}
		}
		if a.shownLast && found {
			yield(first, nil)
		}
	}
}

// listed gives the projection with a [ResultColumn] for each column of its select list.
func (p *Project) listed() *Project {
	if p.Results != nil {
		return p
	}
	project := *p
	project.Star, project.Columns = false, nil
	if p.Star {
		project.Results = []ResultColumn{{Star: true}}
	}
	for _, name := range p.Columns {
		project.Results = append(project.Results, ResultColumn{Column: name})
	}
	return &project
}

// orderDistinct gives d its order, as [distinct.order] does, and the items of the list their places in
// its rows. It keeps the refusal of a term outside the list until every name is looked up. The
// planted bug taken drops the refusal.
func (r *resultList) orderDistinct(d *distinct, o *Order, columns []core.KeyColumn, keys []sortKey, taken bool) error {
	err := d.order(o, columns, keys)
	if e, ok := err.(*stmt.NotSupportedError); ok {
		if r.outside, err = e, nil; taken {
			// The planted bug orders by the terms before it.
			r.outside = nil
		}
	}
	if err != nil {
		return err
	}
	if o != nil {
		of := columnPositions(d.table)
		for _, c := range o.Columns {
			term := distinctKey{position: of[c.Column.Fold()]}
			if c.Result != 0 {
				if term.item, err = r.item(c.Result); err != nil {
					return err
				}
				term.position = -1
			}
			d.terms = append(d.terms, term)
		}
	}
	if !d.orderedAsListed() {
		d.sources = nil
	}
	d.place()
	return d.tooMany()
}

// nameDistinct sets up the DISTINCT of a scalar subquery once its names are looked up: its one column
// is the only key.
func (in *inner) nameDistinct() error {
	d := &distinct{offset: in.project.DistinctAt, table: in.s.table, limited: in.limit != nil, scalar: true}
	if in.project.Star {
		for position := range in.s.table.GetColumns() {
			d.add(distinctKey{position: position})
		}
	} else if in.position >= 0 {
		d.add(distinctKey{position: in.position})
	}
	by := slices.DeleteFunc(slices.Clone(in.by.columns), func(c core.KeyColumn) bool { return c.Position < 0 })
	for _, c := range by {
		d.terms = append(d.terms, distinctKey{position: c.Position})
	}
	err := d.order(in.order, by, nil)
	if e, ok := err.(*stmt.NotSupportedError); ok {
		in.outside, err = e, nil
	}
	in.by.columns, in.by.distinct = nil, d
	return err
}

// drawn reports whether the direction that the engine draws decides the order of the rows of a: of
// all of them for a key that delivers them both ways, and otherwise of those that tie in a sort.
func (d *distinct) drawn(a access) bool {
	return d != nil && (a.turns || a.order == sorted && d.explicit < len(d.keys))
}
