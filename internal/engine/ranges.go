package engine

import (
	"cmp"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// An OR whose every side pins, lists, or bounds the same column of a key leaves out every row that is in none of the
// ranges that the sides make, so the scan reads the ranges alone.
//
// Whether an OR serves a key follows from its text: each side has to have a condition on the column of the key that
// comes after those that the statement pins, by which [fit] would pin, look up, or bound it. The first OR of the text
// that serves the key does. What the ranges are is computed from the values at each run, as the bounds of one range are.
//
// The rows are those of a scan of the whole key that pass the filter, each once and in the same order:
//
//   - A side is true only of rows within its ranges, since a range is made of conditions of the side and of those
//     beside the OR, all of which the row has to pass. So a row in none of the ranges does not pass the OR, and leaving
//     it out changes nothing. The filter still tests the whole WHERE on every row that is read.
//   - A range holds the first columns of the key to values and bounds the next one, so its rows stand together in the
//     key. Two ranges are therefore apart, or one is within the other, or they hold the same columns to the same values
//     and overlap in the next. [keyOrdered] drops the one within another, joins two that overlap, and puts the rest in the
//     order of the key. What is left has no row in common, so no row comes twice.
//   - Read one after the other in the order of the key, or all in the reverse of it, their rows come as those of one
//     scan do. So a key delivers the order of an ORDER BY by the ranges when it does by a scan of all of it.
//
// A row that is not read is not tested, so an error that a condition gives for it does not come. SQLite reads such a
// statement by its own search of the index for each side, and doesn't test the row either.

// keyRange is a part of a key: the rows whose first columns have the values equal, and whose next column is within
// lower and upper, or has any value, also NULL, without either. Rows with NULL are within no bound.
type keyRange struct {
	equal        []*s4qlpb.Value
	lower, upper bound
}

// bounded reports whether r bounds the column after those of equal.
func (r keyRange) bounded() bool {
	return r.lower.value != nil || r.upper.value != nil
}

// servingSides gives the conditions with each OR reduced to what can make ranges of a key: those conditions of its sides
// that compare a column with a literal or an argument, or with a list of them, or test it for NULL. An OR with a side
// that has none is left out. The other values of a side, those of expressions and of subqueries, are computed when a row
// reaches them, after the ranges are read, so their conditions make none. limit is that of the length of a value.
func servingSides(conditions []condition, limit int) ([]condition, error) {
	if !slices.ContainsFunc(conditions, func(c condition) bool { return c.sides != nil }) {
		return conditions, nil
	}
	var served []condition
	for _, c := range conditions {
		if c.sides == nil {
			served = append(served, c)
			continue
		}
		first := c.sides[0][0]
		or := condition{position: -1, op: stmt.OpOr, equals: !slices.ContainsFunc(c.sides, func(side []condition) bool {
			equal := side[0].op == stmt.OpEqual || side[0].op == stmt.OpIn && len(side[0].list) == 1
			return len(side) != 1 || !equal || side[0].position != first.position
		})}
		for _, side := range c.sides {
			serving, err := servingOf(side, limit)
			if err != nil {
				return nil, err
			}
			if serving == nil {
				break
			}
			or.sides = append(or.sides, serving)
		}
		if len(or.sides) == len(c.sides) {
			served = append(served, or)
		}
	}
	return served, nil
}

// servingOf the conditions of one side of an OR.
func servingOf(side []condition, limit int) ([]condition, error) {
	var serving []condition
	for _, c := range side {
		if c.position < 0 || !c.serves() {
			continue
		}
		switch c.op {
		case stmt.OpEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
			if c.value == nil {
				continue
			}
		case stmt.OpIsNull:
		case stmt.OpIn:
			if slices.ContainsFunc(c.list, func(e condition) bool { return e.value == nil }) {
				continue
			}
			for _, e := range c.list {
				// The IN fails for a value too long for it once a row reaches it, so every row that may is read.
				c.unlisted = c.unlisted || checkInRecordLength(e.value, limit) != nil
			}
			var err error
			if c.points, err = distinctOf(c.list); err != nil {
				return nil, err
			}
		default:
			continue
		}
		serving = append(serving, c)
	}
	return serving, nil
}

// rangesOf the OR or, one of [servingSides], in the key of the table t, whose columns are at the positions, for a scan
// that the other conditions pin and bound as around does: a range for each side, and one for each value of an IN in a side,
// in the order of the text, without those whose value is outside the bounds of around, or false if a side has no
// condition on the column of the key after the pinned ones.
func rangesOf(t *s4qlpb.CreateTable, key []int, conditions []condition, or condition, around access, b bugs) ([]keyRange, bool, error) {
	equal := around.equal
	if len(equal) == len(key) {
		return nil, false, nil
	}
	next := key[len(equal)]
	for _, side := range or.sides {
		if !slices.ContainsFunc(side, func(c condition) bool {
			return c.position == next && (c.op != stmt.OpIsNull || pinOf(t, next, []condition{c}) != nil)
		}) {
			return nil, false, nil
		}
	}
	ranges := []keyRange{}
	for _, side := range or.sides {
		if never(t, side) {
			continue
		}
		// An IN that fails makes no range: it fails at the first row within the other conditions of its side.
		side = slices.DeleteFunc(slices.Clone(side), func(c condition) bool { return c.unlisted })
		a, err := fit(t, "", key, slices.Concat(conditions, side), b)
		if err != nil {
			return nil, false, err
		}
		if a.points == nil {
			ranges = append(ranges, keyRange{equal: a.equal, lower: a.lower, upper: a.upper})
			continue
		}
		for i := range a.points {
			ranges = append(ranges, keyRange{equal: slices.Concat(a.equal, a.points[i:i+1], a.after), lower: a.lower, upper: a.upper})
		}
	}
	if !around.ranged() {
		return ranges, true, nil
	}
	var err error
	ranges = slices.DeleteFunc(ranges, func(r keyRange) bool {
		if len(r.equal) == len(equal) {
			return false
		}
		in, e := keyRange{lower: around.lower, upper: around.upper}.has(r.equal[len(equal)])
		err = cmp.Or(err, e)
		return !in
	})
	return ranges, true, err
}

// edge is a place among the values of a column, between NULL, which is below every value, and what is above them all:
// at the value, or just below or above it. The zero value is below NULL.
type edge struct {
	value *s4qlpb.Value
	// side is -1 below the value and 1 above it. Without a value it is 1 above all of them.
	side int
}

// compareEdges a and b in the order of the values.
func compareEdges(a, b edge) (int, error) {
	if a.value == nil || b.value == nil {
		// Without a value an edge is outside all of them.
		out := func(e edge) int {
			if e.value != nil {
				return 0
			}
			return cmp.Or(e.side, -1)
		}
		return cmp.Compare(out(a), out(b)), nil
	}
	n, err := compareKey(a.value, b.value)
	return cmp.Or(n, cmp.Compare(a.side, b.side)), err
}

// first edge of the range r in the column after those of equal, which the key holds descending or not.
func (r keyRange) first(descending bool) edge {
	switch {
	case descending && r.upper.value != nil:
		if r.upper.open {
			return edge{r.upper.value, -1}
		}
		return edge{r.upper.value, 1}
	case descending:
		return edge{side: 1}
	case r.lower.value != nil:
		if r.lower.open {
			return edge{r.lower.value, 1}
		}
		return edge{r.lower.value, -1}
	case r.upper.value != nil:
		return edge{null(), 1}
	}
	return edge{}
}

// compareStarts of the ranges a and b in the key.
func compareStarts(a, b keyRange, key []core.KeyColumn) (int, error) {
	at := func(r keyRange, i int) edge {
		if i < len(r.equal) {
			return edge{value: r.equal[i]}
		}
		return r.first(key[i].Descending)
	}
	for i := range min(max(len(a.equal), len(b.equal))+1, len(key)) {
		n, err := compareEdges(at(a, i), at(b, i))
		if err != nil {
			return 0, err
		}
		if key[i].Descending {
			n = -n
		}
		if n != 0 || i >= len(a.equal) || i >= len(b.equal) {
			return n, nil
		}
	}
	return 0, nil
}

// empty reports whether no value is within the bounds of r.
func (r keyRange) empty() (bool, error) {
	if r.lower.value == nil || r.upper.value == nil {
		return false, nil
	}
	n, err := compare(r.lower.value, r.upper.value)
	return n > 0 || n == 0 && (r.lower.open || r.upper.open), err
}

// joined gives the range of the rows of a and of b, of which a starts first in the key, if they have a row in common or
// nothing lies between them, and whether they do.
func joined(a, b keyRange) (keyRange, bool, error) {
	for i, v := range a.equal {
		n, err := compareKey(v, b.equal[i])
		if n != 0 || err != nil {
			return keyRange{}, false, err
		}
	}
	if !a.bounded() {
		return a, true, nil
	}
	if len(b.equal) > len(a.equal) {
		in, err := a.has(b.equal[len(a.equal)])
		return a, in, err
	}
	if !b.bounded() {
		return b, true, nil
	}
	for _, apart := range [][2]bound{{a.upper, b.lower}, {b.upper, a.lower}} {
		if apart[0].value == nil || apart[1].value == nil {
			continue
		}
		if n, err := compare(apart[0].value, apart[1].value); err != nil || n < 0 || n == 0 && apart[0].open && apart[1].open {
			return keyRange{}, false, err
		}
	}
	var err error
	r := keyRange{equal: a.equal}
	if r.lower, err = looser(a.lower, b.lower, false); err != nil {
		return keyRange{}, false, err
	}
	if r.upper, err = looser(a.upper, b.upper, true); err != nil {
		return keyRange{}, false, err
	}
	if !r.bounded() {
		// Every value, but not NULL.
		v := cmp.Or(a.lower.value, a.upper.value)
		r.lower.value = lowest(typeOf(v))
	}
	return r, true, nil
}

// has reports whether a row whose value in the next column of r is v is within r.
func (r keyRange) has(v *s4qlpb.Value) (bool, error) {
	if v.HasNull() {
		return !r.bounded(), nil
	}
	if r.lower.value != nil {
		if n, err := compare(v, r.lower.value); err != nil || n < 0 || n == 0 && r.lower.open {
			return false, err
		}
	}
	if r.upper.value != nil {
		if n, err := compare(v, r.upper.value); err != nil || n > 0 || n == 0 && r.upper.open {
			return false, err
		}
	}
	return true, nil
}

// at gives the range of the values that r has in the column of the key at the place i, which is not before the first that r
// bounds, or none with NULL.
func (r keyRange) at(i int) keyRange {
	switch {
	case i >= len(r.equal):
		return keyRange{lower: r.lower, upper: r.upper}
	case r.equal[i].HasNull():
		return keyRange{}
	}
	return keyRange{lower: bound{value: r.equal[i]}, upper: bound{value: r.equal[i]}}
}

// looser of the bounds a and b, which are both upper bounds if upper, and both lower bounds otherwise: the one that lets
// more values through.
func looser(a, b bound, upper bool) (bound, error) {
	if a.value == nil || b.value == nil {
		return bound{}, nil
	}
	tight, err := tighter(a, b, upper)
	if tight == a {
		return b, err
	}
	return a, err
}

// typeOf the value v, as a column that holds it has it.
func typeOf(v *s4qlpb.Value) s4qlpb.Type {
	switch {
	case v.HasReal():
		return s4qlpb.Type_TYPE_REAL
	case v.HasText():
		return s4qlpb.Type_TYPE_TEXT
	case v.HasBlob():
		return s4qlpb.Type_TYPE_BLOB
	}
	return s4qlpb.Type_TYPE_INTEGER
}

// keyOrdered gives the ranges of the key in its order, with no row in two of them: without the ones that are empty or
// within another, and with those that overlap or touch joined. With overlapping, a planted bug, they stay apart.
func keyOrdered(ranges []keyRange, key []core.KeyColumn, overlapping bool) ([]keyRange, error) {
	var err error
	ranges = slices.DeleteFunc(slices.Clone(ranges), func(r keyRange) bool {
		empty, e := r.empty()
		err = cmp.Or(err, e)
		return empty
	})
	slices.SortStableFunc(ranges, func(a, b keyRange) int {
		n, e := compareStarts(a, b, key)
		err = cmp.Or(err, e)
		return n
	})
	apart := []keyRange{}
	for _, r := range ranges {
		if n := len(apart); n > 0 && !overlapping && len(apart[n-1].equal) <= len(r.equal) {
			one, ok, e := joined(apart[n-1], r)
			err = cmp.Or(err, e)
			if ok {
				apart[n-1] = one
				continue
			}
		}
		apart = append(apart, r)
	}
	return apart, err
}

// between reports whether the scan, one of [access.scans], reads the rows between the ranges of the access too, as
// [sortedRanges] says.
func (a access) between(scan core.IndexScan) bool {
	return len(a.ranges) > 1 && len(a.by) > 0 && len(scan.Ranges) == 0
}

// inRanges reports whether the row of the table is within one of the ranges of the access.
func (a access) inRanges(row []*s4qlpb.Value) (bool, error) {
	for _, r := range a.ranges {
		in := true
		var err error
		for i, v := range r.equal {
			if err := asked(row[a.places[i]], a.places[i]); err != nil {
				return false, err
			}
			var n int
			if n, err = compareKey(row[a.places[i]], v); err != nil {
				return false, err
			}
			if in = n == 0; !in {
				break
			}
		}
		if in && r.bounded() {
			position := a.places[len(r.equal)]
			if err := asked(row[position], position); err != nil {
				return false, err
			}
			in, err = r.has(row[position])
		}
		if in || err != nil {
			return in, err
		}
	}
	return false, nil
}

// sortedRanges is the scan of the ranges, one or more, whose rows the storage sorts, as scan says beside them. The storage
// takes [core.MaxScanRanges] in one scan, with [core.MaxRangeValues]. Of more it reads all from the least to the greatest
// value of the first column in which they differ from what the scan pins, and [scanCursor.next] leaves out what is between them.
func sortedRanges(scan core.IndexScan, ranges []keyRange) core.IndexScan {
	if len(ranges) == 1 {
		scan.Equal, scan.Lower, scan.Upper = ranges[0].equal, ranges[0].lower.core(), ranges[0].upper.core()
		return scan
	}
	values := 0
	for _, r := range ranges {
		values += len(r.equal) + 2
	}
	if len(ranges) > core.MaxScanRanges || values > core.MaxRangeValues {
		around := ranges[0].at(len(scan.Equal))
		for _, r := range ranges[1:] {
			r = r.at(len(scan.Equal))
			// The values are those of one column, which compare without an error.
			around.lower, _ = looser(around.lower, r.lower, false)
			around.upper, _ = looser(around.upper, r.upper, true)
		}
		scan.Lower, scan.Upper = around.lower.core(), around.upper.core()
		return scan
	}
	scan.Equal, scan.Lower, scan.Upper = nil, core.Bound{}, core.Bound{}
	for _, r := range ranges {
		scan.Ranges = append(scan.Ranges, core.KeyRange{Equal: r.equal, Lower: r.lower.core(), Upper: r.upper.core()})
	}
	return scan
}
