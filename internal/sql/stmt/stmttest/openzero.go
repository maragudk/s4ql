package stmttest

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// OpenZeros has SQLite tell whether the order of the rows decides between 0.0 and -0.0 in what a statement returns or
// stores, where s4ql fails. The answer of [OpenZeros.Text] in some order of the rows then differs from that in another in the sign
// of a zero alone.
type OpenZeros struct {
	src     string
	columns func(table string) []TableColumn
	// Ordered is whether the rows of the texts have an order, which counts. Those that an INSERT stores have none.
	Ordered bool
	// Counts reports whether the result column at the position is returned, or stored in a column of type REAL. The
	// columns that are not are those that tell the rows of an UPDATE apart.
	Counts func(position int) bool
	// Subqueries is the number of the subqueries of a DO UPDATE. What it stores is not told of a statement
	// where the order decides the zero of one.
	Subqueries int
	// Conflicts is whether the statement has an ON CONFLICT. Of two rows of one key it then stores the first, or the last of a DO UPDATE.
	Conflicts bool
}

// OpenZerosOf the statement src with the arguments args, on tables whose columns columns gives. ok is false for a
// statement in which no value is -0.0, or no rows with equal values come together.
func OpenZerosOf(src string, args []any, columns func(table string) []TableColumn) (z OpenZeros, ok bool) {
	e := editsOf(src)
	if e == nil || !negativeZeros(e.root, args) || !meetsRows(e.root) {
		return OpenZeros{}, false
	}
	z = OpenZeros{src: src, columns: columns}
	real := func(table ast.Token, name string) bool {
		return slices.ContainsFunc(columns(unquoted(table.Text)), func(c TableColumn) bool {
			return strings.EqualFold(c.Name, name) && strings.EqualFold(c.Type, "real")
		})
	}
	switch s := e.root.Cmd.(type) {
	case *ast.SelectCmd:
		by := lastOrder(s.Select)
		z.Ordered = by != nil && !strings.Contains(strings.ToLower(e.text(by.Bounds())), "random")
		z.Counts = func(int) bool { return true }
	case *ast.Insert:
		if s.Select == nil {
			return OpenZeros{}, false
		}
		var reals []bool
		if s.Columns != nil {
			for _, name := range s.Columns.Names {
				reals = append(reals, real(s.Table.Name.Name, unquoted(name.Text)))
			}
		} else {
			for _, c := range columns(unquoted(s.Table.Name.Name.Text)) {
				reals = append(reals, strings.EqualFold(c.Type, "real"))
			}
		}
		z.Counts = func(i int) bool { return i < len(reals) && reals[i] }
		z.Subqueries, z.Conflicts = len(updated(s)), len(s.Upserts) > 0
	case *ast.Update:
		width := len(columns(unquoted(s.Table.Name.Name.Text)))
		var reals []bool
		for _, a := range s.Assignments {
			reals = append(reals, real(s.Table.Name.Name, unquoted(a.Column.Text)))
		}
		z.Counts = func(i int) bool { return i >= width && i-width < len(reals) && reals[i-width] }
	default:
		return OpenZeros{}, false
	}
	return z, true
}

// ZeroOrder is what SQLite says of the zeros of a statement: see [OpenZeros.Judge].
type ZeroOrder struct {
	// Due is whether the order of the rows decides the sign of a zero that the statement returns or stores.
	Due bool
	// Unsure is whether that is not told: SQLite fails for some order of the rows, or a DO UPDATE has a subquery with such
	// a zero, whose value may not be stored, or two rows that can have one key differ in the sign of a zero.
	Unsure bool
}

// OpenZeroPragmas are the statements for SQLite before [OpenZeros.Judge], and those after it if back. An index that SQLite makes for a
// join has the rows of one key in the order of their other columns, whatever the order of the text.
func OpenZeroPragmas(back bool) []string {
	return []string{fmt.Sprintf("pragma automatic_index = %v", map[bool]string{false: "off", true: "on"}[back])}
}

// Judge runs the texts of the statement in as many orders of the rows, and compares the signs of their zeros. query gives the
// rows of a select in SQLite, the texts of its values, and false where it fails, or where SQLite does not prepare
// it, which only an optional one may not. positive and negative are the texts of 0.0 and -0.0.
func (z OpenZeros) Judge(orders int, positive, negative string, query func(text string, optional bool) ([][]string, bool)) ZeroOrder {
	base, ok := query(z.Text(0), false)
	out := ZeroOrder{Unsure: !ok}
	zeros := out.Unsure || slices.ContainsFunc(base, func(row []string) bool { return slices.Contains(row, positive) || slices.Contains(row, negative) })
	if !zeros && z.Subqueries == 0 {
		return ZeroOrder{}
	}
	if z.Conflicts {
		seen := map[string]string{}
		for _, row := range base {
			signed := strings.Join(row, ",")
			unsigned := unsignedRow(row, positive, negative)
			out.Unsure = out.Unsure || seen[unsigned] != "" && seen[unsigned] != signed
			seen[unsigned] = signed
		}
	}
	subqueries := make([][][]string, z.Subqueries)
	for i := range subqueries {
		subqueries[i], _ = query(z.Subquery(i, 0), true)
	}
	for run := 1; run <= orders && !out.Due; run++ {
		rows, ran := query(z.Text(run), false)
		varies, same := zerosVary(base, rows, z.Ordered, positive, negative, z.Counts)
		out.Due = ok && ran && same && varies
		out.Unsure = out.Unsure || !ran || !same
		for i, of := range subqueries {
			if rows, ran := query(z.Subquery(i, run), true); ran {
				varies, same := zerosVary(of, rows, true, positive, negative, func(int) bool { return true })
				out.Unsure = out.Unsure || varies || !same
			}
		}
	}
	return out
}

// unsignedRow gives the values of the row with 0.0 in place of -0.0.
func unsignedRow(row []string, positive, negative string) string {
	values := slices.Clone(row)
	for i, v := range values {
		if v == negative {
			values[i] = positive
		}
	}
	return strings.Join(values, ",")
}

// zerosVary reports whether two answers of a select differ in the sign of a zero of a column that counts, and same whether they are
// the same rows else, in their order if ordered.
func zerosVary(a, b [][]string, ordered bool, positive, negative string, counts func(position int) bool) (varies, same bool) {
	if len(a) != len(b) {
		return false, false
	}
	unsigned := func(row []string) string { return unsignedRow(row, positive, negative) }
	if !ordered {
		byRow := func(a, b []string) int {
			return cmp.Or(strings.Compare(unsigned(a), unsigned(b)), slices.Compare(a, b))
		}
		a, b = slices.SortedFunc(slices.Values(a), byRow), slices.SortedFunc(slices.Values(b), byRow)
	}
	for i := range a {
		if unsigned(a[i]) != unsigned(b[i]) {
			return false, false
		}
		for j, v := range a[i] {
			varies = varies || v != b[i][j] && counts(j)
		}
	}
	return varies, true
}

// Text gives the statement as a select of the rows that it returns or stores, with the rows of each table and of each
// subquery in FROM, and the arms of each compound, in an order that run draws, and as they come for run 0. A UNION
// shows the zero of its last arm, whatever the order of the rows. A group that a single min or max stands for has a second one, so
// that SQLite takes its key from any of its rows.
func (z OpenZeros) Text(run int) string {
	e := z.edits(run)
	with := func(w *ast.With) string {
		if w == nil {
			return ""
		}
		return e.text(w.Bounds()) + " "
	}
	switch s := e.root.Cmd.(type) {
	case *ast.Insert:
		return with(s.With) + e.text(s.Select.Bounds())
	case *ast.Update:
		table := s.Table.Name.Name.Text
		if s.Table.Alias.Present() {
			table = s.Table.Alias.Text
		}
		// A name such as raise stands alone as that of a table, and not before a dot.
		text := with(s.With) + "select " + Quote(dequoteAny(table)) + ".*"
		for _, a := range s.Assignments {
			text += ", " + e.text(a.X.Bounds())
		}
		text += " from " + e.text(s.Table.Bounds())
		if s.Where != nil {
			text += " " + e.text(s.Where.Bounds())
		}
		return text
	default:
		return e.text(e.root.Cmd.Bounds())
	}
}

// Subquery is [OpenZeros.Text] of the subquery i of a DO UPDATE, alone.
func (z OpenZeros) Subquery(i, run int) string {
	e := z.edits(run)
	return "select " + e.text(updated(e.root.Cmd.(*ast.Insert))[i].Bounds())
}

// updated gives the subqueries of the DO UPDATE of the insert s.
func updated(s *ast.Insert) []*ast.Subquery {
	var all []*ast.Subquery
	for _, u := range s.Upserts {
		for _, a := range u.Assignments {
			ast.Walk(a.X, func(n ast.Node) bool {
				q, ok := n.(*ast.Subquery)
				if ok {
					all = append(all, q)
				}
				return !ok
			})
		}
	}
	return all
}

// edits of the statement for the run.
func (z OpenZeros) edits(run int) *edits {
	e := editsOf(z.src)
	e.columns = z.columns
	e.secondExtremum()
	if run > 0 {
		e.shuffle(e.root, nil, &turns{state: uint64(run)})
	}
	return e
}

// shuffle the rows of the tables and the subqueries in FROM in n, and the arms of its compounds, as r draws. ctes are the names of the
// common table expressions in the scope of n.
func (e *edits) shuffle(n ast.Node, ctes []string, r *turns) {
	order := func() string { return anyOrderOf(r) }
	shuffled := func(s *ast.Select) {
		e.replace(s.Bounds(), "select * from ("+e.text(s.Bounds())+")"+order())
	}
	var with *ast.With
	switch s := n.(type) {
	case *ast.Select:
		with = s.With
	case *ast.Insert:
		with = s.With
	case *ast.Update:
		with = s.With
	}
	if with != nil {
		ctes = slices.Clone(ctes)
		for _, c := range with.CTEs {
			e.shuffle(c.Select, ctes, r)
			shuffled(c.Select)
			ctes = append(ctes, unquoted(c.Name.Text))
		}
	}
	for _, c := range ast.Children(n) {
		if _, ok := c.(*ast.With); !ok {
			e.shuffle(c, ctes, r)
		}
	}
	switch n := n.(type) {
	case *ast.FromItem:
		switch s := n.Source.(type) {
		case *ast.SubquerySource:
			shuffled(s.Select)
		case *ast.TableSource:
			if name := unquoted(s.Name.Name.Text); !slices.Contains(ctes, name) && name != SchemaTable && name != "sqlite_schema" {
				text := "(select * from " + e.text(s.Bounds()) + order() + ")"
				if !n.Alias.Present() {
					text += " as " + s.Name.Name.Text
				}
				e.replace(s.Bounds(), text)
				if n.Indexed != nil {
					e.replace(n.Indexed.Bounds(), "")
				}
			}
		}
	case *ast.Select:
		if len(n.Compounds) > 0 {
			e.shuffleArms(n, r)
		} else {
			e.shuffleResults(n, r)
		}
	}
}

// turns are numbers in [0, n) that a run fixes, by the generator SplitMix64.
type turns struct{ state uint64 }

func (o *turns) number(n int) int {
	o.state += 0x9e3779b97f4a7c15
	z := o.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

// permuted gives the numbers in [0, n) in an order.
func (o *turns) permuted(n int) []int {
	all := make([]int, n)
	for i := range all {
		j := o.number(i + 1)
		all[i], all[j] = all[j], i
	}
	return all
}

// anyOrderOf gives an ORDER BY of rows that r draws, at the end of a select from a subquery.
func anyOrderOf(r *turns) string {
	return fmt.Sprintf(" order by (row_number() over () * %v + %v) %% 10007 limit -1", 1+r.number(10006), r.number(10007))
}

// negativeZeros reports whether an operator of the statement can give -0.0, or an argument is one. No column holds it.
func negativeZeros(root ast.Node, args []any) bool {
	found := slices.ContainsFunc(args, func(a any) bool {
		f, ok := a.(float64)
		return ok && f == 0 && math.Signbit(f)
	})
	ast.Walk(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Unary:
			_, literal := n.X.(*ast.Literal)
			found = found || n.Op.Kind == token.Minus && literal
		case *ast.Binary:
			found = found || slices.Contains([]string{"*", "/", "->>"}, n.Op.Text)
		case *ast.Cast:
			found = true
		case *ast.FuncCall:
			found = found || unquoted(n.Name.Text) == "avg"
		}
		return !found
	})
	return found
}

// meetsRows reports whether rows with equal values come together in the statement.
func meetsRows(root ast.Node) bool {
	found := false
	ast.Walk(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SimpleSelect:
			found = found || n.Distinct.Present() || n.GroupBy != nil || n.OrderBy != nil || n.Limit != nil
		case *ast.Compound:
			found = true
		case *ast.FuncCall:
			found = found || n.Over != nil || extremum(n)
		}
		return !found
	})
	return found
}

// extremum reports whether the call is an aggregate min or max.
func extremum(n *ast.FuncCall) bool {
	return n.Over == nil && len(n.Args) == 1 && slices.Contains([]string{"min", "max"}, unquoted(n.Name.Text))
}

// lastOrder is the ORDER BY of the select s, which stands after its last arm, or nil.
func lastOrder(s *ast.Select) *ast.OrderBy {
	core := s.First
	if n := len(s.Compounds); n > 0 {
		core = s.Compounds[n-1].Core
	}
	if c, ok := core.(*ast.SimpleSelect); ok {
		return c.OrderBy
	}
	return nil
}

// secondExtremum has each select with a GROUP BY and a single min or max compute two more, of a constant, in its HAVING.
func (e *edits) secondExtremum() {
	ast.Walk(e.root, func(n ast.Node) bool {
		core, ok := n.(*ast.SimpleSelect)
		if !ok || core.GroupBy == nil {
			return true
		}
		calls := 0
		var count func(n ast.Node)
		count = func(n ast.Node) {
			if _, ok := n.(*ast.Select); ok {
				return
			}
			if c, ok := n.(*ast.FuncCall); ok && extremum(c) {
				calls++
			}
			for _, c := range ast.Children(n) {
				count(c)
			}
		}
		count(core)
		if calls == 0 {
			return true
		}
		const both = "min(0) = 0 and max(0) = 0"
		if core.Having != nil {
			at := core.Having.X.Bounds()
			e.replace(ast.Span{Start: at.Start, End: at.Start}, "(")
			e.replace(ast.Span{Start: at.End, End: at.End}, ") and "+both)
		} else {
			at := core.GroupBy.Bounds().End
			e.replace(ast.Span{Start: at, End: at}, " having "+both)
		}
		return true
	})
}

// shuffleArms puts the arms of the compound s, and the rows of each, in an order that r draws: those before its last UNION, which gives
// every row once, and those of the UNION ALL after it.
func (e *edits) shuffleArms(s *ast.Select, r *turns) {
	cores := []ast.SelectCore{s.First}
	last := 0
	for i, c := range s.Compounds {
		cores = append(cores, c.Core)
		if strings.ToLower(c.Op.Text) != "union" {
			return
		}
		if !c.All.Present() {
			last = i + 1
		}
	}
	at := ast.Span{Start: cores[0].Bounds().Start, End: s.Bounds().End}
	var arms []string
	tail := ""
	for i, c := range cores {
		span := c.Bounds()
		if core, ok := c.(*ast.SimpleSelect); ok && i == len(cores)-1 {
			if core.OrderBy != nil {
				span.End = core.OrderBy.Bounds().Start
			} else if core.Limit != nil {
				span.End = core.Limit.Bounds().Start
			}
			if span.End < at.End {
				if core.OrderBy != nil {
					e.byPosition(core.OrderBy, cores)
				}
				tail = " " + e.text(ast.Span{Start: span.End, End: at.End})
			}
		}
		arms = append(arms, e.text(span))
	}
	// The first arm names the columns.
	text := "select * from (" + arms[0] + ") where 0"
	for i := range arms {
		arms[i] = "select * from (select * from (" + arms[i] + ")" + anyOrderOf(r) + ")"
	}
	before, after := arms[:0:0], arms
	if last > 0 {
		before, after = arms[:last+1], arms[last+1:]
	}
	for _, i := range r.permuted(len(before)) {
		text += " union " + before[i]
	}
	for _, i := range r.permuted(len(after)) {
		text += " union all " + after[i]
	}
	if tail != "" {
		// SQLite merges the arms of an ORDER BY, and gives the rows of an earlier one first where they tie.
		text = "select * from (select * from (" + text + ")" + anyOrderOf(r) + ")"
	}
	e.replace(at, text+tail)
}

// shuffleResults puts the rows that the select s with groups or a window function sorts by result columns in an order that r draws. SQLite
// gives them in that of the groups, or of the window, where they tie, whatever the order of the rows that it reads.
func (e *edits) shuffleResults(s *ast.Select, r *turns) {
	core, ok := s.First.(*ast.SimpleSelect)
	if !ok || core.OrderBy == nil {
		return
	}
	sorted := core.GroupBy != nil
	for _, c := range core.Columns {
		if c.Expr == nil {
			continue
		}
		ast.Walk(c.Expr, func(n ast.Node) bool {
			f, call := n.(*ast.FuncCall)
			sorted = sorted || call && f.Over != nil
			return !sorted
		})
	}
	if !sorted {
		return
	}
	results, with := "*", ""
	if others := e.byPosition(core.OrderBy, []ast.SelectCore{core}); others != nil {
		var ok bool
		if results, with, ok = e.addResults(core, others); !ok {
			return
		}
	}
	at := core.OrderBy.Bounds().Start
	rows := e.text(ast.Span{Start: core.Bounds().Start, End: at})
	if with != "" {
		rows = "with " + with + " as (" + rows + ") select * from s4ql_q"
	}
	e.replace(ast.Span{Start: core.Bounds().Start, End: at}, "select "+results+" from (select * from ("+rows+")"+anyOrderOf(r)+") ")
}

// addResults gives the select core each term, which its ORDER BY has, as a result column more, has the ORDER BY name that, and gives the
// results of a select of the others alone, over a common table expression of the head with. ok is false where it cannot: a DISTINCT
// compares each column, and a term can name a result.
func (e *edits) addResults(core *ast.SimpleSelect, terms []ast.Expr) (results, with string, ok bool) {
	var names, aliases, shown []string
	for i, c := range core.Columns {
		if c.Expr == nil {
			return "", "", false
		}
		name := fmt.Sprintf("s4ql_c%v", i)
		names = append(names, name)
		aliases = append(aliases, strings.ToLower(dequoteAny(c.Alias.Text)))
		if of, column := c.Expr.(*ast.ColumnRef); c.Alias.Present() {
			name += " as " + c.Alias.Text
		} else if column {
			name += " as " + of.Column.Text
		}
		shown = append(shown, name)
	}
	ok = !core.Distinct.Present()
	for _, x := range terms {
		ast.Walk(x, func(n ast.Node) bool {
			c, name := n.(*ast.ColumnRef)
			ok = ok && (!name || c.Table.Present() || !slices.Contains(aliases, strings.ToLower(dequoteAny(c.Column.Text))))
			return ok
		})
	}
	if !ok {
		return "", "", false
	}
	more := ""
	for i, x := range terms {
		name := fmt.Sprintf("s4ql_o%v", i)
		names = append(names, name)
		more += ", " + e.text(x.Bounds())
		e.replace(x.Bounds(), name)
	}
	end := core.Columns[len(core.Columns)-1].Bounds().End
	e.replace(ast.Span{Start: end, End: end}, more)
	return strings.Join(shown, ", "), "s4ql_q(" + strings.Join(names, ", ") + ")", true
}

// byPosition gives each term of by, the ORDER BY of a compound of the arms cores, that is the name or the expression of a result column
// of an arm by the position of the column, and gives the others. The names in the arms are not known around them, but for
// those of the first.
func (e *edits) byPosition(by *ast.OrderBy, cores []ast.SelectCore) (others []ast.Expr) {
	spelled := func(x ast.Expr) string {
		if c, ok := x.(*ast.ColumnRef); ok {
			return strings.ToLower(dequoteAny(c.Column.Text))
		}
		var words []string
		span := x.Bounds()
		for _, t := range token.Tokens(e.src[span.Start:span.End]) {
			if t.Kind != token.Space && t.Kind != token.Comment {
				words = append(words, strings.ToLower(dequoteAny(t.Text(e.src[span.Start:span.End]))))
			}
		}
		return strings.Join(words, " ")
	}
	for _, term := range by.Terms {
		if _, ok := term.X.(*ast.Literal); ok {
			continue
		}
		name, table, found := "", "", false
		if c, ok := term.X.(*ast.ColumnRef); ok && c.Table.Present() {
			table = strings.ToLower(dequoteAny(c.Table.Text))
		}
		if c, ok := term.X.(*ast.ColumnRef); ok && !c.Table.Present() {
			name = spelled(c)
		}
		for _, core := range cores {
			columns := e.shown(core, spelled)
			position := slices.IndexFunc(columns, func(c shownColumn) bool { return name != "" && c.name == name })
			if position == -1 {
				position = slices.IndexFunc(columns, func(c shownColumn) bool {
					return c.of == spelled(term.X) && (table == "" || c.table == "" || c.table == table)
				})
			}
			if position != -1 {
				e.replace(term.X.Bounds(), fmt.Sprint(position+1))
				found = true
				break
			}
		}
		if !found {
			others = append(others, term.X)
		}
	}
	return others
}

// shownColumn is a result column: its name, or "" where it has none of its own, its expression as it is spelled, and the table or the
// alias of that where it names one, or "".
type shownColumn struct{ name, of, table string }

// named gives the name that an item of FROM has for its columns.
func named(i *ast.FromItem) string {
	if of, ok := i.Source.(*ast.TableSource); ok && !i.Alias.Present() {
		return strings.ToLower(dequoteAny(of.Name.Name.Text))
	}
	return strings.ToLower(dequoteAny(i.Alias.Text))
}

// shown gives the result columns of the core. A * stands for those of each table and of each subquery in FROM, or of the one that it names.
func (e *edits) shown(core ast.SelectCore, spelled func(ast.Expr) string) []shownColumn {
	s, ok := core.(*ast.SimpleSelect)
	if !ok {
		return nil
	}
	var all []shownColumn
	for _, r := range s.Columns {
		if r.Expr != nil {
			c := shownColumn{of: spelled(r.Expr)}
			if of, ok := r.Expr.(*ast.ColumnRef); ok {
				c.name, c.table = c.of, strings.ToLower(dequoteAny(of.Table.Text))
				if c.table == "" && s.From != nil && len(s.From.Items) == 1 {
					c.table = named(s.From.Items[0])
				}
			}
			if r.Alias.Present() {
				c.name = strings.ToLower(dequoteAny(r.Alias.Text))
			}
			all = append(all, c)
			continue
		}
		if s.From == nil {
			return nil
		}
		for _, i := range s.From.Items {
			table := named(i)
			if r.Table.Present() && strings.ToLower(dequoteAny(r.Table.Text)) != table {
				continue
			}
			switch of := i.Source.(type) {
			case *ast.SubquerySource:
				for _, c := range e.shown(of.Select.First, spelled) {
					all = append(all, shownColumn{name: c.name, of: c.name, table: table})
				}
			case *ast.TableSource:
				columns := e.columns(unquoted(of.Name.Name.Text))
				if columns == nil {
					// A common table expression, whose columns nothing here tells.
					return nil
				}
				for _, c := range columns {
					all = append(all, shownColumn{name: strings.ToLower(c.Name), of: strings.ToLower(c.Name), table: table})
				}
			}
		}
	}
	return all
}
