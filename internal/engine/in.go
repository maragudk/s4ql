package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The subquery of IN and NOT IN. It is a query as a statement has it, of one column, and
// [build.node] builds it as such, in the transaction of the statement, reading forward. Its rows are
// read once, where [build.compute] computes the subqueries of the statement, into a [valueSet], in
// which each row of the statement then looks its value up. The condition is a filter: it serves no
// access, unlike IN of a list.
//
// The query is built when the walk over the statement reaches it, since SQLite resolves its names
// there. The errors that SQLite gives later are kept in the [inSet], and come with those of the same
// kind of the statement: see [inSet.keep].

// inSet is the subquery of IN that is being built, and then its values.
type inSet struct {
	// not is set for NOT IN.
	not bool
	// star is SQLite's error for a * of a table that the subquery does not have, or nil.
	star error
	// rows of the query, and the class and the name in a message of their one column.
	rows  source
	class class
	name  string
	// misuse, long, refused, and failed are the first error of the build, of the code generator, of the
	// lengths, of what s4ql does not support, and of a value that is computed once.
	misuse, long, refused, failed error
	// values once they are read, or nil.
	values *valueSet
	// first reads the values for the first row or group that needs them, or is nil.
	first func() error
	// lateral reads the values for each row where the subquery is correlated, or is nil.
	lateral *lateral
}

// atStart gives the error of a text in the conditions of the subquery in that SQLite computes when the
// statement starts, as [textsAtStart] says of the conditions of a statement, or nil. It is nil for a
// subquery that is neither of IN nor correlated.
func (b build) atStart(in *inner) error {
	if in.set == nil && in.lateral == nil {
		return nil
	}
	var conditions []Condition
	if in.filter != nil {
		conditions = in.filter.Conditions
	}
	for _, c := range leaves(conditions) {
		if callsAlone(c) {
			continue
		}
		values := []Expr{c.Value}
		if testedAtStart(c) {
			values = append(values, c.Tested)
		}
		if len(c.List) <= 2 || slices.ContainsFunc(c.List, perRow) {
			// SQLite computes a longer list of constants when the subquery runs.
			values = append(values, c.List...)
		}
		for _, e := range values {
			a, ok := e.(*Arithmetic)
			if !ok || !hasConcat(a.Expression) || !plain(a.Expression) {
				continue
			}
			bound, err := b.how.kept.bindExpression(in.s.table, b.positions(in.s.table), a.Expression, b.args, b.limit, b.env)
			if errors.Is(err, stmt.ErrNotSupported) {
				// The build of the subquery has given it.
				continue
			}
			if err != nil {
				return err
			}
			if err := evalTexts([]*expr.Bound{bound}); err != nil {
				return err
			}
		}
	}
	return nil
}

// keep the error err of the build of the query for its time, or give it if that is now.
func (s *inSet) keep(err error) error {
	se, _ := errors.AsType[*sqlerr.Error](err)
	_, step := errors.AsType[*stepError](err)
	switch {
	case step, errors.Is(err, expr.ErrEvaluation):
		s.failed = err
	case errors.Is(err, stmt.ErrNotSupported):
		s.refused = err
	case se != nil && se.Code == sqlerr.CodeTooBig:
		s.long = err
	case se != nil && strings.HasPrefix(se.Message, "misuse of aggregate: "):
		s.misuse = err
	default:
		return err
	}
	return nil
}

// firstColumn is the class and the name in a message of the first column of a query.
type firstColumn struct {
	class class
	name  string
}

// typed records the first column of a query of the table t, whose select list is list, or whose columns
// are at the positions.
func (b build) typed(t *s4qlpb.CreateTable, list *resultList, positions []int) {
	if b.first == nil {
		return
	}
	if list != nil {
		it := &list.items[0]
		switch {
		case b.agg != nil:
			b.first.class = it.resultClass
		case it.position >= 0:
			positions = []int{it.position}
		case it.bound != nil:
			b.first.class = expressionClass(it.arithmetic.Expression, it.bound)
		case it.value != nil:
			b.first.class = valueClass(it.value)
		}
		b.first.name = expressionName(b.first.class)
	}
	if positions != nil {
		b.first.class, b.first.name = columnClass(t.GetColumns()[positions[0]].GetType()), columnName(t, positions[0])
	}
}

// findSet finds the tables of the subquery of IN in the transaction of r, the one of FROM and then the
// joined one, and counts its columns.
func (in *inner) findSet(ctx context.Context, r reader) error {
	src, err := build{r: r}.node(ctx, in.table)
	if err != nil {
		return err
	}
	s, p := src.(*scan), in.project
	n := len(s.table.GetColumns())
	if in.table.Inner != nil || in.table.Qualified {
		p, in.set.star = expandStars(p, s.table)
	}
	if err := tooManyResults(p, n); err != nil {
		return err
	}
	in.s, in.width = s, resultWidth(p, n)
	return nil
}

// setNames looks the names of the subquery of IN in up, and builds its query, or that of its [lateral] if a
// name that only the statement around it has makes it correlated.
func (s *subqueries) setNames(ctx context.Context, b build, in *inner) error {
	if err := in.find(ctx, b.r); err != nil {
		return err
	}
	if in.set.star != nil {
		return in.set.star
	}
	of := columnPositions(in.s.table)
	names, ambiguous := s.outside(in, of)
	// missing gives SQLite's error for a name that err says the subquery does not have, and err otherwise.
	missing := func(err error) error {
		se, _ := errors.AsType[*sqlerr.Error](err)
		for _, n := range ambiguous {
			// SQLite looks further out for a name that the subquery does not have.
			if se != nil && se.Message == missingColumn(nil, n).(*sqlerr.Error).Message {
				return missingColumn(columnPositions(s.outer), n)
			}
		}
		return err
	}
	if names != nil {
		return missing(s.correlate(ctx, b, in, of, names))
	}
	return missing(s.buildSet(ctx, b, in))
}

func (s *subqueries) buildSet(ctx context.Context, b build, in *inner) error {
	first := &firstColumn{}
	inside := build{r: b.r, args: b.args, limit: b.limit, env: b.env, how: b.how.inner(in.number), first: first, columns: b.columns}
	inside.env.Set = nil
	rows, err := inside.node(ctx, in.query.Root)
	if err != nil {
		if err := in.set.keep(err); err != nil {
			return err
		}
	}
	in.set.rows, in.set.class = rows, first.class
	in.set.name = fmt.Sprintf("subquery %v, of %v,", in.number, first.name)
	if in.width > 1 && !b.how.bugs.inFirstColumn {
		if in.set.misuse != nil {
			in.set.misuse = &stmt.NotSupportedError{What: "competing errors in a subquery of IN", Offset: in.table.Table.Offset}
		} else {
			in.set.misuse = subSelectColumns(in.width)
		}
	}
	return nil
}

// scopedTable gives the table t with both spellings of each column, as [build.scope] does for a
// statement that names its table, called name, or t itself for a body in FROM without a name.
func scopedTable(name string, t *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	if name == "" || len(t.GetColumns()) == 0 || strings.Contains(t.GetColumns()[0].GetName(), "\x00") {
		return t
	}
	scoped := s4qlpb.CreateTable_builder{Table: new(t.GetTable())}
	for _, c := range t.GetColumns() {
		scoped.Columns = append(scoped.Columns, s4qlpb.Column_builder{Name: new(name + "\x00" + c.GetName()), Type: new(c.GetType())}.Build())
	}
	return scoped.Build()
}

// clause of a query that has a name.
type clause int

const (
	inConditions clause = iota
	// inOn is the ON of a left join.
	inOn
	// inList is the select list, where SQLite takes no alias.
	inList
	inOrder
)

// namesOf the query q: found gets each name of a column in it, with its clause. Those of GROUP BY and
// HAVING count as conditions.
func namesOf(q *Query, found func(n stmt.Name, at clause)) {
	var walk func(e stmt.Expression, at clause)
	walk = func(e stmt.Expression, at clause) {
		if e.Kind == stmt.ExprColumn {
			found(e.Column, at)
		}
		for _, o := range e.Operands {
			walk(o, at)
		}
	}
	expressionsOf(q, walk)
}

// expressionsOf the query q: expression gets each expression in it, and each column that stands alone as one,
// with its clause, as [namesOf] says.
func expressionsOf(q *Query, expression func(e stmt.Expression, at clause)) {
	found := func(n stmt.Name, at clause) { expression(stmt.Expression{Kind: stmt.ExprColumn, Column: n}, at) }
	value := func(e Expr, at clause) {
		if a, ok := e.(*Arithmetic); ok {
			expression(a.Expression, at)
		}
	}
	conditions := func(cs []Condition, at clause) {
		for _, c := range leaves(cs) {
			if c.Column != (stmt.Name{}) {
				found(c.Column, at)
			}
			expression(c.Expression, at)
			value(c.Tested, at)
			value(c.Value, at)
			for _, e := range c.List {
				value(e, at)
			}
		}
	}
	var node func(n Node)
	node = func(n Node) {
		switch n := n.(type) {
		case *Project:
			for _, c := range n.Columns {
				found(c, inList)
			}
			for _, c := range n.Results {
				if c.Column != (stmt.Name{}) {
					found(c.Column, inList)
				}
				value(c.Value, inList)
			}
			node(n.Source)
		case *Limit:
			node(n.Source)
		case *Order:
			for _, c := range n.Columns {
				// The text of a position is no name.
				if c.Column != (stmt.Name{}) && (c.Column.Raw[0] < '0' || c.Column.Raw[0] > '9') {
					found(c.Column, inOrder)
				}
				expression(c.Expression, inOrder)
			}
			node(n.Source)
		case *Aggregate:
			for _, e := range slices.Concat(n.GroupBy, n.Having) {
				expression(e, inConditions)
			}
			node(n.Source)
		case *Filter:
			conditions(n.Conditions, inConditions)
			node(n.Source)
		case *Scan:
			for j := n.Inner; j != nil; j = j.Inner {
				conditions(j.On, inOn)
			}
		}
	}
	node(q.Root)
}

// setsOf the condition e of a HAVING: found gets each [stmt.ExprIn] of a subquery, with whether it is
// inside an OR.
func setsOf(e stmt.Expression, inOr bool, found func(e stmt.Expression, inOr bool)) {
	if e.Kind == stmt.ExprIn && e.Subquery > 0 {
		found(e, inOr)
	}
	for _, o := range e.Operands {
		setsOf(o, inOr || e.Kind == stmt.ExprOr, found)
	}
}

// sets of the HAVING of the list, in the order of the text, or none for a nil list.
func (r *resultList) sets(found func(e stmt.Expression, inOr bool)) {
	if r != nil {
		for _, e := range r.predicates {
			setsOf(e, false, found)
		}
	}
}

// setAt gives the subquery of IN of the number, of the operator op.
func (s *subqueries) setAt(number int, op stmt.Operator) (*inner, error) {
	in, err := s.at(&Subquery{Number: number}, nil)
	if err != nil {
		return nil, err
	}
	if in.set == nil {
		return nil, internalError("IN of the subquery %v, which is not one of IN", number)
	}
	in.set.not = op == stmt.OpNotIn
	return in, nil
}

// setMisuse gives the error of the code generator of the subqueries of IN in the HAVING of the list.
func (s *subqueries) setMisuse(list *resultList) error {
	var misuse error
	list.sets(func(e stmt.Expression, _ bool) {
		switch err := s.list[e.Subquery-1].set.misuse; {
		case err == nil:
		case misuse != nil:
			misuse = &stmt.NotSupportedError{What: "competing subquery errors in HAVING", Offset: e.Span.Start}
		default:
			misuse = err
		}
	})
	return misuse
}

// bindSets gives the evaluator just this select's subqueries. Capturing
// the entire build here would keep its reader, arguments and plans too.
func (b *build) bindSets() {
	b.env.Set = nil
	if b.subs != nil {
		b.env.Set = b.subs.boundSet
	}
}

// boundSet gives the subquery of IN of the number to the evaluator, or refuses it.
func (s *subqueries) boundSet(number int) (expr.Set, error) {
	in, err := s.at(&Subquery{Number: number}, nil)
	if err != nil {
		return nil, err
	}
	if in.set == nil {
		return nil, internalError("IN of the subquery %v, which is not one of IN", number)
	}
	return in.set, in.set.refused
}

// Type of the values, for the evaluator.
func (s *inSet) Type() expr.Type {
	switch s.class {
	case classInteger:
		return expr.TypeInteger
	case classReal:
		return expr.TypeReal
	case classText:
		return expr.TypeText
	case classBlob:
		return expr.TypeBlob
	case classNumbers:
		return expr.TypeNumber
	case classMixed:
		return expr.TypeMixed
	}
	return expr.TypeNull
}

// Arithmetic reports whether every value is NULL of arithmetic, as [expr.Set] says.
func (s *inSet) Arithmetic() bool { return s.class == classNumber }

// Open the values, as [expr.Set] says: read them if they are left for the first group that needs them.
func (s *inSet) Open() error {
	if s.first == nil {
		return nil
	}
	if err := s.first(); err != nil {
		return err
	}
	s.first = nil
	return nil
}

// Find the value v of the evaluator in the values, as [expr.Set] says.
func (s *inSet) Find(v expr.Value) (found, null, empty bool, err error) {
	x, err := scalarOf(v)
	if err != nil {
		return false, false, false, err
	}
	return s.values.find(x)
}

// holds reports whether IN, or NOT IN, of the value x is true.
func (s *inSet) holds(x scalar) (bool, error) {
	found, null, empty, err := s.values.find(x)
	if err != nil || !s.not {
		return found, err
	}
	return empty || !found && !null && x.class != classAny, nil
}

// readSet reads the values of the subquery of IN in, and gives what it read.
func (b build) readSet(ctx context.Context, in *inner) (subqueryRead, error) {
	s := in.set
	if s.failed != nil {
		return subqueryRead{access: "none"}, s.failed
	}
	if s.rows == nil {
		return subqueryRead{}, internalError("the subquery %v of IN without its rows", in.number)
	}
	from := s.rows.scanned()
	read := readOf(from.access)
	none := false
	if in.limit != nil {
		count, err := eval(in.limit.Count, b.args)
		if err != nil {
			return subqueryRead{}, err
		}
		none = count.GetInteger() == 0
	}
	if j := from.join; none {
		read = subqueryRead{access: "none"}
	} else if j != nil {
		read = readOf(j.first().outer.access)
		accesses, indexes, named := []string{read.access}, []string{read.index}, read.index != ""
		for _, l := range j.loops() {
			with := readOf(l.inner.access)
			accesses, indexes, named = append(accesses, with.access), append(indexes, with.index), named || with.index != ""
		}
		if read.access = strings.Join(accesses, "+"); named {
			read.index = strings.Join(indexes, "+")
		}
	}
	if !none {
		read.of = from
	}
	before := b.r.rowsRead()
	s.values, read.set = &valueSet{ctx: ctx, how: b.how, limit: b.limit}, true
	var err error
	readAhead(s.rows, everyRow)
	for row, failed := range s.rows.rows(ctx) {
		if err = failed; err == nil {
			err = s.values.add(row[0])
		}
		if b.how.bugs.inErrorLost && errors.Is(err, expr.ErrEvaluation) {
			err = nil
			break
		}
		if err != nil {
			break
		}
		read.found = true
	}
	read.rows, read.values, read.null = b.r.rowsRead()-before, s.values.count, s.values.null
	if err == nil {
		b.how.bugs.keepSet(b.how.e, in)
	}
	return read, err
}

// valueSet is the distinct values of a subquery of IN, in a [core.ValueSet], which keeps them in Go while
// they are few, and in a temporary database after that, and charges them to the budget of the statement.
// A nil one has no value.
type valueSet struct {
	ctx   context.Context
	how   reading
	limit int
	// held is nil before the first value that is not NULL.
	held *core.ValueSet
	// null reports whether a value is NULL, and filled whether there is any.
	null, filled bool
	// count of the values that are not NULL.
	count int64
	// given counts the values, and places are those of each, for the planted bugs of [bugs.repeated].
	given  int
	places map[scalar][]int
}

// add the value v. SQLite keeps each in a record of its own, which can be longer than its limit where the
// value is not. It checks that only where the memory that it has at hand is too small for the record, so
// s4ql can give the error where SQLite gives none.
func (s *valueSet) add(v *s4qlpb.Value) error {
	s.filled = true
	if v.HasNull() {
		s.null = true
		return nil
	}
	if err := checkInRecordLength(v, s.limit); err != nil {
		return err
	}
	if s.held == nil {
		if err := s.open(); err != nil {
			return err
		}
	}
	if s.how.bugs.inDuplicates || s.how.bugs.inValueOrder {
		x, err := protoScalar(cloneValue(v))
		if err != nil {
			return err
		}
		if s.places == nil {
			s.places = map[scalar][]int{}
		}
		s.given++
		s.places[x] = append(s.places[x], s.given)
	}
	added, err := s.held.Add(s.ctx, 0, v)
	if added {
		s.count++
	}
	return err
}

// open the set, without a value.
func (s *valueSet) open() error {
	e := s.how.e
	if e == nil || e.newValueSet == nil {
		return internalError("missing value set")
	}
	usage, inGo := s.how.usage, e.sortBuffer
	if s.how.bugs.inUncharged {
		// The planted bug charges a budget that is not that of the statement.
		usage = &core.SpoolUsage{}
	}
	if s.how.bugs.inKept {
		// The planted bug never closes the set, so it opens no database.
		inGo = math.MaxInt64
	}
	var err error
	if s.held, err = e.newValueSet(usage, inGo); err != nil {
		return err
	}
	if s.how.sets != nil && !s.how.bugs.inKept {
		*s.how.sets = append(*s.how.sets, s)
	}
	return nil
}

// find x: whether it is one of the values, whether one of them is NULL, and whether there is none.
func (s *valueSet) find(x scalar) (found, null, empty bool, err error) {
	if s == nil {
		return false, false, true, nil
	}
	if s.held != nil && x.class != classAny {
		found, err = s.held.Has(s.ctx, 0, x.proto())
	}
	null, empty = s.null, !s.filled
	if b := s.how.bugs; x.class == classAny {
		found, empty = b.inNullFound && null, empty && !b.inEmptyNull
	} else if b.inNullForgotten {
		null = false
	}
	return found, null, empty, err
}

// closer is what a statement holds open until it ends.
type closer interface {
	close(ctx context.Context) error
}

// close the values, which nothing looks up after that.
func (s *valueSet) close(ctx context.Context) error {
	return s.held.Close(ctx)
}

// proto gives the scalar as a value.
func (x scalar) proto() *s4qlpb.Value {
	switch x.class {
	case classInteger:
		return s4qlpb.Value_builder{Integer: new(x.i)}.Build()
	case classReal:
		return s4qlpb.Value_builder{Real: new(x.f)}.Build()
	case classText:
		return s4qlpb.Value_builder{Text: new(x.s)}.Build()
	case classBlob:
		return s4qlpb.Value_builder{Blob: []byte(x.s)}.Build()
	}
	return null()
}
