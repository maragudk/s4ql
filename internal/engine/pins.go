package engine

import (
	"context"
	"slices"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// A select whose ORDER BY can tie runs where the text decides that the rows that tie show the same, agreed on
// 2026-12-25 for a LIMIT, and since 2026-12-28 also for the rows that a statement returns. Two rules say so, both of
// the text and the schema alone, and [tying] says what follows from them.
//
// Rule 1: a column that a condition pins counts as if the ORDER BY had it. A condition pins its column where = compares
// it with one value for the run of the statement: a literal, a parameter, an expression of these, a scalar subquery
// that is not correlated, or, inside a correlated subquery, a column of the statement around it. It has to stand
// alone or be joined by AND, in WHERE or in the ON of an inner join: every row that passes then has that value, and not
// NULL, there. So the pinned columns can complete a primary key or a unique set, also one of which a pinned column
// takes NULL, and no two rows tie. IS NULL, IN, a side of an OR, a comparison of two columns, and the ON of a left
// join, which leaves out no row, pin nothing.
//
// Rule 2: every result column depends only on columns that are the same in all rows that tie. A column of the ORDER BY
// or a pinned one is, unless it is a REAL, and so is every column of a table whose rows are told apart as by rule 1.
// So is a column of the statement around a correlated subquery, which is one value for the run of the subquery, as a
// parameter is. Equal values of the other types are the same bytes, as a text compares by its bytes; a REAL can hold
// 0.0 and -0.0, which are equal and show. The rule is for rows of tables: not for those of a common table expression or
// a subquery in FROM, nor for a select with a window function. A result column with a call of randomblob, a correlated
// subquery, or IN of a subquery is not decided.
//
// A DISTINCT, a GROUP BY, and a UNION give one row for rows that are equal, and a UNION ALL can give equal rows twice. With a
// REAL among their columns, 0.0 or -0.0 shows by the order in which the rows are read. So neither rule serves a DISTINCT
// that lists a REAL, unless the rows of the table that has it are told apart, nor the rows of a body that are told apart
// by a REAL among the values that it gives.
//
// The two rules are all that [build.tells] has, for a scalar subquery, a window, a sum of reals, and the rows of an INSERT that meet. For
// all rows of a select, [build.sequence] takes more: the rows of bodies, those with a window function, and what [tying] adds.
//
// Which of the tied rows a statement reads can still decide whether it fails. Every query reads in one direction, that of its text and
// its access, so that it fails on every run or on none.

// pins are the columns that conditions pin, by rule 1. The zero value has none.
type pins struct {
	columns map[int]bool
	// equal are those that are the same in all rows that tie for another reason, and can be NULL: see [tying].
	equal map[int]bool
	// present are those that hold no NULL in a row that comes from their table, beside the pinned ones.
	present map[int]bool
	bugs    limitBugs
	// off turns both rules off, for what the ORDER BY alone has to decide.
	off bool
}

// has reports whether the column at the position is pinned.
func (p pins) has(position int) bool { return p.columns[position] }

// hold reports whether every column of the set is pinned, or one that holds has.
func (p pins) hold(s uniqueSet, holds func(position int) bool) bool {
	if p.bugs.pinPart && slices.ContainsFunc(s.columns, p.has) {
		// The planted bug: the rest of the set is not looked at.
		return true
	}
	return s.held(func(position int) bool { return holds(position) || p.has(position) || p.equal[position] })
}

// pinsOf the conditions, which AND joins, once [build.types] has bound them.
func (b limitBugs) pinsOf(conditions []condition) pins {
	p := pins{columns: map[int]bool{}, bugs: b}
	for _, c := range conditions {
		if c.pins(b) {
			p.columns[c.position] = true
		}
		for _, side := range c.sides {
			if b.pinInOr {
				// The planted bug.
				for position := range b.pinsOf(side).columns {
					p.columns[position] = true
				}
			}
		}
	}
	return p
}

// pins reports whether the condition pins its column, by rule 1.
func (c condition) pins(b limitBugs) bool {
	if c.position < 0 || c.match && !b.pinLeftOn {
		return false
	}
	// The planted bug constantsServeNothing is of the access alone.
	c.unserved = false
	switch c.op {
	case stmt.OpEqual:
		return !c.perRow() || c.paired && b.pinPaired
	case stmt.OpIsNull:
		return b.pinIsNull
	case stmt.OpIn:
		return b.pinIn && c.listed()
	case stmt.OpGreaterOrEqual:
		return b.pinRange && !c.perRow()
	}
	return false
}

// decided reports whether rows of the scan s that tie show the same, by rule 2, where holds reports whether the ORDER
// BY has the column at a position, and gives the names of the unique indexes that it needs for that.
func (b build) decided(ctx context.Context, s *scan, holds func(position int) bool) (indexes []string, ok bool, err error) {
	if b.pins.off || s.streams || b.joinsBodies(s) {
		return nil, false, nil
	}
	reads, ok := b.reads(s)
	if !ok {
		return nil, false, nil
	}
	return b.alike(ctx, s, reads, holds)
}

// alike reports whether rows of the scan s that tie have the same values in the columns at the positions reads, as
// [build.decided] says.
func (b build) alike(ctx context.Context, s *scan, reads []int, holds func(position int) bool) (indexes []string, ok bool, err error) {
	keys, err := b.keysOf(ctx, s)
	if err != nil {
		return nil, false, err
	}
	for _, position := range reads {
		if b.fixed(s.table, position, holds) {
			continue
		}
		needs, ok := keys.at(position).apart(holds, b.pins)
		if !ok {
			return nil, false, nil
		}
		indexes = append(indexes, needs...)
	}
	return indexes, true, nil
}

// fixed reports whether the column of t at the position has the same value in all rows that tie, since holds
// has it or a condition pins it. Two zeros that a body gives there are left to [openTies].
func (b build) fixed(t *s4qlpb.CreateTable, position int, holds func(position int) bool) bool {
	return !b.pins.off && (holds(position) || b.pins.has(position)) && b.how.bugs.oneSpelling(t.GetColumns()[position].GetType())
}

// oneSpelling reports whether equal values of a column of the type are the same but for the two zeros, which only the column
// of a body can both have. Those of a column of a body with values of several types need not be.
func (z zeroBugs) oneSpelling(t s4qlpb.Type) bool {
	switch t {
	case s4qlpb.Type_TYPE_REAL:
		return !z.storedSigned
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB:
		return true
	}
	return false
}

// reads gives the positions of the columns that the select list computes its values from, or false if more than they
// decide one.
func (b build) reads(s *scan) (positions []int, ok bool) {
	if b.list == nil {
		return b.shown, b.shown != nil
	}
	if b.list.windowed() {
		return nil, false
	}
	of := columnPositions(s.table)
	for _, it := range b.list.items {
		switch {
		case it.position >= 0:
			positions = append(positions, it.position)
		case it.arithmetic != nil:
			e := it.arithmetic.Expression
			if e.Random() || e.HasSet() {
				return nil, false
			}
			if !b.how.bugs.tiedExpression {
				positions = append(positions, expressionPositions(e, of)...)
			}
		case it.lateral() != nil:
			return nil, false
		}
	}
	return positions, true
}
