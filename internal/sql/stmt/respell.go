package stmt

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/token"
)

// Rewrite is a statement to write in place of one that [Check] refuses, which gives the same rows, with the
// same types and in an order that the refused one promises too.
type Rewrite struct {
	// SQL of the statement, or "" where the pass knows none. It holds the literals of the refused statement.
	SQL string

	// Arguments of the statement, by the numbers and the names of the parameters of the refused one, such as
	// "2, 1" or ":name, :id", or "" where they are those of the refused one in their order.
	Arguments string

	// If says what must hold for the statement to give the same rows, or is "" if nothing must.
	If string

	// Then is what the statement is refused for in turn, with its advice, or "" if the pass takes it.
	Then string
}

// rewriteStart is how the text of a [Rewrite] starts.
const rewriteStart = "write this statement, which gives the same rows"

// maxRewrite is the most bytes of a statement that a message holds, and that respell reads.
const maxRewrite = 20_000

// respell gives a statement that means the same as the one of src, without the forms that are other
// spellings of supported ones, for the refusal of it, or the zero Rewrite if it knows none. Each rule of the
// [respeller] gives the same value for every content of the tables, and [Rewrite.If] says what else must hold.
func respell(src string, refused *NotSupportedError) Rewrite {
	rewrite, _ := respellWith(src, refused, 0)
	return rewrite
}

// respellWith is [respell] with the planted bug, or without one for 0. The error is that of a text that the
// rules gave and that is no statement, which no text should give.
func respellWith(src string, refused *NotSupportedError, bug RewriteBug) (Rewrite, error) {
	if strings.Contains(refused.What, ":\n") {
		// It names a statement of its own.
		return Rewrite{}, nil
	}
	if len(src) > maxRewrite {
		return Rewrite{}, nil
	}
	tree, tail, err := parser.ParseAt(src, 0, len(src))
	if err != nil || tree == nil || firstToken(src, tail) < len(src) {
		return Rewrite{}, nil
	}
	if tree.Explain.Present() || tree.Cmd == nil {
		return Rewrite{}, nil
	}
	switch tree.Cmd.(type) {
	case *ast.SelectCmd, *ast.Insert, *ast.Update, *ast.Delete:
	default:
		return Rewrite{}, nil
	}
	r := &respeller{src: src, tokens: ast.AllTokens(tree), numbers: map[int]parameter{}, bug: bug}
	if !r.number() {
		return Rewrite{}, nil
	}
	ast.Walk(tree, func(n ast.Node) bool {
		if with, ok := n.(*ast.With); ok && len(with.CTEs) > 0 {
			r.with = true
		}
		if c, ok := n.(*ast.ResultColumn); ok && c.Alias.Present() && (nameKey(c.Alias) == "true" || nameKey(c.Alias) == "false") {
			r.truthful = true
		}
		return true
	})
	out := r.node(tree.Cmd)
	if r.failed || len(out.sql) > maxRewrite || out.sql == src[tree.Cmd.Bounds().Start:tree.Cmd.Bounds().End] {
		return Rewrite{}, nil
	}
	w := Rewrite{SQL: out.sql, Arguments: r.order(out.arguments), If: strings.Join(r.conditions, ", and ")}
	if bug == RewriteArgumentsAsBefore {
		w.Arguments = ""
	}
	if r.placeholder {
		return w, nil
	}
	_, _, err = statementAt(out.sql, 0)
	if err == nil {
		return w, nil
	}
	next, ok := err.(*NotSupportedError)
	if !ok {
		return Rewrite{}, fmt.Errorf("%w: %v", err, out.sql)
	}
	if next.What == refused.What {
		// The rules did not reach the form that is refused.
		return Rewrite{}, nil
	}
	w.Then = next.reason()
	if name, _, ok := strings.Cut(w.Then, "; "); ok && strings.Contains(w.Then, ":\n") {
		w.Then = name + ", whose message holds the statement to write"
	}
	return w, nil
}

// String of the advice to write the statement, or "" if there is none.
func (w Rewrite) String() string {
	if w.SQL == "" {
		return ""
	}
	s := rewriteStart
	if w.If != "" {
		s += " " + w.If
	}
	if w.Arguments != "" {
		s += ", with the arguments in the order " + w.Arguments
	}
	if w.Then != "" {
		s += "; it is refused in turn for " + w.Then
	}
	return s + ":\n" + w.SQL + "\n"
}

// respeller of a statement: a pass over its tree that gives its text with other spellings.
type respeller struct {
	src    string
	tokens []ast.Token
	// numbers of the parameters by their offsets.
	numbers map[int]parameter
	named   bool
	// with is that the statement has a common table expression, whose names hide those of tables.
	with bool
	// target is the key of the name by which an UPDATE, a DELETE, or a DO UPDATE names its table, or "".
	target string
	// dropped is the key of the alias of the table that an UPDATE or a DELETE writes, which the rewrite does not
	// have, or "".
	dropped string
	// merged are the keys of the columns that USING merges, each with the name of the table whose it is.
	merged map[string]string
	// around are the keys of the columns that USING merges in the queries around the one being read.
	around map[string]bool
	// arms has the keys of the names of the values in the arms of a compound select up to the one being read, each
	// with whether the rewrite spells it differently in the first arm that has it: a column that USING merges or that
	// has a plus or a collation, or the text of a value, which becomes its alias.
	arms map[string]bool
	// truthful is that a select names a column true or false, which hides the value.
	truthful bool
	// aliases of the select list being read, by which ORDER BY names its columns: the expression of each by its
	// key, the first of several.
	aliases map[string]ast.Expr
	// inner is that the select list being read is one whose names nothing reads.
	inner bool
	// nested is that a subquery or a common table expression is being read.
	nested bool

	bug         RewriteBug
	conditions  []string
	placeholder bool
	failed      bool
	// visits of expressions.
	visits int
}

// stops counts a visit of an expression, and reports whether the rules are to give up: each reads some
// expressions more than once, which doubles the text and the time for each level of nesting.
func (r *respeller) stops() bool {
	r.visits++
	if r.visits > 20_000 {
		r.failed = true
	}
	return r.failed
}

// RewriteBug is a planted bug of the rewrites, to give a wrong one on purpose.
type RewriteBug int

// The planted bugs.
const (
	// RewriteBetweenOpen leaves the upper end out of a BETWEEN.
	RewriteBetweenOpen RewriteBug = iota + 1
	// RewriteNotKeepsAnd gives NOT over AND and OR its opposite sides, and leaves the operator.
	RewriteNotKeepsAnd
	// RewriteIsWithoutNull writes IS of two values as = alone, and IS NOT as <>.
	RewriteIsWithoutNull
	// RewriteArgumentsAsBefore does not say that the arguments change their order.
	RewriteArgumentsAsBefore
	// RewriteOffsetShort skips a row less than OFFSET.
	RewriteOffsetShort
	// RewriteConditionElse gives a condition as a value 0 where it is NULL.
	RewriteConditionElse
	// RewriteCollateOnce folds the letters of the left side of a comparison with NOCASE alone.
	RewriteCollateOnce
	// RewriteRightInner writes a RIGHT JOIN as a JOIN.
	RewriteRightInner
	// RewriteNullsUsual leaves NULLS FIRST and NULLS LAST out of an ORDER BY.
	RewriteNullsUsual
)

// PlantRewrite gives err, the error of [Check] for the text src, with the rewrite that the planted bug gives, if
// it has one.
func PlantRewrite(src string, err error, bug RewriteBug) error {
	refused, ok := err.(*NotSupportedError)
	if !ok || refused.Rewrite.SQL == "" {
		return err
	}
	planted := *refused
	if planted.Rewrite, _ = respellWith(src, refused, bug); planted.Rewrite.SQL == "" {
		return err
	}
	return &planted
}

// parameter of a statement: its number in SQLite, and its text if it is named.
type parameter struct {
	number int
	name   string
}

// spelled is a text with the parameters in it, in its order.
type spelled struct {
	sql       string
	arguments []parameter
	// atom is that it needs no parentheses as an operand.
	atom bool
}

// join of texts and [spelled] texts.
func join(parts ...any) spelled {
	var s spelled
	for _, p := range parts {
		switch p := p.(type) {
		case string:
			s.sql += p
		case spelled:
			s.sql += p.sql
			s.arguments = append(s.arguments, p.arguments...)
		default:
			panic(fmt.Sprintf("unexpected part %T", p))
		}
	}
	return s
}

// number the parameters as SQLite does: a ? has the number after the highest one before it, a ?5 has its own,
// and a named one that of the same name before it, or else the number after the highest one.
func (r *respeller) number() bool {
	highest := 0
	names := map[string]int{}
	for _, t := range r.tokens {
		if t.Kind != token.Variable {
			continue
		}
		p := parameter{}
		switch {
		case t.Text == "?":
			highest++
			p.number = highest
		case t.Text[0] == '?':
			n, err := strconv.Atoi(t.Text[1:])
			if err != nil || n < 1 || n > 32766 {
				return false
			}
			p.number = n
			highest = max(highest, n)
		default:
			if strings.ContainsAny(t.Text, "(), ") {
				return false
			}
			if names[t.Text] == 0 {
				highest++
				names[t.Text] = highest
			}
			p.number, p.name = names[t.Text], t.Text
			r.named = true
		}
		r.numbers[t.Offset] = p
	}
	return true
}

// order of the arguments of the rewrite, or "" if it is that of the refused statement, whose parameters are all
// without a name then.
func (r *respeller) order(arguments []parameter) string {
	highest := 0
	for _, p := range r.numbers {
		highest = max(highest, p.number)
	}
	same := !r.named && len(arguments) == highest
	var order []string
	for i, p := range arguments {
		same = same && p.number == i+1
		order = append(order, cmp.Or(p.name, fmt.Sprint(p.number)))
	}
	if same {
		return ""
	}
	return cmp.Or(strings.Join(order, ", "), "none")
}

// word gives the keyword in the case of the first word of the statement.
func (r *respeller) word(keyword string) string {
	if first := r.tokens[0].Text; first == strings.ToUpper(first) {
		return strings.ToUpper(keyword)
	}
	return keyword
}

// given adds what must hold for the rewrite.
func (r *respeller) given(condition string) {
	if !slices.Contains(r.conditions, condition) {
		r.conditions = append(r.conditions, condition)
	}
}

// fail gives up on the statement: it has a form that a rule would change into another meaning.
func (r *respeller) fail() spelled {
	r.failed = true
	return spelled{}
}

// source of the statement from one offset to another, which holds no parameter.
func (r *respeller) source(from, to int) string { return r.src[from:to] }

// name of a table, a column, or an alias: a bare one or one in double quotes.
func (r *respeller) name(t ast.Token) string {
	if quotingName(t) == "" {
		if slices.Contains([]string{"current_date", "current_time", "current_timestamp", "cast", "raise", "true", "false"}, asciiLower(t.Text)) {
			// A name after a table or AS, which is a value, or begins one, where it stands alone.
			return quoteName(t.Text)
		}
		return t.Text
	}
	name := unquote(t)
	if kind, n := token.Next(name); kind == token.ID && n == len(name) && !isWord(t, "") && name[0] < 0x80 {
		if lower := asciiLower(name); lower != "true" && lower != "false" {
			return name
		}
	}
	return quoteName(name)
}

// quoteName in double quotes.
func quoteName(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// copied is the text of n, each child of it as [respeller.node] gives it, or as with gives it for that child.
func (r *respeller) copied(n ast.Node, with map[ast.Node]spelled) spelled {
	return r.copiedWithout(n, with, nil)
}

// copiedWithout is [respeller.copied] without the tokens and the children for which leave reports true, and
// without the space before each.
func (r *respeller) copiedWithout(n ast.Node, with map[ast.Node]spelled, leave func(from int) bool) spelled {
	type part struct {
		from, to int
		text     spelled
	}
	var parts []part
	for _, t := range ast.Tokens(n) {
		text := t.Text
		if named(n) {
			text = r.name(t)
		}
		parts = append(parts, part{t.Offset, t.End(), spelled{sql: text}})
	}
	for _, c := range ast.Children(n) {
		b := c.Bounds()
		if b.Start == b.End {
			continue
		}
		p := part{from: b.Start, to: b.End}
		if leave == nil || !leave(b.Start) {
			text, ok := with[c]
			if !ok {
				text = r.node(c)
			}
			p.text = text
		}
		parts = append(parts, p)
	}
	slices.SortFunc(parts, func(a, b part) int { return a.from - b.from })
	var out spelled
	at := n.Bounds().Start
	for _, p := range parts {
		if leave != nil && leave(p.from) {
			at = p.to
			continue
		}
		gap := r.source(at, p.from)
		if gap == "" && out.sql != "" && p.text.sql != "" {
			// Without a space two names are one, and two signs start a comment.
			if last, next := out.sql[len(out.sql)-1], p.text.sql[0]; inWord(last) && inWord(next) || last == '-' && next == '-' {
				gap = " "
			}
		}
		if out.sql == "" {
			gap = ""
		}
		out = join(out, gap, p.text)
		at = p.to
	}
	return out
}

// named reports whether the tokens of n that are texts or names in quotes are names.
func named(n ast.Node) bool {
	switch n.(type) {
	case *ast.ColumnRef, *ast.ResultColumn, *ast.FromItem, *ast.TableSource, *ast.IDList, *ast.Assignment, *ast.TargetTable,
		*ast.CTE, *ast.ColumnName, *ast.FuncCall, *ast.WindowDef, *ast.Window, *ast.Over, *ast.TableFunction:
		return true
	}
	return false
}

// node n with its other spellings: an expression as a value, and any other node by the rules of its clause.
func (r *respeller) node(n ast.Node) spelled {
	switch n := n.(type) {
	case ast.Expr:
		return r.value(n, false, false)
	case *ast.Where:
		return join(n.Where.Text, r.source(n.Where.End(), n.X.Bounds().Start), r.condition(n.X, true).written())
	case *ast.Having:
		return join(n.Having.Text, r.source(n.Having.End(), n.X.Bounds().Start), r.condition(n.X, true).written())
	case *ast.JoinOn:
		return join(n.On.Text, r.source(n.On.End(), n.X.Bounds().Start), r.condition(n.X, true).written())
	case *ast.Filter:
		return r.copied(n, map[ast.Node]spelled{n.X: r.condition(n.X, true).text})
	case *ast.ResultColumn:
		return r.resultColumn(n)
	case *ast.TableSource:
		return spelled{sql: r.table(n.Name)}
	case *ast.TargetTable:
		text := r.table(n.Name)
		if n.Alias.Present() && r.dropped == "" {
			text += " " + r.word("as") + " " + r.name(n.Alias)
		}
		return spelled{sql: text}
	case *ast.FromItem:
		return r.fromItem(n)
	case *ast.Select:
		return r.query(n)
	case *ast.SimpleSelect:
		return r.simpleSelect(n)
	case *ast.SubquerySource:
		return r.within(false, func() spelled { return r.copied(n, nil) })
	case *ast.CTE:
		return r.within(false, func() spelled { return r.copied(n, nil) })
	case *ast.Assignment:
		return r.assignment(n)
	case *ast.GroupBy:
		for _, x := range n.Exprs {
			if turnsPosition(x, r.value(x, false, false).sql) {
				return r.fail()
			}
		}
	case *ast.Limit:
		if n.Sep.Kind == token.Comma {
			return join(n.Limit.Text, " ", r.node(n.Y), " ", r.word("offset"), " ", r.node(n.X))
		}
	case *ast.Insert:
		return r.insert(n)
	case *ast.Update:
		r.writes(n.Table, n.From == nil)
		return r.copiedWithout(n, nil, func(from int) bool { return n.Indexed != nil && from == n.Indexed.Bounds().Start })
	case *ast.Delete:
		r.writes(n.Table, true)
		return r.copiedWithout(n, nil, func(from int) bool { return n.Indexed != nil && from == n.Indexed.Bounds().Start })
	}
	return r.copied(n, nil)
}

// writes sets the name by which a statement that writes the table t alone names it, if alone.
func (r *respeller) writes(t *ast.TargetTable, alone bool) {
	if !alone {
		return
	}
	r.target = nameKey(t.Name.Name)
	if t.Alias.Present() {
		r.target = nameKey(t.Alias)
		r.dropped = r.target
	}
}

// table of the name q, without the name of the schema main, which holds every table.
func (r *respeller) table(q ast.QualifiedName) string {
	name := r.name(q.Name)
	if !q.Schema.Present() {
		return name
	}
	if r.with || nameKey(q.Schema) != "main" {
		return r.name(q.Schema) + "." + name
	}
	return name
}

// resultColumn c, with its name in SQLite as an alias if its text changes: without one, a value is named by its
// text.
func (r *respeller) resultColumn(c *ast.ResultColumn) spelled {
	if c.Expr == nil {
		return r.copied(c, nil)
	}
	value := r.value(c.Expr, true, false)
	if c.Alias.Present() {
		return join(value, " ", cmp.Or(c.As.Text, r.word("as")), " ", r.name(c.Alias))
	}
	if _, ok := r.namedAsColumn(c); ok || r.inner {
		return value
	}
	name := r.textName(c)
	if value.sql == name {
		return value
	}
	return join(value, " ", r.word("as"), " ", quoteName(name))
}

// namedAsColumn gives the column whose name the result column c has without an alias, if it is one: in a subquery
// also with a COLLATE.
func (r *respeller) namedAsColumn(c *ast.ResultColumn) (*ast.ColumnRef, bool) {
	e := withoutParentheses(c.Expr)
	if r.nested {
		e = collationless(e)
	}
	ref, ok := e.(*ast.ColumnRef)
	return ref, ok && !isTrueOrFalse(ref)
}

// textName is the name in SQLite of the result column c without an alias, a value: its text up to the token after
// it, with a comment there.
func (r *respeller) textName(c *ast.ResultColumn) string {
	start := c.Expr.Bounds().Start
	end := len(r.src)
	for _, t := range r.tokens {
		if t.Offset >= c.Expr.Bounds().End {
			end = t.Offset
			break
		}
	}
	return strings.TrimRight(r.src[start:end], " \t\n\v\f\r")
}

// fromItem i of FROM with the operator before it and the constraint after it.
func (r *respeller) fromItem(i *ast.FromItem) spelled {
	out := r.fromSource(i)
	if i.Join != nil {
		out = join(r.source(i.Join.Bounds().Start, i.Join.Bounds().End), " ", out)
	}
	if i.Constraint != nil {
		out = join(out, " ", r.node(i.Constraint))
	}
	return out
}

// fromSource is the table or the subquery of the item i of FROM, without INDEXED BY, and with AS before its
// alias.
func (r *respeller) fromSource(i *ast.FromItem) spelled {
	source := r.node(i.Source)
	if i.Alias.Present() {
		source = join(source, " ", cmp.Or(i.As.Text, r.word("as")), " ", r.name(i.Alias))
	}
	return source
}

// assignment of SET: that of a list of columns to a row as one of each column.
func (r *respeller) assignment(a *ast.Assignment) spelled {
	row, ok := a.X.(*ast.Row)
	if !ok || a.Columns == nil || len(a.Columns.Names) != len(row.Exprs) {
		return r.copied(a, nil)
	}
	var out spelled
	for i, n := range a.Columns.Names {
		if i > 0 {
			out = join(out, ", ")
		}
		out = join(out, r.name(n), " = ", r.value(row.Exprs[i], false, false))
	}
	return out
}

// insert c, with ON CONFLICT in place of OR IGNORE and of REPLACE.
func (r *respeller) insert(c *ast.Insert) spelled {
	if len(c.Upserts) > 0 {
		r.writes(c.Table, true)
	}
	resolution := asciiLower(c.Resolution.Text)
	replace := c.Insert.Kind == token.Replace || resolution == "replace"
	ignore := resolution == "ignore"
	if !replace && !ignore {
		return r.copied(c, nil)
	}
	if len(c.Upserts) > 0 || c.Select == nil || c.With != nil || replace && c.Columns == nil {
		return r.copied(c, nil)
	}
	if _, ok := c.Select.First.(*ast.Values); !ok || len(c.Select.Compounds) > 0 {
		return r.copied(c, nil)
	}
	out := join(r.word("insert into"), " ", r.node(c.Table))
	if c.Columns != nil {
		out = join(out, " (", r.node(c.Columns), ")")
	}
	out = join(out, " ", r.node(c.Select))
	if ignore {
		r.given("where a row that breaks NOT NULL is an error instead of being left out")
		out = join(out, " ", r.word("on conflict do nothing"))
	} else {
		if _, ok := c.Select.First.(*ast.Values); ok && len(c.Select.First.(*ast.Values).Rows) > 1 {
			// A row can conflict with one before it by another key.
			return r.copied(c, nil)
		}
		r.given("if no row with another primary key has a unique value of the new one, no NOT NULL column with a default is given NULL, and no row references the row ON DELETE CASCADE or ON DELETE SET NULL, " +
			"with the columns of the primary key in place of <primary key>, SET without those and with each column of the table that is not in the list too, " +
			"and DO NOTHING, which counts and returns no row, if SET has none")
		r.placeholder = true
		var set []string
		for _, n := range c.Columns.Names {
			set = append(set, r.name(n)+" = excluded."+r.name(n))
		}
		out = join(out, " ", r.word("on conflict"), " (<primary key>) ", r.word("do update set"), " ", strings.Join(set, ", "))
	}
	if c.Returning != nil {
		out = join(out, " ", r.node(c.Returning))
	}
	return out
}
