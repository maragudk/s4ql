package engine

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// UNION ALL and UNION: a compound select is a select of every column of a body with several arms, as
// [stmt.Select.Compound] says, and is a level like any other; see [buildBodies]. Its arms are levels
// too, each of which runs as the statement that it is.
//
//   - The arms run one after the other, in the order of the text. Each starts when its first row is
//     asked for, so an error of a later arm comes after the rows of an earlier one, unless the rows are
//     sorted: an ORDER BY of the compound, and a UNION, read every arm to its end before they give a row.
//   - UNION is a DISTINCT of the rows of the arms, and ORDER BY and LIMIT are those of a select over a
//     body. Their spools are under the budget of the statement.
//   - A term of ORDER BY is a position, or a name that [level.orderCompound] looks up in the arms.
//   - No key tells the rows of two arms apart, so a LIMIT needs every column in the ORDER BY. Rows that
//     tie then are equal in every column.
//   - UNION ALL gives each value with the type that it has in its arm. What compares the values of a
//     column, UNION and ORDER BY, needs one type in every arm.

// Arm is the plan of a select of a compound after its first, with the operator before it, at the offset.
type Arm struct {
	Operator string
	Offset   int
	Query    *Query
}

// compound reports whether the level is a compound, whose arms are the levels in it.
func (l *level) compound() bool {
	return l != nil && l.query.Select != nil && l.query.Select.Compound
}

// namedArm is the first arm of the compound in the text, whose names are those of the result columns.
func (l *level) namedArm() *level {
	if l.bugs.unionLastNames {
		return l.declaringArm()
	}
	for l.compound() {
		l = l.in[0]
	}
	return l
}

// declaringArm is the last arm of the compound in the text, or the level itself. The declared types of the columns of a
// compound in a body are those of this arm in SQLite, and those of a compound that is the statement of the first arm.
func (l *level) declaringArm() *level {
	for l.compound() {
		l = l.in[len(l.in)-1]
	}
	return l
}

// textTables has the name of the table of each arm in the level, the first of a join, and "" for one without
// FROM. An arm that reads a compound stands for the arms of that, and a level without a compound has one name.
func (l *level) textTables() []string {
	if l.items != nil {
		if len(l.in) > 0 && l.in[0].item == 0 {
			return l.in[0].textTables()[:1]
		}
		return []string{l.items[0].table.GetTable()}
	}
	if l.in == nil {
		if name := l.table.GetTable(); name != "" {
			return []string{name}
		}
		return []string{l.query.Select.Table.Value}
	}
	var tables []string
	for _, in := range l.in {
		tables = append(tables, in.textTables()...)
	}
	return tables
}

// texts are the arms of the compound in the order of the text, where the arms of one inside it, which stands
// for the arms before the last UNION, are its own.
func (l *level) texts() []*level {
	var all []*level
	for _, in := range l.in {
		if in.compound() {
			all = append(all, in.texts()...)
			continue
		}
		all = append(all, in)
	}
	return all
}

// sameWidth gives SQLite's error for an arm with another number of result columns than the arm after it.
func (l *level) sameWidth() error {
	if l.next == nil || len(l.columns) == len(l.next.columns) {
		return nil
	}
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Offset: -1,
		Message: fmt.Sprintf("SELECTs to the left and right of %v do not have the same number of result columns", l.next.operator)}
}

// orderCompound resolves the terms of the ORDER BY of a compound to its columns, or gives SQLite's error for
// them. A name is, in the first arm that has it as either, the first result column with it as an alias or from
// a *, or else the first that is the column of that name in the tables of the arm.
func (l *level) orderCompound() error {
	if !l.compound() || l.query.Select.OrderBy == nil {
		return nil
	}
	if len(l.query.Select.OrderBy) > maxResultColumns {
		// SQLite counts the terms before it looks one up.
		return tooManyOrderTerms()
	}
	s := *l.query.Select
	s.OrderBy = slices.Clone(s.OrderBy)
	columns := l.from.GetColumns()
	to := func(i, at int) {
		c := &s.OrderBy[i]
		name := columns[at].GetName()
		c.Name, c.Position = stmt.Name{Value: name, Raw: identifier(name), Offset: c.Name.Offset}, 0
	}
	var names []int
	for i, c := range s.OrderBy {
		switch {
		case c.Position == 0:
			names = append(names, i)
		case c.Position < 1 || c.Position > len(columns):
			return outOfRange(i, "ORDER", len(columns), c.Name.Offset)
		default:
			to(i, c.Position-1)
		}
	}
	arms := l.texts()
	for _, i := range names {
		at := -1
		for _, arm := range arms {
			if at = arm.resultNamed(s.OrderBy[i].Name); at >= 0 {
				break
			}
		}
		if at < 0 {
			return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Offset: -1,
				Message: ordinal(i+1) + " ORDER BY term does not match any column in the result set"}
		}
		to(i, at)
	}
	q := *l.query
	q.Root, q.Select = rootOf(&s), &s
	l.query = &q
	return nil
}

// resultNamed finds the result column of the level that the name n of an ORDER BY is, from 0, or -1.
func (l *level) resultNamed(n stmt.Name) int {
	s := l.query.Select
	table := l.table
	if source := s.Table.Value; n.Qualifier != "" && (source != "" || s.Alias.Raw != "") {
		// An arm that writes no qualifier has the names of its columns alone.
		if s.Alias.Raw != "" {
			source = s.Alias.Value
		}
		table = scopedTable(source, table)
	}
	of := columnPositions(table)
	column, found := of[n.Fold()]
	if found = found && !ambiguousColumn(of, n); !found {
		column = -1
	}
	i, same := 0, -1
	for _, c := range listOf(s) {
		if !c.Star {
			if n.Qualifier == "" && c.Alias != (stmt.Name{}) && fold(c.Alias.Value) == fold(n.Value) {
				return i
			}
			if same < 0 && found && c.Column != (stmt.Name{}) && of[c.Column.Fold()] == column {
				same = i
			}
			i++
			continue
		}
		for at, t := range l.table.GetColumns() {
			table, name, scoped := strings.Cut(t.GetName(), "\x00")
			if !scoped {
				table, name = "", table
			}
			if scoped && c.StarTable.Raw != "" && fold(table) != c.StarTable.Fold() {
				continue
			}
			if n.Qualifier == "" && fold(name) == fold(n.Value) {
				return i
			}
			if same < 0 && at == column {
				same = i
			}
			i++
		}
	}
	return same
}

// columnTypes is the set of the types that the values of a result column can have, but for NULL, which is
// no type.
type columnTypes uint8

const (
	integers columnTypes = 1 << iota
	reals
	texts
	blobs
)

// column is the type of a column with values of the types. NULL alone has no type, and takes that of an integer.
func (c columnTypes) column() s4qlpb.Type {
	switch c {
	case 0, integers:
		return s4qlpb.Type_TYPE_INTEGER
	case reals:
		return s4qlpb.Type_TYPE_REAL
	case texts:
		return s4qlpb.Type_TYPE_TEXT
	case blobs:
		return s4qlpb.Type_TYPE_BLOB
	case integers | reals:
		return expr.ColumnNumber
	}
	return expr.ColumnMixed
}

// apart says what to write in place of a column with values of the types c, of a compound that compares them, or, if
// ordered, that sorts by them. A column for each type is exact, since values of two types are never equal, but for
// integers and reals: 1 is equal to 1.0, and SQLite gives the one or the other. Only a CAST of the integers puts those in one
// column, which gives other values. NULL sorts first, so the columns in the reverse of SQLite's order of the types sort as
// the one column does.
func (c columnTypes) apart(ordered bool) string {
	var kinds []string
	if c&blobs != 0 {
		kinds = append(kinds, "blobs")
	}
	if c&texts != 0 {
		kinds = append(kinds, "texts")
	}
	instead := "give each type a result column of its own, with NULL in the SELECTs without it"
	if c&(integers|reals) == integers|reals {
		instead = "no rewrite as one statement is known to give the same values; run each SELECT in a statement of its own and put the rows together in the application, or, if reals can stand for the integers and none is beyond 2^53, write CAST(a AS REAL) AS a for the integers"
		if kinds != nil {
			instead += ", and give each other type a result column of its own, with NULL in the SELECTs without it"
		}
	}
	if c&(integers|reals) != 0 {
		kinds = append(kinds, "numbers")
	}
	if ordered && len(kinds) > 1 {
		instead += ", and in ORDER BY write the column of the " + strings.Join(kinds, " before that of the ") + ", each in the same direction"
	}
	return instead
}

// adviceOfArms gives the refusal err of a level over a compound, or over a body that reads one, where a column of that has
// several types and err says to write one, with what to write for that column.
func (l *level) adviceOfArms(err error) error {
	what := func(err error) string {
		if refused, ok := err.(*stmt.NotSupportedError); ok {
			return refused.What
		}
		return err.Error()
	}
	if !errors.Is(err, stmt.ErrNotSupported) || !strings.HasSuffix(what(err), expr.OneType) {
		return err
	}
	var several columnTypes
	var read func(l *level)
	read = func(l *level) {
		for _, in := range l.in {
			read(in)
		}
		if !l.compound() {
			return
		}
		for _, c := range l.within {
			if columnClass(c.column()).several() {
				several |= c
			}
		}
	}
	read(l)
	if several == 0 {
		return err
	}
	advice := ", or, for a column of a compound SELECT, " + several.apart(strings.Contains(what(err), "in ORDER BY"))
	if refused, ok := err.(*stmt.NotSupportedError); ok {
		return &stmt.NotSupportedError{Offset: refused.Offset, What: refused.What + advice}
	}
	return fmt.Errorf("%w%v", err, advice)
}

// joinArms gives the compound the types of its columns, those of its arms together, and every column as what tells
// its rows apart. SQLite turns the integers of a column in a CTE or a subquery in FROM into reals where the first arm
// with a column of a table there has a column of reals, also beside the literal of a blob, but not where a value of the
// column can be a text. An arm with reals, and with blobs of any kind at most beside them, is refused there beside one
// that can have an integer.
func (l *level) joinArms() error {
	l.within = make([]columnTypes, len(l.from.GetColumns()))
	var key []uint32
	for i, c := range l.from.GetColumns() {
		var all columnTypes
		ofReals := false
		for n, arm := range l.in {
			all |= arm.types[i]
			ofReals = ofReals || arm.types[i] == reals || arm.types[i] == reals|blobs
			if n == 0 || l.inStatement() || !ofReals || all&integers == 0 {
				continue
			}
			// The types of every arm decide what to write.
			for _, arm := range l.in[n:] {
				all |= arm.types[i]
			}
			what := "integers and reals"
			if all&(texts|blobs) != 0 {
				what = "values of several types beside reals"
			}
			return &stmt.NotSupportedError{Offset: l.offsetOf(n), What: fmt.Sprintf("%v in result column %v of a compound SELECT in a CTE or a subquery in FROM; %v", what, i+1, all.apart(l.query.Select.OrderBy != nil))}
		}
		c.SetType(all.column())
		l.within[i] = all
		key = append(key, uint32(i))
	}
	l.from.SetPrimaryKey(key)
	arms := l.query.Select.Body.Arms
	l.alike = !arms[len(arms)-1].Union
	return nil
}

// inStatement reports whether the compound is the statement, or stands for arms of it.
func (l *level) inStatement() bool {
	for l.around.compound() {
		l = l.around
	}
	return l.last
}

// offsetOf the operator before the arm n of the compound, which is not the first.
func (l *level) offsetOf(n int) int {
	return l.query.Body.Arms[n-1].Offset
}

// oneTypeOfArms refuses values of several types in a column of a compound that its UNION, the DISTINCT d,
// or its ORDER BY o compares.
func (l *level) oneTypeOfArms(d *distinct, o *Order) error {
	refuse := func(position int, what string, offset int) error {
		if !columnClass(l.from.GetColumns()[position].GetType()).several() {
			return nil
		}
		return &stmt.NotSupportedError{Offset: offset,
			What: fmt.Sprintf("values of several types in result column %v of a compound SELECT with %v; %v", position+1, what, l.within[position].apart(o != nil))}
	}
	if d != nil {
		for i := range l.from.GetColumns() {
			if err := refuse(i, "UNION", d.offset); err != nil {
				return err
			}
		}
	}
	if o != nil {
		of := columnPositions(l.from)
		for _, c := range o.Columns {
			if err := refuse(of[c.Column.Fold()], "ORDER BY", c.Column.Offset); err != nil {
				return err
			}
		}
	}
	return nil
}

// totalCompound refuses the limit l of a compound with so many result columns unless its ORDER BY has the
// position of every one, from 0, in by.
func totalCompound(columns int, by []int, l *Limit) error {
	var missing []string
	for i := range columns {
		if !slices.Contains(by, i) {
			missing = append(missing, fmt.Sprint(i+1))
		}
	}
	switch {
	case missing == nil:
		return nil
	case len(missing) == columns:
		return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a compound SELECT without ORDER BY; add ORDER BY " + strings.Join(missing, ", ")}
	}
	return &stmt.NotSupportedError{Offset: l.Offset, What: "LIMIT on a compound SELECT whose rows can tie in the ORDER BY; order by " + strings.Join(missing, ", ") + " too"}
}

// arms gives the rows of each of its sources after those of the one before it.
type arms []*lazy

func (arms) scanned() *scan { return nil }

func (arms) columns() []Column { return nil }

func (a arms) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		for _, arm := range a {
			for row, err := range arm.rows(ctx) {
				if !yield(row, err) || err != nil {
					return
				}
			}
		}
	}
}
