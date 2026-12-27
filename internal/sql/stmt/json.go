package stmt

import (
	"errors"
	"strings"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// The operators -> and ->>, which read a value of a JSON document, a text, by its path. SQLite reads each as
// a call of a function of its name. s4ql takes a part of what SQLite does: a literal full path, a ->> only
// where what holds it says which type the value has, and no comparison of the text of -> that compares
// something else than the reader thinks.

// readsJSON gives e as an operator -> or ->>, or nil for another expression.
func readsJSON(e ast.Expr) *ast.Binary {
	if b, ok := e.(*ast.Binary); ok && b.Op.Kind == token.Ptr {
		return b
	}
	return nil
}

// jsonValue gives e as an operator ->>, or nil.
func jsonValue(e ast.Expr) *ast.Binary {
	if b := readsJSON(e); b != nil && b.Op.Text == "->>" {
		return b
	}
	return nil
}

// jsonText gives e as an operator ->, in parentheses or not, or nil.
func jsonText(e ast.Expr) *ast.Binary {
	if b := readsJSON(withoutParentheses(e)); b != nil && b.Op.Text == "->" {
		return b
	}
	return nil
}

// json is the operator -> or ->> b, as [recognizer.expression] reads an operator, in a place that takes its
// value: its document, a text as the first argument of a function that takes one, and its path, a string
// that [jsondoc.ParsePath] takes. It is one deeper than its document, as SQLite's function of two arguments.
func (r *recognizer) json(b *ast.Binary, deep string) (Expression, int) {
	f := FuncJSON
	if b.Op.Text == "->>" {
		f = FuncJSONValue
	}
	if readsJSON(withoutParentheses(b.X)) != nil {
		r.reject("-> or ->> after another")
	}
	if x, ok := b.X.(*ast.Binary); ok && x.Op.Kind == token.Concat {
		r.reject("concatenation before -> or ->>")
	}
	r.accept(b)
	doc, height := r.expression(b.X, deep, argumentPlace(f, 0))
	r.take(b.Op)
	r.checkPath(b)
	path, span := r.value(b.Y, false, r.at())
	if height+1 > maxDepth {
		r.reject(deep)
	}
	name := Name{Value: b.Op.Text, Raw: b.Op.Text, Offset: b.Op.Offset}
	return Expression{Kind: ExprCall, Function: f, Name: name, Operands: []Expression{doc, {Kind: ExprValue, Value: path, Span: span}}, Span: spanOf(b)}, height + 1
}

// stringOf gives the value of e where it is a string literal.
func stringOf(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.Literal)
	if !ok || l.Value.Kind != token.String {
		return "", false
	}
	return strings.ReplaceAll(l.Value.Text[1:len(l.Value.Text)-1], "''", "'"), true
}

// checkPath of the operator b, whose path is next, and refuse what is no literal path.
func (r *recognizer) checkPath(b *ast.Binary) {
	s, ok := stringOf(b.Y)
	if !ok {
		x := b.Y
		if u, ok := x.(*ast.Unary); ok && u.Op.Kind == token.Minus {
			x = u.X
		}
		if l, ok := x.(*ast.Literal); ok && l.Value.Kind == token.Integer {
			r.reject("JSON path that is an integer")
		}
		r.reject("JSON path that is no string in the statement")
	}
	if err := pathError(s); err != nil {
		r.reject("JSON " + err.Reason)
	}
}

// pathError of the text s, or nil for a path.
func pathError(s string) *jsondoc.PathError {
	_, err := jsondoc.ParsePath(s)
	if pe, ok := errors.AsType[*jsondoc.PathError](err); ok {
		return pe
	}
	return nil
}

// rejectJSONInDefault refuses the expression e of a DEFAULT where it has an operator -> or ->>, before any
// refusal of the operator itself.
func (r *recognizer) rejectJSONInDefault(e ast.Expr) {
	ast.Walk(e, func(n ast.Node) bool {
		if x, ok := n.(ast.Expr); ok && readsJSON(x) != nil {
			r.rejectAt("-> or ->> in a DEFAULT", spanOf(x).Start)
		}
		return true
	})
}

// jsonRefusal of the operator b as an operand at the place p, or "" where p takes it.
func (p place) jsonRefusal(b *ast.Binary) string {
	switch {
	case b.Op.Text == "->>":
		return "->> without a CAST directly around it"
	case p == inArithmetic || p == inLength || p.argument() != 0 && p.refusal("text") != "":
		return "-> as a number"
	}
	return ""
}

// needlessAroundJSON refuses parentheses around a ->> alone, e, in a CAST or before IS, where it stands
// without them.
func (r *recognizer) needlessAroundJSON(e ast.Expr) {
	if p, ok := e.(*ast.Paren); ok && jsonValue(withoutParentheses(p)) != nil {
		r.reject("parentheses")
	}
}

// castOfJSON is the ->> b in a CAST to f, or to another type where f is 0, as [recognizer.json] reads it.
func (r *recognizer) castOfJSON(b *ast.Binary, f Function, deep string) (Expression, int) {
	switch f {
	case 0:
		r.reject("type of CAST around ->> other than TEXT, INTEGER, and REAL")
	case FuncCastBlob:
		r.reject("CAST of ->> to BLOB")
	}
	return r.json(b, deep)
}

// castOfJSONText refuses a CAST to f of the text of a ->.
func (r *recognizer) castOfJSONText(f Function) {
	switch f {
	case FuncCastText:
		r.reject("CAST of -> to TEXT")
	case FuncCastInteger, FuncCastReal:
		r.reject("CAST of -> to a number")
	}
}

// jsonCondition refuses e, a condition of WHERE, ON, HAVING, or a CASE, where it is a -> or ->> alone, in parentheses or not.
func (r *recognizer) jsonCondition(e ast.Expr) {
	b := readsJSON(withoutParentheses(e))
	if b == nil {
		return
	}
	if b.Op.Text == "->" {
		r.reject("-> as a condition")
	}
	r.reject("->> as a condition")
}

// jsonCompared refuses a comparison by op, or by equality where op is 0, of the operands, the next of which is
// the first, where one is the text of a -> and another is no string in the statement that such a text can be.
// The text of a string has its quotes and any escapes, that of a number its spelling, and either compares as
// text, so a comparison with a value is mostly false for every row, and never says so.
func (r *recognizer) jsonCompared(op Operator, operands []ast.Expr) {
	reads := 0
	comparable := true
	for _, e := range operands {
		if jsonText(e) != nil {
			reads++
			continue
		}
		s, ok := stringOf(e)
		comparable = comparable && ok && jsondoc.IsCompact(s)
	}
	switch {
	case reads == 0:
	case op != 0 && op != OpEqual && op != OpNotEqual:
		r.reject("-> compared by its order")
	case reads > 1 || !comparable:
		r.reject("-> compared with another value than a text of JSON in the statement")
	}
}

// jsonFunction names the function or the table-valued function of the name, in ASCII lower case, where it is
// one of SQLite's for JSON, and is "" for another.
func jsonFunction(name string) string {
	what, isJSON := strings.CutPrefix(name, "json")
	if !isJSON {
		return ""
	}
	if what, isJSON = strings.CutPrefix(what, "b"); isJSON && what == "" {
		return "jsonb"
	}
	switch what {
	case "":
		return "json"
	case "_extract":
		return "json_extract"
	case "_type":
		return `json_type`
	case "_array_length":
		return "json_array_length"
	case "_valid", "_error_position":
		return "json_valid or json_error_position"
	case "_quote", "_array", "_object", "_pretty":
		return "json_array, json_object, json_quote, or json_pretty"
	case "_set", "_insert", "_replace", "_remove", "_patch", "_array_insert":
		return "json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert"
	case "_group_array", "_group_object":
		return "json_group_array or json_group_object"
	case "_each", "_tree":
		return "json_each or json_tree"
	}
	return ""
}

// rejectJSONFunction refuses the call e where it is one of a function of JSON.
func (r *recognizer) rejectJSONFunction(e ast.Expr) {
	c, ok := e.(*ast.FuncCall)
	if !ok || quotingName(c.Name) != "" {
		return
	}
	what := jsonFunction(asciiLower(dequote(c.Name)))
	if what != "" && r.inDefault {
		what = "function of JSON in a DEFAULT"
	}
	if what != "" {
		r.reject(what)
	}
}
