package stmttest

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// The rule of an insert of the rows of a select, as s4ql's documents give it: every refusal comes before anything is
// computed; the defaults of the first row and the parts of DO UPDATE without a column are computed; the select then gives every row,
// from the state before the statement, or its error, before the first of them is written; and the statement does what the insert
// of those rows as VALUES does, in the order in which the select gives them. With ON CONFLICT that order is SQLite's wherever two
// rows can meet, or the insert is refused, as [SelectedPlan.meets] says. So the select is judged by the models of
// selects, which give its rows in the order of the directions that the event names, and the insert by [ValuesPlan] as
// one of arguments.

// ErrSelectNotHeld is the error of [PlanSelected] for an insert whose select no model of selects holds, or whose RETURNING
// has an expression without a column, such as 1 + 2, which the insert can compute before the select.
var ErrSelectNotHeld = errors.New("no model of selects holds the insert")

// SelectedPlan is what an insert of the rows of a select does by its rule.
type SelectedPlan struct {
	// Refusals are the starts of the messages of which the insert gives one before anything is computed, or none.
	Refusals []string
	// Outcomes are what the insert can do: one where the directions of its select are known, and otherwise one for each set of
	// them that gives another.
	Outcomes []SelectedOutcome
	// Unsure is the start of the message of a refusal that s4ql can give too, where the model does not say whether
	// it does, or "".
	Unsure string

	s       *stmt.Insert
	columns []TableColumn
	table   string
	// tail is the offset of ON CONFLICT or RETURNING in the text of the insert, or 0 without either.
	tail int
}

// SelectedOutcome is what an insert does for the rows that its select gives in one order.
type SelectedOutcome struct {
	// Rows of the select, up to its error, as a [JoinQuery] writes them, and Err that error, or "".
	Rows []string
	Err  string
	// Values is the insert of the rows as VALUES, or nil where there is none of them or the insert fails before.
	Values *ValuesPlan
	// early is what fails before the select runs, or nil.
	early *ValuesPlan
	// Table holds the rows of the table after the insert, in the order of its key.
	Table []string
}

// PlanSelected of the insert s of the text src, of the rows of a select, which SQLite prepares, with the arguments args as SQLite
// binds them, in a write transaction. The function table gives a table by its name, forced is the access that the select is
// forced to, or nil, and event has the attributes of the event of the insert, or is nil where the directions of the select
// are not known. rows runs a select of the models of selects; the rest is as for [PlanValues]. The error is
// [ErrSelectNotHeld], [ErrNotHeld], or a fault of the model.
func PlanSelected(src string, s *stmt.Insert, args []any, table func(n stmt.Name) JoinTable, name string, limit int, forced *Access, event map[string]string,
	rows, query JoinQuery, run func(src string, args []any) ([]string, int64, string)) (*SelectedPlan, error) {
	if len(args) != s.Parameters() {
		return nil, fmt.Errorf("%v arguments for %v parameters", len(args), s.Parameters())
	}
	if limit <= 0 {
		limit = 1_000_000_000
	}
	if event != nil {
		event = maps.Clone(event)
		event["statement.direction"] = event["statement.insert.direction"]
	}
	p := &SelectedPlan{s: s, columns: table(s.Table).Columns, table: name, tail: tailOf(s)}
	positions, ok := p.positions()
	if !ok {
		return nil, errors.New("an insert whose columns the table does not have")
	}
	if slices.ContainsFunc(s.Returning.Results, func(r stmt.ResultColumn) bool { return computesOnce(r.Value.Expression) }) {
		return nil, ErrSelectNotHeld
	}
	values := func(given []string) (*ValuesPlan, error) {
		text, flat, bound, err := flatInsert(src, s, args, given, len(positions))
		if err != nil {
			return nil, err
		}
		n := len(flat.Rows())
		return &ValuesPlan{s: flat, flat: flat, Src: text, Args: bound, table: name, columns: p.columns, limit: limit, query: query, run: run,
			failures: make([]*Failure, n), plain: make([]bool, n)}, nil
	}
	// The insert of a row of NULL has every part of the statement but the select.
	nulls := strings.TrimSuffix(strings.Repeat("null,", len(positions)), ",")
	first, err := values([]string{nulls})
	if err != nil {
		return nil, err
	}
	p.Refusals = UpsertRefusals(name, p.columns, first.flat, first.Args, false)
	for _, core := range coresOf(s.Select) {
		if core.Always && slices.ContainsFunc(core.Results, func(r stmt.ResultColumn) bool { return r.Alias.Fold() == "true" }) {
			// SQLite tests the result column there.
			p.Refusals = append(p.Refusals, "s4ql: not supported: WHERE TRUE beside a result column named true")
		}
	}
	sel := s.Select
	if s.Conflict.Present() {
		refusal, sure := p.meets(positions, args, table, query)
		if sure && refusal != "" {
			p.Refusals = append(p.Refusals, refusal)
		} else {
			p.Unsure = refusal
		}
		if sel.Compound && (sel.Distinct || mixes(sel)) && !sel.Limited() {
			if sel, err = ascending(sel, len(positions), args, table, query); err != nil {
				return nil, err
			}
		}
	}
	outcomes, refusals, err := selectOutcomes(sel, args, table, forced, event, rows)
	if err != nil {
		return nil, err
	}
	for _, r := range refusals {
		p.Refusals = append(p.Refusals, "s4ql: not supported: "+r)
	}
	if len(p.Refusals) > 0 {
		return p, nil
	}
	early, err := first.early()
	if err != nil {
		return nil, err
	}
	for _, o := range outcomes {
		is := SelectedOutcome{Rows: o.Rows, Err: o.Err}
		switch {
		case early:
			is = SelectedOutcome{early: first}
		case o.Err != "" || len(o.Rows) == 0:
		default:
			if is.Values, err = values(o.Rows); err != nil {
				return nil, err
			}
			if rule := TypeRule(name, p.columns, is.Values.flat, is.Values.Args); rule != "" {
				return nil, fmt.Errorf("the select gives a value of another type than its column: %v", rule)
			}
			if err := is.Values.walk(); err != nil {
				return nil, err
			}
		}
		if is.Table, err = p.after(is, query, run); err != nil {
			return nil, err
		}
		p.Outcomes = append(p.Outcomes, is)
	}
	return p, nil
}

// The refusals of an insert whose rows can meet in an order that SQLite's planner decides.
const (
	meetsUnordered = "s4ql: not supported: ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet"
	meetsTied      = "s4ql: not supported: ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY"
)

// ascending is the compound s with the result columns that its ORDER BY does not have after its terms, as SQLite merges
// one with a UNION.
func ascending(s *stmt.Select, width int, args []any, table func(n stmt.Name) JoinTable, query JoinQuery) (*stmt.Select, error) {
	m, err := PlanCompound(s, args, table, nil, query)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSelectNotHeld, err)
	}
	by, err := m.order(s, make([]string, width))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSelectNotHeld, err)
	}
	full := *s
	full.OrderBy = nil
	for _, o := range by {
		full.OrderBy = append(full.OrderBy, stmt.OrderColumn{Position: o.column + 1, Descending: o.descending})
	}
	for i := range width {
		if !slices.ContainsFunc(by, func(o compoundTerm) bool { return o.column == i }) {
			full.OrderBy = append(full.OrderBy, stmt.OrderColumn{Position: i + 1})
		}
	}
	return &full, nil
}

// randomBytes is a call of randomblob with its length.
var randomBytes = regexp.MustCompile(`(?i)randomblob\((\d+)\)`)

// meets is the message with which s4ql refuses the insert because of its ON CONFLICT, at the offset of that, and whether the model is
// sure of it, or "": two rows of the select can have the same values in a unique set of the table, and nothing in the text decides which of them
// SQLite writes first. The model asks the rule of a LIMIT: rows that do not meet, or are in an order, are those that
// a LIMIT 1 of the select would take with the columns of the set at the end of its ORDER BY.
func (p *SelectedPlan) meets(positions []int, args []any, table func(n stmt.Name) JoinTable, query JoinQuery) (string, bool) {
	refusal := meetsUnordered
	if p.s.Select.OrderBy != nil {
		refusal = meetsTied
	}
	refusal = fmt.Sprintf("%v (at offset %v)", refusal, p.s.Conflict.Span.Start)
	sets := [][]int{KeyOf(p.columns)}
	for _, ix := range table(p.s.Table).Indexes {
		if ix.Unique {
			var set []int
			for _, c := range ix.Columns {
				set = append(set, c.Position)
			}
			sets = append(sets, set)
		}
	}
	moves := slices.ContainsFunc(p.s.Conflict.Set, func(a stmt.Assignment) bool {
		return slices.ContainsFunc(sets, func(set []int) bool { return slices.Contains(set, ColumnOf(p.columns, a.Column)) })
	})
	if moves {
		sets = [][]int{nil}
	}
	sure := true
	for _, set := range sets {
		var given []int
		apart := false
		for _, position := range set {
			if k := slices.Index(positions, position); k >= 0 {
				given = append(given, k)
				continue
			}
			c := p.columns[position]
			apart = apart || defaultIsNull(c)
			if e, _ := DefaultExpression(c.Type, c.Default); e.Random() && !apart {
				// SQLite says whether two values of the random blob give two values of the default.
				bytes := func(blob string) string { return randomBytes.ReplaceAllString(c.Default, blob) }
				got, err := query("select ("+bytes("zeroblob($1)")+"\n) = ("+bytes("cast(substr(hex(zeroblob($1)), 1, $1) as blob)")+"\n)", nil)
				if err != nil || !randomBytes.MatchString(c.Default) {
					return refusal, false
				}
				apart = slices.Equal(got, []string{"0"})
			}
		}
		if apart {
			continue
		}
		reals := func(k int) bool { return ColumnClass(p.columns[positions[k]].Type) == "real" }
		switch decided, held := decides(p.s.Select, given, len(positions), reals, args, table, query); {
		case !held:
			sure = false
		case !decided:
			return refusal, true
		}
	}
	if !sure {
		return refusal, false
	}
	return "", true
}

// decides reports whether every two rows of the select s, of so many result columns, that have the same values in those of the set come
// in an order that the text decides, or are the same, and whether the model knows. reals reports whether a result column can hold a zero of
// either sign.
func decides(s *stmt.Select, set []int, width int, reals func(k int) bool, args []any, table func(n stmt.Name) JoinTable, query JoinQuery) (decided, held bool) {
	if s.Compound {
		if s.OrderBy == nil && !s.Limited() && !s.Distinct && !mixes(s) {
			held = true
			arms := []*stmt.Select{s.Body.Select}
			for _, a := range s.Body.Arms {
				arms = append(arms, a.Select)
			}
			for _, arm := range arms {
				d, h := decides(arm, set, width, reals, args, table, query)
				if h && !d {
					return false, true
				}
				held = held && h
			}
			return held, held
		}
		m, err := PlanCompound(s, args, table, nil, query)
		if err != nil {
			return false, false
		}
		by, err := m.order(s, make([]string, width))
		if err != nil {
			return false, false
		}
		zero := false
		for k := range width {
			merged := (s.Distinct || mixes(s)) && !s.Limited()
			if !merged && !slices.Contains(set, k) && !slices.ContainsFunc(by, func(o compoundTerm) bool { return o.column == k }) {
				return false, true
			}
			zero = zero || reals(k)
		}
		// The model does not follow the sign of a zero.
		return !zero || s.Distinct, !zero || s.Distinct
	}
	if givesOne(s) {
		return true, true
	}
	if Compounds(s) || s.JoinsBody() {
		return false, false
	}
	// The columns of the set and of the ORDER BY decide it alone.
	whole := table
	table = func(n stmt.Name) JoinTable {
		t := whole(n)
		t.Pinned = func(int) bool { return false }
		return t
	}
	var tables []JoinTable
	if s.Body == nil {
		tables = append(tables, table(s.Table))
		for _, j := range s.Joins {
			tables = append(tables, table(j.Table))
		}
	}
	q := *s
	q.OrderBy = slices.Clone(s.OrderBy)
	for _, k := range set {
		if e := s.Results; k < len(e) && !starBefore(e) && e[k].Value.Expression.Kind == stmt.ExprWindow && e[k].Value.Expression.Window.Function == stmt.WindowCount {
			// It has one value for the rows of a partition, and no term of ORDER BY is one.
			continue
		}
		term := stmt.OrderColumn{Position: k + 1, Name: stmt.Name{Raw: fmt.Sprint(k + 1), Value: fmt.Sprint(k + 1)}}
		if s.Results == nil && k < len(s.Columns) {
			term = stmt.OrderColumn{Name: s.Columns[k]}
		} else if e := s.Results; k < len(e) && !starBefore(e) && slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool {
			return e[k].Column != (stmt.Name{}) && o.Result == 0 && !o.Expression.Present() && o.Name.Fold() == e[k].Column.Fold() && asciiFold(o.Name.Qualifier) == asciiFold(e[k].Column.Qualifier)
		}) {
			// The ORDER BY has the column.
			continue
		}
		q.OrderBy = append(q.OrderBy, term)
	}
	q = *Named(&q, ColumnsOf(tables)...)
	if !q.Limited() {
		q.Limit = stmt.Term{Value: stmt.Integer(1)}
	}
	var terms []stmt.OrderColumn
	for _, o := range q.OrderBy {
		if !slices.ContainsFunc(terms, func(p stmt.OrderColumn) bool {
			return p.Result == o.Result && p.Position == o.Position && p.Name.Fold() == o.Name.Fold() && p.Expression.Equal(o.Expression)
		}) {
			terms = append(terms, o)
		}
	}
	q.OrderBy = terms
	if same, zero, unsure := sameWhereTied(&q, set, width, reals); same && (!zero || unsure || s.Distinct) {
		// The rows of a DISTINCT are not equal, also but for a zero.
		return !zero || s.Distinct, !zero || s.Distinct
	}
	if q.GroupBy != nil && !s.Distinct {
		for g := range q.GroupBy {
			if !slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == g+1 }) {
				return false, true
			}
		}
		return true, true
	}
	refusal := ""
	if s.Body == nil && !s.Distinct && !HasWindow(s) {
		m, err := PlanJoin(&q, args, tables, nil, query)
		if err != nil {
			return false, false
		}
		refusal = m.Refusal()
	} else if s.Body == nil && s.Distinct && !HasWindow(s) && !s.HasAggregate() && s.GroupBy == nil {
		m, err := PlanDistinct(&q, args, tables, nil, query)
		if err != nil {
			return false, false
		}
		refusal = m.Refusal()
	} else {
		m, err := PlanBody(&q, args, table, nil, query)
		if err != nil {
			return false, false
		}
		refusal = m.Refusal()
	}
	limits := strings.Contains(refusal, "LIMIT")
	return !limits, limits || refusal == ""
}

// givesOne reports whether the select s, which is no compound, gives one row at the most, whatever the tables hold.
func givesOne(s *stmt.Select) bool {
	switch n, ok := s.Limit.Value.(stmt.Integer); {
	case s.Compound:
		return false
	case !s.HasTable() && s.Body == nil, s.GroupBy == nil && s.HasAggregate(), ok && n <= 1:
		return true
	}
	return s.Body != nil && s.Joins == nil && givesOne(s.Body.Select)
}

// sameWhereTied reports whether two rows of the select q that tie in its ORDER BY, which has the result columns of the set, have the
// same values in every result column, and whether one of those can be a zero of either sign, or whether the model is unsure of that.
func sameWhereTied(q *stmt.Select, set []int, width int, reals func(k int) bool) (same, zero, unsure bool) {
	if q.Results == nil && q.Columns == nil || q.Results != nil && len(q.Results) != width || starBefore(q.Results) {
		return false, false, false
	}
	column := func(k int) stmt.Name {
		if q.Results == nil {
			return q.Columns[k]
		}
		return q.Results[k].Column
	}
	for k := range width {
		c := column(k)
		if c == (stmt.Name{}) && !variesByRow(q.Results[k].Value) {
			continue
		}
		held := slices.Contains(set, k) || slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool {
			if o.Expression.Present() {
				return false
			}
			name := o.Name
			if o.Result > 0 {
				if name = column(o.Result - 1); o.Result == k+1 {
					return true
				}
			}
			return c != (stmt.Name{}) && name.Fold() == c.Fold() && asciiFold(name.Qualifier) == asciiFold(c.Qualifier)
		}) || c != (stmt.Name{}) && slices.ContainsFunc(set, func(s int) bool {
			return column(s).Fold() == c.Fold() && asciiFold(column(s).Qualifier) == asciiFold(c.Qualifier)
		})
		if !held {
			return false, false, false
		}
		zero = zero || reals(k)
		// Whether a body or an expression can give -0.0 is not decided here.
		unsure = unsure || reals(k) && (c == (stmt.Name{}) || q.Body != nil)
	}
	return true, zero, unsure
}

// starBefore reports whether one of the results is a *.
func starBefore(results []stmt.ResultColumn) bool {
	return slices.ContainsFunc(results, func(r stmt.ResultColumn) bool { return r.Star })
}

// variesByRow reports whether the value of a result column can be another for each row: whether it has more than literals and
// parameters, and calls of them.
func variesByRow(v stmt.Term) bool {
	var varies func(e stmt.Expression) bool
	varies = func(e stmt.Expression) bool {
		return e.Kind == stmt.ExprSubquery || e.Kind == stmt.ExprExists || e.Kind == stmt.ExprAggregate || e.PerRow() || e.HasSet() || slices.ContainsFunc(e.Operands, varies)
	}
	return v.Subquery > 0 || varies(v.Expression)
}

// computesOnce reports whether the expression e of RETURNING is or holds one with operands and without a column. The insert can compute
// that before the select, also where that gives no row, and it can fail. The model has neither.
func computesOnce(e stmt.Expression) bool {
	return len(e.Operands) > 0 && !e.PerRow() || slices.ContainsFunc(e.Operands, computesOnce)
}

// coresOf the select s of an insert: the arms of a compound, and of the compounds in it, or s itself. Unlike [Arms], it does
// not look into the body of a select that is no compound, whose names SQLite does not look up in the WHERE around it.
func coresOf(s *stmt.Select) []*stmt.Select {
	if !s.Compound {
		return []*stmt.Select{s}
	}
	cores := coresOf(s.Body.Select)
	for _, a := range s.Body.Arms {
		cores = append(cores, coresOf(a.Select)...)
	}
	return cores
}

// positions of the columns that the insert gives, in the order of the select list.
func (p *SelectedPlan) positions() ([]int, bool) {
	var all []int
	if p.s.Columns == nil {
		for i := range p.columns {
			all = append(all, i)
		}
	}
	for _, n := range p.s.Columns {
		at := ColumnOf(p.columns, n)
		if at < 0 {
			return nil, false
		}
		all = append(all, at)
	}
	return all, len(all) > 0
}

// tailOf is the offset of the ON CONFLICT of the insert s, or of its RETURNING without one, or 0 without either.
func tailOf(s *stmt.Insert) int {
	switch {
	case s.Conflict.Present():
		return s.Conflict.Span.Start
	case s.Returning.Present():
		return s.Returning.Span.Start
	}
	return 0
}

// moved is the message of an error with its offset in the ON CONFLICT or the RETURNING of the insert as the offset there in the
// insert flat, which has the same text from there on.
func (p *SelectedPlan) moved(message string, flat *stmt.Insert) string {
	offset := regexp.MustCompile(`at offset (\d+)\)`)
	return offset.ReplaceAllStringFunc(message, func(at string) string {
		n, err := strconv.Atoi(offset.FindStringSubmatch(at)[1])
		if err != nil || p.tail == 0 || n < p.tail {
			return at
		}
		return fmt.Sprintf("at offset %v)", n-p.tail+tailOf(flat))
	})
}

// flatInsert is the insert s of the text src with the rows given, of width values each, as VALUES of arguments, and its arguments.
func flatInsert(src string, s *stmt.Insert, args []any, given []string, width int) (string, *stmt.Insert, []any, error) {
	start := -1
	for _, tk := range token.Tokens(src[:s.Table.Offset]) {
		if tk.Kind == token.Insert {
			start = tk.Offset
		}
	}
	if start < 0 {
		return "", nil, nil, errors.New("an insert without INSERT")
	}
	head, tail := src[start:s.Table.Offset]+Quote(s.Table.Value), ""
	for i, n := range s.Columns {
		head += []string{" (", ", "}[min(i, 1)] + Quote(n.Value)
	}
	if s.Columns != nil {
		head += ")"
	}
	if at := tailOf(s); at > 0 {
		tail = src[at:]
	}
	text := head + " values "
	var bound []any
	for i, row := range given {
		values, err := RowValues(row)
		if err != nil {
			return "", nil, nil, err
		}
		if len(values) != width {
			return "", nil, nil, fmt.Errorf("the row %v for %v columns", row, width)
		}
		text += []string{"(", ", ("}[min(i, 1)] + strings.TrimSuffix(strings.Repeat("?, ", width), ", ") + ")"
		bound = append(bound, values...)
	}
	text += " " + tail
	flat, err := stmt.Check(text)
	if err != nil {
		return "", nil, nil, fmt.Errorf("the insert of the rows, %q: %w", text, err)
	}
	insert := flat.(*stmt.Insert)
	rest := insert.Parameters() - len(bound)
	if rest < 0 || rest > len(args) {
		return "", nil, nil, fmt.Errorf("the insert of the rows, %q, has %v parameters", text, insert.Parameters())
	}
	return text, insert, append(bound, args[len(args)-rest:]...), nil
}

// RowValues are the values of a row as a [JoinQuery] writes them, an integer, a text, or NULL, and a real and a blob as the
// tests do.
func RowValues(row string) ([]any, error) {
	var values []any
	for rest := row; ; {
		var text string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, fmt.Errorf("the row %v: %w", row, err)
			}
			value, err := strconv.Unquote(quoted)
			if err != nil {
				return nil, fmt.Errorf("the row %v: %w", row, err)
			}
			values, text = append(values, value), quoted
		} else {
			text, _, _ = strings.Cut(rest, ",")
			var value any
			var err error
			switch {
			case text == "null":
			case strings.HasPrefix(text, "x'"):
				value, err = hex.DecodeString(strings.Trim(text, "x'"))
			case strings.HasPrefix(text, "real "), strings.HasPrefix(text, "float64:"):
				value, err = strconv.ParseFloat(strings.TrimPrefix(strings.TrimPrefix(text, "real "), "float64:"), 64)
			default:
				value, err = strconv.ParseInt(text, 10, 64)
			}
			if err != nil {
				return nil, fmt.Errorf("the row %v: %w", row, err)
			}
			values = append(values, value)
		}
		if rest = rest[len(text):]; rest == "" {
			return values, nil
		}
		rest = rest[1:]
	}
}

// selectOutcomes gives what the select s gives by the models of selects: its one outcome where the event says which
// directions were drawn, but for a compound, and otherwise one for each set of directions that gives another. It gives the starts of
// the messages with one of which s4ql refuses it, if any.
func selectOutcomes(s *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, event map[string]string, query JoinQuery) ([]JoinOutcome, []string, error) {
	held := func(err error) error { return fmt.Errorf("%w: %w", ErrSelectNotHeld, err) }
	if s.Body == nil && !s.Compound && !s.Distinct && s.HasTable() && !HasWindow(s) {
		return joinOutcomes(s, args, table, forced, event, query)
	}
	if event != nil && !Compounds(s) {
		b, err := PlanBody(s, args, table, forced, query)
		if err != nil {
			return nil, nil, held(err)
		}
		if b.Refusal() != "" {
			return nil, []string{b.Refusal()}, nil
		}
		o, _, err := b.Outcome(event)
		if err != nil {
			return nil, nil, held(err)
		}
		return []JoinOutcome{o}, nil, nil
	}
	m, err := PlanCompound(s, args, table, forced, query)
	if err != nil {
		return nil, nil, held(err)
	}
	a, err := m.of(s, false)
	if err != nil {
		return nil, nil, held(err)
	}
	var all []JoinOutcome
	for _, o := range a.outcomes {
		if !slices.ContainsFunc(all, func(p JoinOutcome) bool { return p.Err == o.err && slices.Equal(p.Rows, o.rows) }) {
			all = append(all, JoinOutcome{Rows: o.rows, Err: o.err})
		}
	}
	return all, m.refusals, nil
}

// joinOutcomes is [selectOutcomes] for a select of tables that [JoinModel] holds, also with a correlated subquery.
func joinOutcomes(s *stmt.Select, args []any, table func(n stmt.Name) JoinTable, forced *Access, event map[string]string, query JoinQuery) ([]JoinOutcome, []string, error) {
	tables := []JoinTable{table(s.Table)}
	for _, j := range s.Joins {
		tables = append(tables, table(j.Table))
	}
	m, err := PlanJoin(Named(s, ColumnsOf(tables)...), args, tables, forced, query)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrSelectNotHeld, err)
	}
	if refusal := m.Refusal(); refusal != "" {
		return nil, []string{refusal}, nil
	}
	var all []JoinOutcome
	for set := range 1 << len(tables) {
		drawn := make([]bool, len(tables))
		for i := range drawn {
			drawn[i] = set>>i&1 == 1
		}
		if event != nil {
			if set > 0 {
				break
			}
			for i, d := range append([]string{event["statement.direction"]}, strings.Split(event["statement.join.direction"], ",")...) {
				if i < len(drawn) {
					drawn[i] = d == "backward"
				}
			}
		}
		o, err := m.Outcome(drawn)
		switch {
		case err != nil || o.Err == "":
		case m.one && m.grouped():
			o, err = m.groupsBefore(drawn)
		case m.correlated && m.one && m.Order == "sorted":
			o, err = m.sortedBefore(drawn)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrSelectNotHeld, err)
		}
		if !slices.ContainsFunc(all, func(p JoinOutcome) bool { return p.Err == o.Err && slices.Equal(p.Rows, o.Rows) }) {
			all = append(all, o)
		}
	}
	return all, nil, nil
}

// TableRows is the select of the rows of the table of the name and of the columns, in the order of its key.
func TableRows(name string, columns []TableColumn) string {
	src := "select * from " + Quote(name) + " order by "
	for i, n := range KeyNames(columns) {
		src += []string{"", ", "}[min(i, 1)] + Quote(n)
	}
	return src
}

// after gives the rows of the table after the outcome o, which it takes back.
func (p *SelectedPlan) after(o SelectedOutcome, query JoinQuery, run func(src string, args []any) ([]string, int64, string)) ([]string, error) {
	for _, src := range []string{"savepoint s4ql_after", "", "rollback to s4ql_after", "release s4ql_after"} {
		if src != "" {
			if _, _, err := run(src, nil); err != "" {
				return nil, fmt.Errorf("%v: %v", src, err)
			}
			continue
		}
		if o.Values != nil && o.Succeeds() {
			// A record of RETURNING can be too long for SQLite, and s4ql measures none.
			text, args := o.Values.Src, o.Values.Args
			if r := o.Values.flat.Returning; r.Present() {
				text = text[:r.Span.Start] + text[r.Span.End:]
				without := *o.Values.flat
				without.Returning = stmt.Returning{}
				args = args[:without.Parameters()]
			}
			if _, _, err := run(text, args); err != "" {
				return nil, fmt.Errorf("the insert of the rows, %q: %v", text, err)
			}
		}
		rows, err := query(TableRows(p.table, p.columns), nil)
		if err != nil {
			return nil, err
		}
		o.Table = rows
	}
	return o.Table, nil
}

// Succeeds reports whether the insert fails nowhere by the rules.
func (o *SelectedOutcome) Succeeds() bool {
	return o.early == nil && o.Err == "" && (o.Values == nil || o.Values.Succeeds())
}

// SelectedAnswer is what s4ql gave for an insert of the rows of a select, as a [ValuesAnswer], with the rows of the table after it,
// in the order of its key, or nil where they are not known.
type SelectedAnswer struct {
	ValuesAnswer
	Table []string
}

// Judge the answer got by the plan. It gives the outcome that is that of the answer, or nil and what is wrong. A refusal that the
// rules give has neither.
func (p *SelectedPlan) Judge(got SelectedAnswer) (*SelectedOutcome, string) {
	refused := strings.Contains(got.Err, "s4ql: not supported: ")
	if p.Unsure != "" && refusedWith(got.Err, p.Unsure) {
		return nil, ""
	}
	if len(p.Refusals) > 0 || refused {
		if !slices.ContainsFunc(p.Refusals, func(start string) bool { return refusedWith(got.Err, start) }) {
			return nil, fmt.Sprintf("the insert gives %q, and the rules refuse it with %q", got.Err, p.Refusals)
		}
		return nil, ""
	}
	var failures []string
	for i := range p.Outcomes {
		failure := p.judge(&p.Outcomes[i], got)
		if failure == "" {
			return &p.Outcomes[i], ""
		}
		failures = append(failures, failure)
	}
	if len(failures) == 0 {
		return nil, "the model gives the insert no outcome"
	}
	if len(failures) > 1 {
		return nil, fmt.Sprintf("%v, and for each of %v other orders something else", failures[0], len(failures)-1)
	}
	return nil, failures[0]
}

// selectError is the error of a select in the message of s4ql's error, as [JoinOutcome.Err] has it.
func selectError(message string) string {
	if own := joinErrorPattern.FindString(message); own != "" {
		return own
	}
	if at := strings.Index(message, JoinTwoRows); at >= 0 {
		return message[at:]
	}
	return message
}

func (p *SelectedPlan) judge(o *SelectedOutcome, got SelectedAnswer) string {
	event := func(want map[string]string) string {
		if got.Event == nil {
			return ""
		}
		for _, name := range []string{"statement.insert.rows", "statement.insert.failed_row"} {
			if want, ok := want[name]; ok && got.Event[name] != want {
				return fmt.Sprintf("the event of the insert has %v %q, and by the rules %q", name, got.Event[name], want)
			}
		}
		return ""
	}
	switch {
	case o.early != nil:
		early := got.ValuesAnswer
		early.Event = nil
		early.Err = p.moved(early.Err, o.early.flat)
		if failure := o.early.Judge(early); failure != "" {
			return "before the select, " + failure
		}
		return event(map[string]string{"statement.insert.rows": "0", "statement.insert.failed_row": ""})
	case o.Err != "":
		if selectError(got.Err) != o.Err {
			return fmt.Sprintf("the insert gives %q, and the select fails with %q", got.Err, o.Err)
		}
		if failure := event(map[string]string{"statement.insert.rows": fmt.Sprint(len(o.Rows)), "statement.insert.failed_row": ""}); failure != "" {
			return failure
		}
	case o.Values == nil:
		if got.Err != "" {
			return fmt.Sprintf("the insert gives %q, and the select gives no row", got.Err)
		}
		if len(got.Rows) > 0 || got.Changes != nil && *got.Changes != 0 {
			return fmt.Sprintf("the insert gives the rows %v, and the select gives none", got.Rows)
		}
		if failure := event(map[string]string{"statement.insert.rows": "0", "statement.insert.failed_row": ""}); failure != "" {
			return failure
		}
	default:
		answer := got.ValuesAnswer
		answer.Err = p.moved(answer.Err, o.Values.flat)
		if failure := o.Values.Judge(answer); failure != "" {
			return fmt.Sprintf("for the rows %v of the select, as %q, %v", o.Rows, o.Values.Src, failure)
		}
	}
	if got.Table != nil && !slices.Equal(got.Table, o.Table) {
		return fmt.Sprintf("the insert leaves the table with the rows %v, and by the rules, for the rows %v of the select, with %v", got.Table, o.Rows, o.Table)
	}
	return ""
}

// Flat is the text and the arguments of the insert of the rows of the select as VALUES, or "" for one that writes nothing.
func (o *SelectedOutcome) Flat() (string, []any) {
	if o.Values == nil || !o.Succeeds() {
		return "", nil
	}
	return o.Values.Src, o.Values.Args
}

// Kinds counts what the insert reached that did the outcome o, or that the rules refuse where o is nil. The function table gives the name
// of a table as it stores it.
func (p *SelectedPlan) Kinds(o *SelectedOutcome, table func(n stmt.Name) string, count func(kind string)) {
	form := InsertShape(p.s)
	if o == nil {
		count(form + ": refused")
		return
	}
	outcome := "ok"
	switch {
	case o.early != nil:
		outcome = "an error before the select"
	case strings.HasPrefix(o.Err, "s4ql: "):
		outcome = "an evaluation error of the select"
	case o.Err != "":
		outcome = "SQLite's error of the select"
	case o.Values == nil:
		outcome = "no row"
	case !o.Values.Succeeds():
		outcome = map[bool]string{true: "UNIQUE constraint failed", false: "another error of a row"}[strings.Contains(o.Values.Err, "UNIQUE")]
		if strings.Contains(o.Values.Err, "NOT NULL") {
			outcome = "NOT NULL constraint failed"
		}
	}
	count(form + ": " + outcome)
	if o.Err != "" && len(o.Rows) > 0 {
		count("the select fails after a row")
	}
	if o.Values != nil && o.Values.Failed > 1 {
		count("a later row fails: " + outcome)
	}
	sel := p.s.Select
	shape := selectShape(sel)
	count("select: " + shape + ": " + map[bool]string{true: "ok", false: "fails"}[o.Succeeds()])
	if o.Values == nil || !o.Succeeds() {
		return
	}
	target := table(p.s.Table)
	if places := readsTable(sel, func(n stmt.Name) bool { return table(n) == target }); len(places) > 0 {
		for _, at := range places {
			count("rows of the table that the insert writes, read in " + at)
		}
	}
	n := len(o.Rows)
	count("rows: " + map[bool]string{true: "one", false: "several"}[n == 1])
	walk := o.Values.Walk
	if walk.Met > 0 {
		count(form + ": a row meets one of the statement")
	}
	if walk.Updated > 0 && walk.Changes > walk.Updated {
		count("DO UPDATE of some rows beside inserted ones")
	}
	switch {
	case sel.OrderBy != nil && n > 1:
		count("order: ORDER BY" + map[bool]string{true: " and LIMIT"}[sel.Limited()])
	case n > 1:
		count("order: none")
	}
	positions, _ := p.positions()
	if !slices.IsSorted(positions) {
		count("columns in another order")
	}
	for i, c := range p.columns {
		if !slices.Contains(positions, i) && c.Default != "" {
			count("a column left out with a default" + map[bool]string{true: " that is an expression"}[strings.HasPrefix(c.Default, "(") || strings.ContainsAny(c.Default, "*|")])
		}
	}
	for i, r := range sel.Results {
		if i < len(positions) && r.Column.Raw != "" {
			if at := ColumnOf(p.columns, stmt.Name{Value: r.Column.Value}); at >= 0 && at != positions[i] {
				count("a result column with the name of another column")
				break
			}
		}
	}
}

// selectShape names what the select of an insert is.
func selectShape(s *stmt.Select) string {
	switch {
	case s.Compound && s.Distinct:
		return "UNION"
	case s.Compound:
		return "UNION ALL"
	case HasWindow(s):
		return "a window function"
	case s.Distinct:
		return "DISTINCT"
	case s.GroupBy != nil:
		return "GROUP BY"
	case s.Body != nil && s.Body.Name.Raw != "":
		return "a common table expression"
	case s.Body != nil:
		return "a subquery in FROM"
	case len(s.Subqueries) > 0:
		return "a subquery in WHERE"
	case s.Joins != nil:
		return "a join"
	case !s.HasTable():
		return "no table"
	}
	return "a table"
}

// readsTable gives the places in which the select s reads the table that is reports: "FROM", "a join", "a body", "an arm", or
// "a subquery".
func readsTable(s *stmt.Select, is func(n stmt.Name) bool) []string {
	var places []string
	add := func(place string) {
		if !slices.Contains(places, place) {
			places = append(places, place)
		}
	}
	if s.HasTable() && is(s.Table) {
		add(map[bool]string{true: "a join", false: "FROM"}[s.Joins != nil])
	}
	for _, j := range s.Joins {
		if is(j.Table) {
			add("a join")
		}
	}
	for i := range s.Subqueries {
		if len(readsTable(&s.Subqueries[i], is)) > 0 {
			add("a subquery")
		}
	}
	if s.Compound {
		for _, arm := range Arms(s) {
			if len(readsTable(arm, is)) > 0 {
				add("an arm")
			}
		}
	} else if s.Body != nil && len(readsTable(s.Body.Select, is)) > 0 {
		add("a body")
	}
	return places
}
