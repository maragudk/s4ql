package engine

import (
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// accessRule is an entry of [accessRules]. It ranks an access by one property: of two candidates, the one of the
// higher rank wins.
type accessRule struct {
	// name of the rule, for the tests and the documents.
	name string
	rank func(o orderBy, a access) int
}

// accessRules are the rules by which a statement reads the rows of a table, in their order. [chooseAccess] has a
// candidate for the primary key and one for each index, and the first rule that ranks two candidates differently
// decides between them. So a rule only ever breaks a tie that every rule before it left, and a new rule goes to the
// place that says what it may overrule.
//
// Each rule asks something of the text and of the schema: which columns the conditions pin, bound, or list, what the
// ORDER BY and the LIMIT want, and which columns the statement uses. None asks for a value or for the rows, so a
// statement on a schema reads by one access, always. What the values decide is what the access looks up, and whether
// it reads anything at all, which is the first rule: a comparison with NULL is never true, whatever the rows are.
//
// The roadmap has the same list in words, under "Order of rows and expressions".
var accessRules = []accessRule{
	// A condition that is never true leaves nothing to read.
	{"no row", func(_ orderBy, a access) int { return truthOf(a.none) }},
	// The whole primary key pinned by = is one row at most, whose place is known.
	{"one row of the primary key", func(_ orderBy, a access) int { return truthOf(a.point != nil) }},
	// The whole primary key pinned by = and one IN is one row at most for each value of the list.
	{"rows of whole primary keys", func(_ orderBy, a access) int { return truthOf(a.whole) }},
	// Each leading column of the key that is pinned leaves rows out, and the column of an IN counts as pinned.
	{"more pinned columns", func(_ orderBy, a access) int { return a.pins() }},
	// Of as many pinned columns, one scan reads less than one for each value of an IN.
	{"no IN", func(_ orderBy, a access) int { return truthOf(a.points == nil) }},
	// A min or a max that the end of the key gives reads one entry, where a range reads all of its own.
	{"the end of the key for a min or a max", func(_ orderBy, a access) int { return truthOf(a.end != nil && a.end.served) }},
	// Under a LIMIT, an access in the order of the ORDER BY stops at the last row that the query gives.
	{"the order under a LIMIT", func(o orderBy, a access) int { return truthOf(o.limited && a.order == delivered) }},
	// Without one the query reads every row of its access, and a bound leaves rows out.
	{"a range", func(_ orderBy, a access) int { return truthOf(a.ranged()) }},
	// The ranges of an OR leave rows out too, and one range that every row is in leaves out more than several.
	{"the ranges of an OR", func(_ orderBy, a access) int { return truthOf(a.ranges != nil) }},
	// Of accesses that read as much, one in the order that the statement asks for saves the sort, or lets a min or a max
	// stop early.
	{"the order", func(_ orderBy, a access) int { return truthOf(a.order == delivered || a.end != nil) }},
	// An index that holds every column that the statement uses saves the search for each row. The primary key is the row.
	{"every column in the key", func(_ orderBy, a access) int { return truthOf(a.index == "" || a.columns != nil) }},
}

// truthOf is the rank of an access that has a property or not.
func truthOf(has bool) int {
	if has {
		return 1
	}
	return 0
}

// better reports whether the access a of a candidate wins over the access best of the candidates before it, by the
// first of the rules that ranks them differently. Where none does, best stays: the candidates come in the order of
// [chooseAccess], the last rule of all.
func (o orderBy) better(a, best access) bool {
	for _, rule := range a.planted.rules() {
		if x, y := rule.rank(o, a), rule.rank(o, best); x != y {
			return x > y
		}
	}
	return false
}

// chooseAccess to the rows of the table t, which has the indexes, in the order in which they were created, for a filter
// of the conditions, and for the ORDER BY and the LIMIT of o, by [accessRules]. This is the only place where a statement
// gets the access of a table: a select, an update, a delete, a subquery, a body, the first table of a join, and the
// lookup of each later one, whose conditions are those that compare it with the tables before it.
//
// The candidates are the primary key and then each index, whose key is its columns and then the columns of the primary
// key that it does not hold, as [core.IndexKey] gives it. Each is fitted to the conditions, as [fit] says, and placed in
// the order of o, as [orderBy.place] says. Where no rule tells two of them apart the primary key wins, and then the
// index that was created first. The rows of the winner are sorted unless it delivers the order, as [ordering] says. A
// primary key that wins with nothing pinned or bounded reads the whole table.
//
// The first three rules do not depend on the indexes: the access is no row, the row of a primary key, or the rows of
// several, for no indexes exactly when it is for any. The values of the conditions are of the types of their columns,
// as [checkType] checks them.
func chooseAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, conditions []condition, o orderBy, b bugs) (access, error) {
	if never(t, conditions) {
		return o.sort(t, access{none: true}), nil
	}
	if point := pointOf(t, conditions); point != nil {
		return o.sort(t, access{point: point}), nil
	}
	best, err := o.candidate(t, "", b.keyOf(t), core.IndexKey(t, nil), conditions, b)
	if err != nil || best.whole {
		return best, err
	}
	for _, ix := range indexes {
		a, err := o.candidate(t, ix.GetIndex(), indexKey(t, ix), core.IndexKey(t, ix), conditions, b)
		if err != nil {
			return access{}, err
		}
		if o.better(a, best) {
			best = a
		}
	}
	return best, nil
}

// candidate for the access to the table t by the index of the name, or by the primary key if it is empty: the
// conditions fitted to the columns of its key at the positions, and placed in the order of o by the key, which has the
// same columns with their directions.
func (o orderBy) candidate(t *s4qlpb.CreateTable, index string, positions []int, key []core.KeyColumn, conditions []condition, b bugs) (access, error) {
	a, err := fit(t, index, positions, conditions, b)
	if err != nil {
		return access{}, err
	}
	if a, err = a.directed(key); err != nil {
		return access{}, err
	}
	a.whole = a.wholeKeys(t)
	a.columns = o.covered(index, key, a.planted.accessBugs)
	return o.place(t, key, conditions, a), nil
}

// covered gives the columns that a scan by the index of the name asks for, if its key has every one that the statement
// uses, or nil for whole rows, as also where o doesn't know them.
//
// The rows are the same as with the lookup of each: SQLite keeps an entry of an index for each row of the table, with
// the values that the row has in the columns of the key, and writes the two together. What the statement does with a
// row looks at no other column, since its name is not in the text, as [textNames] says. A row has no value in a column
// that the scan does not ask for, so that a mistake here fails and gives no wrong value.
func (o orderBy) covered(index string, key []core.KeyColumn, b accessBugs) []int {
	if index == "" || o.used == nil {
		return nil
	}
	used := b.without(o.used, index, key)
	for _, position := range used {
		if !slices.ContainsFunc(key, func(c core.KeyColumn) bool { return c.Position == position }) {
			return nil
		}
	}
	return used
}
