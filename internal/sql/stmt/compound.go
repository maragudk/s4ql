package stmt

import (
	"fmt"
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/token"
)

// A compound select is two or more selects, its arms, with UNION or UNION ALL between them. UNION ALL
// gives the rows of its arms, one arm after the other, and UNION one of every two that are equal among
// all before it. Both read as a select of every column of a [Body] with several arms, which is
// [Select.Compound], and is [Select.Distinct] for UNION:
//
//	select a from t union all select b from u order by a
//	select          * from (t's a, then u's b) order by a
//	select a from t union     select b from u
//	select distinct * from (t's a, then u's b)
//
// SQLite reads the operators from the left, so the last UNION drops the duplicates of every arm before
// it, and the arms after it, each after a UNION ALL, add their rows to that.

// Arm of a compound select after its first.
type Arm struct {
	// Union reports whether the operator before the arm is UNION, and otherwise it is UNION ALL. Offset
	// is that of the operator.
	Union  bool
	Offset int
	Select *Select
}

// Operator before the arm, as SQLite writes it.
func (a Arm) Operator() string {
	if a.Union {
		return "UNION"
	}
	return "UNION ALL"
}

// coreAt gives the i-th core of the select sel, from 0.
func coreAt(sel *ast.Select, i int) ast.SelectCore {
	if i == 0 {
		return sel.First
	}
	return sel.Compounds[i-1].Core
}

// maxArms of a compound is SQLite's SQLITE_MAX_COMPOUND_SELECT.
const maxArms = 500

// compoundError is the error that SQLite gives while it parses the compounds of the statement sel, and the
// offset at which it has read the select of it, or nil: for an ORDER BY or a LIMIT before an operator, and
// for more than 500 arms.
func compoundError(sel ast.Node) (*sqlerr.Error, int) {
	var first *sqlerr.Error
	at := 0
	ast.Walk(sel, func(n ast.Node) bool {
		s, ok := n.(*ast.Select)
		if !ok || len(s.Compounds) == 0 || first != nil && s.Bounds().End >= at {
			return true
		}
		message := ""
		_, values := s.Compounds[len(s.Compounds)-1].Core.(*ast.Values)
		if !values && len(s.Compounds)+1 > maxArms {
			message = "too many terms in compound SELECT"
		}
		for i := len(s.Compounds) - 1; i >= 0; i-- {
			core, ok := coreAt(s, i).(*ast.SimpleSelect)
			if !ok || core.OrderBy == nil && core.Limit == nil {
				continue
			}
			clause := "ORDER BY"
			if core.OrderBy == nil {
				clause = "LIMIT"
			}
			if values || len(s.Compounds)-i+1 <= maxArms {
				// SQLite counts the arms from the last until it finds one.
				message = fmt.Sprintf("%v clause should come after %v not before", clause, operatorName(s.Compounds[i]))
			}
			break
		}
		if message != "" {
			first, at = withError(message), s.Bounds().End
		}
		return true
	})
	return first, at
}

// failsBefore reports whether SQLite can give another error while it parses the statement sel, for a part that starts
// before the offset at. It knows the parts for which SQLite gives none there, and takes every other for one that can
// fail: a row of values, whose length IN and SET check, several rows of VALUES, which SQLite compiles as it reads
// them, a window with a frame or on another, DISTINCT in a window function, a join of no known type, and long lists
// and deep trees among them, whose limits in SQLite count its own nodes.
func failsBefore(sel ast.Node, at int) bool {
	parameters := 0
	var fails func(n ast.Node, depth int) bool
	fails = func(n ast.Node, depth int) bool {
		if n.Bounds().Start >= at {
			return false
		}
		sound := true
		switch n := n.(type) {
		case *ast.SelectCmd, *ast.With, *ast.CTE, *ast.ColumnNames, *ast.Select, *ast.Compound, *ast.ResultColumn,
			*ast.TargetTable, *ast.IDList, *ast.TableSource, *ast.SubquerySource, *ast.IndexedBy, *ast.JoinOn, *ast.JoinUsing, *ast.FromItem,
			*ast.Where, *ast.GroupBy, *ast.Having, *ast.OrderBy, *ast.Limit, *ast.Upsert, *ast.Returning, *ast.ValuesRow,
			*ast.Literal, *ast.ColumnRef, *ast.Paren, *ast.Subquery, *ast.Exists, *ast.Unary, *ast.Binary, *ast.Is, *ast.NullTest, *ast.Like,
			*ast.Between, *ast.InList, *ast.InSelect, *ast.Collate, *ast.Cast, *ast.TypeName, *ast.Case, *ast.When, *ast.Over:
		case *ast.SimpleSelect:
			sound = n.Window == nil
		case *ast.Insert:
			// SQLite's parser holds every ON CONFLICT on its stack until the last.
			sound = len(n.Upserts) <= 10
		case *ast.Variable:
			// SQLite takes 32,766 parameters.
			parameters++
			sound = parameters <= 32766
		case *ast.ColumnName:
			sound = !n.Collate.Present() && !n.Order.Present()
		case *ast.OrderingTerm:
			sound = !n.Nulls.Present()
		case *ast.Assignment:
			sound = n.Columns == nil
		case *ast.Values:
			sound = len(n.Rows) == 1
		case *ast.From:
			// SQLite takes 200 items, and those of a list in parentheses can count.
			sound = n.Items[0].Constraint == nil && itemsIn(n.Items) <= 200
		case *ast.NestedFrom:
			sound = n.Items[0].Constraint == nil
		case *ast.JoinOp:
			sided := hasWord(n, "left") || hasWord(n, "right") || hasWord(n, "full")
			inner := hasWord(n, "inner") || hasWord(n, "cross")
			unknown := slices.ContainsFunc(n.Words, func(w ast.Token) bool {
				return !slices.Contains([]string{"natural", "left", "right", "full", "outer", "inner", "cross"}, asciiLower(w.Text))
			})
			sound = !unknown && (!inner || !sided) && (sided || !hasWord(n, "outer"))
		case *ast.FuncCall:
			sound = len(n.Args) <= 100 && n.OrderBy == nil && n.Filter == nil && (n.Over == nil || !n.Distinct.Present())
		case *ast.Window:
			sound = !n.Base.Present() && n.Frame == nil
		default:
			sound = false
		}
		children := ast.Children(n)
		// SQLite takes expressions of a depth of 1,000, of which NOT IN of one value is up to three, and lists of 2,000.
		_, arms := n.(*ast.Select)
		if !sound || depth > 200 || !arms && len(children) > 200 {
			return true
		}
		return slices.ContainsFunc(children, func(c ast.Node) bool { return fails(c, depth+1) })
	}
	return fails(sel, 0)
}

// itemsIn is the number of the items of a FROM, those of lists in parentheses among them.
func itemsIn(items []*ast.FromItem) int {
	n := len(items)
	for _, item := range items {
		if nested, ok := item.Source.(*ast.NestedFrom); ok {
			n += itemsIn(nested.Items)
		}
	}
	return n
}

func operatorName(c *ast.Compound) string {
	switch {
	case c.All.Present():
		return "UNION ALL"
	case c.Op.Kind == token.Intersect:
		return "INTERSECT"
	case c.Op.Kind == token.Except:
		return "EXCEPT"
	}
	return "UNION"
}

// valuesInCompound is the name of the refusal of VALUES as one of the selects of a compound.
const valuesInCompound = "VALUES in a compound SELECT; write SELECT with the values of one row, without FROM, once for each row, with the same operator before each"

// compound sel: selects as [recognizer.selectOf] reads one that is a statement, with UNION or UNION ALL
// between them, and an ORDER BY and a LIMIT of them all, whose terms are names or positions.
func (r *recognizer) compound(sel *ast.Select) *Select {
	r.accept(sel)
	// SQLite fails for these two, and [recognizer.failedCompound] and
	// [recognizer.failedInsert] do not give its error for every statement.
	if len(sel.Compounds) >= maxArms {
		r.reject("compound SELECT of more than 500 SELECTs; write parts of it in subqueries in FROM with the same operator between all, as in SELECT * FROM (SELECT ... UNION SELECT ...) UNION SELECT * FROM (SELECT ... UNION SELECT ...)")
	}
	for i := range sel.Compounds {
		if core, ok := coreAt(sel, i).(*ast.SimpleSelect); ok && (core.OrderBy != nil || core.Limit != nil) {
			r.reject("ORDER BY or LIMIT before the last SELECT of a compound; leave out an ORDER BY without LIMIT, and write a SELECT with LIMIT in a subquery in FROM, as in SELECT * FROM (SELECT ... ORDER BY k LIMIT 1) UNION ALL SELECT ...")
		}
	}
	around := r.reading
	var arms []Arm
	last := sel.Compounds[len(sel.Compounds)-1].Core
	for i := range len(sel.Compounds) + 1 {
		var arm Arm
		if i > 0 {
			c := sel.Compounds[i-1]
			if c.Op.Kind != token.Union && r.isNext(c.Op) {
				r.reject(setRefusal(c))
			}
			r.accept(c)
			arm.Offset = r.take(c.Op).Offset
			if arm.Union = !c.All.Present(); !arm.Union {
				r.take(c.All)
			}
		}
		core, ok := coreAt(sel, i).(*ast.SimpleSelect)
		if !ok {
			r.reject(valuesInCompound)
		}
		end := around.bodyEnd
		if i < len(sel.Compounds) {
			end = sel.Compounds[i].Op
		} else {
			// Its ORDER BY and its LIMIT are those of the compound.
			r.accept(core)
			alone := *core
			alone.OrderBy, alone.Limit = nil, nil
			switch core = &alone; {
			case last.(*ast.SimpleSelect).OrderBy != nil:
				end = last.(*ast.SimpleSelect).OrderBy.Order
			case last.(*ast.SimpleSelect).Limit != nil:
				end = last.(*ast.SimpleSelect).Limit.Limit
			}
		}
		r.reading = reading{bodyEnd: end, arm: true}
		arm.Select, _ = r.selectOf(&ast.Select{First: core})
		r.reading = around
		arms = append(arms, arm)
	}

	of := func(arms []Arm) *Select {
		return &Select{
			Compound: true,
			Body:     &Body{Select: arms[0].Select, Arms: arms[1:]},
			Span:     Span{Start: arms[0].Select.Span.Start, End: arms[len(arms)-1].Select.Span.End},
		}
	}
	s := of(arms)
	for i := len(arms) - 1; i > 0; i-- {
		if !arms[i].Union {
			continue
		}
		if s = of(arms[: i+1 : i+1]); i < len(arms)-1 {
			s.Distinct, s.DistinctAt = true, arms[i].Offset
			s = of(append([]Arm{{Select: s}}, arms[i+1:]...))
			break
		}
		s.Distinct, s.DistinctAt = true, arms[i].Offset
		break
	}
	if core := last.(*ast.SimpleSelect); core.OrderBy != nil {
		if around.bodyEnd.Present() && !around.inBody && core.Limit == nil && r.isNext(core.OrderBy.Order) {
			r.reject("ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY")
		}
		r.checkSchemaOrder(sel, core.OrderBy)
		r.qualified = true
		s.OrderBy, _ = r.orderBy(core.OrderBy, s, false, "write the position that it has in the first SELECT with it in its list, as in ORDER BY 2, or, where no SELECT has it, read the compound in a subquery in FROM, and give it an alias in the list of the SELECT around that to order by")
	}
	if core := last.(*ast.SimpleSelect); core.Limit != nil {
		s.Limit = r.limit(core.Limit)
	}
	r.reading = around
	s.Span.End = r.tokens[r.next-1].End()
	return s
}

// setRefusal of the compound c, INTERSECT or EXCEPT, with what to write instead. UNION over a number for
// each select drops the duplicates of each alone, and GROUP BY takes NULL for equal to NULL as the operator
// does, so the first rewrite gives the same rows. IN does not, and it converts a value for a column of another type.
// In a compound of more than two selects, the operator takes the rows of every select before it.
func setRefusal(c *ast.Compound) string {
	name, having, in := "INTERSECT", "count(*) = 2", "IN"
	if c.Op.Kind == token.Except {
		name, having, in = "EXCEPT", "max(select_no) = 1", "NOT IN"
	}
	return fmt.Sprintf("%v; write SELECT a FROM (SELECT a, 1 AS select_no FROM ... UNION SELECT a, 2 FROM ...) GROUP BY a HAVING %v, with the name of each result column in place of a, or, for one column of one type without NULL, SELECT DISTINCT a FROM ... WHERE a %v (SELECT a FROM ...); where several SELECTs stand before the %[1]v, the first of the two is all of them, in a subquery in FROM", name, having, in)
}

// existsTakes reports whether an EXISTS can have the select core: one that reads one table by its name alone, without
// GROUP BY, an aggregate, a subquery, an alias, or a column with its table.
func (r *recognizer) existsTakes(core *ast.SimpleSelect) bool {
	if core.From == nil || len(core.From.Items) > 1 || core.GroupBy != nil || core.Having != nil || aggregatesIn(core) {
		return false
	}
	table, ok := core.From.Items[0].Source.(*ast.TableSource)
	if !ok || core.From.Items[0].Alias.Present() || core.From.Items[0].Indexed != nil || table.Name.Schema.Present() {
		return false
	}
	if c, _ := r.scope.find(table.Name); c != nil {
		return false
	}
	alone := true
	ast.Walk(core, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Select:
			alone = false
		case *ast.ColumnRef:
			alone = alone && !n.Table.Present()
		case *ast.ResultColumn:
			alone = alone && !n.Table.Present() && !n.Alias.Present()
		}
		return alone
	})
	return alone
}

// rejectCompound refuses the operator of the compound sel, a scalar subquery, or one of EXISTS.
func (r *recognizer) rejectCompound(sel *ast.Select, exists bool) {
	if len(sel.Compounds) == 0 || !r.isNext(sel.Compounds[0].Op) {
		return
	}
	union := exists
	for i := range len(sel.Compounds) + 1 {
		core, ok := coreAt(sel, i).(*ast.SimpleSelect)
		union = union && (i == 0 || sel.Compounds[i-1].Op.Kind == token.Union) && ok && core.Limit == nil && r.existsTakes(core)
	}
	switch {
	case union && r.inResult:
		r.reject("compound SELECT in EXISTS; write one EXISTS for each SELECT, each a result column of its own, and join them by OR in the application" + forEachRow)
	case union:
		r.reject("compound SELECT in EXISTS; write one EXISTS for each SELECT, joined by OR in parentheses" + forEachRow)
	case exists:
		r.reject("compound SELECT in EXISTS; run it in a statement of its own first, and decide in the application by whether it gives a row" + forEachRow)
	}
	r.reject("compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row" + forEachRow)
}

// failedCompound gives the statement sel with the error of [compoundError] and with nothing else of its text but the
// numbers of its parameters, or nil without that error, or where [failsBefore] says that another can come
// first. The error of two common table expressions of one name that SQLite reads before stands in its place.
func (r *recognizer) failedCompound(sel *ast.Select) *Select {
	err, at := compoundError(sel)
	if err == nil {
		return nil
	}
	if d, end := duplicateNameAt(sel); d != nil && end < at {
		err, at = d, end
	}
	if r.tokens[0].Offset != sel.Bounds().Start || failsBefore(sel, at) {
		return nil
	}
	span := Span{Start: sel.Bounds().Start, End: sel.Bounds().End}
	s := &Select{Results: []ResultColumn{{Value: Term{Value: Integer(1), Span: span}}}, Span: span, withError: err}
	end := 0
	for _, t := range r.tokens {
		if t.Offset >= span.End {
			break
		}
		end++
		if t.Kind == token.Variable {
			r.next = end - 1
			s.Unread = append(s.Unread, r.number(t.Text))
		}
	}
	r.next = end
	return s
}

// bodiesDeep is the number of the bodies that the select reads each through the one before it, at most, where a
// compound counts none of its own.
func (s *Select) bodiesDeep() int {
	deep := 0
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		deep = max(deep, b.Select.bodiesDeep()+1)
		for _, a := range b.Arms {
			deep = max(deep, a.Select.bodiesDeep()+1)
		}
	}
	if s.Compound {
		return deep - 1
	}
	return deep
}
