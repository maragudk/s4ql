package stmt

import (
	"slices"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// An insert of the rows of a select, which [recognizer.insert] reads in place of VALUES.

// selectOfInsert gives the select whose rows the insert c inserts, or nil for one that starts with VALUES or of
// DEFAULT VALUES.
func selectOfInsert(c *ast.Insert) *ast.Select {
	if c.Select == nil {
		return nil
	}
	if _, ok := c.Select.First.(*ast.Values); ok {
		return nil
	}
	return c.Select
}

// failedInsert gives the insert c with the error that SQLite gives for its select while it parses, before
// it looks for the table, and with nothing else of its text but the numbers of its parameters, or nil without
// that error, or where [failsBefore] says that another can come first: the error of [compoundError], or two
// common table expressions of one name, whichever SQLite reads first.
func (r *recognizer) failedInsert(c *ast.Insert) *Insert {
	if c.Select == nil {
		return nil
	}
	// Both errors need one of these words, and many rows of VALUES are not walked for them.
	if !slices.ContainsFunc(r.tokens, func(t ast.Token) bool {
		return t.Kind == token.Union || t.Kind == token.Except || t.Kind == token.Intersect || t.Kind == token.With
	}) {
		return nil
	}
	err, at := compoundError(c)
	if d, end := duplicateNameAt(c); d != nil && (err == nil || end < at) {
		err, at = d, end
	}
	if err == nil || r.tokens[0].Offset != c.Bounds().Start || failsBefore(c, at) {
		return nil
	}
	s := &Insert{Table: Name{Value: dequote(c.Table.Name.Name), Raw: c.Table.Name.Name.Text, Offset: c.Table.Name.Name.Offset}}
	span := Span{Start: c.Select.Bounds().Start, End: c.Select.Bounds().End}
	s.Select = &Select{Results: []ResultColumn{{Value: Term{Value: Integer(1), Span: span}}}, Span: span, withError: err}
	s.failed = true
	end := len(r.tokens)
	if r.tree.Semi.Present() {
		end--
	}
	for _, t := range r.tokens[:end] {
		if t.Kind == token.Variable {
			if t.Text != "?" {
				return nil
			}
			s.Select.Unread = append(s.Select.Unread, len(s.Select.Unread)+1)
		}
	}
	r.next = end
	return s
}

// selectToInsert is the select of the insert c, whose rows it inserts.
func (r *recognizer) selectToInsert(c *ast.Insert) *Select {
	switch {
	case c.Upserts != nil:
		r.selectEnd = c.Upserts[0].On
	case c.Returning != nil:
		r.selectEnd = c.Returning.Returning
	}
	for i := range len(c.Select.Compounds) + 1 {
		if core, ok := coreAt(c.Select, i).(*ast.SimpleSelect); ok && core.Where != nil {
			r.always = append(r.always, core.Where)
		}
	}
	outer := r.reading
	s := r.wholeSelect(c.Select)
	r.reading = outer
	return s
}

// alwaysTrue takes the WHERE w of a select of an insert that is WHERE TRUE, and reports whether it is that. SQLite's
// grammar reads an ON after the FROM of the select as that of a join, so a select without another clause
// needs it before ON CONFLICT. TRUE is a column of the table that has one of that name, or the result column with that
// alias, which is not decided here.
func (r *recognizer) alwaysTrue(w *ast.Where) bool {
	ref, ok := w.X.(*ast.ColumnRef)
	if !ok || !isTrueOrFalse(ref) || !isWord(ref.Column, "true") || !slices.Contains(r.always, w) {
		return false
	}
	r.accept(w)
	r.accept(ref)
	r.take(w.Where)
	r.take(ref.Column)
	return true
}

// conflictAdvice says what to write in place of the statement of src from the offset at, whose syntax error is
// at the offset end, if it is an insert of the rows of a select whose ON CONFLICT SQLite reads as the ON of a join,
// and is "" for any other. The ON of a join takes CONFLICT as a column and CONFLICT (a) as a call, so the error is at
// the DO after either.
func conflictAdvice(src string, at, end int) string {
	if end < 0 {
		return ""
	}
	// words are the tokens before the error, but for those in parentheses.
	var words []token.Kind
	depth := 0
	for i := at; i < end; {
		kind, n := token.Next(src[i:])
		switch {
		case kind == token.LP:
			depth++
		case kind == token.RP:
			depth--
		case depth == 0 && kind != token.Space && kind != token.Comment && kind != token.Semi:
			words = append(words, kind)
		}
		i += n
	}
	n := len(words)
	if kind, _ := token.Next(src[end:]); kind != token.Do || n < 2 || words[n-1] != token.Conflict || words[n-2] != token.On || !slices.Contains(words, token.Insert) || !slices.Contains(words, token.Select) {
		return ""
	}
	return "write WHERE TRUE before the ON CONFLICT of an INSERT with SELECT, since an ON after the FROM is read as that of a join"
}
