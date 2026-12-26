package engine

import (
	"cmp"
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// How a statement with a WHERE or an ORDER BY reads the rows of its table. The engine picks the
// access by fixed rules, [chooseAccess], from the table, its indexes, the conditions, the ORDER BY,
// and whether there is a LIMIT, alone: it has no statistics, so the choice is the same on every
// instance and for every state of the rows, but that a value of a condition can decide that no row is
// read, as [never] says, and a subquery can give that value. The filter above the scan tests every
// condition on every row that the access gives, so an access only leaves rows out, and the rows of a
// statement do not depend on the choice. The order of the rows of a query with ORDER BY does not depend on it either,
// but for the rows that tie: an access either delivers the order, by the key that it reads in, or
// the storage sorts its rows, as [ordering] says.

// access of a [scan] to the rows of its table. The zero value reads every row, in the order of the
// primary key.
type access struct {
	// groupKey holds the physical directions of a delivered grouping prefix.
	groupKey []core.KeyColumn
	// none reads no row, because a condition of the filter is never true.
	none bool
	// point is the primary key of the one row to read, by a get, if it is not nil.
	point []*s4qlpb.Value
	// index is the name of the index that the scan reads by, or empty for the primary key.
	index string
	// equal holds the values of the leading columns of the key of the index, or of the primary key,
	// that the scan pins, in the order of the key. A NULL pins a column to NULL.
	equal []*s4qlpb.Value
	// points, if it is not nil, holds the values of the column of the key after those of equal that the
	// scan looks up, one after the other: the distinct values of the list of an IN that are not NULL, in
	// ascending order, or none, and the scan then reads no row. The column has one value for each
	// lookup and not for the scan, so it is not among those of equal, whose columns order nothing.
	points []*s4qlpb.Value
	// after holds the values of the columns of the key after that of points, as equal holds those before it.
	after []*s4qlpb.Value
	// descending is whether the key holds the column of points in descending order.
	descending bool
	// planted are the planted bugs of the points.
	planted plantedPoints
	// lower and upper bound the column of the key after the pinned ones and that of points.
	lower, upper bound
	// backward makes the scan give its rows in the reverse of the order of the key, and, for an access
	// whose rows are sorted, the rows that tie in the reverse of the order of the primary key. The
	// rules set it for an access that delivers the order of an ORDER BY, to the direction that
	// delivers it, and not otherwise: see [reading].
	backward bool
	// order is how the rows come in the order of the ORDER BY of the statement.
	order ordering
	// by holds the columns of the ORDER BY, for an access of the ordering sorted, and is nil for every
	// other.
	by []core.KeyColumn
	// reverseFrom and reverseTo turn only the unspecified grouping terms
	// of a delivered key, as in [core.IndexScan].
	reverseFrom, reverseTo int
	// turns is whether the rows of a DISTINCT that the key delivers come in either direction, since the
	// ORDER BY asks for none.
	turns bool
}

// ordering is how the rows of an [access] come in the order of the ORDER BY of their query. The zero
// value is the ordering of a statement without ORDER BY: its rows come in the order of the key of
// its access, or in its reverse, as the engine draws for each query.
type ordering int

const (
	// delivered is the ordering of an access whose key holds the rows in the order of the ORDER BY,
	// forward or backward, as [delivers] says. For groups, the cache may sort within a group.
	// Otherwise the scan reads in that direction, nothing sorts,
	// and the rows that tie come in the order in which the key holds them. An access of no row, and of
	// the one row of a primary key, delivers every order.
	delivered ordering = iota + 1
	// sorted is the ordering of an access whose rows the storage sorts, by the columns of the ORDER
	// BY, as [core.IndexScan] says for its Order: it reads every row of the access before it gives the
	// first. The rows that tie come in the order of the primary key, or in its reverse, as the engine
	// draws for each query.
	sorted
)

// ranged reports whether the access bounds the column after its pinned ones.
func (a access) ranged() bool {
	return a.lower.value != nil || a.upper.value != nil
}

// full reports whether the access reads every row of the table.
func (a access) full() bool {
	return !a.none && a.point == nil && a.index == "" && a.pins() == 0 && !a.ranged()
}

// pins is the number of the leading columns of the key that each lookup of the access holds to a value.
func (a access) pins() int {
	if a.points == nil {
		return len(a.equal)
	}
	return len(a.equal) + 1 + len(a.after)
}

// limitedTo the first n pinned columns of the key, without bounds, if the access pins more.
func (a access) limitedTo(n int) access {
	if a.pins() <= n {
		return a
	}
	n = max(n, 0)
	a.lower, a.upper = bound{}, bound{}
	if n <= len(a.equal) {
		a.equal, a.points, a.after = a.equal[:n], nil, nil
	} else {
		a.after = a.after[:n-len(a.equal)-1]
	}
	return a
}

// directed is the access, a scan by the key, with the direction of the column of its points.
func (a access) directed(key []core.KeyColumn) access {
	a.descending = a.points != nil && key[len(a.equal)].Descending
	return a
}

// wholeKeys reports whether the access is a scan of whole primary keys of the table t, one for each of its
// points.
func (a access) wholeKeys(t *s4qlpb.CreateTable) bool {
	return a.points != nil && a.index == "" && a.pins() == len(t.GetPrimaryKey())
}

// atMostOne reports whether the access is empty, a get, or a scan
// pinning the whole primary key. Such an access delivers any order.
func (a access) atMostOne(t *s4qlpb.CreateTable) bool {
	pins := len(a.equal)
	if a.planted.pointsOneRow {
		// The planted bug.
		pins = a.pins()
	}
	return a.none || a.point != nil || a.index == "" && pins == len(t.GetPrimaryKey())
}

// scans of the access, which is neither none nor a point, as the storage reads them, one after the
// other: one, or for an access with points one for each, in the order in which the key holds them, or in
// its reverse where the scan reads that column of the key backward. So the rows come as those of one
// scan of the key that leaves the other values out. The storage sorts the rows of all the points in one
// scan.
func (a access) scans() iter.Seq[core.IndexScan] {
	return func(yield func(core.IndexScan) bool) {
		scan := core.IndexScan{Index: a.index, Equal: a.equal, Lower: a.lower.core(), Upper: a.upper.core(), Backward: a.backward, Order: a.by,
			ReverseFrom: a.reverseFrom, ReverseTo: a.reverseTo}
		at := len(a.equal)
		switch {
		case a.points == nil:
			yield(scan)
			return
		case len(a.points) == 0:
			return
		case len(a.by) > 0:
			scan.Equal, scan.In, scan.InAt = slices.Concat(a.equal, a.after), a.planted.in(a.points, true), at
			yield(scan)
			return
		}
		turned := (a.backward || a.reverseFrom <= at && at < a.reverseTo) && !a.planted.pointsForward
		descending := a.descending && !a.planted.pointsDescending
		points := a.planted.in(a.points, false)
		for i := range points {
			if descending != turned {
				i = len(points) - 1 - i
			}
			scan.Equal = a.planted.pinned(a.equal, points[i:i+1], a.after)
			if !yield(scan) {
				return
			}
		}
	}
}

// orderBy is the ORDER BY and the LIMIT of a query, as the rules of the access read them. The zero
// value is a statement without either, as an update and a delete are.
type orderBy struct {
	// columns of the ORDER BY, in the order of the text: the position of each in the table, and
	// whether it is descending. It is nil for a statement without ORDER BY.
	columns []core.KeyColumn
	// For grouping, only the first explicit columns have a requested
	// direction. The remaining columns keep the groups contiguous.
	grouped  bool
	explicit int
	// limited is whether the query has a LIMIT.
	limited bool
	// scalar is whether the query is a subquery used as a value, which gives one row, also where the statement
	// around it has no table.
	scalar bool
	// distinct is the DISTINCT of the query, which holds its ORDER BY in place of columns, or nil.
	distinct *distinct
	// turnMixed, ascendLast, and skipGap are the planted bugs of the names, as [bugs] says.
	turnMixed, ascendLast, skipGap bool
}

// delivers reports whether a scan in the order of the key, of an index or of the primary key of the
// table t, as [core.IndexKey] gives it, gives the rows that pass a filter of the conditions in the
// order of the columns by, of an ORDER BY, and whether it does so backward, in the reverse of the
// order of the key.
//
// A column that the conditions pin, with = or with a test for NULL, as [pinOf] says, has one value
// in every row that passes the filter, so it orders nothing, wherever it is: the rule takes the
// pinned columns out of the key and out of the ORDER BY. The key delivers the order if what is then
// left of the ORDER BY is the start of what is left of the key, column for column, with either every
// column in the direction that the key holds it in, which a scan forward gives, or every column in
// the other direction, which a scan backward gives. So:
//
//   - An ORDER BY that ends before the key does is delivered. One of pinned columns alone is
//     delivered by every key, forward.
//   - An ORDER BY that names a column that the key does not have next is not delivered, also where
//     the columns before it hold the whole primary key, after which no column orders anything.
//   - An ORDER BY with one column in the direction of the key and one in the other is not delivered.
//
// The order of NULL needs no rule of its own. A key holds NULL before every value in a column that
// it holds ascending, and after every value in one that it holds descending, which is where ORDER BY
// puts NULL for ASC and for DESC, and a scan backward turns both round together.
//
// A column that an IN tests has several values, and orders the rows as any other column does.
//
// Whether the scan pins the pinned columns itself does not matter: the filter drops every row with
// another value in them, and the rows that are left are in the order of the rest of the key.
func delivers(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, by []core.KeyColumn) (ok, backward bool) {
	// at is the place in the key of the next column that the ORDER BY must name, and matched whether a
	// column has fixed the direction.
	at, matched := 0, false
	for _, c := range by {
		if pinOf(t, c.Position, conditions) != nil {
			continue
		}
		for at < len(key) && pinOf(t, key[at].Position, conditions) != nil {
			at++
		}
		if at == len(key) || key[at].Position != c.Position {
			return false, false
		}
		turned := key[at].Descending != c.Descending
		if matched && turned != backward {
			return false, false
		}
		backward, matched = turned, true
		at++
	}
	return true, backward
}

// place the rows of the access a, a scan by the key of an index or of the primary key of the table t
// for a filter of the conditions, in the order of o: delivered, in the direction that delivers it,
// if the key delivers the order, as [delivers] says, and sorted otherwise. A statement without ORDER
// BY keeps a as it is.
func (o orderBy) place(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, a access) access {
	conditions = a.planted.placed(a, key, conditions)
	if o.distinct != nil {
		return o.placeDistinct(t, key, conditions, a)
	}
	if o.columns == nil {
		return a
	}
	if o.grouped {
		// Choose the same access for either draw. [build.reach] turns the groups afterwards.
		// Match the physical key before filtering, including pinned columns.
		for i, c := range o.columns {
			if i >= len(key) || key[i].Position != c.Position || i < o.explicit && key[i].Descending != c.Descending {
				return o.sort(t, a)
			}
		}
		a.order, a.backward = delivered, false
		a.groupKey = key[:len(o.columns)]
		return a
	}
	ok, backward := delivers(t, key, conditions, o.columns)
	if !ok && o.turnMixed {
		// The planted bug turnMixed.
		ok, backward = delivers(t, key, conditions, turnedLike(key, o.columns))
	}
	if !ok && o.skipGap {
		// The planted bug skipGap.
		ok, backward = delivers(t, skippedGaps(key, o.columns), conditions, o.columns)
	}
	if ok {
		a.order, a.backward = delivered, backward
		return a
	}
	return o.sort(t, a)
}

// sort the rows of the access a to the table t by the columns of o, whatever its key delivers. An
// access of no row, of the one row of a primary key, and a scan by the primary key that pins every
// column of it, which reads one row at most, have nothing to sort, and deliver the order. A
// statement without ORDER BY keeps a as it is.
func (o orderBy) sort(t *s4qlpb.CreateTable, a access) access {
	switch {
	case o.distinct != nil:
		return o.sortDistinct(t, a)
	case o.columns == nil:
	case a.atMostOne(t):
		a.order = delivered
	default:
		a.order, a.by, a.backward = sorted, o.columns, false
		if o.ascendLast {
			// The planted bug ascendLast.
			a.by = ascendedLast(o.columns)
		}
	}
	return a
}

// better reports whether the access a of a candidate wins over the access best of the candidates
// before it, both fitted to the same conditions and placed in the order of o, as rule 4 of
// [chooseAccess] says.
func (o orderBy) better(a, best access) bool {
	if a.pins() != best.pins() {
		return a.pins() > best.pins()
	}
	if (a.points == nil) != (best.points == nil) {
		return a.points == nil
	}
	byOrder := (a.order == delivered) != (best.order == delivered)
	byRange := a.ranged() != best.ranged()
	switch {
	case o.limited && byOrder, !byRange && byOrder:
		return a.order == delivered
	case byRange:
		return a.ranged()
	}
	return false
}

// chooseAccess to the rows of the table t, which has the indexes, in the order in which they were
// created, for a filter of the conditions, and for the ORDER BY and the LIMIT of o. These are the
// rules, and the first that holds decides:
//
//  1. No row, if a condition is never true: a comparison with NULL, and a test for NULL of a column
//     of the primary key.
//  2. The one row of a primary key, if a condition with = pins every column of the primary key.
//  3. The rows of a primary key, one for each value, if conditions with = and one IN of a list pin every
//     column of the primary key.
//  4. Otherwise each candidate is fitted to the conditions, as [fit] says, and placed in the order
//     of the ORDER BY, as [orderBy.place] says: the primary key, and each index, whose key is its
//     columns and then the columns of the primary key that it does not hold, as [core.IndexKey]
//     gives it. The candidate that pins the most leading columns of its key wins, where the column of
//     an IN of a list that serves counts as pinned. Of those that pin as many, one that needs no IN
//     wins over one that does. Of those that are the same in that:
//     - for a statement without ORDER BY, one with a bound on the next column wins over one without;
//     - for a query with ORDER BY and LIMIT, one that delivers the order wins over one that does not,
//     since it reads only up to the last row that the query gives, and of those that are the same in
//     that, one with a bound wins over one without;
//     - for a query with ORDER BY and without LIMIT, one with a bound wins over one without, since
//     the query reads every row of its access, and a bound leaves rows out, and of those that are
//     the same in that, one that delivers the order wins over one that does not, since it saves the
//     sort.
//     Of those that are still the same, the primary key wins, and then the index that was created
//     first.
//  5. Every row, in the order of the primary key, if the winner pins nothing, bounds nothing, and is
//     the primary key. An index wins over the primary key by pinning more, by a bound, or by
//     delivering the order: with nothing pinned and nothing bounded, an index that delivers the
//     order wins over the scan of every row with a sort.
//
// The rows of the winner are sorted, as [ordering] says, unless it delivers the order.
//
// Rules 1 and 2 do not depend on the indexes: the access is no row, or the row of a primary key, for
// no indexes exactly when it is for any. They deliver every order. Rule 3 does not depend on them
// either, but its rows have an order. The values of the conditions are of the types of their
// columns, as [checkType] checks them.
func chooseAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, conditions []condition, o orderBy, b bugs) (access, error) {
	if never(t, conditions) {
		return o.sort(t, access{none: true}), nil
	}
	if point := pointOf(t, conditions); point != nil {
		return o.sort(t, access{point: point}), nil
	}
	best, err := fit(t, "", b.keyOf(t), conditions, b)
	if err != nil {
		return access{}, err
	}
	key := core.IndexKey(t, nil)
	best = o.place(t, key, conditions, best.directed(key))
	if best.wholeKeys(t) {
		return best, nil
	}
	for _, ix := range indexes {
		a, err := fit(t, ix.GetIndex(), indexKey(t, ix), conditions, b)
		if err != nil {
			return access{}, err
		}
		key := core.IndexKey(t, ix)
		if a = o.place(t, key, conditions, a.directed(key)); o.better(a, best) {
			best = a
		}
	}
	return best, nil
}

// never reports whether a condition is never true of a row of the table t, as the rules know it: a
// comparison with NULL, which is neither true nor false, a test for NULL of a column of the primary
// key, or EXISTS that is not 1, because its subquery found no row or is not computed. The subqueries
// are computed before the access, as [build.compute] says, so their values are known here. A test
// for NULL of another column that does not take NULL is never true either, and is left to the
// filter: it pins nothing, as [pinOf] says, so it changes no access.
func never(t *s4qlpb.CreateTable, conditions []condition) bool {
	inKey := make([]bool, len(t.GetColumns()))
	for _, position := range t.GetPrimaryKey() {
		inKey[position] = true
	}
	for _, c := range conditions {
		switch c.op {
		case stmt.OpIsNull:
			if inKey[c.position] {
				return true
			}
		case stmt.OpIsNotNull, stmt.OpIn:
		case stmt.OpExists:
			if !c.exists() {
				return true
			}
		default:
			if c.value.HasNull() {
				return true
			}
		}
	}
	return false
}

// pointOf the conditions on the table t: the primary key that they pin, with the value of the first
// condition with = for each of its columns, in key order, as [pinOf] gives it, or nil if some column
// has none. No column of the primary key takes NULL, so a test for NULL pins none of them.
func pointOf(t *s4qlpb.CreateTable, conditions []condition) []*s4qlpb.Value {
	var point []*s4qlpb.Value
	for _, position := range t.GetPrimaryKey() {
		v := pinOf(t, int(position), conditions)
		if v == nil {
			return nil
		}
		point = append(point, v)
	}
	return point
}

// pinOf the column at the position of the table t by the conditions: the value of the first
// condition, in the order of the text, that pins it, which is one with =, or a test for NULL of a
// column that takes NULL, whose value is NULL; or nil if no condition pins it. No row has NULL in a
// column that does not take it, and the storage takes no scan for one, so a test for NULL of such a
// column pins nothing.
func pinOf(t *s4qlpb.CreateTable, position int, conditions []condition) *s4qlpb.Value {
	for _, c := range conditions {
		if c.position != position {
			continue
		}
		switch {
		case c.op == stmt.OpEqual:
			return c.value
		case c.op == stmt.OpIsNull && t.GetColumns()[position].GetNullable():
			return null()
		}
	}
	return nil
}

// primaryKey of the table t: the positions of its columns, in key order.
func primaryKey(t *s4qlpb.CreateTable) []int {
	key := make([]int, len(t.GetPrimaryKey()))
	for i, position := range t.GetPrimaryKey() {
		key[i] = int(position)
	}
	return key
}

// indexKey is the key that a scan by the index ix of the table t reads in the order of, as
// positions of the columns of t, in the order of [core.IndexKey], which defines it.
func indexKey(t *s4qlpb.CreateTable, ix *s4qlpb.CreateIndex) []int {
	var key []int
	for _, c := range core.IndexKey(t, ix) {
		key = append(key, c.Position)
	}
	return key
}

// fit the conditions, none of which is never true, to the key of the index of the table t with the
// name, or of the primary key, if it is empty: the access that pins each leading column of the key
// that a condition pins, with = or with a test for NULL, as [pinOf] says, that looks up the points of
// the first that none pins and that an IN tests, as [inOf] says, and that bounds the first
// column after these by the tightest bounds of the conditions that compare it with <, <=, >, or
// >=. One IN alone serves, and one on a later column is left to the filter. It never sets none or
// point. The bugs b are those planted in it.
func fit(t *s4qlpb.CreateTable, index string, key []int, conditions []condition, b bugs) (access, error) {
	a := access{index: index, planted: plantedPoints{pointBugs: b.pointBugs}}
	for i, position := range key {
		pinned := position
		if b.pinByPlace {
			// The planted bug: the pin of a column of the key is looked for among the conditions on the
			// column of the table at its place in the key.
			pinned = i
		}
		if v := pinOf(t, pinned, conditions); v != nil {
			if a.points != nil {
				a.after = append(a.after, v)
			} else {
				a.equal = append(a.equal, v)
			}
			continue
		}
		var err error
		if a.points == nil {
			if c := inOf(pinned, conditions); c != nil {
				a.points = c.points
				a.planted.column, a.planted.looked = pinned, b.lookedUp(*c, t.GetColumns()[pinned].GetNullable())
				continue
			}
		}
		for _, c := range conditions {
			if c.position != position {
				continue
			}
			op := c.op
			if b.unturnedBound && c.valueFirst {
				// The planted bug: a condition with its value on the left bounds its column by the operator
				// as the text writes it, as if the condition had not been turned round.
				op = op.Swapped()
			}
			switch op {
			case stmt.OpLess, stmt.OpLessOrEqual:
				a.upper, err = tighter(a.upper, bound{value: c.value, open: op == stmt.OpLess}, true)
			case stmt.OpGreater, stmt.OpGreaterOrEqual:
				a.lower, err = tighter(a.lower, bound{value: c.value, open: op == stmt.OpGreater}, false)
			}
			if err != nil {
				return access{}, err
			}
		}
		break
	}
	return a, nil
}

// inOf the column at the position by the conditions: the first IN, in the order of the text, that tests
// it, whose points the access looks up, or nil if none does. So whether there are points does not depend on
// the values of the list, and one of NULL alone has none.
func inOf(position int, conditions []condition) *condition {
	for i, c := range conditions {
		if c.op == stmt.OpIn && c.position == position {
			return &conditions[i]
		}
	}
	return nil
}

// distinctOf the elements of an IN, each with its value: the values that are not NULL, in ascending
// order, each once. It is not nil where there are none.
func distinctOf(list []condition) ([]*s4qlpb.Value, error) {
	points := make([]*s4qlpb.Value, 0, len(list))
	for _, e := range list {
		if !e.value.HasNull() {
			points = append(points, e.value)
		}
	}
	var err error
	by := func(a, b *s4qlpb.Value) int {
		n, e := compare(a, b)
		err = cmp.Or(err, e)
		return n
	}
	slices.SortStableFunc(points, by)
	points = slices.CompactFunc(points, func(a, b *s4qlpb.Value) bool { return by(a, b) == 0 })
	return points, err
}

// tighter of the bounds a and b, which are both upper bounds if upper, and both lower bounds
// otherwise: the one that leaves out more values. b has a value, and a may have none.
func tighter(a, b bound, upper bool) (bound, error) {
	if a.value == nil {
		return b, nil
	}
	n, err := compare(b.value, a.value)
	if err != nil {
		return bound{}, err
	}
	if upper {
		n = -n
	}
	if n > 0 || n == 0 && b.open {
		return b, nil
	}
	return a, nil
}

// path that the tests of this package force every statement to read its rows by, to show that
// every access that can serve a statement gives the same rows. The zero value forces nothing: the
// access is the one of [chooseAccess], and the direction of a query is drawn.
type path struct {
	// kind of the access that is forced.
	kind pathKind
	// index is the name of the index of a path of the kind pathIndex. A statement on a table that has
	// no index of the name reads as the rules say.
	index string
	// limited makes the access pin at most pins leading columns of the key, and then bound nothing
	// unless the conditions pin no more than that, so that every prefix of the key that can serve a
	// statement can be forced.
	limited bool
	pins    int
	// direction of the scan, which is drawn for a query, and forward for an update and a delete, if
	// it is directionDrawn. An access that delivers the order of an ORDER BY reads in the direction
	// that delivers it, whatever the path says, and for one whose rows are sorted, the direction is
	// that of the rows that tie.
	direction direction
	// sort makes the storage sort the rows of every query with ORDER BY, also where the key of the
	// access delivers the order, unless the access reads one row at most, as [orderBy.sort] says.
	// Without it, a forced access delivers the order if its key does, as
	// [delivers] says, and is sorted otherwise. With the kind pathRules, the access is the one that
	// the rules choose for the statement without its ORDER BY.
	sort bool
}

// pathKind is the kind of access that a [path] forces.
type pathKind int

const (
	// pathRules forces no access.
	pathRules pathKind = iota
	// pathFull reads every row in the order of the primary key, and tests no condition for being
	// never true.
	pathFull
	// pathPrimary scans by the primary key, as [fit] fits the conditions to it, also where the rules
	// read one row by a get.
	pathPrimary
	// pathIndex scans by the index of the name, as [fit] fits the conditions to its key.
	pathIndex
)

// direction of a scan that a [path] forces.
type direction int

const (
	// directionDrawn leaves the direction to the engine, which draws it for a query.
	directionDrawn direction = iota
	// directionForward reads in the order of the key.
	directionForward
	// directionBackward reads in the reverse of the order of the key.
	directionBackward
)

// forcedAccess to the rows of the table t for a filter of the conditions and the ORDER BY of o, by the
// path p, whose kind is pathPrimary or pathIndex, and whether p can serve the table: an index of
// another table, or of none, cannot. It reads no row for conditions of which one is never true, as
// the rules do, since the storage takes no such scan. Its rows come in the order of o as
// [path.place] says.
func forcedAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, conditions []condition, o orderBy, p path, b bugs) (access, bool, error) {
	name, key, ordered := "", primaryKey(t), core.IndexKey(t, nil)
	if p.kind == pathIndex {
		var found *s4qlpb.CreateIndex
		for _, ix := range indexes {
			if fold(ix.GetIndex()) == fold(p.index) {
				found = ix
			}
		}
		if found == nil {
			return access{}, false, nil
		}
		name, key, ordered = found.GetIndex(), indexKey(t, found), core.IndexKey(t, found)
	}
	if never(t, conditions) {
		return o.sort(t, access{none: true}), true, nil
	}
	a, err := fit(t, name, key, conditions, b)
	if err != nil {
		return access{}, false, err
	}
	if p.limited {
		a = a.limitedTo(p.pins)
	}
	return p.place(o, t, ordered, conditions, a.directed(ordered)), true, nil
}

// place the rows of the access a, which the path p forces, a scan by the key, in the order of o:
// sorted, if the path says so, and otherwise as [orderBy.place] says, delivered where the key
// delivers the order.
func (p path) place(o orderBy, t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, a access) access {
	if p.sort {
		return o.sort(t, a)
	}
	return o.place(t, key, conditions, a)
}

// reading is how one statement reads the rows of its table: by the path that the tests force, if
// any, and backward or forward. The engine draws backward for each query, so that the order of the
// rows that SQLite leaves unspecified varies from one query to the next, for every access: of all
// the rows of a select without ORDER BY, whose scan reads backward then, and of the rows that tie
// under an ORDER BY whose rows are sorted, which come in the reverse of the order of the primary
// key then. A query whose access delivers the order of its ORDER BY reads in the direction that
// delivers it, and its rows that tie come as the key of the access holds them: the draw decides
// nothing for it. A grouped query draws for the omitted grouping columns alone,
// keeping the inputs to each group forward. An ungrouped aggregate draws nothing.
// An update and a delete read forward, since the order in which they find their rows
// shows nowhere.
//
// A subquery of the statement, scalar or of EXISTS, reads by a reading of its own, which
// [reading.inner] gives: forward, without a draw.
type reading struct {
	// body is the reading of the body that the query streams, or nil for a query without one.
	// arms are those of the arms after the first of a compound, whose first arm body reads.
	body *reading
	arms []reading
	// items are those of the bodies that a query joins, but for the merged ones, in the order of the text.
	items []reading
	// of is the body of the text that it is the reading of, where several places of the text share its rows, or nil.
	of *stmt.Body
	// settled is whether [reading.settle] has made it run forward.
	settled bool
	// innerBackward is the draw of each table that a query joins to the first, in the order of the
	// text. Without one, a table is read forward.
	innerBackward []bool
	usage         *core.SpoolUsage
	// sets are the open sets of the statement, which its report closes, or nil where nothing does.
	sets *[]closer
	// ordered are the names of the unique indexes that make an order of the statement total, for its event,
	// or nil where nothing records them.
	ordered  *[]string
	path     path
	backward bool
	// drawn is whether the engine drew backward, which it does for a query whose path forces no
	// direction.
	drawn bool
	// bugs planted in the choice of the access, for the tests of this package.
	bugs bugs
	// e is the engine that gives the reading of a subquery, or nil, for a reading of a test, whose
	// subqueries read by the path of the zero value.
	e *Engine
	// observe is the hook of the tests of this package that is given the context of the statement and
	// the values of its subqueries, in the order of the text, once they are computed, and gives the
	// values that the statement uses; nil uses them as they are.
	observe func(context.Context, []*s4qlpb.Value) []*s4qlpb.Value
	// outside is the reader of the newest state that is committed, which the subqueries of a statement
	// in a transaction read with the planted bug outsideTx, or nil.
	outside reader
	// aggSubOutside is the reader of the newest state that is committed, which aggregate scalar
	// subqueries in a write transaction read with aggSubqueryOutsideTx, or only grouped ones with
	// groupScalarOutside. Otherwise it is nil.
	aggSubOutside reader
}

// inner is the reading of a subquery of the statement: by the path that the tests force, and
// forward, whatever direction the path says. The engine draws nothing for it, since the order of its
// rows orders nothing, and decides the value of an aggregate in it: a scalar subquery gives its one row, or
// fails at its second, as [build.value] says, and that of EXISTS gives whether a row passes, as [build.exists] says.
func (r reading) inner() reading {
	if r.e == nil {
		return reading{}
	}
	in := r.e.reading(false)
	in.usage, in.sets, in.ordered = r.usage, r.sets, r.ordered
	in.backward = r.bugs.forwardSubquery && r.backward
	return in
}
