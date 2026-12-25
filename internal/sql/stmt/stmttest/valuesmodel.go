package stmttest

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rule of an insert with expressions in VALUES, as s4ql's documents give it: every refusal comes
// before anything is computed; the expressions of a row are computed in the order of the text, and the
// rows one after another; and each value then does what a literal of it does. So the insert is judged as
// one of arguments, the values that SQLite computes for the expressions, by the rule of an insert of
// several rows, up to the first row with an expression that s4ql's evaluator fails.

// HasValueExpressions reports whether s is an insert with an expression in VALUES.
func HasValueExpressions(s stmt.Statement) bool {
	insert, ok := s.(*stmt.Insert)
	return ok && slices.ContainsFunc(insert.Rows(), func(row []stmt.Term) bool {
		return slices.ContainsFunc(row, func(v stmt.Term) bool { return v.Expression.Present() })
	})
}

// ErrNotHeld is the error of [PlanValues] for an insert that the rules here do not hold.
var ErrNotHeld = errors.New("the model of an insert with expressions in VALUES does not hold it")

// ValuesPlan is what an insert with expressions in VALUES does by its rule.
type ValuesPlan struct {
	// Src is the text of the insert with a ? in place of each expression, of the same length, and Args
	// its arguments, with the value of each expression as SQLite computes it, or nil for one that is
	// not computed before the insert fails.
	Src  string
	Args []any
	// Refusals are s4ql's refusals, one of which the insert gives before anything is computed, or none.
	Refusals []string
	// TooBig reports whether the insert fails with SQLite's `string or blob too big`, Err is another
	// error of SQLite that it fails with, or "", and Failures are the evaluation errors of which it
	// gives one, or none. DefaultMessage is that of a default, or "".
	TooBig         bool
	Err            string
	Failures       []Failure
	DefaultMessage string
	// Failed is the number, from 1, of the row that its event names as the one that failed, or 0.
	Failed int
	// Walk is what the rows do, for an insert that reaches them. bare reports whether it holds no rows
	// of RETURNING, since SQLite refuses the record of one of them as too long.
	Walk InsertWalk
	bare bool

	s, flat *stmt.Insert
	table   string
	columns []TableColumn
	limit   int
	query   JoinQuery
	run     func(src string, args []any) ([]string, int64, string)
	// failures holds, for each row, the first failure of its expressions, or nil, and plain whether it
	// is of a literal that stands alone.
	failures []*Failure
	plain    []bool
}

// PlanValues of the insert s of the text src, with an expression in VALUES, which SQLite prepares, with
// the arguments args as SQLite binds them, into the table of the name and of the columns, under the length
// limit of limit bytes, or SQLite's own of 1,000,000,000 where it is 0, in a write transaction. query runs
// a select without the limit, and run is that of [WalkInsert]; both read the database before the insert,
// and PlanValues leaves it as it was. The error is [ErrNotHeld], or a fault of the model: where the insert
// as one of the values that SQLite computed for each expression alone does not do what SQLite does for its
// text.
func PlanValues(src string, s *stmt.Insert, args []any, table string, columns []TableColumn, limit int, query JoinQuery,
	run func(src string, args []any) ([]string, int64, string)) (*ValuesPlan, error) {
	if limit <= 0 {
		limit = 1_000_000_000
	}
	p := &ValuesPlan{s: s, table: table, columns: columns, limit: limit, query: query, run: run}
	if len(args) != s.Parameters() {
		return nil, fmt.Errorf("%v arguments for %v parameters", len(args), s.Parameters())
	}
	for _, a := range s.Conflict.Set {
		if p.long(a.Value) {
			return nil, ErrNotHeld
		}
	}
	for _, c := range s.Conflict.Where {
		if p.long(c.Value) || p.long(stmt.Term{Expression: c.Expression}) || p.long(c.Tested) || slices.ContainsFunc(c.List, p.long) {
			return nil, ErrNotHeld
		}
	}
	alone := func(v stmt.Term) bool { return !v.Expression.Present() && p.long(v) }
	if slices.ContainsFunc(args, func(a any) bool { return bytesOf(a) > limit }) || slices.ContainsFunc(s.Values, alone) {
		// SQLite's error of an argument, and s4ql's of a literal of the first row, come first.
		p.TooBig = true
		return p, nil
	}
	if p.Refusals = UpsertRefusals(table, columns, s, args, false); s.Conflict.Action != stmt.DoUpdate && len(p.Refusals) > 1 {
		p.Refusals = p.Refusals[:1]
	}
	if len(p.Refusals) > 0 {
		return p, nil
	}
	if err := p.compute(src, args); err != nil {
		return nil, err
	}
	if rule := TypeRule(table, columns, p.flat, p.Args); rule != "" {
		return nil, fmt.Errorf("the value that SQLite computes has another type than the rules give its expression: %v", rule)
	}
	early, err := p.early()
	if err != nil {
		return nil, err
	}
	if !early {
		if err := p.walk(); err != nil {
			return nil, err
		}
	}
	return p, p.checkText(src, args)
}

// long reports whether the term t is or holds a literal that is longer than the limit.
func (p *ValuesPlan) long(t stmt.Term) bool {
	if t.Value != nil && bytesOf(BoundValue(stmt.Term{Value: t.Value}, nil)) > p.limit {
		return true
	}
	if e := t.Expression; e.Kind == stmt.ExprValue && e.Present() && bytesOf(BoundValue(stmt.Term{Value: e.Value}, nil)) > p.limit {
		return true
	}
	return slices.ContainsFunc(t.Expression.Operands, func(o stmt.Expression) bool { return p.long(stmt.Term{Expression: o}) })
}

// bytesOf the value v, a text or a blob, or 0.
func bytesOf(v any) int {
	switch v := v.(type) {
	case string:
		return len(v)
	case []byte:
		return len(v)
	}
	return 0
}

// compute each expression with SQLite, up to the first of its row that fails, and write the insert of
// the values.
func (p *ValuesPlan) compute(src string, args []any) error {
	text := []byte(src)
	given := 0
	for _, row := range p.s.Rows() {
		var failure *Failure
		plain := slices.ContainsFunc(row, func(v stmt.Term) bool { return !v.Expression.Present() && p.long(v) })
		if plain {
			failure = &Failure{Kind: expr.ErrTooLong}
		}
		for _, v := range row {
			if v.Parameter > 0 {
				p.Args = append(p.Args, args[v.Parameter-1])
				given++
				continue
			}
			if !v.Expression.Present() {
				continue
			}
			given += len(parametersIn(v.Expression))
			copy(text[v.Span.Start:v.Span.End], "?"+strings.Repeat(" ", v.Span.End-v.Span.Start-1))
			var value any
			if failure == nil && p.long(v) {
				failure = &Failure{Kind: expr.ErrTooLong}
			}
			if failure == nil {
				var err error
				if failure, err = ExpressionFailure(v.Expression, args, p.limit, p.query); err != nil {
					return err
				}
			}
			if failure == nil {
				var err error
				if value, err = valueOfExpression(v.Expression, args, p.query); err != nil {
					return err
				}
			}
			p.Args = append(p.Args, value)
		}
		p.failures, p.plain = append(p.failures, failure), append(p.plain, plain)
	}
	p.Src, p.Args = string(text), append(p.Args, args[given:]...)
	flat, err := stmt.Check(p.Src)
	if err != nil {
		return fmt.Errorf("the insert of the values, %q: %w", p.Src, err)
	}
	p.flat = flat.(*stmt.Insert)
	if p.flat.Parameters() != len(p.Args) {
		return fmt.Errorf("the insert of the values, %q, has %v arguments", p.Src, len(p.Args))
	}
	return nil
}

// parametersIn the expression e.
func parametersIn(e stmt.Expression) []int {
	var all []int
	if e.Kind == stmt.ExprParameter {
		all = append(all, e.Parameter)
	}
	for _, o := range e.Operands {
		all = append(all, parametersIn(o)...)
	}
	return all
}

// valueOfExpression e without a column, with the arguments args, as SQLite computes it.
func valueOfExpression(e stmt.Expression, args []any, query JoinQuery) (any, error) {
	text, bound := ExpressionText(e, args)
	rows, err := query("with v as materialized (select "+text+" as v) select typeof(v) || ' ' || case typeof(v) when 'text' then hex(v) when 'blob' then hex(v) else quote(v) end, case when typeof(v) = 'real' and v = 0 then v end from v", bound)
	if err != nil {
		return nil, fmt.Errorf("the value of %v: %w", text, err)
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("the value of %v has the rows %q", text, rows)
	}
	// The text of a zero has no sign in SQLite, so the value comes after it.
	row, zero := rows[0], rows[0]
	if quoted, err := strconv.QuotedPrefix(row); err == nil {
		row, err = strconv.Unquote(quoted)
		if err != nil {
			return nil, err
		}
	} else if at := strings.LastIndexByte(row, ','); at >= 0 {
		row = row[:at]
	}
	typ, value, _ := strings.Cut(row, " ")
	switch typ {
	case "null":
		return nil, nil
	case "integer":
		return strconv.ParseInt(value, 10, 64)
	case "real":
		f, err := strconv.ParseFloat(value, 64)
		if f == 0 && strings.HasSuffix(zero, "-0") {
			f = math.Copysign(0, -1)
		}
		return f, err
	case "text", "blob":
		data, err := hex.DecodeString(value)
		if err != nil {
			return nil, err
		}
		if typ == "text" {
			return string(data), nil
		}
		return data, nil
	}
	return nil, fmt.Errorf("the value of %v is %q", text, row)
}

// fail the insert with the failure f, of the row number failed for its event, or 0.
func (p *ValuesPlan) fail(f Failure, failed int) {
	p.Failed = failed
	if f.Kind == expr.ErrTooLong {
		p.TooBig = true
		return
	}
	p.Failures = append(p.Failures, f)
}

// early finds what fails before the first row is written, in this order: an expression of the first
// row, a default, a part of DO UPDATE without a column, and, for an insert of several rows with
// RETURNING, the expressions and the record of each row.
func (p *ValuesPlan) early() (bool, error) {
	doUpdate := p.s.Conflict.Action == stmt.DoUpdate
	if f := p.failures[0]; f != nil {
		p.fail(*f, map[bool]int{false: 1}[doUpdate])
		return true, nil
	}
	_, column, f, err := DefaultFailure(p.columns, p.flat, p.limit, p.query)
	if err != nil {
		return false, err
	}
	if f != nil {
		if p.fail(*f, 0); !p.TooBig {
			p.DefaultMessage = DefaultMessage(p.table, column, *f)
		}
		return true, nil
	}
	if f, err = UpsertPartsFailure(p.flat, p.Args, p.limit, p.query); err != nil {
		return false, err
	}
	if f != nil {
		p.fail(*f, 0)
		return true, nil
	}
	if p.s.More == nil || !p.s.Returning.Present() {
		return false, nil
	}
	at := 0
	for n, row := range p.flat.Rows() {
		if f := p.failures[n]; f != nil {
			p.fail(*f, map[bool]int{false: n + 1}[p.plain[n]])
			return true, nil
		}
		given := 0
		for _, v := range row {
			if v.Parameter > 0 {
				given++
			}
		}
		_, _, failed := p.run("with v as materialized (values ("+p.Src[row[0].Span.Start:row[len(row)-1].Span.End]+")) select * from v", p.Args[at:at+given])
		if failed != "" {
			p.TooBig = true
			return true, nil
		}
		at += given
	}
	return false, nil
}

// walk the rows by [WalkInsert], up to one with an expression or a DO UPDATE that fails.
func (p *ValuesPlan) walk() error {
	rows, err := InsertRows(p.flat, p.Src, p.Args)
	if err != nil {
		return err
	}
	n := 0
	var fault error
	stop := func(r InsertRow) (bool, string) {
		n++
		if f := p.failures[n-1]; f != nil {
			p.fail(*f, n)
			return true, ""
		}
		quirks, err := p.quirks(r)
		if err != nil {
			fault = err
			return true, ""
		}
		for _, f := range quirks {
			p.fail(f, n)
		}
		return len(quirks) > 0, ""
	}
	p.Walk, err = WalkInsert(rows, KeyNames(p.columns), p.run, stop)
	if err = errors.Join(err, fault); err != nil {
		return err
	}
	if tooBigError(p.Walk.Err) && p.s.Returning.Present() {
		// SQLite refuses a row of RETURNING whose record is too long, and s4ql measures none.
		p.bare = true
		bare := *p.flat
		src := p.Src[:bare.Returning.Span.Start] + p.Src[bare.Returning.Span.End:]
		bare.Returning = stmt.Returning{}
		if rows, err = InsertRows(&bare, src, p.Args); err != nil {
			return err
		}
		n = 0
		if p.Walk, err = WalkInsert(rows, KeyNames(p.columns), p.run, stop); err != nil {
			return err
		}
	}
	if p.Walk.Failed > 0 {
		p.Failed = p.Walk.Failed
		if p.TooBig = p.TooBig || tooBigError(p.Walk.Err); !p.TooBig {
			p.Err = p.Walk.Err
		}
	}
	return nil
}

func tooBigError(text string) bool { return strings.Contains(text, "string or blob too big") }

// quirks are the operators of DO UPDATE that the row r evaluates and for which SQLite shows a quirk, one
// of which fails, each at its offset in the text of the insert.
func (p *ValuesPlan) quirks(r InsertRow) ([]Failure, error) {
	sites := UpsertSites(r.S.Conflict)
	if len(sites) == 0 {
		return nil, nil
	}
	probe := func(src string, args []any) ([]string, int64, error) {
		if _, _, err := p.run("savepoint s4ql_quirk", nil); err != "" {
			return nil, 0, errors.New(err)
		}
		rows, changes, failed := p.run(src, args)
		for _, end := range []string{"rollback to s4ql_quirk", "release s4ql_quirk"} {
			if _, _, err := p.run(end, nil); err != "" {
				return nil, 0, errors.New(err)
			}
		}
		if failed != "" {
			return nil, 0, fmt.Errorf("%q: %v", src, failed)
		}
		return rows, changes, nil
	}
	src, args := InsertConflictQuery(r, KeyNames(p.columns))
	if _, inserted, err := probe(src, args); err != nil || inserted > 0 {
		// SQLite refuses the row or inserts it, so no operator with a column is evaluated, and one
		// without a column does not fail here.
		return nil, nil
	}
	var found []Failure
	for _, site := range sites {
		for _, n := range Operators(site.Root) {
			for _, kind := range KindsOf(n) {
				if !n.PerRow() {
					continue
				}
				src, args := UpsertQuirkQuery(r.S, r.Src, KeyNames(p.columns), site, n, kind, r.Args)
				rows, _, err := probe(src, args)
				if err != nil {
					return nil, err
				}
				if len(rows) > 0 {
					found = append(found, Failure{Kind: kind, Op: n.Kind, Function: n.Function, Offset: n.Span.Start - r.Shift})
				}
			}
		}
	}
	return found, nil
}

// checkText runs the text src of the insert itself, with its arguments args, in a savepoint, and
// requires what the plan says of an insert that does not fail by a rule of s4ql's own.
func (p *ValuesPlan) checkText(src string, args []any) error {
	if len(p.Failures) > 0 {
		return nil
	}
	if _, _, err := p.run("savepoint s4ql_text", nil); err != "" {
		return errors.New(err)
	}
	rows, changes, failed := p.run(src, args)
	for _, end := range []string{"rollback to s4ql_text", "release s4ql_text"} {
		if _, _, err := p.run(end, nil); err != "" {
			return errors.New(err)
		}
	}
	switch {
	case p.TooBig, tooBigError(failed) && p.s.Returning.Present():
		// SQLite does not measure each record of several rows, and measures those of RETURNING.
		return nil
	case failed != p.Err:
		return fmt.Errorf("SQLite gives %q for the text, and %q for the rows of its values", failed, p.Err)
	case failed == "" && (!slices.Equal(rows, p.Walk.Rows) && !p.bare || changes != p.Walk.Changes):
		return fmt.Errorf("SQLite gives the rows %v and %v changes for the text, and %v and %v for the rows of its values", rows, changes, p.Walk.Rows, p.Walk.Changes)
	}
	return nil
}

// ValuesAnswer is what s4ql gave for an insert with expressions in VALUES.
type ValuesAnswer struct {
	// Err is its error as run gives one of SQLite, or its message for one of s4ql, or "".
	Err string
	// Rows are those of its RETURNING, where Read reports that they are known, and Backward whether they
	// come in the reverse of the order of the text, or nil.
	Rows     []string
	Read     bool
	Backward *bool
	// Changes is its count of changes, or nil.
	Changes *int64
	// Event has the attributes of its event, or is nil.
	Event map[string]string
}

// Judge the answer got by the plan: what is wrong, or "".
func (p *ValuesPlan) Judge(got ValuesAnswer) string {
	refused := strings.Contains(got.Err, "s4ql: not supported: ")
	evaluated, evaluation := EvaluationOf(got.Err)
	switch {
	case len(p.Refusals) > 0:
		if !slices.Contains(p.Refusals, got.Err) {
			return fmt.Sprintf("the insert gives %q, and the rules refuse it with %q", got.Err, p.Refusals)
		}
	case refused:
		return fmt.Sprintf("the insert is refused with %q, and by the rules it is not", got.Err)
	case p.TooBig:
		if !tooBigError(got.Err) {
			return fmt.Sprintf("the insert gives %q, and by the rules a value or a record of the row %v is too long", got.Err, p.Failed)
		}
	case p.DefaultMessage != "":
		if got.Err != p.DefaultMessage {
			return fmt.Sprintf("the insert gives %q, and by the rules a default fails with %q", got.Err, p.DefaultMessage)
		}
	case len(p.Failures) > 0:
		if !slices.ContainsFunc(p.Failures, func(f Failure) bool {
			if own := f.Own(); own != "" {
				return got.Err == own
			}
			return evaluation && evaluated.Kind == f.Kind && evaluated.Op.String() == f.Op.String() && evaluated.Span.Start == f.Offset
		}) {
			return fmt.Sprintf("the insert gives %q, and by the rules an expression fails with one of %v", got.Err, p.Failures)
		}
	case got.Err != p.Err:
		return fmt.Sprintf("the insert gives the error %q, and by its rows %q", got.Err, p.Err)
	}
	if got.Event != nil {
		for name, want := range map[string]string{
			"statement.insert.rows":       fmt.Sprint(len(p.s.Rows())),
			"statement.insert.failed_row": map[bool]string{true: fmt.Sprint(p.Failed)}[p.Failed > 0],
		} {
			if got.Event[name] != want {
				return fmt.Sprintf("the event of the insert has %v %q, and by the rules %q", name, got.Event[name], want)
			}
		}
	}
	if got.Err != "" {
		return ""
	}
	if got.Changes != nil && *got.Changes != p.Walk.Changes {
		return fmt.Sprintf("the insert counts %v changes, and its rows %v", *got.Changes, p.Walk.Changes)
	}
	if updated := got.Event["statement.insert.updated"]; got.Event != nil && p.s.Conflict.Present() && updated != fmt.Sprint(p.Walk.Updated) {
		return fmt.Sprintf("the event of the insert has %q updated rows, and by the rules %v", updated, p.Walk.Updated)
	}
	if got.Read && !p.bare {
		want := p.Walk.Rows
		if got.Backward != nil && *got.Backward {
			want = slices.Clone(want)
			slices.Reverse(want)
		}
		if !slices.Equal(got.Rows, want) {
			return fmt.Sprintf("the insert gives the rows %v, and by the rules %v", got.Rows, want)
		}
	}
	return ""
}

// Draws is the number of times that the insert draws random bytes, once for each call of randomblob that
// it computes, in VALUES and in the default of each row; or false for one that fails after it may have
// drawn, or whose DO UPDATE draws.
func (p *ValuesPlan) Draws() (int, bool) {
	if len(p.Refusals) > 0 {
		return 0, true
	}
	draws := func(e stmt.Expression) int {
		return len(slices.DeleteFunc(Operators(e), func(o stmt.Expression) bool { return o.Kind != stmt.ExprCall || o.Function != stmt.FuncRandomblob }))
	}
	if !p.Succeeds() || slices.ContainsFunc(p.s.Conflict.Set, func(a stmt.Assignment) bool { return a.Value.Expression.Random() }) ||
		slices.ContainsFunc(p.s.Conflict.Where, func(c stmt.Condition) bool {
			return c.Expression.Random() || c.Tested.Expression.Random() || c.Value.Expression.Random() || slices.ContainsFunc(c.List, func(v stmt.Term) bool { return v.Expression.Random() })
		}) {
		return 0, false
	}
	n := 0
	for _, row := range p.s.Rows() {
		for _, v := range row {
			n += draws(v.Expression)
		}
	}
	positions, _ := Positions(p.columns, p.s)
	for at, c := range p.columns {
		if e, ok := DefaultExpression(c.Type, c.Default); ok && !slices.Contains(positions, at) {
			n += draws(e) * len(p.s.Rows())
		}
	}
	return n, true
}

// Succeeds reports whether the insert fails nowhere by the rules.
func (p *ValuesPlan) Succeeds() bool {
	return len(p.Refusals) == 0 && !p.TooBig && p.DefaultMessage == "" && len(p.Failures) == 0 && p.Err == ""
}
