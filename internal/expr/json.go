package expr

import (
	"errors"
	"fmt"
	"math"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// pathOf the call e of a function that [stmt.Function.ReadsJSON], whose second operand the pass gives as a
// literal that is a path.
func pathOf(e stmt.Expression) (*jsondoc.Path, error) {
	s, ok := e.Operands[1].Value.(stmt.Text)
	if !ok {
		return nil, internalError("%v with a path that is no text", e.Function)
	}
	p, err := jsondoc.ParsePath(string(s))
	if err != nil {
		return nil, internalError("%v with a path that is none: %v", e.Function, err)
	}
	return &p, nil
}

// json gives the value of the call n of a function that [stmt.Function.ReadsJSON] on the row: NULL where its
// document is NULL or has nothing at the path, and for ->> also where a JSON null is there, and otherwise the
// JSON text of what is there. The value of ->> itself is that of the CAST around it, [Bound.field]; without
// one, only whether it is NULL is asked for.
func (b Bound) json(n *node, row []*s4qlpb.Value) (Value, error) {
	v, ok, err := b.find(n, row)
	if err != nil || !ok || n.function == stmt.FuncJSONValue && v.Kind == jsondoc.Null {
		return Value{}, err
	}
	text := v.JSON()
	if b.fault != 0 {
		text = b.faultyJSON(text)
	}
	return textValue(text), nil
}

// find what the call n of a function that [stmt.Function.ReadsJSON] reads on the row, and whether there is
// anything. The error is that of a document that is none, at n.
func (b Bound) find(n *node, row []*s4qlpb.Value) (jsondoc.Value, bool, error) {
	doc, err := b.view(n.list[0], row)
	if err != nil || doc.kind == kindNull {
		return jsondoc.Value{}, false, err
	}
	v, ok, err := jsondoc.Find(doc.text, *n.path)
	if b.fault != 0 {
		v, ok, err = b.faultyFind(doc.text, *n.path)
	}
	if err != nil {
		return jsondoc.Value{}, false, &Error{Kind: documentError(err), Op: n.kind, Function: n.function, Span: n.span}
	}
	return v, ok, nil
}

// documentError gives the kind of the error err of a document.
func documentError(err error) error {
	switch {
	case errors.Is(err, jsondoc.ErrMalformed):
		return ErrJSONMalformed
	case errors.Is(err, jsondoc.ErrJSON5):
		return ErrJSON5
	case errors.Is(err, jsondoc.ErrDuplicateName):
		return ErrJSONDuplicate
	case errors.Is(err, jsondoc.ErrSurrogate):
		return ErrJSONSurrogate
	case errors.Is(err, jsondoc.ErrNULName):
		return ErrJSONName
	}
	return internalError("a document: %v", err)
}

// field gives the value of the CAST n of what the ->> of the node read gives on the row: NULL where that is
// NULL, and otherwise the value itself, which must have the type that n casts to. A boolean is an integer,
// 1 or 0, and an integer is a real too.
func (b Bound) field(n, read *node, row []*s4qlpb.Value) (Value, error) {
	v, ok, err := b.find(read, row)
	if b.fault != 0 && err == nil && ok {
		if value, ok := b.faultyField(n.function, v); ok {
			return value, nil
		}
	}
	if err != nil || !ok || v.Kind == jsondoc.Null {
		return Value{}, err
	}
	fail := func(kind error, found string) (Value, error) {
		return Value{}, &Error{Kind: kind, Op: n.kind, Function: n.function, Span: n.span, found: found, path: read.path}
	}
	switch to := n.function; {
	case to == stmt.FuncCastText && v.Kind == jsondoc.String:
		s, ok := v.Text()
		if !ok {
			return fail(ErrInvalidText, "")
		}
		return textValue(s), nil
	case to == stmt.FuncCastInteger && v.Kind == jsondoc.Boolean:
		if v.True() {
			return integerValue(1), nil
		}
		return integerValue(0), nil
	case to == stmt.FuncCastInteger && v.Kind == jsondoc.Integer:
		i, ok := v.Integer()
		if !ok {
			return fail(ErrJSONType, "an integer beyond 64 bits")
		}
		return integerValue(i), nil
	case to == stmt.FuncCastReal && (v.Kind == jsondoc.Integer || v.Kind == jsondoc.Real):
		// SQLite reads an integer of 64 bits first, for which -0 is 0.
		if i, ok := v.Integer(); ok {
			return realValue(float64(i)), nil
		}
		f := stmt.RealOf(v.Number())
		if math.IsInf(f, 0) {
			return fail(ErrNotFinite, "")
		}
		return realValue(f), nil
	}
	return fail(ErrJSONType, v.Kind.String())
}

// typeMessage is the message of an [ErrJSONType], but for its offset, of a CAST by the function f that found
// something else at the path.
func typeMessage(f stmt.Function, found string, path fmt.Stringer) string {
	takes := map[stmt.Function]string{
		stmt.FuncCastText:    "TEXT, which takes a string",
		stmt.FuncCastInteger: "INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean",
		stmt.FuncCastReal:    "REAL, which takes a number",
	}[f]
	return fmt.Sprintf("s4ql: %v at %v in a CAST to %v", found, path, takes)
}
