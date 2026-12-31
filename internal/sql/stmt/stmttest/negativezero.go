package stmttest

import (
	"regexp"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// A REAL column of s4ql holds no -0.0, and a write of one fails. SQLite stores it. A constraint CHECK on each REAL
// column has SQLite fail the same writes: it tests the constraints of a row in the order of the table, after its NOT
// NULL and before it looks for the values of another row, as s4ql does.

// negativeZeroMark stands around such a CHECK in the text of a table, which [WithoutNegativeZeroChecks] looks for.
const negativeZeroMark = "/*-0*/"

// NegativeZeroChecks gives the CREATE TABLE or the ALTER TABLE ADD COLUMN src with a CHECK of -0.0 after the type of
// each REAL column, and any other text as it is.
func NegativeZeroChecks(src string) string {
	var ts []token.Token
	for _, t := range token.Tokens(src) {
		if t.Kind != token.Space && t.Kind != token.Comment && t.Kind != token.Semi {
			ts = append(ts, t)
		}
	}
	word := func(i int, words ...string) bool {
		for j, w := range words {
			if i+j >= len(ts) || !strings.EqualFold(ts[i+j].Text(src), w) {
				return false
			}
		}
		return true
	}
	// starts are the tokens at which the text can have a column.
	var starts []int
	switch {
	case word(0, "create", "table"):
		depth := 0
		for i, t := range ts {
			switch t.Kind {
			case token.LP:
				if depth++; depth == 1 && len(starts) == 0 {
					starts = append(starts, i+1)
				}
			case token.RP:
				depth--
			case token.Comma:
				if depth == 1 {
					starts = append(starts, i+1)
				}
			}
		}
	case word(0, "alter", "table") && word(3, "add", "column"):
		starts = []int{5}
	case word(0, "alter", "table") && word(3, "add"):
		starts = []int{4}
	}
	var b strings.Builder
	last := 0
	for _, i := range starts {
		if !word(i+1, "real") {
			continue
		}
		// A name such as current_time is no column in an expression, unless it is in quotes.
		name, end := Quote(dequoteAny(ts[i].Text(src))), ts[i+1].Offset+ts[i+1].Len
		b.WriteString(src[last:end])
		b.WriteString(" " + negativeZeroMark + "check(" + name + "<>0.0 or atan2(0.0," + name + ")=0.0)" + negativeZeroMark)
		last = end
	}
	return b.String() + src[last:]
}

var negativeZeroCheck = regexp.MustCompile(` /\*-0\*/.*?/\*-0\*/`)

// WithoutNegativeZeroChecks gives the text of a table as it is without the checks of [NegativeZeroChecks].
func WithoutNegativeZeroChecks(text string) string {
	if !strings.Contains(text, negativeZeroMark) {
		return text
	}
	return negativeZeroCheck.ReplaceAllString(text, "")
}

// NegativeZeroColumn reports whether SQLite's message is that of a check of [NegativeZeroChecks], and gives the name of
// its column. No table of s4ql has another CHECK.
func NegativeZeroColumn(message string) (string, bool) {
	return strings.CutPrefix(message, "CHECK constraint failed: ")
}

// WrittenTable gives the name of the table that the INSERT or the UPDATE src writes, or "" for another text.
func WrittenTable(src string) string {
	e := editsOf(src)
	if e == nil {
		return ""
	}
	switch s := e.root.Cmd.(type) {
	case *ast.Insert:
		return dequoteAny(s.Table.Name.Name.Text)
	case *ast.Update:
		return dequoteAny(s.Table.Name.Name.Text)
	}
	return ""
}
