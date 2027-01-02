package stmttest

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// orders gives the selects of a sequence an ORDER BY that leaves no two rows tied, by the tables as the statements of the sequence
// leave them, whether SQLite takes these or not. It leaves one in eight as it is, which s4ql refuses where its rows can tie.
type orders struct {
	tables map[string]*JoinTable
	// indexes holds the fold of the name of the table of each index.
	indexes map[string]string
	// given gives the tables, or is nil for those of the statements before.
	given func(n stmt.Name) JoinTable
	// byText is whether the sequence is one of a profile that is [Profile.JudgedByText], whose groups meet no model.
	byText bool
}

func newOrders() *orders {
	return &orders{tables: map[string]*JoinTable{}, indexes: map[string]string{}}
}

func (o *orders) table(n stmt.Name) JoinTable {
	if o.given != nil {
		return o.given(n)
	}
	if t := o.tables[n.Fold()]; t != nil {
		return *t
	}
	if strings.EqualFold(n.Value, SchemaTable) || strings.EqualFold(n.Value, "sqlite_schema") {
		return JoinTable{Columns: SchemaColumns()}
	}
	return JoinTable{}
}

// position of the column of the name in the table, or -1.
func (t *JoinTable) position(n stmt.Name) int {
	return slices.IndexFunc(t.Columns, func(c TableColumn) bool { return asciiFold(c.Name) == n.Fold() })
}

// note what the statement s does to the tables.
func (o *orders) note(s stmt.Statement) {
	switch s := s.(type) {
	case *stmt.CreateTable:
		if o.tables[s.Table.Fold()] != nil {
			return
		}
		t := &JoinTable{}
		for _, c := range s.Columns {
			t.Columns = append(t.Columns, TableColumn{Name: c.Name.Value, Type: c.Type.String(), PrimaryKey: c.PrimaryKey, Nullable: !c.PrimaryKey && !c.NotNull, Place: 1})
		}
		for i, n := range s.PrimaryKey {
			if at := t.position(n); at >= 0 {
				t.Columns[at].Place = i + 1
			}
		}
		for i, u := range s.Unique {
			t.index(fmt.Sprint(" ", i), true, u.Columns)
		}
		o.tables[s.Table.Fold()] = t
	case *stmt.DropTable:
		delete(o.tables, s.Table.Fold())
	case *stmt.CreateIndex:
		if t := o.tables[s.Table.Fold()]; t != nil && o.indexes[s.Index.Fold()] == "" {
			var names []stmt.Name
			for _, c := range s.Columns {
				names = append(names, c.Name)
			}
			t.index(s.Index.Fold(), s.Unique, names)
			o.indexes[s.Index.Fold()] = s.Table.Fold()
		}
	case *stmt.DropIndex:
		if t := o.tables[o.indexes[s.Index.Fold()]]; t != nil {
			t.Indexes = slices.DeleteFunc(t.Indexes, func(ix TableIndex) bool { return ix.Name == s.Index.Fold() })
		}
		delete(o.indexes, s.Index.Fold())
	case *stmt.AddColumn:
		if t := o.tables[s.Table.Fold()]; t != nil && t.position(s.Column.Name) < 0 {
			t.Columns = append(t.Columns, TableColumn{Name: s.Column.Name.Value, Type: s.Column.Type.String(), Nullable: !s.Column.NotNull})
		}
	case *stmt.DropColumn:
		t := o.tables[s.Table.Fold()]
		if t == nil {
			return
		}
		at := t.position(s.Column)
		if at < 0 || t.Columns[at].PrimaryKey || slices.ContainsFunc(t.Indexes, func(ix TableIndex) bool {
			return slices.ContainsFunc(ix.Columns, func(c IndexKeyColumn) bool { return c.Position == at })
		}) {
			return
		}
		t.Columns = slices.Delete(t.Columns, at, at+1)
		for _, ix := range t.Indexes {
			for i := range ix.Columns {
				if ix.Columns[i].Position > at {
					ix.Columns[i].Position--
				}
			}
		}
	case *stmt.RenameColumn:
		if t := o.tables[s.Table.Fold()]; t != nil {
			if at := t.position(s.Column); at >= 0 && (t.position(s.New) < 0 || t.position(s.New) == at) {
				t.Columns[at].Name = s.New.Value
			}
		}
	case *stmt.RenameTable:
		if t := o.tables[s.Table.Fold()]; t != nil && o.tables[s.New.Fold()] == nil {
			delete(o.tables, s.Table.Fold())
			o.tables[s.New.Fold()] = t
			for name, of := range o.indexes {
				if of == s.Table.Fold() {
					o.indexes[name] = s.New.Fold()
				}
			}
		}
	}
}

func (t *JoinTable) index(name string, unique bool, columns []stmt.Name) {
	ix := TableIndex{Name: name, Unique: unique}
	for _, n := range columns {
		at := t.position(n)
		if at < 0 {
			return
		}
		ix.Columns = append(ix.Columns, IndexKeyColumn{Position: at})
	}
	t.Indexes = append(t.Indexes, ix)
}

// call gives c with an order for each select of its text whose rows are open, and notes its statements.
func (o *orders) call(r Rand, c Call) Call {
	parts, _ := stmt.Split(c.Src)
	keep := c.Typed != nil || strings.Contains(c.Form, "LIMIT") || strings.Contains(c.Form, "ORDER BY") || c.Form == "column named twice in GROUP BY"
	src, end := "", 0
	for _, p := range parts {
		o.note(p.Statement)
		s, ok := p.Statement.(*stmt.Select)
		if !ok {
			continue
		}
		args := c.Args
		if c.Statements > 0 {
			args = nil
		}
		if c.Refusal != "" && s.Limited() && (c.Form == "" || strings.HasPrefix(c.Form, "LIMIT ")) {
			if _, ok := InOrder(s, o.table, args); !ok {
				// The profile draws it to tie.
				continue
			}
			// It has fewer rules for that than there are.
			c.Refusal, c.Form = "", ""
		}
		if keep {
			continue
		}
		text := c.Src[p.Span.Start:p.Span.End]
		if closed := o.closed(r, text, s, args, c.Follows == ""); closed != text {
			src += c.Src[end:p.Span.Start] + closed
			end = p.Span.End
		}
	}
	c.Src = src + c.Src[end:]
	return c
}

// InTotalOrder gives src with terms at the end of its ORDER BY that leave no two of its rows tied, if it is one select that SQLite prepares
// and whose rows can tie, and src as it is otherwise, also where no terms are known to do that. The tables are those that a name says.
func InTotalOrder(src string, tables func(n stmt.Name) JoinTable, args []any) string {
	s, err := stmt.Check(src)
	sel, ok := s.(*stmt.Select)
	if err != nil || !ok {
		return src
	}
	return (&orders{given: tables}).closed(lastOf{}, src, sel, args, false)
}

// lastOf is a [Rand] that gives the last number each time.
type lastOf struct{}

func (lastOf) IntN(n int) int { return n - 1 }

func (lastOf) Uint64() uint64 { return math.MaxUint64 }

// closed gives the text of the select s, with spaces and empty statements around it, with an order that leaves its rows no choice, one
// at random where it asks for that, or as it is.
func (o *orders) closed(r Rand, text string, s *stmt.Select, args []any, open bool) string {
	tied := func(s *stmt.Select) bool {
		t, err := Tied(s, o.table, args)
		return err != nil || t
	}
	m := tieModel{tables: o.table, args: args}
	l, err := m.level(s)
	left := 8
	if s.Limited() {
		left = 4
	}
	if err != nil || s.Random || !tied(s) || open && r.IntN(left) == 0 {
		return text
	}
	if s.OrderBy == nil && !s.Compound && r.IntN(32) == 0 {
		return withOrder(text, false, []string{"random()"})
	}
	ordered := len(s.OrderBy) > 0
	try := func(terms []string) (*stmt.Select, bool) {
		of, err := stmt.Check(withOrder(text, ordered, terms))
		sel, ok := of.(*stmt.Select)
		return sel, err == nil && ok && !tied(sel) && !m.ordersSeveral(sel)
	}
	ways := [][]string{o.byGroups(r, text, s, l), o.byKeys(r, s, l)}
	if !o.spoolsUnmodelled(s) {
		ways = append(ways, o.byResults(s, l))
	}
	if r.IntN(6) == 0 {
		slices.Reverse(ways)
	}
	for _, terms := range ways {
		if len(terms) == 0 {
			continue
		}
		for i := len(terms) - 1; i > 0; i-- {
			j := r.IntN(i + 1)
			terms[i], terms[j] = terms[j], terms[i]
		}
		for i := range terms {
			if r.IntN(3) == 0 {
				terms[i] += " desc"
			}
		}
		if _, ok := try(terms); !ok {
			continue
		}
		if r.IntN(2) == 0 && len(terms) <= 64 {
			// As few terms as it takes: what the conditions pin and what they lead to tell the rest.
			for i := len(terms) - 1; i >= 0 && len(terms) > 1; i-- {
				if _, ok := try(slices.Delete(slices.Clone(terms), i, i+1)); ok {
					terms = slices.Delete(terms, i, i+1)
				}
			}
			if open && len(terms) > 1 && r.IntN(8) == 0 {
				// One too few.
				at := r.IntN(len(terms))
				terms = slices.Delete(terms, at, at+1)
			}
		}
		return withOrder(text, ordered, terms)
	}
	switch {
	case !open || ordered || s.Limited() || r.IntN(4) == 0:
	case !s.Compound:
		// Its values of several types have no order in s4ql.
		if of, err := stmt.Check(withOrder(text, false, []string{"random()"})); err == nil && of.(*stmt.Select).Random {
			return withOrder(text, false, []string{"random()"})
		}
	}
	return text
}

// ordersSeveral reports whether the select s, over a compound, orders by a column that can hold values of several types, which s4ql refuses.
func (m tieModel) ordersSeveral(s *stmt.Select) bool {
	if CompoundOf(s) == nil {
		return false
	}
	l, err := m.level(s)
	return err != nil || slices.ContainsFunc(l.terms, func(t tieTerm) bool {
		var kind tieKind
		switch {
		case t.result >= 0:
			kind = l.list[t.result].kind
		case t.at >= 0:
			it := l.item(t.at)
			kind = it.columns[t.at-it.from].kind
		}
		return kind&(kind-1) != 0
	})
}

// byGroups gives the terms of GROUP BY that no term of the ORDER BY of the select s of the text is.
func (o *orders) byGroups(r Rand, text string, s *stmt.Select, l *tieLevel) (terms []string) {
	start := s.Span.Start
	if parts, _ := stmt.Split(text); len(parts) == 1 {
		// The offsets of s are those in the text of the call.
		start -= parts[0].Statement.(*stmt.Select).Span.Start
	}
	for g, e := range s.GroupBy {
		if slices.ContainsFunc(s.OrderBy, func(c stmt.OrderColumn) bool { return c.Group == g+1 }) {
			continue
		}
		term := text[e.Span.Start-start : e.Span.End-start]
		for i, p := range l.list {
			if p.number >= 0 && r.IntN(2) == 0 && (p.at < 0 && l.same(p.value, e) || e.Kind == stmt.ExprColumn && p.at >= 0 && l.same(e, stmt.Expression{Kind: stmt.ExprColumn, Column: l.name(p.at)})) {
				term = fmt.Sprint(i + 1)
			}
		}
		terms = append(terms, term)
	}
	return terms
}

// name of the column at the place, with the name of its item.
func (l *tieLevel) name(at int) stmt.Name {
	it := l.item(at)
	name := it.columns[at-it.from].name
	return stmt.Name{Raw: Quote(name), Value: name, Qualifier: it.name}
}

// byKeys gives a key of each item of the FROM of the select s that no term of its ORDER BY is.
func (o *orders) byKeys(r Rand, s *stmt.Select, l *tieLevel) (terms []string) {
	if s.GroupBy != nil || s.Distinct || s.Compound {
		return nil
	}
	named := map[int]bool{}
	for _, t := range l.terms {
		if t.at >= 0 {
			named[t.at] = true
		}
	}
	for _, it := range l.items {
		keys := it.parts
		if len(it.whole) > 0 && r.IntN(2) == 0 {
			keys = [][]tieKey{it.whole}
		}
		for _, part := range keys {
			if len(part) == 0 {
				return nil
			}
			k := part[0]
			if len(part) > 1 && r.IntN(3) == 0 {
				k = part[1+r.IntN(len(part)-1)]
			}
			for _, at := range k.columns {
				if at += it.from; named[at] {
					continue
				}
				named[at] = true
				n := l.name(at)
				if len(l.items) == 1 && s.Results == nil && r.IntN(2) == 0 {
					terms = append(terms, n.Raw)
					continue
				}
				terms = append(terms, Quote(n.Qualifier)+"."+n.Raw)
			}
		}
	}
	return terms
}

// spoolsUnmodelled reports whether the select s has groups of one table that s4ql would sort by an aggregate, and whose model
// [GroupPlan.Groups] does not hold: with a parameter, or with a division in HAVING or an operator in the argument of an
// aggregate that can fail.
func (o *orders) spoolsUnmodelled(s *stmt.Select) bool {
	if s.GroupBy == nil || s.Body != nil || len(s.Joins) > 0 {
		return false
	}
	var divides, overflows, argument func(e stmt.Expression) bool
	divides = func(e stmt.Expression) bool {
		return e.Kind == stmt.ExprDivide || slices.ContainsFunc(e.Operands, divides)
	}
	// The sequences overflow only with a literal near the end of the integers.
	overflows = func(e stmt.Expression) bool {
		n, ok := e.Value.(stmt.Integer)
		return ok && (n > math.MaxInt64/2 || n < math.MinInt64/2) || slices.ContainsFunc(e.Operands, overflows)
	}
	argument = func(e stmt.Expression) bool {
		if e.Kind == stmt.ExprAggregate {
			return slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return divides(o) || overflows(o) })
		}
		return slices.ContainsFunc(e.Operands, argument)
	}
	if s.Parameters() > 0 || slices.ContainsFunc(s.Having, divides) {
		return true
	}
	// Groups that count distinct values, and those of a select with a set, have models of their own.
	return !o.byText && !CountsDistinct(s) && !HasSet(s) && (slices.ContainsFunc(s.Having, argument) ||
		slices.ContainsFunc(s.Results, func(c stmt.ResultColumn) bool { return argument(c.Value.Expression) }))
}

// byResults gives the numbers of the result columns that no term of the ORDER BY of the select s is.
func (o *orders) byResults(s *stmt.Select, l *tieLevel) (terms []string) {
	for i, r := range l.list {
		if e := r.value; r.at < 0 && (e.Kind == stmt.ExprWindow && e.Window.Function == stmt.WindowCount ||
			s.GroupBy != nil && e.Kind != stmt.ExprAggregate && e.Kind != stmt.ExprWindow && !slices.ContainsFunc(s.GroupBy, func(g stmt.Expression) bool { return l.same(e, g) })) {
			// s4ql orders by no count(*) over (), and orders groups by their terms and by aggregates alone.
			continue
		}
		if !slices.ContainsFunc(l.terms, func(t tieTerm) bool { return t.result == i || !s.Compound && r.at >= 0 && t.at == r.at }) &&
			(s.Compound || r.at < 0 || !slices.ContainsFunc(l.list[:i], func(o tieResult) bool { return o.at == r.at })) {
			term := fmt.Sprint(i + 1)
			named := 0
			for _, o := range l.list {
				if asciiFold(o.name) == asciiFold(r.name) {
					named++
				}
			}
			if name := asciiFold(r.name); r.number < 0 && named == 1 && (!s.Compound || s.Body.Select.Joins == nil) && name != "true" && name != "false" {
				// The models of bodies and of compounds know the names of a *. SQLite takes those two for values, and a name
				// that two tables of the first arm have for that of a later one.
				term = Quote(r.name)
			}
			terms = append(terms, term)
		}
	}
	return terms
}

// withOrder gives the text of a select with the terms after those of its ORDER BY, if it has one, and before its LIMIT.
func withOrder(text string, ordered bool, terms []string) string {
	at, depth := 0, 0
	for _, t := range token.Tokens(text) {
		switch t.Kind {
		case token.Space, token.Comment:
			continue
		case token.LP:
			depth++
		case token.RP:
			depth--
		}
		if at > 0 && (depth == 0 && t.Kind == token.Limit || t.Kind == token.Semi) {
			break
		}
		if t.Kind != token.Semi {
			at = t.Offset + t.Len
		}
	}
	lead := " order by "
	if ordered {
		lead = ", "
	}
	return text[:at] + lead + strings.Join(terms, ", ") + text[at:]
}
