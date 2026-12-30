package engine

import (
	"iter"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// A min or a max that is all that a query computes, of a column of its one table and without GROUP BY, is the value of
// one row. An access whose key has the rows in the order of that column has this row at one of its ends, and the query
// stops at the first row that passes its filter.
//
// The value is that of reading every row, up to the sign of a zero: of values that are equal it is the first that the scan
// comes to, from its end of the key. The scan gives the rows of the access by the value of the column, for a max
// from the greatest down and for a min from the least up, and the rows without a value, those with NULL, last. A key has
// NULL before every value, which is right for a max; for a min the scan reads the rows with a value first and then those
// with NULL. So the first row that passes has the greatest or the least value of all that pass, or NULL, and then no row
// that passes has a value, which is when min and max give NULL. Where no row passes, the scan ends without one, and the
// query gives its row with NULL, as it does for a table without rows.
//
// The rows after the first that passes are not read, so an error that a condition gives for one of them does not come.
// SQLite reads such a query by the same index in the same way, and stops at the same row.

// endOf a key that gives the one min or max of a query.
type endOf struct {
	// position of its column, and whether it is a min.
	position int
	min      bool
	// filtered is whether the query has conditions beside those by which the access is chosen.
	filtered bool
}

// endOf the select whose bound list is r over the scan s, and whose order is o: the one min or max that it computes, or
// nil if it computes anything else over the rows.
func (r *resultList) endOf(s *scan, o orderBy) *endOf {
	if r == nil || len(r.aggTerms) != 1 || len(r.group) > 0 || r.inputs != nil || r.windowed() || s.join != nil || s.streams || o.columns != nil || o.distinct != nil {
		return nil
	}
	term := r.aggTerms[0]
	if term.agg != stmt.AggMin && term.agg != stmt.AggMax || term.col < 0 {
		return nil
	}
	return &endOf{position: term.col, min: term.agg == stmt.AggMin}
}

// place the access a, a scan by the key of the table t for a filter of the conditions, at the end of the key that has
// the value of e, if the key has the rows in the order of its column, or leave it to read every row.
func (e *endOf) place(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, a access) access {
	at := slices.IndexFunc(key, func(c core.KeyColumn) bool { return c.Position == e.position })
	ok, backward := delivers(t, key, conditions, []core.KeyColumn{{Position: e.position, Descending: !e.min}})
	if !ok || at < 0 || at > len(a.equal) {
		return a
	}
	column := t.GetColumns()[e.position]
	a.backward = backward != a.planted.endOther
	a.end = &keyEnd{
		at: at, position: e.position, min: e.min, nullable: column.GetNullable() && (!e.min || !a.planted.endNull), lowest: lowest(column.GetType()),
		notNull: slices.ContainsFunc(conditions, func(c condition) bool { return c.op == stmt.OpIsNotNull && c.position == e.position }),
		served:  !e.filtered && a.servesAll(t, key, conditions, e.position),
	}
	return a
}

// servesAll reports whether every row that the access a, a scan by the key, gives passes the conditions, as far as their
// columns and their operators say: each is one that the scan looks up or is bounded by, or says that the column at the
// position ofEnd is not NULL.
func (a access) servesAll(t *s4qlpb.CreateTable, key []core.KeyColumn, conditions []condition, ofEnd int) bool {
	return !slices.ContainsFunc(conditions, func(c condition) bool {
		at := slices.IndexFunc(key, func(k core.KeyColumn) bool { return k.Position == c.position })
		switch {
		case c.op == stmt.OpIsNotNull:
			return c.position != ofEnd && t.GetColumns()[c.position].GetNullable()
		case at < 0, c.sides != nil:
			return true
		case at < len(a.equal):
			// A second condition on a pinned column is left to the filter.
			return c.op != stmt.OpEqual && c.op != stmt.OpIsNull || count(conditions, c.position) > 1
		case at > len(a.equal):
			return true
		case a.points != nil:
			return c.op != stmt.OpIn || count(conditions, c.position) > 1
		}
		return c.op != stmt.OpLess && c.op != stmt.OpLessOrEqual && c.op != stmt.OpGreater && c.op != stmt.OpGreaterOrEqual
	})
}

// count of the conditions on the column at the position.
func count(conditions []condition, position int) int {
	n := 0
	for _, c := range conditions {
		if c.position == position {
			n++
		}
	}
	return n
}

// keyEnd is how a scan reads from the end of its key that has a min or a max.
type keyEnd struct {
	// at is the place in the key of the column of the value.
	at int
	// position of that column in the table, and whether the value is a min.
	position int
	min      bool
	// nullable is whether the column takes NULL, and notNull whether a condition leaves out the rows with NULL.
	nullable, notNull bool
	// lowest is the least value that the column can hold.
	lowest *s4qlpb.Value
	// served is whether the first row that the scan gives passes every condition, so that the query reads one entry.
	served bool
}

// scans that read the parts of a key, which come in the direction of e, with the rows whose value is NULL last. Those rows
// come first in a key for a min, so a part that has both is read in two scans. A part without them is read as it is, and so
// is one for a max, whose end has the values, unless a condition leaves the rows with NULL out: then they are not read.
func (e *keyEnd) scans(parts iter.Seq[core.IndexScan]) iter.Seq[core.IndexScan] {
	return func(yield func(core.IndexScan) bool) {
		var nulls []core.IndexScan
		for scan := range parts {
			switch {
			case len(scan.Equal) > e.at:
				if e.notNull && scan.Equal[e.at].HasNull() {
					continue
				}
				if e.min && scan.Equal[e.at].HasNull() {
					nulls = append(nulls, scan)
					continue
				}
			case e.nullable && (e.min || e.notNull) && scan.Lower.Value == nil && scan.Upper.Value == nil:
				if !e.notNull {
					without := scan
					without.Equal = append(slices.Clip(scan.Equal), null())
					nulls = append(nulls, without)
				}
				scan.Lower = core.Bound{Value: e.lowest}
			}
			if !yield(scan) {
				return
			}
		}
		for _, scan := range nulls {
			if !yield(scan) {
				return
			}
		}
	}
}

// lowestValues are those of [lowest], which every run shares.
var lowestValues = map[s4qlpb.Type]*s4qlpb.Value{
	s4qlpb.Type_TYPE_INT:     s4qlpb.Value_builder{Integer: new(int64(math.MinInt64))}.Build(),
	s4qlpb.Type_TYPE_INTEGER: s4qlpb.Value_builder{Integer: new(int64(math.MinInt64))}.Build(),
	s4qlpb.Type_TYPE_REAL:    s4qlpb.Value_builder{Real: new(-math.MaxFloat64)}.Build(),
	s4qlpb.Type_TYPE_TEXT:    s4qlpb.Value_builder{Text: new("")}.Build(),
	s4qlpb.Type_TYPE_BLOB:    s4qlpb.Value_builder{Blob: []byte{}}.Build(),
}

// lowest is the least value that a column of the type can hold, as SQLite orders them. No column holds an infinity.
func lowest(t s4qlpb.Type) *s4qlpb.Value {
	return lowestValues[t]
}
