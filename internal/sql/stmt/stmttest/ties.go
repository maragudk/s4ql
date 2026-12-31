package stmttest

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The two refusals of a select whose rows have no order of their own.
const (
	OpenUnordered = "SELECT of more than one row without ORDER BY"
	OpenTied      = "SELECT with an ORDER BY that can tie"
)

// keysDecide reports whether the ORDER BY of the select s of one table leaves no two rows tied by the keys of the table alone, whatever
// the conditions pin and the columns show.
func keysDecide(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (bool, error) {
	m := tieModel{tables: tables, args: args, keys: true}
	l, err := m.level(s)
	if err != nil {
		return false, err
	}
	tied, err := m.tied(l)
	return !tied, err
}

// OpenRefusal gives s4ql's refusal of the select s, a statement that SQLite prepares, for rows that can come in more than one
// order, with its offset, or "" where [Tied] finds that they cannot.
func OpenRefusal(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (string, error) {
	tied, err := Tied(s, tables, args)
	if err != nil || !tied {
		return "", err
	}
	return openText(s), nil
}

// openText is the refusal of the select s for the order of its rows, with its offset.
func openText(s *stmt.Select) string {
	if s.OrderBy == nil {
		return fmt.Sprintf("%v (at offset %v)", OpenUnordered, s.Span.Start)
	}
	at := s.OrderBy[0].Name.Offset
	if e := s.OrderBy[0].Expression; e.Present() {
		at = e.Span.Start
	}
	return fmt.Sprintf("%v (at offset %v)", OpenTied, at)
}

// ReadsNested reports whether the select s reads a common table expression or a subquery in FROM that reads another.
func ReadsNested(s *stmt.Select) bool {
	return slices.ContainsFunc(s.Bodies(), func(b *stmt.Body) bool {
		if b == nil {
			return false
		}
		of := []*stmt.Select{b.Select}
		for _, a := range b.Arms {
			of = append(of, a.Select)
		}
		return slices.ContainsFunc(of, func(q *stmt.Select) bool {
			return slices.ContainsFunc(q.Bodies(), func(in *stmt.Body) bool { return in != nil })
		})
	})
}

// Tied reports whether two rows that the select s gives can be equal in every term of its ORDER BY and still differ, by its text and
// the tables that it reads alone. It is a model of the rule of the engine, and has it in another way: as dependencies between
// columns, which a list of rules adds to until no rule adds more. An error is a statement that it does not hold.
//
// Two rows of a select are taken, which are equal in every term. A column is known where these must have one value in it.
func Tied(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (bool, error) {
	if s.Random {
		return true, nil
	}
	m := tieModel{tables: tables, args: args}
	l, err := m.level(s)
	if err != nil {
		return false, err
	}
	return m.tied(l)
}

// TiedBySigns reports whether two rows that the select s gives can tie as [Tied] says, but only as 0.0 and -0.0 are two values.
func TiedBySigns(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (bool, error) {
	if tied, err := Tied(s, tables, args); err != nil || !tied || s.Random {
		return false, err
	}
	m := tieModel{tables: tables, args: args, signless: true}
	l, err := m.level(s)
	if err != nil {
		return false, err
	}
	tied, err := m.tied(l)
	return !tied, err
}

// InOrder reports whether the rows of the select s come in one order, which a LIMIT needs, by the test of [Tied], and gives the
// unique indexes, joined by commas, without which they would not.
func InOrder(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (needs string, ok bool) {
	return inOrderUnder(s, nil, tables, args)
}

// inOrderUnder is [InOrder] of the subquery s of outer, whose columns have one value for a run of s, or of a statement for nil.
func inOrderUnder(s, outer *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (needs string, ok bool) {
	plain := *s
	plain.Random = false
	m := tieModel{tables: tables, args: args, outer: outer}
	if l, err := m.level(&plain); err != nil {
		return "", false
	} else if tied, err := m.tied(l); err != nil || tied {
		return "", false
	}
	for _, index := range indexesUnder(s, tables) {
		m.index = index
		if l, err := m.level(&plain); err == nil {
			if tied, err := m.tied(l); err == nil && tied {
				needs = addNeed(needs, index)
			}
		}
	}
	return needs, true
}

// TiedLimitRefusals gives each message with which s4ql refuses the select s since the rows of a compound or of a join with a LIMIT that s
// is, or reads in a body, can come in more than one order.
func TiedLimitRefusals(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (refusals []string) {
	if s.Limited() && (s.Compound || s.Joins != nil && !s.Distinct && s.GroupBy == nil) {
		if _, ok := InOrder(s, tables, args); !ok {
			what := refusedLimit
			if s.Compound {
				what = "LIMIT on a compound SELECT whose rows can tie in the ORDER BY"
				if s.OrderBy == nil {
					what = "LIMIT on a compound SELECT without ORDER BY"
				}
			}
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, s.Limit.Span.Start))
		}
	}
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		refusals = append(refusals, TiedLimitRefusals(b.Select, tables, args)...)
		for _, a := range b.Arms {
			refusals = append(refusals, TiedLimitRefusals(a.Select, tables, args)...)
		}
	}
	return refusals
}

// indexesUnder gives the unique indexes of the tables that the select s and its bodies read.
func indexesUnder(s *stmt.Select, tables func(n stmt.Name) JoinTable) (names []string) {
	add := func(table stmt.Name, body *stmt.Body) {
		if body != nil {
			names = append(names, indexesUnder(body.Select, tables)...)
			for _, a := range body.Arms {
				names = append(names, indexesUnder(a.Select, tables)...)
			}
			return
		}
		for _, u := range tables(table).uniqueSets() {
			names = append(names, u.Index)
		}
	}
	if s.HasTable() {
		add(s.Table, s.Body)
	}
	for _, j := range s.Joins {
		add(j.Table, j.Body)
	}
	return names
}

// tablesOf gives the tables of the select q by their names, and those that its subqueries read.
func tablesOf(q *stmt.Select, tables []JoinTable) func(n stmt.Name) JoinTable {
	return func(n stmt.Name) JoinTable {
		if n.Fold() == q.Table.Fold() {
			return tables[0]
		}
		for i, j := range q.Joins {
			if n.Fold() == j.Table.Fold() {
				return tables[i+1]
			}
		}
		if len(tables) > 0 && tables[0].Others != nil {
			return tables[0].Others(n)
		}
		return JoinTable{}
	}
}

// OrderNeeds gives the unique indexes that s4ql names in the event of the select s, joined by commas, but for those that a
// row_number of s itself needs: those of the order of its rows, of its bodies that have a LIMIT, and of its subqueries.
func OrderNeeds(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) string {
	needs := ""
	if !s.Random {
		needs, _ = InOrder(s, tables, args)
	}
	return addNeeds(needs, SubqueryNeeds(s, tables))
}

// NumberedZeros gives each message with which s4ql refuses the select s since a row_number of it, or of a body in it, numbers two rows of a
// UNION ALL that are equal in all that a window can name, and shows a column in which one of them can have 0.0 where the other has -0.0.
func NumberedZeros(s *stmt.Select, tables func(n stmt.Name) JoinTable, args []any) (refusals []string, err error) {
	m := tieModel{tables: tables, args: args}
	var read func(s *stmt.Select) error
	read = func(s *stmt.Select) error {
		for _, b := range s.Bodies() {
			if b == nil {
				continue
			}
			for _, in := range append([]*stmt.Select{b.Select}, armsOf(b)...) {
				if err := read(in); err != nil {
					return err
				}
			}
		}
		if !slices.ContainsFunc(s.Results, numbers) {
			return nil
		}
		l, err := m.level(s)
		if err != nil {
			return err
		}
		if shows, err := m.showsTwice(l); err != nil || !shows {
			return err
		}
		what := "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"
		if s.Joins != nil {
			what = "row_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"
		}
		for _, r := range s.Results {
			if numbers(r) {
				refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, r.Value.Expression.Span.Start))
			}
		}
		return nil
	}
	err = read(s)
	return refusals, err
}

// numbers reports whether the result column is a row_number.
func numbers(r stmt.ResultColumn) bool {
	return r.Value.Expression.Kind == stmt.ExprWindow && r.Value.Expression.Window.Function == stmt.WindowRowNumber
}

// showsTwice reports whether a result column of the level can be 0.0 in one and -0.0 in the other of two rows that a UNION ALL gives twice.
func (m tieModel) showsTwice(l *tieLevel) (bool, error) {
	splits := func(at int) bool { return l.item(at).twice && l.column(at).kind&tieMinus != 0 }
	for _, r := range l.list {
		if r.fixed || r.kind&tieMinus == 0 {
			continue
		}
		places := []int{r.at}
		var err error
		switch {
		case r.at >= 0:
		case r.value.Kind == stmt.ExprSubquery:
			places = nil
			for _, n := range outsideNames(l.s.Subqueries[r.value.Subquery-1], func(name string) (string, []TableColumn) {
				return name, m.tables(stmt.Name{Raw: name, Value: name}).Columns
			}) {
				if at, err := l.place(n); err == nil {
					places = append(places, at)
				}
			}
		default:
			if places, err = l.places(r.value); err != nil {
				return false, err
			}
		}
		if slices.ContainsFunc(places, splits) {
			return true, nil
		}
	}
	return false, nil
}

type tieModel struct {
	tables func(n stmt.Name) JoinTable
	args   []any
	// index is one that the model leaves out, or "".
	index string
	// outer is the select around the one that the model judges, whose columns that one can name, or nil.
	outer *stmt.Select
	// around is the level around the one that the model judges, whose columns that one can name, or nil.
	around *tieLevel
	// keys is whether only the terms and the keys of the tables tell two rows apart, and no condition, nor what a column shows.
	keys bool
	// signless is whether 0.0 and -0.0 are one value.
	signless bool
}

// tieKind is what the values of a column can be, a set.
type tieKind int

const (
	tieInteger tieKind = 1 << iota
	tieReal
	tieText
	tieBlob
	// tieMinus is a real that can be -0.0, which is equal to 0.0.
	tieMinus
)

// tieKey is a set of columns: two rows that are equal in them, NULL being equal to NULL, are one row. If nulls is not nil, this
// holds only where these of them are not NULL.
type tieKey struct {
	columns, nulls []int
}

type tieColumn struct {
	name string
	kind tieKind
}

// tieRows are the rows of a table, a body, or a select.
type tieRows struct {
	columns []tieColumn
	// parts are the rows that each row is made of, one of each part, each with the keys that tell which. whole are keys of the
	// rows, whatever the parts.
	parts [][]tieKey
	whole []tieKey
	// one is whether there is one row at the most, and twice whether two rows can be equal in every column, or differ in the sign
	// of a zero alone.
	one, twice bool
}

// tieItem is an item of a FROM, whose columns start at the place from.
type tieItem struct {
	tieRows
	name string
	from int
	left bool
	// on are the conditions of the ON of a left join.
	on []stmt.Condition
	// around is whether it is an item of the select around, which gives one row.
	around bool
}

// tieLevel is a select with what it reads.
type tieLevel struct {
	s     *stmt.Select
	items []*tieItem
	width int
	// where are the conditions that every row passes.
	where []stmt.Condition
	list  []tieResult
	terms []tieTerm
	// redrawn is whether two of its rows can be equal in every column of what it reads and have other random values.
	redrawn bool
}

// callsRandom reports whether a call of randomblob is in v, a part of a select, beside its bodies and its subqueries.
func callsRandom(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Struct:
		if e, ok := reflect.TypeAssert[stmt.Expression](v); ok {
			return e.Random()
		}
		for i := range v.NumField() {
			switch v.Type().Field(i).Name {
			case "Body", "Subqueries", "Arms":
				continue
			}
			if v.Type().Field(i).IsExported() && callsRandom(v.Field(i)) {
				return true
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			if callsRandom(v.Index(i)) {
				return true
			}
		}
	}
	return false
}

// redraws reports whether two equal rows of the items of the select s can have other random values: those of its expressions, or of a
// subquery that runs for each row.
func (m tieModel) redraws(s *stmt.Select, items []*tieItem) bool {
	if !slices.ContainsFunc(items, func(it *tieItem) bool { return it.twice }) {
		return false
	}
	return callsRandom(reflect.ValueOf(*s)) || slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool {
		return outside(&q, m.tables) && callsRandom(reflect.ValueOf(q))
	})
}

// tieTerm is a term of the ORDER BY: the result column at a place of the list, the column at one of the FROM, or a term of GROUP BY, from 0, each
// -1 where it is none.
type tieTerm struct {
	result, at, group int
}

// tieResult is a result column: the column at a place of the FROM, or an expression with -1.
type tieResult struct {
	name  string
	at    int
	value stmt.Expression
	// fixed is whether it is a literal or an argument.
	fixed bool
	kind  tieKind
	// number is that of the result column in the select list, from 0, or -1 for one of a *.
	number int
}

func (m tieModel) level(s *stmt.Select) (*tieLevel, error) {
	l, outside := &tieLevel{}, m.around
	m.around = nil
	add := func(table, alias stmt.Name, body *stmt.Body, left bool, on []stmt.Condition) error {
		name := alias
		if name.Raw == "" {
			name = table
		}
		it := &tieItem{name: asciiFold(name.Value), from: l.width, left: left, on: on}
		if body != nil {
			rows, err := m.body(body)
			if err != nil {
				return err
			}
			it.tieRows = rows
		} else {
			t := m.tables(table)
			if t.Columns == nil {
				return fmt.Errorf("no table %v", table.Value)
			}
			it.tieRows = m.table(t)
		}
		l.items, l.width = append(l.items, it), l.width+len(it.columns)
		return nil
	}
	if s.HasTable() {
		if err := add(s.Table, s.Alias, s.Body, false, nil); err != nil {
			return nil, err
		}
	}
	l.where = slices.Clone(s.Where)
	for _, j := range s.Joins {
		if err := add(j.Table, j.Alias, j.Body, j.Left, j.On); err != nil {
			return nil, err
		}
		if !j.Left {
			l.where = append(l.where, j.On...)
		}
	}
	if o := m.outer; o != nil {
		m.outer = nil
		around, err := m.level(o)
		if err != nil {
			return nil, err
		}
		outside = around
	}
	if outside != nil {
		for _, it := range outside.items {
			it := *it
			it.from, it.around, it.one, it.twice, it.left = l.width, true, true, false, false
			l.items, l.width = append(l.items, &it), l.width+len(it.columns)
		}
	}
	var columns [][]TableColumn
	for _, it := range l.items {
		if it.around {
			continue
		}
		var of []TableColumn
		for _, c := range it.columns {
			of = append(of, TableColumn{Name: c.name})
		}
		columns = append(columns, of)
	}
	l.s = Named(s, columns...)
	if err := m.results(l); err != nil {
		return nil, err
	}
	for i := range s.OrderBy {
		t, err := m.term(l, s.OrderBy[i], l.s.OrderBy[i])
		if err != nil {
			return nil, err
		}
		l.terms = append(l.terms, t)
	}
	return l, nil
}

// term resolves the term o of the ORDER BY of the level, which [Named] gives as named.
func (m tieModel) term(l *tieLevel, o, named stmt.OrderColumn) (tieTerm, error) {
	t := tieTerm{result: -1, at: -1, group: named.Group - 1}
	switch {
	case o.Position > 0:
		if t.result = o.Position - 1; t.result >= len(l.list) {
			return t, errors.New("a position of ORDER BY that no result column has")
		}
	case l.s.Compound:
		for _, s := range textArms(l.s) {
			arm, err := m.level(s)
			if err != nil {
				return t, err
			}
			if t.result = arm.result(o.Name); t.result >= 0 {
				return t, nil
			}
		}
		return t, fmt.Errorf("no column %v in an arm", o.Name.Raw)
	case named.Result > 0:
		if t.result = slices.IndexFunc(l.list, func(r tieResult) bool { return r.number == named.Result-1 }); t.result < 0 {
			return t, errors.New("a term of ORDER BY that is no result column")
		}
	case !o.Expression.Present():
		at, err := l.place(named.Name)
		t.at = at
		return t, err
	}
	if t.result >= 0 {
		t.at = l.list[t.result].at
	}
	return t, nil
}

// constant reports whether the term e of GROUP BY is the alias of a value that is the same for every row, which s4ql refuses for that.
func (l *tieLevel) constant(e stmt.Expression) bool {
	if e.Kind != stmt.ExprColumn {
		return false
	}
	_, err := l.place(e.Column)
	return err != nil && slices.ContainsFunc(l.s.Results, func(r stmt.ResultColumn) bool {
		return r.Alias.Raw != "" && r.Alias.Fold() == e.Column.Fold() && !resultValue(r).HasColumn()
	})
}

// result gives the place in the list of the result column that the name in the ORDER BY of a compound is, or -1: the first that has it as an alias
// or from a *, or else the first that is the column.
func (l *tieLevel) result(n stmt.Name) int {
	if n.Qualifier == "" {
		if i := slices.IndexFunc(l.list, func(r tieResult) bool {
			return asciiFold(r.name) == asciiFold(n.Value) && (r.number < 0 || l.s.Results != nil && l.s.Results[r.number].Alias.Raw != "")
		}); i >= 0 {
			return i
		}
	}
	at, err := l.place(n)
	if err != nil {
		return -1
	}
	return slices.IndexFunc(l.list, func(r tieResult) bool { return r.at == at })
}

func (m tieModel) table(t JoinTable) tieRows {
	var rows tieRows
	for i, c := range t.Columns {
		kind := map[string]tieKind{"int": tieInteger, "integer": tieInteger, "real": tieReal | tieMinus, "text": tieText, "blob": tieBlob}[asciiFold(c.Type)]
		if slices.Contains(t.Signed, i) {
			kind = tieReal | tieMinus
		}
		rows.columns = append(rows.columns, tieColumn{name: c.Name, kind: kind})
	}
	keys := []tieKey{{columns: KeyOf(t.Columns)}}
	for _, u := range t.uniqueSets() {
		if m.index != "" && u.Index == m.index {
			continue
		}
		k := tieKey{columns: u.Columns}
		for _, at := range u.Columns {
			if takesNull(t.Columns[at]) {
				k.nulls = append(k.nulls, at)
			}
		}
		keys = append(keys, k)
	}
	rows.parts = [][]tieKey{keys}
	return rows
}

func (m tieModel) body(b *stmt.Body) (tieRows, error) {
	m.outer = nil
	l, err := m.level(b.Select)
	if err != nil {
		return tieRows{}, err
	}
	rows, err := m.rows(l)
	if err != nil {
		return tieRows{}, err
	}
	if b.Arms != nil {
		// Every column of a UNION tells its rows apart, and the last operator says whether a row can come twice.
		all := tieKey{}
		for i := range rows.columns {
			all.columns = append(all.columns, i)
		}
		rows.parts, rows.whole, rows.one, rows.twice = [][]tieKey{{all}}, nil, false, !b.Arms[len(b.Arms)-1].Union
		for _, a := range b.Arms {
			in, err := m.body(&stmt.Body{Select: a.Select})
			if err != nil {
				return tieRows{}, err
			}
			if len(in.columns) != len(rows.columns) {
				return tieRows{}, errors.New("arms of several numbers of columns")
			}
			for i := range rows.columns {
				rows.columns[i].kind |= in.columns[i].kind
			}
		}
	}
	if b.Columns != nil && len(b.Columns) != len(rows.columns) {
		return tieRows{}, errors.New("a body with other columns than its select has")
	}
	for i, n := range b.Columns {
		rows.columns[i].name = n.Value
	}
	return rows, nil
}

// results resolves the select list.
func (m tieModel) results(l *tieLevel) error {
	star := func(table stmt.Name) {
		for _, it := range l.items {
			if it.around || table.Raw != "" && asciiFold(table.Value) != it.name {
				continue
			}
			for i, c := range it.columns {
				l.list = append(l.list, tieResult{name: c.name, at: it.from + i, kind: c.kind, number: -1})
			}
		}
	}
	column := func(n stmt.Name, alias string, number int) error {
		at, err := l.place(n)
		if err != nil {
			return err
		}
		if alias == "" {
			alias = l.column(at).name
		}
		l.list = append(l.list, tieResult{name: alias, at: at, kind: l.column(at).kind, number: number})
		return nil
	}
	switch s := l.s; {
	case s.Results != nil:
		for i, r := range s.Results {
			switch {
			case r.Star:
				star(r.StarTable)
			case r.Column.Raw != "":
				if err := column(r.Column, r.Alias.Value, i); err != nil {
					return err
				}
			default:
				name := r.Alias.Value
				if r.Alias.Raw == "" {
					name = r.Text
				}
				e := r.Value.Expression
				l.list = append(l.list, tieResult{name: name, at: -1, value: e, fixed: !e.Present() && r.Value.Subquery == 0, kind: m.kindOfTerm(l, r.Value), number: i})
			}
		}
	case s.Columns != nil:
		for i, n := range s.Columns {
			if err := column(n, "", i); err != nil {
				return err
			}
		}
	default:
		star(stmt.Name{})
	}
	return nil
}

func (l *tieLevel) item(at int) *tieItem {
	for _, it := range l.items {
		if at < it.from+len(it.columns) {
			return it
		}
	}
	panic("stmttest: a place after every column")
}

func (l *tieLevel) column(at int) tieColumn {
	it := l.item(at)
	return it.columns[at-it.from]
}

// place of the column of the name in the FROM.
func (l *tieLevel) place(n stmt.Name) (int, error) {
	for _, it := range l.items {
		if n.Qualifier != "" && asciiFold(n.Qualifier) != it.name {
			continue
		}
		if i := slices.IndexFunc(it.columns, func(c tieColumn) bool { return asciiFold(c.name) == asciiFold(n.Value) }); i >= 0 {
			return it.from + i, nil
		}
	}
	return 0, fmt.Errorf("no column %v", n.Raw)
}

// places of the columns of e, or an error for one that is none of the FROM.
func (l *tieLevel) places(e stmt.Expression) (places []int, err error) {
	if e.Kind == stmt.ExprColumn {
		at, err := l.place(e.Column)
		return []int{at}, err
	}
	for _, o := range e.Operands {
		more, err := l.places(o)
		if err != nil {
			return nil, err
		}
		places = append(places, more...)
	}
	return places, nil
}

func (m tieModel) kindOfTerm(l *tieLevel, t stmt.Term) tieKind {
	switch {
	case t.Expression.Present():
		return m.kind(l, t.Expression)
	case t.Subquery > 0:
		return m.kindOfSubquery(l, t.Subquery)
	case t.Parameter > 0 && t.Parameter <= len(m.args):
		return kindOfArgument(m.args[t.Parameter-1])
	}
	return m.kind(l, stmt.Expression{Kind: stmt.ExprValue, Value: t.Value})
}

func (m tieModel) kindOfSubquery(l *tieLevel, n int) tieKind {
	sub := l.s.Subqueries[n-1]
	m.outer, m.around = nil, l
	in, err := m.level(&sub)
	if err != nil || len(in.list) != 1 {
		// One that this does not hold.
		return tieInteger | tieReal | tieText | tieBlob | tieMinus
	}
	if kind := in.list[0].kind; kind&tieReal == 0 {
		return kind
	}
	// The rule is of the columns that it reads, and takes every real for one that can be -0.0.
	return in.list[0].kind | tieMinus
}

func kindOfReal(v float64) tieKind {
	if v == 0 && math.Signbit(v) {
		return tieReal | tieMinus
	}
	return tieReal
}

func kindOfArgument(a any) tieKind {
	switch a := a.(type) {
	case int64, int:
		return tieInteger
	case float64:
		return kindOfReal(a)
	case string:
		return tieText
	case []byte:
		return tieBlob
	}
	return 0
}

// kind of the values of e, NULL left out.
func (m tieModel) kind(l *tieLevel, e stmt.Expression) tieKind {
	of := func(operands ...stmt.Expression) (all tieKind) {
		for _, o := range operands {
			all |= m.kind(l, o)
		}
		return all
	}
	switch e.Kind {
	case stmt.ExprValue:
		switch v := e.Value.(type) {
		case stmt.Integer:
			return tieInteger
		case stmt.Real:
			return kindOfReal(float64(v))
		case stmt.Text:
			return tieText
		case stmt.Blob:
			return tieBlob
		}
		return 0
	case stmt.ExprParameter:
		if e.Parameter > len(m.args) || m.args[e.Parameter-1] == nil {
			return 0
		}
		// The text does not say which value it has, so a sum with it counts as one that can be -0.0.
		return kindOfArgument(m.args[e.Parameter-1]) | tieMinus
	case stmt.ExprColumn:
		at, err := l.place(e.Column)
		if err != nil {
			return tieInteger | tieReal | tieText | tieBlob | tieMinus
		}
		return l.column(at).kind
	case stmt.ExprSubquery:
		return m.kindOfSubquery(l, e.Subquery)
	case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
		// Each operand is looked at once, since they nest deep.
		var all tieKind
		var kinds []tieKind
		for _, o := range e.Operands {
			kind := m.kind(l, o)
			if kind == 0 {
				// NULL in every row.
				return 0
			}
			all, kinds = all|kind&^tieMinus, append(kinds, kind)
		}
		if all&tieReal == 0 {
			return tieInteger
		}
		// 0 - x and x + 0.0 are never -0.0, and x - y only of -0.0 and a zero.
		minus := false
		switch e.Kind {
		case stmt.ExprAdd:
			minus = !slices.ContainsFunc(kinds, func(kind tieKind) bool { return kind&tieMinus == 0 })
		case stmt.ExprSubtract:
			v, integer := e.Operands[1].Value.(stmt.Integer)
			r, real := e.Operands[1].Value.(stmt.Real)
			minus = kinds[0]&tieMinus != 0 && (!integer || v == 0) && (!real || r == 0)
		case stmt.ExprMultiply, stmt.ExprDivide:
			minus = true
		}
		if minus {
			all |= tieMinus
		}
		return all
	case stmt.ExprConcat:
		return tieText
	case stmt.ExprAggregate:
		switch e.Aggregate {
		case stmt.AggMin, stmt.AggMax:
			return of(e.Operands[0])
		case stmt.AggSum:
			// It starts at 0.0.
			return of(e.Operands[0]) &^ tieMinus
		case stmt.AggTotal:
			return tieReal
		case stmt.AggAvg:
			return tieReal | tieMinus
		}
		return tieInteger
	}
	if e.Chooses() {
		var all tieKind
		for _, i := range e.Choices() {
			all |= of(e.Operands[i])
		}
		return all
	}
	if e.Kind != stmt.ExprCall {
		return tieInteger
	}
	switch e.Function {
	case stmt.FuncRound:
		return tieReal
	case stmt.FuncJulianday:
		return tieReal | tieMinus
	case stmt.FuncCastReal:
		if x := e.Operands[0]; x.Kind == stmt.ExprColumn && of(x) == tieInteger {
			return tieReal
		}
		return tieReal | tieMinus
	case stmt.FuncAbs:
		return of(e.Operands[0]) &^ tieMinus
	case stmt.FuncRandomblob, stmt.FuncCastBlob:
		return tieBlob
	case stmt.FuncUnixepoch, stmt.FuncLength, stmt.FuncInstr, stmt.FuncUnicode, stmt.FuncOctetLength, stmt.FuncCastInteger:
		return tieInteger
	case stmt.FuncJSONValue:
		return tieInteger | tieReal | tieText | tieMinus
	}
	return tieText
}

// limitedToOne reports whether the LIMIT of s is a literal of 1 or 0.
func limitedToOne(s *stmt.Select) bool {
	n, ok := s.Limit.Value.(stmt.Integer)
	return ok && s.Limit.Parameter == 0 && n <= 1
}

// rows that the level gives to the select around it.
func (m tieModel) rows(l *tieLevel) (tieRows, error) {
	s := l.s
	var rows tieRows
	for _, r := range l.list {
		rows.columns = append(rows.columns, tieColumn{name: r.name, kind: r.kind})
	}
	rows.one = len(l.items) == 0 || s.GroupBy == nil && s.HasAggregate() || limitedToOne(s) || !slices.ContainsFunc(l.items, func(it *tieItem) bool { return !it.one })
	shown := func(at int) int { return slices.IndexFunc(l.list, func(r tieResult) bool { return r.at == at }) }
	expression := func(e stmt.Expression) (int, error) {
		if e.Kind == stmt.ExprColumn {
			at, err := l.place(e.Column)
			return shown(at), err
		}
		return slices.IndexFunc(l.list, func(r tieResult) bool { return r.at < 0 && l.same(r.value, e) }), nil
	}
	switch {
	case len(l.items) == 0, s.GroupBy == nil && s.HasAggregate():
		return rows, nil
	case s.GroupBy != nil:
		var key tieKey
		for _, e := range s.GroupBy {
			at, err := expression(e)
			if err != nil {
				return rows, err
			}
			key.columns = append(key.columns, at)
		}
		rows.parts = [][]tieKey{{}}
		if !slices.Contains(key.columns, -1) {
			rows.parts[0] = append(rows.parts[0], key)
		}
		return rows, nil
	}
	through := func(k tieKey, from int) (tieKey, bool) {
		var out tieKey
		for _, at := range k.columns {
			to := shown(from + at)
			if to < 0 {
				return out, false
			}
			out.columns = append(out.columns, to)
			if slices.Contains(k.nulls, at) {
				out.nulls = append(out.nulls, to)
			}
		}
		return out, true
	}
	// Two rows that a UNION ALL gives twice have two numbers, so no key of the FROM tells them apart. A body draws no random value.
	apart := slices.ContainsFunc(l.list, func(r tieResult) bool { return r.at < 0 && r.value.Window.Function == stmt.WindowRowNumber })
	for _, it := range l.items {
		rows.twice = rows.twice || it.twice
		if it.one {
			continue
		}
		if it.twice && apart {
			rows.parts = append(rows.parts, nil)
			continue
		}
		for _, part := range it.parts {
			if len(l.items) > 1 {
				// A key of the whole row of a body tells every part of it.
				part = slices.Concat(part, it.whole)
			}
			var left []tieKey
			for _, k := range part {
				if to, ok := through(k, it.from); ok {
					left = append(left, to)
				}
			}
			rows.parts = append(rows.parts, left)
		}
		if len(l.items) == 1 {
			for _, k := range it.whole {
				if to, ok := through(k, 0); ok {
					rows.whole = append(rows.whole, to)
				}
			}
		}
	}
	for i, r := range l.list {
		if r.at >= 0 || r.value.Window.Function != stmt.WindowRowNumber {
			continue
		}
		k := tieKey{columns: []int{i}}
		for _, p := range r.value.PartitionBy() {
			at, err := expression(p)
			if err != nil {
				return rows, err
			}
			k.columns = append(k.columns, at)
		}
		if !slices.Contains(k.columns, -1) {
			rows.whole = append(rows.whole, k)
		}
		// Two equal rows have two numbers.
		rows.twice = false
	}
	if s.Distinct {
		all := tieKey{}
		for i := range l.list {
			all.columns = append(all.columns, i)
		}
		rows.whole, rows.twice = append(rows.whole, all), false
	}
	return rows, nil
}

// same reports whether two expressions of the select are one, with their names resolved.
func (l *tieLevel) same(a, b stmt.Expression) bool {
	if a.Kind == stmt.ExprColumn && b.Kind == stmt.ExprColumn {
		x, errX := l.place(a.Column)
		y, errY := l.place(b.Column)
		return errX == nil && errY == nil && x == y
	}
	if len(a.Operands) != len(b.Operands) {
		return false
	}
	x, y := a, b
	x.Operands, y.Operands = nil, nil
	return a.Kind != stmt.ExprColumn && x.Equal(y) && slices.EqualFunc(a.Operands, b.Operands, l.same)
}

// tieFacts are what holds for two rows of the FROM that tie: known are the columns that are equal in both, and there those that are
// not NULL in either.
type tieFacts struct {
	m            tieModel
	l            *tieLevel
	known, there []bool
	// told are the items of which both have one row.
	told []bool
}

// facts of two rows that are equal in the columns at the places.
func (m tieModel) facts(l *tieLevel, places []int) (*tieFacts, error) {
	f := &tieFacts{m: m, l: l, known: make([]bool, l.width), there: make([]bool, l.width), told: make([]bool, len(l.items))}
	for _, at := range places {
		f.known[at] = true
	}
	for {
		before := fmt.Sprint(f.known, f.there, f.told)
		if !m.keys {
			if err := f.conditions(l.where, -1); err != nil {
				return nil, err
			}
		}
		for i, it := range l.items {
			if it.left {
				if err := f.conditions(it.on, i); err != nil {
					return nil, err
				}
			}
			if f.told[i] || it.left && l.s.Joins[i-1].Body != nil && !f.toldBefore(i) {
				continue
			}
			if f.tells(it) {
				f.told[i] = true
				for c := range it.columns {
					f.known[it.from+c] = true
				}
			}
		}
		if fmt.Sprint(f.known, f.there, f.told) == before {
			return f, nil
		}
	}
}

func (f *tieFacts) toldBefore(i int) bool { return !slices.Contains(f.told[:i], false) }

// tells reports whether the known columns tell which row of the item it is.
func (f *tieFacts) tells(it *tieItem) bool {
	held := func(k tieKey) bool {
		return !slices.ContainsFunc(k.columns, func(at int) bool { return !f.known[it.from+at] }) &&
			!slices.ContainsFunc(k.nulls, func(at int) bool { return !f.there[it.from+at] })
	}
	return it.one || slices.ContainsFunc(it.whole, held) || !slices.ContainsFunc(it.parts, func(p []tieKey) bool { return !slices.ContainsFunc(p, held) })
}

// conditions adds what those of WHERE and of the inner joins say with a side of -1, or those of the ON of the left join of the item at
// side. There a row without a match has NULL in the columns of the item, so they say nothing but for one row of what is before it.
func (f *tieFacts) conditions(cs []stmt.Condition, side int) error {
	if side >= 0 && (!f.toldBefore(side) || f.l.redrawn) {
		return nil
	}
	inside := func(at int) bool {
		it := f.l.items[max(side, 0)]
		return at >= it.from && at < it.from+len(it.columns)
	}
	learn := func(at int) {
		f.known[at] = true
		// A match of a left join is not NULL, and what has no match is.
		f.there[at] = true
	}
	for _, c := range cs {
		// NULL passes neither a comparison nor IN and LIKE.
		nulls := []stmt.Operator{stmt.OpIsNull, stmt.OpExists, stmt.OpNotIn, stmt.OpOr}
		if side < 0 && c.Sides == nil && c.Column.Raw != "" && !slices.Contains(nulls, c.Operator) {
			names := []stmt.Name{c.Column}
			if c.Value.Expression.Kind == stmt.ExprColumn {
				names = append(names, c.Value.Expression.Column)
			}
			for _, n := range names {
				at, err := f.l.place(n)
				if err != nil {
					return err
				}
				f.there[at] = true
			}
		}
		if c.Operator != stmt.OpEqual || c.Sides != nil || c.Column.Raw == "" {
			continue
		}
		x, err := f.l.place(c.Column)
		if err != nil {
			return err
		}
		if c.Value.Expression.Kind == stmt.ExprColumn {
			y, err := f.l.place(c.Value.Expression.Column)
			if err != nil {
				return err
			}
			if !comparableKinds(f.l.column(x).kind, f.l.column(y).kind) {
				continue
			}
			switch {
			case side >= 0:
				if inside(x) && !inside(y) {
					learn(x)
				}
				if inside(y) && !inside(x) {
					learn(y)
				}
			case f.known[x] || f.known[y]:
				learn(x)
				learn(y)
			}
			continue
		}
		if e := c.Value.Expression; e.Present() && (e.PerRow() || e.HasSet() || f.reads(e)) || c.Value.Subquery > 0 && f.correlated(c.Value.Subquery) || side >= 0 && !inside(x) {
			continue
		}
		learn(x)
	}
	return nil
}

func comparableKinds(a, b tieKind) bool {
	const numbers = tieInteger | tieReal
	a, b = a&^tieMinus, b&^tieMinus
	return a != 0 && b != 0 && (a|b)&^numbers == 0 || a == b && (a == tieText || a == tieBlob)
}

// reads reports whether e has a subquery that reads the row.
func (f *tieFacts) reads(e stmt.Expression) bool {
	return e.Subquery > 0 && f.correlated(e.Subquery) || slices.ContainsFunc(e.Operands, f.reads)
}

func (f *tieFacts) correlated(n int) bool {
	return outside(&f.l.s.Subqueries[n-1], f.m.tables)
}

// bytes reports whether both rows have the same bytes in the column at the place.
func (f *tieFacts) bytes(at int) bool {
	kind := f.l.column(at).kind
	i := slices.Index(f.l.items, f.l.item(at))
	return f.known[at] && kind&tieReal == 0 || f.told[i] && (kind&tieMinus == 0 || f.m.signless || !f.l.items[i].twice)
}

// computes reports whether both rows give e one value.
func (f *tieFacts) computes(e stmt.Expression) (bool, error) {
	if e.Random() || e.HasSet() || f.reads(e) || f.m.keys && !f.toldBefore(len(f.l.items)) {
		return false, nil
	}
	places, err := f.l.places(e)
	return err == nil && !slices.ContainsFunc(places, func(at int) bool { return !f.bytes(at) }), err
}

// tied reports whether two rows of the level can tie.
func (m tieModel) tied(l *tieLevel) (bool, error) {
	s := l.s
	if !s.HasTable() || s.GroupBy == nil && (s.HasAggregate() || s.Having != nil) {
		return false, nil
	}
	// ordered are the result columns of the ORDER BY, places the columns of the FROM that it has, and groups the terms of GROUP BY.
	ordered, groups := make([]bool, len(l.list)), map[int]bool{}
	var places []int
	for _, o := range l.terms {
		if o.group >= 0 {
			groups[o.group] = true
		}
		if o.result >= 0 {
			ordered[o.result] = true
		}
		if o.at >= 0 && s.GroupBy == nil {
			places = append(places, o.at)
		}
	}
	// given reports whether an ordered result column has the value of the expression e.
	given := func(e stmt.Expression) bool {
		for i, r := range l.list {
			if r.at < 0 && ordered[i] && !r.fixed && l.same(r.value, e) {
				return true
			}
		}
		return false
	}
	for i, r := range l.list {
		ordered[i] = ordered[i] || r.at >= 0 && slices.Contains(places, r.at) || r.at < 0 && !r.fixed && !r.value.Random() && given(r.value)
	}
	if s.Compound {
		// Two rows of a UNION ALL can be 0.0 and -0.0.
		return slices.Contains(ordered, false) || !m.signless && l.items[0].twice && slices.ContainsFunc(l.list, func(r tieResult) bool { return r.kind&tieMinus != 0 }), nil
	}
	if s.GroupBy != nil {
		for g := range groups {
			if e := s.GroupBy[g]; e.Kind == stmt.ExprColumn {
				at, err := l.place(e.Column)
				if err != nil {
					return false, err
				}
				places = append(places, at)
			}
		}
	}
	l.redrawn = m.redraws(s, l.items)
	f, err := m.facts(l, places)
	if err != nil {
		return false, err
	}
	if s.GroupBy != nil {
		told := true
		for g, e := range s.GroupBy {
			switch {
			case groups[g], l.constant(e):
			case e.Kind == stmt.ExprColumn:
				at, err := l.place(e.Column)
				if err != nil {
					return true, err
				}
				told = told && f.known[at]
			default:
				ok, err := f.computes(e)
				if err != nil {
					return true, err
				}
				told = told && ok
			}
		}
		// Groups that tie can still show the same: values of the statement, and what the order names, but for the two zeros.
		for i, r := range l.list {
			named := r.kind != 0 && r.kind&tieReal == 0 && slices.ContainsFunc(l.terms, func(t tieTerm) bool { return t.result == i })
			if !told && !r.fixed && !named && r.value.Window.Function != stmt.WindowCount {
				return true, nil
			}
		}
		return false, nil
	}
	if s.Distinct {
		for i, r := range l.list {
			switch {
			case ordered[i], r.fixed:
			case r.at >= 0:
				if !f.known[r.at] {
					return true, nil
				}
			default:
				if ok, err := f.computes(r.value); err != nil || !ok {
					return true, err
				}
			}
		}
		return false, nil
	}
	numbers := false
	for i, r := range l.list {
		if r.at >= 0 || r.value.Window.Function != stmt.WindowRowNumber {
			continue
		}
		numbers = true
		if !ordered[i] {
			continue
		}
		all := true
		for _, p := range r.value.PartitionBy() {
			if p.Kind == stmt.ExprColumn {
				at, err := l.place(p.Column)
				if err != nil {
					return false, err
				}
				all = all && slices.Contains(places, at)
				continue
			}
			all = all && (given(p) || slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool { return o.Expression.Present() && l.same(o.Expression, p) }))
		}
		if all {
			return false, nil
		}
	}
	twice := slices.ContainsFunc(l.items, func(it *tieItem) bool { return it.twice })
	minus := !m.keys && !m.signless && slices.ContainsFunc(l.items, func(it *tieItem) bool {
		return it.twice && slices.ContainsFunc(it.columns, func(c tieColumn) bool { return c.kind&tieMinus != 0 })
	})
	if f.toldBefore(len(l.items)) && (!numbers || !twice) && !l.redrawn && !minus {
		return false, nil
	}
	if m.keys {
		return true, nil
	}
	for i, r := range l.list {
		switch {
		case r.fixed, r.value.Window.Function == stmt.WindowCount:
		case ordered[i] && r.kind&tieReal == 0:
		case r.value.Kind == stmt.ExprWindow:
			return true, nil
		case r.at >= 0:
			if !f.bytes(r.at) {
				return true, nil
			}
		default:
			if ok, err := f.computes(r.value); err != nil || !ok {
				return true, err
			}
		}
	}
	return false, nil
}
