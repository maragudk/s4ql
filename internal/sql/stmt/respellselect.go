package stmt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// query q, a select or several of a compound one.
func (r *respeller) query(q *ast.Select) spelled {
	core, ok := q.First.(*ast.SimpleSelect)
	if !ok || len(q.Compounds) > 0 {
		before := r.arms
		defer func() { r.arms = before }()
		r.arms = map[string]bool{}
		return r.copied(q, nil)
	}
	return r.copied(q, map[ast.Node]spelled{core: r.selectAlone(core)})
}

// clauses of a select: each with its text, or "" where it has none.
type clauses struct {
	list, from, where, group, having, order, limit spelled
}

// simpleSelect s of a compound one.
func (r *respeller) simpleSelect(s *ast.SimpleSelect) spelled {
	defer r.scope()()
	out, _ := r.clauses(s, true)
	return out.text(r, s)
}

// scope gives the function that takes the names of a select away again.
func (r *respeller) scope() func() {
	merged, target, aliases := r.merged, r.target, r.aliases
	return func() { r.merged, r.target, r.aliases = merged, target, aliases }
}

// text of the clauses of s, with the space of s between two that both are there.
func (c clauses) text(r *respeller, s *ast.SimpleSelect) spelled {
	out := join(s.Select.Text)
	if s.Distinct.Kind == token.Distinct && r.count != s {
		out = join(out, " ", s.Distinct.Text)
	}
	out = join(out, " ", c.list)
	at := s.Columns[len(s.Columns)-1].Bounds().End
	add := func(text spelled, n ast.Node, present bool) {
		gap := " "
		if present {
			if g := r.source(at, n.Bounds().Start); g != "" && strings.TrimSpace(g) == "" {
				gap = g
			}
			at = n.Bounds().End
		}
		if text.sql != "" {
			out = join(out, gap, text)
		}
	}
	add(c.from, s.From, s.From != nil)
	add(c.where, s.Where, s.Where != nil)
	add(c.group, s.GroupBy, s.GroupBy != nil)
	add(c.having, s.Having, s.Having != nil)
	if s.Window != nil {
		add(r.copied(s.Window, nil), s.Window, true)
	}
	add(c.order, s.OrderBy, s.OrderBy != nil)
	add(c.limit, s.Limit, s.Limit != nil)
	return out
}

// clauses of s with their other spellings, whose names it leaves for what else of s is read. It reports whether
// ORDER BY and LIMIT are left out, since the select gives one row at most. Those of an arm are of the whole compound
// select.
func (r *respeller) clauses(s *ast.SimpleSelect, arm bool) (clauses, bool) {
	r.merged, r.aliases = nil, map[string]ast.Expr{}
	for _, c := range s.Columns {
		if c.Alias.Present() && r.aliases[nameKey(c.Alias)] == nil {
			r.aliases[nameKey(c.Alias)] = c.Expr
		}
	}
	if r.inner && s.From != nil && len(s.From.Items) == 1 {
		// A subquery names the columns of its table without it.
		r.target, _ = itemName(s.From.Items[0])
	}
	var c clauses
	moved := map[ast.Expr]bool{}
	if s.From != nil {
		c.from = r.from(s, moved)
	}
	if r.count == s {
		c.list = spelled{sql: "count(*)"}
	} else {
		for i, rc := range s.Columns {
			if i > 0 {
				c.list = join(c.list, r.source(s.Columns[i-1].Bounds().End, rc.Bounds().Start))
			}
			c.list = join(c.list, r.node(rc))
		}
	}
	if s.Where != nil {
		c.where = r.where(s.Where, moved)
	}
	if s.From == nil && s.Where != nil && !slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() }) {
		if slices.ContainsFunc(columnRefs(s), func(ref *ast.ColumnRef) bool {
			return nameKey(ref.Column) == "x" || ref.Table.Present() && nameKey(ref.Table) == "one"
		}) {
			// The name of the column of the subquery, or its own, would hide one of a query around it, or an alias.
			r.fail()
		}
		c.from = spelled{sql: r.word("from") + " (" + r.word("select") + " 1 " + r.word("as") + " x) " + r.word("as") + " one"}
	}
	if s.Distinct.Kind == token.Distinct {
		for _, column := range s.Columns {
			if column.Expr != nil {
				r.unnested(column.Expr)
			}
		}
	}
	if arm {
		names := map[string]bool{}
		for _, column := range s.Columns {
			if key, respelled := r.nameOf(column); key != "" {
				if _, found := names[key]; !found {
					names[key] = respelled
				}
			}
		}
		for key := range r.merged {
			names[key] = names[key] || r.aliases[key] == nil
		}
		for _, column := range s.Columns {
			if ref, ok := peeled(column.Expr).(*ast.ColumnRef); ok && withoutParentheses(column.Expr) != ref && r.aliases[nameKey(ref.Column)] == nil {
				names[nameKey(ref.Column)] = true
			}
		}
		for key, respelled := range names {
			if _, found := r.arms[key]; !found {
				r.arms[key] = respelled
			}
		}
	}
	if s.GroupBy != nil {
		r.unnested(s.GroupBy.Exprs...)
		c.group = r.node(s.GroupBy)
	}
	if s.Having != nil {
		c.having = r.node(s.Having)
	}
	one := !arm && (s.From == nil && s.GroupBy == nil || oneRow(s)) && !limitsToNone(s.Limit)
	if one || r.count == s {
		return c, true
	}
	if s.OrderBy != nil {
		if !arm {
			r.hidden(s)
		}
		c.order = r.orderBy(s.OrderBy, arm)
	}
	if s.Limit != nil {
		c.limit = r.node(s.Limit)
	}
	return c, false
}

// nameOf gives the key of the alias of the result column c, or, without one, that of its text, or "" for a column
// that keeps its name, and whether that text becomes an alias in the rewrite.
func (r *respeller) nameOf(c *ast.ResultColumn) (string, bool) {
	if c.Alias.Present() {
		return nameKey(c.Alias), false
	}
	if c.Expr == nil {
		return "", false
	}
	if name := r.textName(c); r.node(c).sql != name {
		return asciiLower(name), true
	}
	return "", false
}

// hidden fails where a quoted name alone in ORDER BY would name a value of the select list of s before the alias that
// it names, once the text of the value is its alias.
func (r *respeller) hidden(s *ast.SimpleSelect) {
	for _, t := range s.OrderBy.Terms {
		ref, ok := collationless(t.X).(*ast.ColumnRef)
		if !ok || ref.Table.Present() || asciiLower(ref.Column.Text) == nameKey(ref.Column) {
			continue
		}
		for _, c := range s.Columns {
			key, respelled := r.nameOf(c)
			if key != nameKey(ref.Column) {
				continue
			}
			if respelled {
				r.fail()
			}
			break
		}
	}
}

// orderBy o without the terms that repeat one before them, which order nothing, and without the NULLS FIRST or
// NULLS LAST that the order of a term has already. The terms of an arm name the columns of the whole compound
// select.
func (r *respeller) orderBy(o *ast.OrderBy, arm bool) spelled {
	var terms []string
	out := join(r.source(o.Bounds().Start, o.Terms[0].Bounds().Start))
	for i, t := range o.Terms {
		x := r.ordering(t.X, arm)
		if i > 0 && slices.Contains(terms, x.sql) && len(x.arguments) == 0 {
			r.repeated(t.X)
			continue
		}
		if i > 0 {
			out = join(out, strings.TrimSpace(o.Commas[i-1].Text), r.source(o.Commas[i-1].End(), t.Bounds().Start))
		}
		terms = append(terms, x.sql)
		out = join(out, x, direction(t))
		if !r.nullsAsUsual(t) {
			out = join(out, " ", t.Nulls.Text, " ", t.Which.Text)
		}
	}
	return out
}

// ordering is the value of the term x of ORDER BY. A name alone is an alias of the select list before it is a
// column, and in any other expression the other way round.
func (r *respeller) ordering(x ast.Expr, arm bool) spelled {
	r.unnested(x)
	value := r.value(x, false, false)
	if turnsPosition(x, value.sql) {
		return r.fail()
	}
	ref, name := collationless(x).(*ast.ColumnRef)
	name = name && !ref.Table.Present()
	if arm && !name && !isPosition(value.sql) {
		return r.fail()
	}
	if name && arm && r.arms[nameKey(ref.Column)] {
		// The arm has another spelling of the column, so SQLite finds the name in another arm.
		return r.fail()
	}
	if name && (arm || r.aliases[nameKey(ref.Column)] != nil) {
		if name := r.name(ref.Column); value.atom {
			value.sql = name
		} else if r.merged[nameKey(ref.Column)] != "" {
			return r.fail()
		}
		return value
	}
	if ref, ok := peeled(x).(*ast.ColumnRef); ok {
		// The rewrite can leave the name alone, without what made it that of the column.
		column := r.value(ref, false, false).sql
		if alias := r.aliases[nameKey(ref.Column)]; alias != nil && column == r.name(ref.Column) && r.value(alias, false, false).sql != column {
			return r.fail()
		}
	}
	return value
}

// isPosition reports whether SQLite reads the text of a term of ORDER BY or GROUP BY as the number of a column: a
// number in parentheses and after signs.
func isPosition(text string) bool {
	_, err := strconv.ParseUint(strings.Trim(text, "+-( )"), 10, 64)
	return err == nil
}

// turnsPosition reports whether the term x of ORDER BY or GROUP BY, which is no position, can be read as one in its
// new spelling text: TRUE as 1, and a constant such as 1 IS NOT NULL, which SQLite computes before it counts columns.
func turnsPosition(x ast.Expr, text string) bool {
	return !positionInDisguise(x) && (isConstant(x) || isPosition(text))
}

// direction of the term t with a space before it, or "" if it has none.
func direction(t *ast.OrderingTerm) string {
	if !t.Order.Present() {
		return ""
	}
	return " " + t.Order.Text
}

// nullsAsUsual reports whether the term t has NULL where SQLite has it for its direction: before every value,
// and after every one under DESC.
func (r *respeller) nullsAsUsual(t *ast.OrderingTerm) bool {
	return r.bug == RewriteNullsUsual || !t.Nulls.Present() || isWord(t.Which, "last") == (t.Order.Kind == token.Desc)
}

// itemName is the key of the name by which columns name the item i of FROM, and that name as the rewrite has it.
func itemName(i *ast.FromItem) (string, ast.Token) {
	if i.Alias.Present() {
		return nameKey(i.Alias), i.Alias
	}
	if t, ok := i.Source.(*ast.TableSource); ok {
		return nameKey(t.Name.Name), t.Name.Name
	}
	return "", ast.Token{}
}

// conjuncts of e, the conditions that AND joins outside every parenthesis.
func conjuncts(e ast.Expr) []ast.Expr {
	if b, ok := e.(*ast.Binary); ok && b.Op.Kind == token.And {
		return append(conjuncts(b.X), conjuncts(b.Y)...)
	}
	return []ast.Expr{e}
}

// where w without the conditions that are moved to an ON.
func (r *respeller) where(w *ast.Where, moved map[ast.Expr]bool) spelled {
	if len(moved) == 0 {
		return r.node(w)
	}
	var sides []formula
	for _, e := range conjuncts(w.X) {
		if !moved[e] {
			sides = append(sides, r.condition(e, true))
		}
	}
	if len(sides) == 0 {
		return spelled{}
	}
	if len(sides) == 1 {
		return join(w.Where.Text, " ", sides[0].written())
	}
	return join(w.Where.Text, " ", r.joined(token.And, sides...).text)
}

// from of s: a comma join and a join without ON as a JOIN whose ON has the conditions of WHERE that compare a
// column of its table by = with one of an earlier table or with a constant, which it adds to moved; USING as
// the ON that it is short for; and a RIGHT JOIN of two tables as a LEFT JOIN. The conditions that are moved leave
// no row of a LEFT JOIN without a match, so it is a JOIN.
func (r *respeller) from(s *ast.SimpleSelect, moved map[ast.Expr]bool) spelled {
	items := s.From.Items
	star := slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() && !c.Table.Present() }) && r.count != s
	asWritten := func() spelled {
		clear(moved)
		return r.copied(s.From, nil)
	}
	var keys []string
	outer := false
	for _, i := range items {
		key, _ := itemName(i)
		if key == "" || slices.Contains(keys, key) || i.Join != nil && (hasWord(i.Join, "natural") || hasWord(i.Join, "full")) {
			return asWritten()
		}
		outer = outer || i.Join != nil && hasWord(i.Join, "right")
		keys = append(keys, key)
	}
	if outer {
		on, ok := items[len(items)-1].Constraint.(*ast.JoinOn)
		if len(items) != 2 || star || !ok {
			return asWritten()
		}
		word := r.word("left join")
		if r.bug == RewriteRightInner {
			word = r.word("join")
		}
		return join(s.From.From.Text, " ", r.fromSource(items[1]), " ", word, " ", r.fromSource(items[0]), " ", r.node(on))
	}
	ons := make([]spelled, len(items))
	merged := map[string]string{}
	// uses of USING of a name, one for each join in a row from the first.
	uses := map[string]int{}
	for i, item := range items[1:] {
		i++
		switch c := item.Constraint.(type) {
		case *ast.JoinOn:
		case *ast.JoinUsing:
			var text spelled
			for n, name := range c.Columns.Names {
				key := nameKey(name)
				if star || uses[key] != i-1 {
					return asWritten()
				}
				uses[key] = i
				_, first := itemName(items[0])
				_, own := itemName(item)
				merged[key] = r.name(first)
				if n > 0 {
					text = join(text, " ", r.word("and"), " ")
				}
				text = join(text, r.name(first), ".", r.name(name), " = ", r.name(own), ".", r.name(name))
			}
			ons[i] = join(r.word("on"), " ", text)
		default:
			if s.Where == nil {
				return asWritten()
			}
			on := lookups(s.Where.X, keys, i)
			if len(on) == 0 {
				return asWritten()
			}
			ons[i] = join(r.word("on"), " ")
			for n, e := range on {
				moved[e] = true
				if n > 0 {
					ons[i] = join(ons[i], " ", r.word("and"), " ")
				}
				ons[i] = join(ons[i], r.condition(e, true).written())
			}
		}
	}
	r.merged = merged
	out := join(s.From.From.Text, r.source(s.From.From.End(), items[0].Bounds().Start), r.fromSource(items[0]))
	for i, item := range items[1:] {
		i++
		gap := r.source(items[i-1].Bounds().End, item.Bounds().Start)
		if gap == "" || strings.TrimSpace(gap) != "" {
			gap = " "
		}
		word := r.word("join")
		if !item.Join.Comma.Present() {
			word = r.source(item.Join.Bounds().Start, item.Join.Bounds().End)
		}
		on := ons[i]
		if on.sql == "" {
			on = r.node(item.Constraint)
		} else if item.Constraint == nil && hasWord(item.Join, "left") {
			word = r.word("join")
		}
		out = join(out, gap, word, " ", r.fromSource(item), " ", on)
	}
	return out
}

// lookups are the conditions of e, joined to it by AND, that compare by = a column of the i-th of the items of
// the keys with one of an earlier item, or, if there is none, with a constant.
func lookups(e ast.Expr, keys []string, i int) []ast.Expr {
	of := func(e ast.Expr) int {
		if ref, ok := e.(*ast.ColumnRef); ok && ref.Table.Present() && !ref.Schema.Present() {
			return slices.Index(keys, nameKey(ref.Table))
		}
		return -1
	}
	var columns, constants []ast.Expr
	for _, e := range conjuncts(e) {
		b, ok := e.(*ast.Binary)
		if !ok || b.Op.Kind != token.EQ {
			continue
		}
		x, y := b.X, b.Y
		if of(x) != i {
			x, y = y, x
		}
		switch {
		case of(x) != i:
		case of(y) >= 0 && of(y) < i:
			columns = append(columns, e)
		case isLiteral(y):
			constants = append(constants, e)
		}
	}
	if len(columns) == 0 {
		return constants
	}
	return columns
}

// selectAlone is the select s that is no part of a compound one. ORDER BY of an expression and OFFSET are ones
// of a subquery in FROM around it, whose columns are the expression and the number of the row.
func (r *respeller) selectAlone(s *ast.SimpleSelect) spelled {
	defer r.scope()()
	c, one := r.clauses(s, false)
	if one || s.OrderBy == nil || s.Window != nil {
		return c.text(r, s)
	}
	offset := s.Limit != nil && s.Limit.Y != nil
	if !offset && !slices.ContainsFunc(s.OrderBy.Terms, func(t *ast.OrderingTerm) bool { return computed(t.X) || !r.nullsAsUsual(t) }) {
		return c.text(r, s)
	}
	p := &paged{r: r, s: s, c: c}
	if out, ok := p.text(offset); ok {
		return out
	}
	return c.text(r, s)
}

// computed reports whether the term x of ORDER BY is no column, position, or aggregate.
func computed(x ast.Expr) bool {
	if positionInDisguise(x) {
		return false
	}
	switch x := withoutParentheses(x).(type) {
	case *ast.ColumnRef, *ast.Literal:
		return false
	case *ast.FuncCall:
		return !callsAggregate(x)
	}
	return true
}

// paged is a select whose rows a select around it orders and skips.
type paged struct {
	r *respeller
	s *ast.SimpleSelect
	c clauses
	// names of the columns of the select, and keys of them.
	names, keys []string
	// written are the keys of the names that the columns have in the refused select.
	written []string
}

func (p *paged) text(offset bool) (spelled, bool) {
	r, s := p.r, p.s
	if s.Distinct.Present() && offset || slices.ContainsFunc(s.Columns, func(c *ast.ResultColumn) bool { return c.Star.Present() || windowIn(c.Expr) != nil }) {
		return spelled{}, false
	}
	for _, c := range s.Columns {
		name := ""
		ref, column := r.namedAsColumn(c)
		switch {
		case c.Alias.Present():
			name = r.name(c.Alias)
		case column:
			name = r.name(ref.Column)
		default:
			name = quoteName(r.textName(c))
			if !strings.HasSuffix(r.node(c).sql, " "+name) {
				p.c.list = spelled{}
			}
		}
		p.names = append(p.names, name)
		p.keys = append(p.keys, asciiLower(strings.Trim(name, `"`)))
	}
	outside := slices.Clone(p.names)
	p.written = slices.Clone(p.keys)
	for i, k := range p.written {
		if slices.Index(p.written, k) != i || slices.Contains(p.written[i+1:], k) || k == "true" || k == "false" {
			// Two columns of one name: each has a name of its own inside, by which ORDER BY reads it. SQLite reads no
			// column named true or false of a subquery, in quotes neither.
			p.names[i] = p.free("value")
			outside[i] = join(p.names[i], " ", r.word("as"), " ", outside[i]).sql
			p.keys[i] = p.names[i]
			p.c.list = spelled{}
		}
	}
	if p.c.list.sql == "" {
		// A value without an alias has its text as its name.
		p.name()
	}
	inner := p.c
	inner.order, inner.limit = spelled{}, spelled{}
	var order, over spelled
	var terms, keys []string
	for i, t := range s.OrderBy.Terms {
		name, value, ok := p.term(t)
		if !ok {
			return spelled{}, false
		}
		if slices.Contains(terms, value.sql) && len(value.arguments) == 0 {
			continue
		}
		terms = append(terms, value.sql)
		if name == "" {
			if s.Distinct.Present() {
				return spelled{}, false
			}
			name = p.free("key")
			keys = append(keys, name)
			inner.list = join(inner.list, ", ", value, " ", r.word("as"), " ", name)
		}
		if i > 0 {
			order, over = join(order, ", "), join(over, ", ")
		}
		if !r.nullsAsUsual(t) {
			if s.Distinct.Present() {
				return spelled{}, false
			}
			null, test := p.free("key"), join(value, " ", r.word("is null"))
			keys = append(keys, null)
			inner.list = join(inner.list, ", ", test, " ", r.word("as"), " ", null)
			order, over = join(order, null, direction(t), ", "), join(over, test, direction(t), ", ")
		}
		order, over = join(order, name, direction(t)), join(over, value, direction(t))
	}
	outer := join(s.Select.Text, " ", strings.Join(outside, ", "), " ", r.word("from"), " (")
	if !offset {
		out := join(outer, inner.text(r, s), ") ", r.word("as"), " sorted ", r.word("order by"), " ", order)
		if p.c.limit.sql != "" {
			out = join(out, " ", p.c.limit)
		}
		return out, true
	}
	place := p.free("place")
	window := func(order spelled) spelled {
		return join("row_number() ", r.word("over"), " (", r.word("order by"), " ", order, ") ", r.word("as"), " ", place)
	}
	var body spelled
	if s.GroupBy == nil {
		inner.list = join(inner.list, ", ", window(over))
		body = inner.text(r, s)
	} else {
		body = join(s.Select.Text, " ", strings.Join(slices.Concat(p.names, keys), ", "), ", ", window(order), " ", r.word("from"), " (", inner.text(r, s), ") ", r.word("as"), " sorted")
	}
	after := " > "
	if r.bug == RewriteOffsetShort {
		after = " >= "
	}
	out := join(outer, body, ") ", r.word("as"), " page ", r.word("where"), " ", place, after, r.offset(s.Limit), " ", r.word("order by"), " ", order)
	if limit := r.most(s.Limit); limit.sql != "" {
		out = join(out, " ", r.word("limit"), " ", limit)
	}
	return out, true
}

// offset of l, the rows that it skips.
func (r *respeller) offset(l *ast.Limit) spelled {
	if l.Sep.Kind == token.Comma {
		return r.node(l.X)
	}
	return r.node(l.Y)
}

// most rows that l gives, or "" for a negative literal, which is no limit.
func (r *respeller) most(l *ast.Limit) spelled {
	n := l.X
	if l.Sep.Kind == token.Comma {
		n = l.Y
	}
	if u, ok := n.(*ast.Unary); ok && u.Op.Kind == token.Minus {
		if l, ok := u.X.(*ast.Literal); ok && (l.Value.Kind == token.Integer || l.Value.Kind == token.QNumber) {
			if n, err := strconv.ParseUint(literalText(l.Value), 10, 64); err == nil && n > 0 {
				return spelled{}
			}
		}
	}
	return r.node(n)
}

// free gives a name that begins with the word and that no column has, and takes it.
func (p *paged) free(word string) string {
	for i := 1; ; i++ {
		name := fmt.Sprint(word, i)
		if word == "place" && i == 1 {
			name = word
		}
		if !slices.Contains(p.keys, name) && !slices.Contains(p.written, name) {
			p.keys = append(p.keys, name)
			return name
		}
	}
}

// name gives every value of the list its text as an alias.
func (p *paged) name() {
	var list spelled
	for i, c := range p.s.Columns {
		if i > 0 {
			list = join(list, ", ")
		}
		text := p.r.node(c)
		_, column := p.r.namedAsColumn(c)
		if p.keys[i] == p.names[i] && strings.HasPrefix(p.names[i], "value") || !column && !c.Alias.Present() {
			text = join(p.r.value(c.Expr, false, false), " ", p.r.word("as"), " ", p.names[i])
		}
		list = join(list, text)
	}
	p.c.list = list
}

// term t of ORDER BY: the name of the column of the select that it is, or "" if it is none, and its value.
func (p *paged) term(t *ast.OrderingTerm) (string, spelled, bool) {
	r, x := p.r, withoutParentheses(t.X)
	at := -1
	c := collation(x)
	if bare := uncollated(x); isConstant(bare) && (c != "" || !positionInDisguise(bare)) {
		return "", spelled{}, false
	}
	if positionInDisguise(x) {
		n, err := strconv.Atoi(r.value(x, false, false).sql)
		if err != nil || n < 1 || n > len(p.names) {
			return "", spelled{}, false
		}
		at = n - 1
	}
	switch y := x.(type) {
	case *ast.ColumnRef:
		if isTrueOrFalse(y) {
			return "", spelled{}, false
		}
		if !y.Table.Present() {
			at = slices.IndexFunc(p.s.Columns, func(c *ast.ResultColumn) bool { return c.Alias.Present() && nameKey(c.Alias) == nameKey(y.Column) })
		}
		if at < 0 {
			at = slices.IndexFunc(p.s.Columns, func(c *ast.ResultColumn) bool {
				ref, ok := withoutParentheses(c.Expr).(*ast.ColumnRef)
				return ok && nameKey(ref.Column) == nameKey(y.Column) && ref.Table.Present() == y.Table.Present() && (!y.Table.Present() || nameKey(ref.Table) == nameKey(y.Table))
			})
		}
	default:
		if at >= 0 {
			break
		}
		value := r.value(x, false, false)
		for i, c := range p.s.Columns {
			if same := r.value(c.Expr, false, false); same.sql == value.sql && slices.Equal(same.arguments, value.arguments) && collation(x) == "" {
				at = i
			}
		}
		if at < 0 {
			for _, ref := range columnRefs(x) {
				if !ref.Table.Present() && slices.ContainsFunc(p.s.Columns, func(c *ast.ResultColumn) bool {
					return c.Alias.Present() && nameKey(c.Alias) == nameKey(ref.Column)
				}) {
					// An alias is no name in the list that it stands in, and the table can have a column of the name.
					return "", spelled{}, false
				}
			}
		}
	}
	r.repeated(t.X)
	if at >= 0 {
		return p.names[at], r.value(p.s.Columns[at].Expr, false, false), true
	}
	if c != "" {
		return "", r.collated(x, c), true
	}
	return "", r.value(x, false, false), true
}

// nestedAggregate reports whether a subquery in the select list of core has an aggregate of a column, which is one of
// core itself if the column is.
func nestedAggregate(core *ast.SimpleSelect) bool {
	found := false
	for _, c := range core.Columns {
		ast.Walk(c, func(n ast.Node) bool {
			if inner, ok := n.(*ast.SimpleSelect); ok {
				ast.Walk(inner, func(n ast.Node) bool {
					f, ok := n.(*ast.FuncCall)
					found = found || ok && f.Over == nil && aggregates(f) && len(columnRefs(f)) > 0
					return !found
				})
			}
			return !found
		})
	}
	return found
}

// aggregates reports whether SQLite has an aggregate of the name and the number of arguments of f.
func aggregates(f *ast.FuncCall) bool {
	switch name := nameKey(f.Name); name {
	case "json_group_array", "json_group_object", "jsonb_group_array", "jsonb_group_object", "median", "percentile", "percentile_cont", "percentile_disc":
		return true
	default:
		return isAggregateName(name, len(f.Args))
	}
}

// gathers reports whether the select core gives one row for all that it reads, by any aggregate of SQLite.
func gathers(core *ast.SimpleSelect) bool {
	if core.GroupBy != nil {
		return false
	}
	found := false
	for _, c := range core.Columns {
		ast.Walk(c, func(n ast.Node) bool {
			f, ok := n.(*ast.FuncCall)
			found = found || ok && f.Over == nil && aggregates(f)
			_, inner := n.(*ast.SimpleSelect)
			return !found && !inner
		})
	}
	return found
}

// conditionReadsAlias reports whether the WHERE of s reads a name without a table that is an alias of its select list, which a
// rewrite with another list does not have.
func conditionReadsAlias(s *ast.SimpleSelect) bool {
	aliases := map[string]bool{}
	for _, c := range s.Columns {
		if c.Alias.Present() {
			aliases[nameKey(c.Alias)] = true
		}
	}
	return len(aliases) > 0 && s.Where != nil && slices.ContainsFunc(columnRefs(s.Where), func(ref *ast.ColumnRef) bool {
		return !ref.Table.Present() && aliases[nameKey(ref.Column)]
	})
}

// existsIn gives an EXISTS whose subquery compares a column of its table by = with one of a table around it as
// an IN of the values of that column, or its opposite if not want.
func (r *respeller) existsIn(e *ast.Exists, want bool) (formula, bool) {
	core, ok := e.Select.First.(*ast.SimpleSelect)
	if !ok || len(e.Select.Compounds) > 0 || e.Select.With != nil || core.GroupBy != nil || core.Having != nil || core.Window != nil || limitsToNone(core.Limit) ||
		gathers(core) || nestedAggregate(core) || core.From == nil || len(core.From.Items) != 1 || core.Where == nil || conditionReadsAlias(core) {
		return formula{}, false
	}
	key, _ := itemName(core.From.Items[0])
	if _, ok := core.From.Items[0].Source.(*ast.TableSource); !ok || key == "" {
		return formula{}, false
	}
	outside := func(e ast.Expr) bool {
		ref, ok := e.(*ast.ColumnRef)
		return ok && ref.Table.Present() && !ref.Schema.Present() && nameKey(ref.Table) != key
	}
	inside := func(e ast.Expr) bool {
		ref, ok := e.(*ast.ColumnRef)
		return ok && ref.Table.Present() && !ref.Schema.Present() && nameKey(ref.Table) == key
	}
	var other, own ast.Expr
	var rest []formula
	target, merged, around := r.target, r.merged, r.around
	defer func() { r.target, r.merged, r.around = target, merged, around }()
	for _, c := range conjuncts(core.Where.X) {
		if b, ok := c.(*ast.Binary); ok && b.Op.Kind == token.EQ && own == nil {
			switch {
			case inside(b.X) && outside(b.Y):
				own, other = b.X, b.Y
				continue
			case inside(b.Y) && outside(b.X):
				own, other = b.Y, b.X
				continue
			}
		}
		if slices.ContainsFunc(columnRefs(c), func(ref *ast.ColumnRef) bool { return outside(ref) }) {
			return formula{}, false
		}
		r.enter()
		r.target = key
		rest = append(rest, r.condition(c, true))
		r.target, r.merged, r.around = target, merged, around
	}
	if own == nil {
		return formula{}, false
	}
	x := r.value(other, false, false)
	r.enter()
	r.target = key
	y := r.value(own, false, false)
	if !want && r.bug != RewriteNotInNull {
		rest = append([]formula{leaf(true, y, " ", r.word("is not null"))}, rest...)
	}
	list := join("(", r.word("select"), " ", y, " ", r.word("from"), " ", r.fromSource(core.From.Items[0]))
	if len(rest) > 0 {
		list = join(list, " ", r.word("where"), " ", r.joined(token.And, rest...).text)
	}
	list = join(list, ")")
	if want {
		return leaf(false, x, " ", r.word("in"), " ", list), true
	}
	if r.bug == RewriteNotInNull {
		return leaf(false, x, " ", r.word("not in"), " ", list), true
	}
	return r.joined(token.Or, leaf(true, x, " ", r.word("is null")), leaf(false, x, " ", r.word("not in"), " ", list)), true
}
