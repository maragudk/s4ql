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
		r.reject(chain(b))
	}
	if x, ok := b.X.(*ast.Binary); ok && x.Op.Kind == token.Concat {
		r.reject("concatenation before -> or ->>, which reads the whole of it as the document; write parentheses around the operator and its document, or around the concatenation if it gives the document")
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

// chain refuses the operator b whose document is what another gives, with the one path of all of them where
// each has one. The text of a -> is JSON of the same document, and a ->> takes the quotes off a string, which
// SQLite then reads as a document, so only operators -> before the last make one path.
func chain(b *ast.Binary) string {
	for inner := readsJSON(withoutParentheses(b.X)); inner != nil; inner = readsJSON(withoutParentheses(inner.X)) {
		if inner.Op.Text == "->>" {
			return "-> or ->> after ->>, which reads a string as a document of its own; write CAST(x ->> '$.a' AS TEXT) " + b.Op.Text + " '$.b' where the field is a string that holds a document, and one path, as in x " + b.Op.Text + " '$.a.b', where it is an object or an array"
		}
	}
	const what = "-> or ->> after another, which reads JSON within the same document; write one with "
	path, ok := pathFor(b.Y)
	for inner := readsJSON(withoutParentheses(b.X)); ok && inner != nil; inner = readsJSON(withoutParentheses(inner.X)) {
		var before string
		if before, ok = pathFor(inner.Y); ok {
			path = jsondoc.Join(before, path)
		}
	}
	if !ok || len(path) > maxWrittenPath || pathError(path) != nil {
		return what + "one path, such as '$.a.b'"
	}
	return what + writtenPath(path)
}

// writtenPath ends a refusal that writes out the path p.
func writtenPath(p string) string { return "this path: " + quoted(p) }

// maxWrittenPath is the length in bytes of the longest path that a refusal writes out.
const maxWrittenPath = 200

// pathFor the literal e, which SQLite takes for a path: the path itself, or the one to write for it, or false.
func pathFor(e ast.Expr) (string, bool) {
	s, ok := stringOf(e)
	if !ok {
		return indexPath(e)
	}
	err := pathError(s)
	if err == nil {
		return s, true
	}
	return err.Instead, err.Instead != ""
}

// indexPath is the path for e, an integer alone, which SQLite takes for the index of an element, one from the end
// where it is negative, or false.
func indexPath(e ast.Expr) (string, bool) {
	sign := "$["
	if u, ok := e.(*ast.Unary); ok && u.Op.Kind == token.Minus {
		e, sign = u.X, "$[#-"
	}
	l, ok := e.(*ast.Literal)
	if !ok || l.Value.Kind != token.Integer || len(l.Value.Text) > 9 {
		return "", false
	}
	p := sign + l.Value.Text + "]"
	return p, pathError(p) == nil
}

// stringOf gives the value of e where it is a string literal.
func stringOf(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.Literal)
	if !ok || l.Value.Kind != token.String {
		return "", false
	}
	return strings.ReplaceAll(l.Value.Text[1:len(l.Value.Text)-1], "''", "'"), true
}

// quoted is s as a string literal of SQL.
func quoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// checkPath of the operator b, whose path is next, and refuse what is no literal path, with the path to write
// where there is one.
func (r *recognizer) checkPath(b *ast.Binary) {
	s, ok := stringOf(b.Y)
	if !ok {
		if p, ok := indexPath(b.Y); ok {
			r.reject("JSON path that is an integer; write " + writtenPath(p))
		}
		r.reject("JSON path that is no string in the statement; write the path in its text, such as '$.a', and where the application chooses the name, a statement for each name")
	}
	err := pathError(s)
	switch {
	case err == nil:
		return
	case err.Instead != "" && len(err.Instead) <= maxWrittenPath:
		r.reject("JSON " + err.Reason + "; write " + writtenPath(err.Instead))
	case err.Reason == "path of more than 100 steps":
		r.reject("JSON " + err.Reason + "; read a part of the document with a shorter path, and the rest of the way in the application")
	}
	r.reject("JSON " + err.Reason + `; write a path such as '$.a', '$."a b"', '$.a[0]', or '$.a[#-1]' for the last element`)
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
// refusal of the operator itself, whose advice would be refused in the DEFAULT too.
func (r *recognizer) rejectJSONInDefault(e ast.Expr) {
	ast.Walk(e, func(n ast.Node) bool {
		if x, ok := n.(ast.Expr); ok && readsJSON(x) != nil {
			r.rejectAt("-> or ->> in a DEFAULT; leave the DEFAULT out, read the document in the application, and pass the value as a ? in each INSERT", spanOf(x).Start)
		}
		return true
	})
}

// castJSON is what a refusal says to write for the value of a field.
const castJSON = "write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field"

// jsonRefusal of the operator b as an operand at the place p, or "" where p takes it.
func (p place) jsonRefusal(b *ast.Binary) string {
	switch {
	case b.Op.Text == "->>":
		return "->> without a CAST directly around it; " + castJSON
	case p == inArithmetic || p == inLength || p.argument() != 0 && p.refusal("text") != "":
		return "-> as a number, which gives the text of JSON; write CAST(x ->> '$.a' AS INTEGER), or AS REAL"
	}
	return ""
}

// needlessAroundJSON refuses parentheses around a ->> alone, e, in a CAST or before IS, where it stands
// without them.
func (r *recognizer) needlessAroundJSON(e ast.Expr) {
	if p, ok := e.(*ast.Paren); ok && jsonValue(withoutParentheses(p)) != nil {
		r.rejectNeedless(p)
	}
}

// castOfJSON is the ->> b in a CAST to f, or to another type where f is 0, as [recognizer.json] reads it.
func (r *recognizer) castOfJSON(b *ast.Binary, f Function, deep string) (Expression, int) {
	switch f {
	case 0:
		r.reject("type of CAST around ->> other than TEXT, INTEGER, and REAL; write TEXT for a string, INTEGER for a number without a fraction or a boolean, or REAL for any number")
	case FuncCastBlob:
		r.reject("CAST of ->> to BLOB; write CAST(CAST(x ->> '$.a' AS TEXT) AS BLOB) for a string")
	}
	return r.json(b, deep)
}

// castOfJSONText refuses a CAST to f of the text of a ->.
func (r *recognizer) castOfJSONText(f Function) {
	switch f {
	case FuncCastText:
		r.reject("CAST of -> to TEXT; write CAST(x ->> '$.a' AS TEXT) for a string, or leave out the CAST for the text of JSON")
	case FuncCastInteger, FuncCastReal:
		r.reject("CAST of -> to a number; write CAST(x ->> '$.a' AS INTEGER), or AS REAL")
	}
}

// jsonCondition refuses e, a condition of WHERE, ON, HAVING, or a CASE, where it is a -> or ->> alone, in parentheses or not.
func (r *recognizer) jsonCondition(e ast.Expr) {
	b := readsJSON(withoutParentheses(e))
	if b == nil {
		return
	}
	what := "->> as a condition"
	if b.Op.Text == "->" {
		what = "-> as a condition, whose text SQLite reads as a number, 0 also for 'true'"
	}
	r.reject(what + "; write CAST(x ->> '$.a' AS INTEGER) <> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) <> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value")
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
		r.reject("-> compared by its order, which is that of the text of JSON, where '10' is below '9'; write CAST(x ->> '$.a' AS INTEGER), AS REAL, or AS TEXT")
	case reads > 1 || !comparable:
		r.reject("-> compared with another value than a text of JSON in the statement; write CAST(x ->> '$.a' AS TEXT) = 'x', AS INTEGER, or AS REAL, or, for an object, an array, a boolean, or null, its text, as in x -> '$.a' = '[]' or x -> '$.a' = 'true'")
	}
}

// jsonFunction names the function or the table-valued function of the name, in ASCII lower case, where it is
// one of SQLite's for JSON, of the number of arguments args, with what to write instead, and is "" for another.
func jsonFunction(name string, args int) string {
	what, isJSON := strings.CutPrefix(name, "json")
	if !isJSON {
		return ""
	}
	if what, isJSON = strings.CutPrefix(what, "b"); isJSON && what == "" {
		return "jsonb, SQLite's own binary form of JSON; store the document as text, and read it with x -> '$.a'"
	}
	switch what {
	case "":
		return "json; write x -> '$', which gives the document without the space between its tokens, or build a document in the application and pass it as a ?"
	case "_extract":
		if args > 2 {
			return "json_extract of several paths; write an expression for each of them, such as CAST(x ->> '$.a' AS TEXT)"
		}
		return "json_extract; " + castJSON + ", nullif(x -> '$.a', 'null') for the text of an object or an array, or x ->> '$.a' IS NULL"
	case "_type":
		return `json_type; write x -> '$.a' = 'null', x -> '$.a' IN ('true', 'false'), or substr(x -> '$.a', 1, 1) = '[' for an array, '{' for an object, and '"' for a string`
	case "_array_length":
		return "json_array_length; write x -> '$.a' = '[]' for whether the array is empty, and count its elements in the application"
	case "_valid", "_error_position":
		return "json_valid or json_error_position, for which SQL has nothing else; check the document in the application before it is written"
	case "_quote", "_array", "_object", "_pretty":
		return "json_array, json_object, json_quote, or json_pretty, for which SQL has nothing else; select the values, and build the JSON in the application"
	case "_set", "_insert", "_replace", "_remove", "_patch", "_array_insert":
		return "json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert, for which SQL has nothing else; select the document, change it in the application, and write it whole as a ?, in one transaction"
	case "_group_array", "_group_object":
		return "json_group_array or json_group_object, for which SQL has nothing else; select the rows, and build the JSON in the application"
	case "_each", "_tree":
		return "json_each or json_tree, for which SQL has nothing else; write x IN (?, ?) for a list of values that the application has, or select the document and walk it in the application"
	}
	return ""
}

// rejectJSONFunction refuses the call e where it is one of a function of JSON.
func (r *recognizer) rejectJSONFunction(e ast.Expr) {
	c, ok := e.(*ast.FuncCall)
	if !ok || quotingName(c.Name) != "" {
		return
	}
	what := jsonFunction(asciiLower(dequote(c.Name)), len(c.Args))
	if what != "" && r.inDefault {
		what = "function of JSON in a DEFAULT; " + r.inApplication(c)
	}
	if what != "" {
		r.reject(what)
	}
}
