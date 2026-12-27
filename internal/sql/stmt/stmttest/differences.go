package stmttest

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// DifferenceClass says how s4ql differs from SQLite in a [Difference].
type DifferenceClass string

// The classes of a [Difference]. The spec allows the first alone: SQLite's answer or an error.
const (
	// ErrorForAnswer is an error of s4ql where SQLite has an answer.
	ErrorForAnswer DifferenceClass = "error where SQLite answers"
	// AnswerForError is an answer of s4ql where SQLite has an error.
	AnswerForError DifferenceClass = "answer where SQLite errors"
	// OtherRows are other values, rows, or contents of a table.
	OtherRows DifferenceClass = "other rows"
	// OtherState is another content of the tables after a statement that fails in both.
	OtherState DifferenceClass = "other state after an error"
	// OtherOrder is another order of the same rows, which neither promises.
	OtherOrder DifferenceClass = "order"
	// OtherMessage is another error.
	OtherMessage DifferenceClass = "message"
	// OtherDriver is a difference of mattn's driver, or of its SQLite, from the pinned SQLite, whose answer s4ql has.
	OtherDriver DifferenceClass = "other driver"
	// OtherTime is an error that comes at another time, before or after other rows or errors.
	OtherTime DifferenceClass = "timing"
)

// Observed is what s4ql and SQLite give for one statement.
type Observed struct {
	Src  string
	Args []any
	// Limit is the length limit in bytes, or 0 for SQLite's own.
	Limit        int
	Ours, Theirs Given
	// Unlimited is what SQLite gives without the limit.
	Unlimited Given
}

// Given is an answer: the rows, or an error, which is "not supported" with s4ql's Message for a refusal, "evaluation
// error" with it for an error of an operator, and else SQLite's code and message.
type Given struct {
	Err, Message string
	// Rows of the answer, or, beside an error, those that [Shown.Before] and [Shown.After] ask for.
	Rows []string
}

// The errors of [Given.Err] that are not SQLite's alone.
const (
	GivenRefusal    = "not supported"
	GivenEvaluation = "evaluation error"
	GivenTooBig     = "18/18: string or blob too big"
	GivenOverflow   = "1/1: integer overflow"

	givenEscape  = "1/1: ESCAPE expression must be a single character"
	givenPattern = "1/1: LIKE or GLOB pattern too complex"

	givenMalformed = "1/1: malformed JSON"
)

// Difference is a known difference between s4ql and SQLite, with what implies it, what records it, and what shows
// it on the pinned SQLite. Every excuse of a generated check is that of one.
type Difference struct {
	// ID by which an excuse and a document name the difference.
	ID    string
	Class DifferenceClass
	// When says which statements on which data have the difference.
	When string
	// Record is the document that records it, in docs, and Words are words of it that say so.
	Record, Words string
	// Excuses are the kinds under which a check of an engine counts an answer that differs so, and Driver those of a
	// check of a driver.
	Excuses, Driver []string
	// Holds is the predicate of the difference: whether what was observed is what When says of the answers, without what
	// it says of the statement. Nil for one that Test shows.
	Holds func(o Observed) bool
	// Shown is a statement with the difference.
	Shown Shown
	// Test is the test that shows the difference where one statement cannot, as package.Test.
	Test string
	// Planted are the names of bugs in the area of the difference, with spaces between them: a wrong answer that is not
	// the difference.
	Planted string
	// Decided says who decided it, and when. A difference in what a caller reads without an error, which is one of
	// [AnswerForError], [OtherRows], or [OtherState], has it, or Open.
	Decided string
	// Open says what nobody has decided about it, or "".
	Open string
}

// Shown is a statement with a [Difference] and what each side gives for it.
type Shown struct {
	// Limit of the length in bytes, or 0 for SQLite's own.
	Limit int
	Setup []string
	Src   string
	Args  []any
	// Within are statements that run before Src in one transaction with it, which starts after Setup, or nil.
	Within []string
	// After is a query of what the statement left, whose rows then stand behind those of the statement or its error,
	// or "".
	After string
	// Before puts the rows before an error in front of it.
	Before bool
	// Ours and Theirs are what s4ql and SQLite give, as [Given.String] writes it.
	Ours, Theirs string
	// Near is a statement beside it, with the same arguments, for which both give the same.
	Near string
}

// String of the answer: its rows, or its error, and then what stands behind it.
func (g Given) String() string {
	rows := "[" + strings.Join(g.Rows, "; ") + "]"
	switch {
	case g.Err == "":
		return rows
	case g.Err == GivenRefusal || g.Err == GivenEvaluation || strings.HasPrefix(g.Message, "s4ql: "):
		rows = g.Message + " " + rows
	default:
		rows = g.Err + " " + rows
	}
	return strings.TrimSuffix(rows, " []")
}

// Unordered is the text of the answer with its rows in the order of their texts.
func (g Given) Unordered() string {
	g.Rows = slices.Sorted(slices.Values(g.Rows))
	return g.String()
}

// refusedFor reports whether s4ql refuses the statement for what, where SQLite does not have a syntax error.
func refusedFor(what ...string) func(o Observed) bool {
	return func(o Observed) bool {
		return o.Ours.Err == GivenRefusal && slices.ContainsFunc(what, func(w string) bool { return strings.Contains(o.Ours.Message, w) })
	}
}

// failsWith reports whether s4ql has an error of evaluation with what, where SQLite has another answer.
func failsWith(what string) func(o Observed) bool {
	return func(o Observed) bool {
		return o.Ours.Err == GivenEvaluation && strings.Contains(o.Ours.Message, what) && o.Theirs.Err != GivenEvaluation
	}
}

// computesFirst reports whether s4ql has an error of a value that SQLite does not have, in a statement with one of parts,
// what s4ql computes there and SQLite can leave out.
func computesFirst(parts ...string) func(o Observed) bool {
	return func(o Observed) bool {
		ofValue := []string{GivenEvaluation, GivenTooBig, GivenOverflow, givenEscape, givenPattern, givenMalformed}
		return slices.Contains(ofValue, o.Ours.Err) && o.Theirs.Err != o.Ours.Err &&
			slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(strings.ToLower(o.Src), p) })
	}
}

// computesAlone reports whether the statement of src has an operator in an expression without a column or in a select in
// parentheses, which s4ql computes before it reads a row.
func computesAlone(src string) bool {
	r, err := Raise(src, 0)
	if err != nil {
		return false
	}
	for i := range r.Operators {
		if r.Alone(i) != "" || r.Subqueries(i) != nil {
			return true
		}
	}
	return false
}

// rowsForTooBig reports whether SQLite has `string or blob too big`, and s4ql the rows that SQLite gives without the
// limit, but for the sign of a zero, or any where SQLite fails without it too.
func rowsForTooBig(o Observed) bool {
	return o.Ours.Err == "" && o.Theirs.Err == GivenTooBig && (o.Unlimited.Err != "" || sameRows(unsigned(o.Ours.Rows), unsigned(o.Unlimited.Rows)))
}

// tooBigForRows reports whether s4ql has `string or blob too big`, and SQLite rows.
func tooBigForRows(o Observed) bool { return o.Ours.Err == GivenTooBig && o.Theirs.Err == "" }

// otherOrder reports whether both give the same rows in another order.
func otherOrder(o Observed) bool {
	return o.Ours.Err == "" && o.Theirs.Err == "" && !slices.Equal(o.Ours.Rows, o.Theirs.Rows) && sameRows(o.Ours.Rows, o.Theirs.Rows)
}

// otherZero reports whether both give the same rows but for the sign of a zero.
func otherZero(o Observed) bool {
	return o.Ours.Err == "" && o.Theirs.Err == "" && !sameRows(o.Ours.Rows, o.Theirs.Rows) && sameRows(unsigned(o.Ours.Rows), unsigned(o.Theirs.Rows))
}

// textOrZero matches a TEXT of a row, which has quotes, and a REAL that is a zero with a sign.
var textOrZero = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|real -0(?:,|$)`)

// unsigned gives rows without the signs of their zeros.
func unsigned(rows []string) []string {
	all := make([]string, len(rows))
	for i, r := range rows {
		all[i] = textOrZero.ReplaceAllStringFunc(r, func(v string) string {
			if strings.HasPrefix(v, `"`) {
				return v
			}
			return strings.Replace(v, "-0", "0", 1)
		})
	}
	return all
}

func sameRows(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// DifferencesOf gives the differences with the excuse kind, of which there is at least one, or an error.
func DifferencesOf(kind string) ([]Difference, error) {
	ds := byExcuse()[kind]
	if ds == nil {
		return nil, fmt.Errorf("the excuse %q is that of no known difference; add it to one of stmttest.Differences, or make the check judge it", kind)
	}
	return ds, nil
}

// byExcuse has each difference under each of its excuses, once for an excuse of both checks.
var byExcuse = sync.OnceValue(func() map[string][]Difference {
	all := map[string][]Difference{}
	for _, d := range Differences() {
		for _, kind := range slices.Concat(d.Excuses, d.Driver) {
			if ds := all[kind]; len(ds) == 0 || ds[len(ds)-1].ID != d.ID {
				all[kind] = append(ds, d)
			}
		}
	}
	return all
})

// longText is a text of n bytes.
func longText(n int) string { return strings.Repeat("x", n) }

// manyColumns are n columns behind another.
func manyColumns(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, ",c%v int", i)
	}
	return b.String()
}

// Differences are the known differences between s4ql and SQLite, in the order of
// docs/research/oracle-drift-2026-12-25.md, which found most of them.
func Differences() []Difference {
	// shownTables are the tables of most of the statements of [Differences]. A NULL and a zero stand in t, and u is
	// smaller than t.
	shownTables := []string{
		"create table t (k int primary key, a int, s text, r real) strict, without rowid",
		"insert into t values (1, 1, 'a', 1.5), (2, 2, 'b', 2.0), (3, 0, null, null)",
		"create table u (k int primary key, a int, s text) strict, without rowid",
		"insert into u values (1, 1, 'a'), (2, 1, 'b')",
	}
	return []Difference{
		{
			ID: "type-of-value", Class: ErrorForAnswer,
			When:   "a value meets a column of another type in a comparison, an insert, or an assignment",
			Record: "roadmap.md", Words: "A value must have the type of its column",
			Excuses: []string{
				"a value of another type than its column, checked against s4ql's rule",
				"an upsert refused by the rule of exact types, checked against s4ql's rules",
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"a value of another type than its column, checked against s4ql's rule",
				"an upsert refused by the rules of its types, checked against s4ql's rules",
				"a subquery of a column of another type than the column that it is compared with, checked against s4ql's rule",
			},
			Holds: refusedFor(" compared with ", " for the column "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k = '1'",
				Ours:   "s4ql: not supported: a string literal compared with the column t.k of type INT",
				Theirs: "[1]",
				Near:   "select k from t where k = 1",
			},
		},
		{
			ID: "type-of-operand", Class: ErrorForAnswer,
			When:   "an operator or a function has an operand of a type that its place does not take",
			Record: "todo/arithmetic.md", Words: "Text and blobs beside arithmetic are refused from the types",
			Excuses: []string{
				"arithmetic refused by the rule of exact types",
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"arithmetic refused by the rules of its types, checked against s4ql's rules",
			},
			Holds: refusedFor(" in arithmetic", " in text"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select s + 1 from t",
				Ours:   "s4ql: not supported: column of type TEXT in arithmetic (at offset 7)",
				Theirs: "[1; 1; null]",
				Near:   "select a + 1 from t",
			},
			Planted: "refusalShifted",
		},
		{
			ID: "argument-count", Class: ErrorForAnswer,
			When:   "the call has another number of arguments than the statement has parameters",
			Record: "roadmap.md", Words: "The number of arguments must equal the number of",
			Excuses: []string{
				"the wrong number of arguments, checked against s4ql's rule",
			},
			Driver: []string{
				"the wrong number of arguments, checked against s4ql's rule",
				"the wrong number of arguments of a text of several statements, checked against s4ql's rule",
			},
			Holds: func(o Observed) bool { return strings.HasPrefix(o.Ours.Message, "s4ql: wrong number of arguments: ") },
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k = ?",
				Ours:   "s4ql: wrong number of arguments: 0 for a statement with 1 parameter",
				Theirs: "[]",
				Near:   "select k from t where k = 1",
			},
		},
		{
			ID: "argument-value", Class: ErrorForAnswer,
			When:   "an argument is a NaN, an infinity, or a text with a NUL or without UTF-8",
			Record: "roadmap.md", Words: "A text that is not valid UTF-8 or has the character NUL",
			Excuses: []string{
				"an argument that no column holds, checked against s4ql's rule",
			},
			Driver: []string{
				"an argument that s4ql does not support, checked against s4ql's rule",
			},
			Holds: refusedFor("which is a real that is not a number", "which is an infinite real", "which is text that "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where s = ?",
				Args:   []any{"a\x00"},
				Ours:   "s4ql: not supported: argument 1, which is text that holds the character NUL",
				Theirs: "[]",
				Near:   "select k from t where s = 'b'",
			},
		},
		{
			ID: "limit-that-can-tie", Class: ErrorForAnswer,
			When:   "a LIMIT stands without an ORDER BY that holds a unique key",
			Record: "todo/limit-order.md", Words: "LIMIT without ORDER BY",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"a LIMIT whose ORDER BY can tie, checked against s4ql's rule",
			},
			Holds: refusedFor("LIMIT "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select a from t limit 1",
				Ours:   "s4ql: not supported: LIMIT without ORDER BY (at offset 22)",
				Theirs: "[1]",
				Near:   "select a from t order by k limit 1",
			},
			Decided: "Markus, 2026-11-30",
		},
		{
			ID: "limit-argument", Class: ErrorForAnswer,
			When:   "the argument of a LIMIT is no integer from 0",
			Record: "roadmap.md", Words: "a `limit` argument that is not an integer",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"an argument of the LIMIT of a subquery that is no integer from 0, checked against s4ql's rule",
			},
			Holds: refusedFor(" for LIMIT, which takes an integer from 0"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t order by k limit ?",
				Args:   []any{int64(-1)},
				Ours:   "s4ql: not supported: argument 1, which is a negative integer, for LIMIT, which takes an integer from 0",
				Theirs: "[1; 2; 3]",
				Near:   "select k from t order by k limit 1",
			},
		},
		{
			ID: "form", Class: ErrorForAnswer,
			When:   "the statement has a form that the statement pass refuses",
			Record: "../internal/sql/stmt/README.md", Words: "when SQLite's parser accepts the text and the text is not, token for token, a statement of",
			Excuses: []string{
				"a statement with a select list or EXISTS that s4ql's rules refuse, judged by the rules",
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"a correlated subquery, checked against s4ql's rule",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == GivenRefusal },
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t natural join u",
				Ours:   "s4ql: not supported: NATURAL join (at offset 16)",
				Theirs: "[1]",
				Near:   "select k from t",
			},
		},
		{
			ID: "subquery-rows", Class: ErrorForAnswer,
			When:   "a scalar subquery that s4ql computes gives a second row",
			Record: "todo/subquery-rows.md", Words: "subquery used as a value gave more than one row",
			Excuses: []string{
				"subquery that found a second row, which s4ql fails",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"a subquery that found a second row, which s4ql fails, checked against SQLite's rows of the subquery",
			},
			Holds: failsWith("more than one row"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where a = (select k from u)",
				Ours:   "s4ql: subquery used as a value gave more than one row (at offset 26)",
				Theirs: "[1]",
				Near:   "select k from t where a = (select k from u where k = 1)",
			},
			Planted: "lastRow",
		},
		{
			ID: "competing-errors", Class: OtherMessage,
			When:   "two subqueries of a statement each have an error of their own",
			Record: "todo/in-list.md", Words: "Two errors at once are refused",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Driver: []string{
				"two subqueries of * of more than one column, checked against s4ql's rule",
			},
			Holds: refusedFor("competing "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k in (select k, a from u) and a in (select k, a from u)",
				Ours:   "s4ql: not supported: competing subquery errors in WHERE (at offset 57)",
				Theirs: "1/1: sub-select returns 2 columns - expected 1",
				Near:   "select k from t where k in (select k, a from u)",
			},
		},
		{
			ID: "named-twice", Class: ErrorForAnswer,
			When:   "a column stands twice in ORDER BY, GROUP BY, SET, or a key",
			Record: "todo/names.md", Words: "A column twice in one clause is refused",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("named twice", "twice"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t order by k, k",
				Ours:   "s4ql: not supported: column named twice in ORDER BY (at offset 28)",
				Theirs: "[1; 2; 3]",
				Near:   "select k from t order by k",
			},
		},
		{
			ID: "add-to-emptied", Class: ErrorForAnswer,
			When:   "ADD COLUMN adds what only an empty table takes, after the transaction emptied the table",
			Record: "todo/schema.md", Words: "in one transaction is refused, as is a default that is an expression",
			Excuses: []string{
				"a column that only a table without rows takes, on one that the transaction emptied, checked against s4ql's rule",
			},
			Driver: []string{
				"a column for a table that the transaction emptied, checked against s4ql's rule",
			},
			Holds: refusedFor("add column", "ADD COLUMN", "column"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "alter table t add c int not null",
				Within: []string{"delete from t"},
				Ours:   "s4ql: not supported: the column c, which only a table without rows takes, on the table t, whose rows the transaction deleted",
				Theirs: "[]",
				Near:   "alter table t add c int",
			},
		},
		{
			ID: "held-column", Class: OtherMessage,
			When:   "ALTER TABLE DROP COLUMN of a column that a constraint, a foreign key, or an index holds",
			Record: "todo/schema.md", Words: "error in index i after drop column: no such column: a",
			Excuses: []string{"a column that a constraint or an index holds, checked against s4ql's rule"},
			Driver:  []string{"a column that a constraint or an index holds, checked against s4ql's rule"},
			Holds: func(o Observed) bool {
				return strings.HasPrefix(o.Ours.Message, "s4ql: not supported: ALTER TABLE DROP COLUMN of the column ") && o.Theirs.Err != ""
			},
			Shown: Shown{
				Setup:  append(slices.Clone(shownTables), "create index t_a on t (a)"),
				Src:    "alter table t drop column a",
				Ours:   "s4ql: not supported: ALTER TABLE DROP COLUMN of the column a, which an index holds (at offset 26)",
				Theirs: "1/1: error in index t_a after drop column: no such column: a",
				Near:   "alter table t drop column s",
			},
		},
		{
			ID: "add-cast-default", Class: ErrorForAnswer,
			When:   "ADD COLUMN on a table with rows has a CAST of a literal as its default",
			Record: "todo/schema.md", Words: "cast('12' as int)",
			Holds: refusedFor("default"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "alter table t add c int default (cast('12' as int))",
				After:  "select k, c from t order by k",
				Ours:   "s4ql: not supported: the column c, whose default is a CAST, on the table t, which has rows",
				Theirs: "[1,12; 2,12; 3,12]",
				Near:   "alter table t add c int default 12",
			},
		},
		{
			ID: "real-in-returning", Class: ErrorForAnswer,
			When:   "RETURNING of an insert or an update hands a REAL column on through CASE or a function",
			Record: "todo/names.md", Words: "A whole `real` in `returning`",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("REAL column as a value of CASE or of a function in RETURNING"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "insert into t (k, r) values (9, 2.0) returning coalesce(r, null)",
				Ours:   "s4ql: not supported: REAL column as a value of CASE or of a function in RETURNING (at offset 56)",
				Theirs: "[2]",
				Near:   "insert into t (k, r) values (9, 2.0) returning coalesce(r + 0.0, null)",
			},
		},
		{
			ID: "subquery-in-returning", Class: ErrorForAnswer,
			When:   "RETURNING has a subquery",
			Record: "todo/writing.md", Words: "A subquery run as a `select` after the statement can give another value",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("RETURNING"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "delete from t returning k, (select count(*) from t)",
				Ours:   "s4ql: not supported: subquery in RETURNING (at offset 27)",
				Theirs: "[1,2; 2,1; 3,0]",
				Near:   "delete from t returning k",
			},
		},
		{
			ID: "bare-column", Class: ErrorForAnswer,
			When:   "a column stands beside an aggregate and in no GROUP BY",
			Record: "todo/aggregates.md", Words: "No bare columns",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("GROUP BY", "aggregate"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select max(a), k from t",
				Ours:   "s4ql: not supported: column beside an aggregate (at offset 15)",
				Theirs: "[2,2]",
				Near:   "select max(a), max(k) from t",
			},
		},
		{
			ID: "window-that-can-tie", Class: ErrorForAnswer,
			When:   "the ORDER BY of a row_number holds no unique key",
			Record: "todo/aggregates.md", Words: "An order that can tie",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("row_number under an ORDER BY that can tie"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select row_number() over (order by a) from t",
				Ours:   "s4ql: not supported: row_number under an ORDER BY that can tie (at offset 7)",
				Theirs: "[1; 2; 3]",
				Near:   "select row_number() over (order by a, k) from t",
			},
		},
		{
			ID: "overflow", Class: ErrorForAnswer,
			When:   "an operator on integers has a value that no integer holds",
			Record: "todo/arithmetic.md", Words: "An integer overflow is an error, where SQLite gives a real",
			Excuses: []string{
				"evaluation error that SQLite's result of its operator justifies",
				"insert that computes a default, checked against s4ql's rule",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an insert that computes a default, checked against s4ql's rule",
				"an evaluation error of arithmetic, which SQLite's result of its operator justifies",
			},
			Holds: failsWith("integer overflow"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k + 9223372036854775807 from t",
				Ours:   "s4ql: integer overflow in + (at offset 7)",
				Theirs: "[real 9.223372036854776e+18; real 9.223372036854776e+18; real 9.223372036854776e+18]",
				Near:   "select k + 1 from t",
			},
			Planted: "failedRowGiven",
		},
		{
			ID: "not-finite", Class: ErrorForAnswer,
			When:   "an operator or an aggregate has a real value that is infinite",
			Record: "todo/arithmetic.md", Words: "A real result that is infinite is an error",
			Excuses: []string{
				"evaluation error that SQLite's result of its operator justifies",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an evaluation error of arithmetic, which SQLite's result of its operator justifies",
			},
			Holds: failsWith("real result that is not finite in "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select r * 1e308 from t where k = 2",
				Ours:   "s4ql: real result that is not finite in * (at offset 7)",
				Theirs: "[real +Inf]",
				Near:   "select r * 1e307 from t where k = 2",
			},
		},
		{
			ID: "division-by-zero", Class: ErrorForAnswer,
			When:   "a divisor is 0",
			Record: "todo/arithmetic.md", Words: "A division by zero gives NULL",
			Excuses: []string{
				"evaluation error that SQLite's result of its operator justifies",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an evaluation error of arithmetic, which SQLite's result of its operator justifies",
			},
			Holds: failsWith("division by zero"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select 6 / a from t",
				Ours:   "s4ql: division by zero in / (at offset 7)",
				Theirs: "[3; 6; null]",
				Near:   "select 6 / k from t",
			},
			Planted: "divisionOverflows failureEnds",
		},
		{
			ID: "literal-zero", Class: ErrorForAnswer,
			When:   "the text divides by a literal 0, or has a literal length of randomblob below 1, also where no row takes it",
			Record: "todo/expressions.md", Words: "A division by a literal 0 is refused from the text",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("division by zero", "randomblob"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select coalesce(1, 1 / 0)",
				Ours:   "s4ql: not supported: division by zero (at offset 23)",
				Theirs: "[1]",
				Near:   "select coalesce(1, 1 / (1 - 1))",
			},
		},
		{
			ID: "constants-first", Class: ErrorForAnswer,
			When:   "an expression without a column, or a subquery, fails, and no row needs it",
			Record: "roadmap.md", Words: "after it has computed every expression without a column",
			Excuses: []string{
				"part without a column of DO UPDATE that fails before the insert, checked against s4ql's rule",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: func(o Observed) bool { return computesFirst("")(o) && computesAlone(o.Src) },
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k = 99 and 1 / (1 - 1) = 1",
				Ours:   "s4ql: division by zero in / (at offset 33)",
				Theirs: "[]",
				Near:   "select k from t where k = 99 and 1 / (1 - 0) = 1",
			},
			Planted: "failureEnds",
		},
		{
			ID: "in-every-element", Class: ErrorForAnswer,
			When:   "an element of IN after an equal one fails",
			Record: "todo/in-list.md", Words: "Every element is computed.",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: computesFirst(" in ("),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k in (k, 6 / a)",
				Ours:   "s4ql: division by zero in / (at offset 31)",
				Theirs: "[1; 2; 3]",
				Near:   "select k from t where k in (k, 6 / k)",
			},
		},
		{
			ID: "unread-join", Class: ErrorForAnswer,
			When:   "a left join that nothing reads, or an inner join with an empty table, has an ON that fails",
			Record: "todo/joins.md", Words: "SQLite leaves out a left join in the middle",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: computesFirst(" join "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select t.k from t left join t as y on y.k = t.k and 6 / y.a > 0",
				Ours:   "s4ql: division by zero in / (at offset 52)",
				Theirs: "[1; 2; 3]",
				Near:   "select t.k from t left join t as y on y.k = t.k and 6 / y.k > 0",
			},
		},
		{
			ID: "unread-set-columns", Class: ErrorForAnswer,
			When:   "the subquery of an IN has several columns, in a condition or a left join that SQLite leaves out",
			Record: "todo/in-list.md", Words: "SQLite can drop a condition with its subquery",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: func(o Observed) bool {
				return strings.HasPrefix(o.Ours.Err, "1/1: sub-select returns ") && o.Theirs.Err == "" && strings.Contains(strings.ToLower(o.Src), " in (select ")
			},
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select t.k from t left join t as y on y.k = t.k and y.k not in (select k, a from u)",
				Ours:   "1/1: sub-select returns 2 columns - expected 1",
				Theirs: "[1; 2; 3]",
				Near:   "select t.k from t left join t as y on y.k = t.k and y.k not in (select k from u)",
			},
		},
		{
			ID: "unread-body", Class: ErrorForAnswer,
			When:   "a column of a body that nothing names, or a condition that SQLite moves into it, leaves out what fails",
			Record: "todo/cte.md", Words: "A column of a streamed body that nothing names",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: computesFirst(" from (", "with "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from (select k, 6 / a as w from t order by k limit 3) as x order by k desc",
				Ours:   "s4ql: division by zero in / (at offset 25)",
				Theirs: "[1; 2; 3]",
				Near:   "select k from (select k, 6 / k as w from t order by k limit 3) as x order by k desc",
			},
		},
		{
			ID: "strftime-range", Class: ErrorForAnswer,
			When:   "the clock is outside the range of the date and time functions",
			Record: "todo/date-functions.md", Words: "A time out of range is an error.",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Test: "engine.TestDifference_timeRange",
		},
		{
			ID: "random-length", Class: ErrorForAnswer,
			When:   "the length of a randomblob is NULL or below 1",
			Record: "todo/randomness.md", Words: "length of randomblob that is NULL or below 1",
			Excuses: []string{
				"insert that computes a default, checked against s4ql's rule",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an insert that computes a default, checked against s4ql's rule",
			},
			Holds: failsWith("randomblob"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select length(randomblob(a)) from t where k = 3",
				Ours:   "s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 14)",
				Theirs: "[1]",
				Near:   "select length(randomblob(k)) from t where k = 3",
			},
		},
		{
			ID: "text-that-is-none", Class: ErrorForAnswer,
			When:   "a CAST or char gives bytes that are no UTF-8, or a NUL",
			Record: "todo/text-functions.md", Words: "that is not valid UTF-8 or has the character NUL",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: failsWith("text that is not valid UTF-8"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select cast(x'ff' as text)",
				Ours:   "s4ql: text that is not valid UTF-8 or has the character NUL in cast (at offset 7)",
				Theirs: `["\xff"]`,
				Near:   "select cast(x'61' as text)",
			},
		},
		{
			ID: "json-document", Class: ErrorForAnswer,
			When:   "-> or ->> reads a document that is JSON5, or has a name twice in one object, half of a surrogate pair, or a NUL in a name",
			Record: "todo/json.md", Words: "an unpaired surrogate, and the character NUL in a name are errors of s4ql's own",
			Excuses: []string{
				"evaluation error that SQLite's result of its operator justifies",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an evaluation error of arithmetic, which SQLite's result of its operator justifies",
			},
			Holds: failsWith("s4ql: document "),
			Shown: Shown{
				Src:    "select '{\"a\":1,\"a\":2}' -> '$.a'",
				Ours:   "s4ql: document with a name twice in one object in -> (at offset 7)",
				Theirs: `["1"]`,
				Near:   "select '{\"a\":1,\"b\":2}' -> '$.a'",
			},
			Planted: "jsonComma jsonFirstName",
		},
		{
			ID: "json-type", Class: ErrorForAnswer,
			When:   "the value at a path has another type than its CAST",
			Record: "todo/json.md", Words: "SQLite converts anything to anything",
			Excuses: []string{
				"evaluation error that SQLite's result of its operator justifies",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an evaluation error of arithmetic, which SQLite's result of its operator justifies",
			},
			Holds: failsWith(" in a CAST to "),
			Shown: Shown{
				Src:    "select cast('{\"a\":true}' ->> '$.a' as text)",
				Ours:   "s4ql: a boolean at $.a in a CAST to TEXT, which takes a string (at offset 7)",
				Theirs: `["1"]`,
				Near:   "select cast('{\"a\":true}' ->> '$.a' as integer)",
			},
			Planted: "jsonTrueAny jsonWide jsonNullText",
		},
		{
			ID: "json-by-plan", Class: ErrorForAnswer,
			When:   "a text that is no JSON is one that no row needs, or that SQLite's plan leaves out",
			Record: "todo/json.md", Words: "can fail for a document that SQLite's plan leaves out",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"a select that fails for a text that is no JSON, in a row that SQLite's plan leaves out",
				"a write that fails for an argument that is no JSON, where SQLite finds no row",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == givenMalformed && computesFirst("->")(o) },
			Shown: Shown{
				Setup:  shownTables,
				Src:    "update t set s = '{' -> '$.a' where k = 99",
				Ours:   "1/1: malformed JSON",
				Theirs: "[]",
				Near:   "update t set s = '{}' -> '$.a' where k = 99",
			},
			Planted: "jsonMalformedNull",
		},
		{
			ID: "like-constant-first", Class: ErrorForAnswer,
			When:   "a pattern or an escape without a column is one that LIKE does not take, and no row needs it",
			Record: "todo/text-functions.md", Words: "A pattern or an escape character without a column",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: func(o Observed) bool {
				return (o.Ours.Err == givenEscape || o.Ours.Err == givenPattern) && o.Theirs.Err != o.Ours.Err
			},
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k > 100 and s like 'a' escape 'ab'",
				Ours:   "1/1: ESCAPE expression must be a single character",
				Theirs: "[]",
				Near:   "select k from t where k > 100 and s like 'a' escape 'b'",
			},
		},
		{
			ID: "text-constant-first", Class: ErrorForAnswer,
			When:   "a text without a column is longer than the limit, and no row needs it",
			Record: "todo/text-functions.md", Words: "a text without a column follows the rule of every other expression without a column",
			Excuses: []string{
				"text without a column, too long, which the engine computes before any row and SQLite only when a row reaches it",
				"scalar subquery with a text too long, which the engine computes and SQLite does not",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: tooBigForRows,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where k = 99 and s = lower(? || ?)",
				Args:   []any{longText(600), longText(600)},
				Ours:   "18/18: string or blob too big",
				Theirs: "[]",
				Near:   "select k from t where k = 99 and s = lower(?) and s = lower(?)",
			},
			Planted: "tooLongIsFalse",
		},
		{
			ID: "unread-set", Class: ErrorForAnswer,
			When:   "the subquery of an IN that no row needs fails",
			Record: "todo/in-list.md", Words: "The subquery is read although no row needs it",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: computesFirst(" in (select "),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where k > 99 and k in (select 6 / (k - 1) from u)",
				Ours:   "s4ql: division by zero in / (at offset 46)",
				Theirs: "[]",
				Near:   "select k from t where k > 99 and k in (select 6 / k from u)",
			},
			Planted: "conditionsAll",
		},
		{
			ID: "not-null-planned", Class: ErrorForAnswer,
			When:   "an update or a delete has an OR with a test for NULL of a column that is NOT NULL, which SQLite decides while it plans",
			Record: "todo/or.md", Words: "A test for NULL of a `not null` column",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: computesFirst(" or "),
			Shown: Shown{
				Setup:  []string{"create table n (k int primary key, a int, b int not null) strict, without rowid", "insert into n values (1, 1, 1), (2, 0, 0)"},
				Src:    "update n set a = 10 where k = 1 or 6 / a > 9 and b is null",
				After:  "select k, a from n order by k",
				Ours:   "s4ql: division by zero in / (at offset 35) [1,1; 2,0]",
				Theirs: "[1,10; 2,0]",
				Near:   "update n set a = 10 where k = 1 or a > 9 and b is null",
			},
		},
		{
			ID: "long-literal", Class: ErrorForAnswer,
			When:   "a literal is longer than the limit, and SQLite computes it for no row, or measures it nowhere",
			Record: "todo/writing.md", Words: "A literal longer than the limit",
			Excuses: []string{
				"a literal longer than the length limit, checked against s4ql's rule",
				"an update or a delete with a literal longer than the length limit, checked against s4ql's rule",
				"a literal in a condition longer than the length limit, for which SQLite gives rows, checked against s4ql's rule",
			},
			Holds: tooBigForRows,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where k = 99 and s = lower('" + longText(1001) + "')",
				Ours:   "18/18: string or blob too big",
				Theirs: "[]",
				Near:   "select k from t where k = 99 and s = lower('x')",
			},
		},
		{
			ID: "record-slip", Class: ErrorForAnswer,
			When:   "a record of a later row is over the limit by the bytes that SQLite's allocator leaves free",
			Record: "todo/sql-front-end.md", Words: "a record that is too long in an update of many rows",
			Excuses: []string{
				"an update of rows of which SQLite does not measure every record, checked by an update of each row alone",
				"an insert of rows of which SQLite does not measure every record, checked by an insert of each row alone",
			},
			Test: "engine.TestRowsSlip",
		},
		{
			ID: "row-over-limit", Class: ErrorForAnswer,
			When:   "a row of a DISTINCT, a group, or a window could make a record over the limit in some plan of SQLite",
			Record: "todo/distinct.md", Words: "Rows over the length limit",
			Excuses: []string{
				"a grouped select whose record is longer than the length limit, checked against SQLite and the length of the rows",
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("over the length limit"),
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select distinct ?, ? from t where k = 1",
				Args:   []any{longText(600), longText(600)},
				Ours:   "s4ql: not supported: SELECT DISTINCT of a row over the length limit (at offset 7)",
				Theirs: `["xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"]`,
				Near:   "select ?, ? from t where k = 1",
			},
		},
		{
			ID: "cache-text", Class: ErrorForAnswer,
			When:   "the statement of a table in the cache, with every name in quotes, is longer than the limit, and the text of the statement is not",
			Record: "todo/slice-04.md", Words: "whose statement in the cache is longer than the limit",
			Excuses: []string{
				"a create table whose statement in the cache is longer than the length limit, checked against the length of that statement",
			},
			Holds: refusedFor("longer than the length limit"),
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "create table c (k int primary key" + manyColumns(90) + ") strict, without rowid",
				Ours:   "s4ql: not supported: the table c, whose statement in the cache is longer than the length limit",
				Theirs: "[]",
				Near:   "create table c (k int primary key) strict, without rowid",
			},
		},
		{
			ID: "blob-that-conflicts", Class: ErrorForAnswer,
			When:   "a literal blob over the limit stands in a row of an insert that meets a conflict",
			Record: "todo/writing.md", Words: "A blob literal that is too long, in a row that meets a conflict",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: tooBigForRows,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table b (k int primary key, v blob) strict, without rowid", "insert into b values (1, x'00')"},
				Src:    "insert into b values (2, x'00'), (1, x'" + strings.Repeat("00", 1001) + "') on conflict (k) do nothing",
				Ours:   "18/18: string or blob too big",
				Theirs: "[]",
				Near:   "insert into b values (2, x'00'), (1, x'00') on conflict (k) do nothing",
			},
		},
		{
			ID: "sorted-groups", Class: ErrorForAnswer,
			When:   "the record of a group is over the limit for the ORDER BY, and SQLite reads the groups in that order without a sort",
			Record: "todo/answers.md", Words: "The record of a finished group that SQLite may not sort",
			Excuses: []string{
				"a grouped select whose record is longer than the length limit, checked against SQLite and the length of the rows",
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: tooBigForRows,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table g (k int primary key, n int not null, s text not null) strict, without rowid", "insert into g values (1, 1, 'a'), (2, 2, '" + longText(600) + "')"},
				Src:    "select n, s, count(*), s from g group by n, s order by n, s",
				Before: true,
				Ours:   `18/18: string or blob too big [1,"a",1,"a"]`,
				Theirs: `[1,"a",1,"a"; 2,"` + longText(600) + `",1,"` + longText(600) + `"]`,
				Near:   "select n, s, count(*) from g group by n, s order by n, s",
			},
			Planted: "longGroupsRefused",
		},
		{
			ID: "sorted-record", Class: AnswerForError,
			When:   "the record that SQLite sorts of a row is over the limit",
			Record: "todo/slice-13.md", Words: "stays as a known difference, by the lead's decision",
			Excuses: []string{
				"a sorted select that SQLite refuses for the length of what it sorts, checked against SQLite without the length limit",
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table l (k int primary key, s text, v int) strict, without rowid", "insert into l values (1, '" + longText(600) + "', 1)"},
				Src:    "select s, s || 'y' from l order by v, k",
				Ours:   `["xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxy"]`,
				Theirs: "18/18: string or blob too big",
				Near:   "select s from l order by v, k",
			},
			Decided: "the lead, in slice 13",
		},
		{
			ID: "streamed-group-record", Class: AnswerForError,
			When:   "a value of a body that s4ql streams is computed from columns that pass the limit in SQLite's record of a row of a GROUP BY, which has them beside the value",
			Record: "todo/answers.md", Words: "The record of a `group by` over a body that s4ql streams",
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table l (k int primary key, s text, v int) strict, without rowid", "insert into l values (1, '" + longText(600) + "', 1)"},
				Src:    "select max(n) from (select s || '' as x, length(s) as n, 1 as c from l) group by x",
				Ours:   "[600]",
				Theirs: "18/18: string or blob too big",
				Near:   "select max(n) from (select s || '' as x, k + 1 as n, 1 as c from l) group by x",
			},
			Open: "s4ql would have to keep the columns beside each value of the body",
		},
		{
			ID: "returned-record", Class: AnswerForError,
			When:   "a row of RETURNING is over the limit",
			Record: "todo/slice-14.md", Words: "the lead kept as a known difference",
			Excuses: []string{
				"a statement with RETURNING, which SQLite refuses for the length of a row of RETURNING, checked against SQLite without the length limit",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "insert into u values (7, 7, ?) returning s, s",
				Args:   []any{longText(600)},
				Ours:   `["xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"]`,
				Theirs: "18/18: string or blob too big",
				Near:   "insert into u values (7, 7, ?) returning k",
			},
			Decided: "the lead, 2026-11-25",
		},
		{
			ID: "added-default", Class: AnswerForError,
			When:   "a row with the default of an added column is over the limit, and a statement copies it",
			Record: "todo/schema.md", Words: "A row of an earlier commit can be longer",
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table l (k int primary key, s text, v int) strict, without rowid", "insert into l values (1, '" + longText(600) + "', 1)", "insert into l values (2, 'a', 1)", "alter table l add c text default '" + longText(410) + "'"},
				Src:    "select k from l order by c, s",
				Ours:   "[1; 2]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from l order by s",
			},
			Open: "nobody has decided whether s4ql measures a row with an added default as SQLite does",
		},
		{
			ID: "table-comments", Class: AnswerForError,
			When:   "the text of a table is over the limit with its comments, and not without them",
			Record: "todo/schema.md", Words: "with its comments, which s4ql does not have",
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table c (k int primary key /* " + longText(700) + " */) strict, without rowid"},
				Src:    "alter table c add v text default '" + longText(300) + "'",
				Ours:   "[]",
				Theirs: "18/18: string or blob too big",
				Near:   "alter table c add v int",
			},
			Open: "nobody has decided whether comments count for the length of a table",
		},
		{
			ID: "too-big-in-transaction", Class: OtherState,
			When:   "a write in a transaction has string or blob too big, and SQLite holds no statement journal for it: it rolls the transaction back",
			Record: "todo/writing.md", Words: "`string or blob too big` in a transaction",
			Holds: func(o Observed) bool {
				return o.Ours.Err == GivenTooBig && o.Theirs.Err == GivenTooBig && !slices.Equal(o.Ours.Rows, o.Theirs.Rows)
			},
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table l (k int primary key, s text, v int) strict, without rowid", "insert into l values (1, 'a', 1)", "insert into l values (2, '" + longText(600) + "', 1)"},
				Src:    "delete from l returning s || s",
				Within: []string{"update l set v = 5"},
				After:  "select k, v from l order by k",
				Ours:   "18/18: string or blob too big [1,5; 2,5]",
				Theirs: "18/18: string or blob too big [1,1; 2,1]",
				Near:   "update l set v = 9 returning s || s",
			},
			Planted: "keepTooBig",
			Decided: "Markus, 2026-12-25: a statement that fails partway leaves nothing changed in its transaction",
		},
		{
			ID: "text-order", Class: AnswerForError,
			When:   "a text over the limit stands in a condition that SQLite tests before one that the text has first, and no row reaches it in the order of the text",
			Record: "todo/or.md", Words: "## Known differences from SQLite",
			Excuses: []string{
				"text that SQLite finds too long only on rows that the access of the engine does not read",
				"text with a column that SQLite finds too long on a row of the access of the engine, which SQLite reads otherwise and computes on no row",
				"comparison with NULL, which makes the engine read no row, beside a text that SQLite finds too long",
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where k = 99 and s || (? || ?) = 'x'",
				Args:   []any{longText(600), longText(600)},
				Ours:   "[]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from t where k = 99 and s || ? = 'x' and s || ? = 'x'",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
			Planted: "tooLongIsFalse",
		},
		{
			ID: "or-order", Class: AnswerForError,
			When:   "a side of an OR has a subquery, which SQLite tests last, and a side that fails follows it",
			Record: "todo/or.md", Words: "The order of the sides",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where (select count(*) from u) > 0 or s || ? || ? = 'x'",
				Args:   []any{longText(600), longText(600)},
				Ours:   "[1; 2; 3]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from t where (select count(*) from u) > 0 or s || ? = 'x' or s || ? = 'x'",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
			Planted: "conditionsTurned longDropsLast",
		},
		{
			ID: "or-equalities", Class: AnswerForError,
			When:   "sides of an OR are equalities of one column, which SQLite reads as an IN",
			Record: "todo/or.md", Words: "Equalities of one column",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == "" && o.Theirs.Err == GivenOverflow },
			Shown: Shown{
				Setup:  []string{"create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 1)"},
				Src:    "update t set a = 10 where k = 1 or k = abs(?)",
				Args:   []any{int64(math.MinInt64)},
				After:  "select k, a from t order by k",
				Ours:   "[1,10]",
				Theirs: "1/1: integer overflow [1,1]",
				Near:   "update t set a = 10 where k = 1 or k = abs(5) and ? < 0",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
		},
		{
			ID: "constant-part", Class: AnswerForError,
			When:   "a part without a column of a larger expression is over the limit, and no row reaches it",
			Record: "todo/or.md", Words: "A long concatenation inside a larger expression",
			Excuses: []string{
				"part without a column of a text with a column, too long, which SQLite computes before any row and the engine on each row",
				"text of a subquery without a call, too long, which SQLite computes before any row and the engine with the subquery",
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where k >= 0 or s || (? || ?) = 'x'",
				Args:   []any{longText(600), longText(600)},
				Ours:   "[1; 2; 3]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from t where k >= 0 or s || ? = 'x' or s || ? = 'x'",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
			Planted: "tooLongIsFalse longDropsLast",
		},
		{
			ID: "rejected-left-join", Class: AnswerForError,
			When:   "the ON of a left join whose WHERE leaves out the row of NULLs has a text over the limit",
			Record: "todo/or.md", Words: "A long concatenation in the `on` of a left join",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select t.k, u.k from t left join u on u.k = t.k and (t.k > 0 or u.s = ? || ?) where u.k > 0",
				Args:   []any{longText(600), longText(600)},
				Ours:   "[1,1; 2,2]",
				Theirs: "18/18: string or blob too big",
				Near:   "select t.k, u.k from t left join u on u.k = t.k and (t.k > 0 or u.s = ? or u.s = ?) where u.k > 0",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
		},
		{
			ID: "like-propagated", Class: AnswerForError,
			When:   "a WHERE sets a column equal to a constant that a LIKE has as its escape, and no row has it",
			Record: "todo/text-functions.md", Words: "An equality that gives every column of a `like` its value",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Driver: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == "" && strings.HasPrefix(o.Theirs.Err, "1/1: ESCAPE ") },
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where s = 'kiwi' and s like 'a' escape s",
				Ours:   "[]",
				Theirs: "1/1: ESCAPE expression must be a single character",
				Near:   "select k from t where s = 'k' and s like 'a' escape s",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
		},
		{
			ID: "random-bound", Class: AnswerForError,
			When:   "a randomblob is the bound of a search of a key",
			Record: "todo/sql-front-end.md", Words: "as the bound of its search",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table e (k text primary key) strict, without rowid"},
				Src:    "select k from e where k > hex(randomblob(1000))",
				Ours:   "[]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from e where k > hex(randomblob(10))",
			},
			Decided: "the lead, from the spec",
		},
		{
			ID: "distinct-behind-limit", Class: AnswerForError,
			When:   "a DISTINCT under an ORDER BY of its whole list and a LIMIT has an error behind its last row",
			Record: "todo/distinct.md", Words: "An error behind a `limit`",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table d (k int primary key, g int, s text) strict, without rowid", "create index dg on d (g)", "insert into d values (1, 1, 'a')", "insert into d values (2, 1, '" + longText(600) + "')"},
				Src:    "select distinct g from d where s || s || s <> 'q' order by g limit 1",
				Ours:   "[1]",
				Theirs: "18/18: string or blob too big",
				Near:   "select distinct g from d where s || 'x' <> 'q' order by g limit 1",
			},
			Decided: "the lead, 2026-12-24",
		},
		{
			ID: "groups-behind-limit", Class: AnswerForError,
			When:   "a sum of a group behind the last of a LIMIT overflows, and SQLite sorts the groups",
			Record: "todo/cte.md", Words: "A `limit` on groups with a `sum`",
			Excuses: []string{
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == "" && o.Theirs.Err == GivenOverflow },
			Shown: Shown{
				Setup:  []string{"create table g (k int primary key, g int, a int, h int) strict, without rowid", "insert into g values (1, 2, 2, 9223372036854775807), (2, 2, 2, 1), (3, 1, 1, 1)"},
				Src:    "select g, a, sum(h) from g group by g, a order by a, g limit 1",
				Ours:   "[1,1,1]",
				Theirs: "1/1: integer overflow",
				Near:   "select g, a, min(h) from g group by g, a order by a, g limit 1",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
		},
		{
			ID: "joined-total", Class: ErrorForAnswer,
			When:   "the integers of a sum over a body with a join of a UNION ALL overflow in some order, and not in the one that SQLite reads",
			Record: "todo/union.md", Words: "fails where any order of its rows overflows",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Driver: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == GivenOverflow && o.Theirs.Err == "" },
			Shown: Shown{
				Setup:  []string{"create table p (k int primary key) strict, without rowid", "insert into p values (1), (2)"},
				Src:    "select sum(v) from (select x.v from p join (select 1 as a, 5000000000000000000 as v union all select 1, -5000000000000000000 union all select 2, 5000000000000000000) as x on x.a = p.k union all select -1)",
				Ours:   "1/1: integer overflow",
				Theirs: "[4999999999999999999]",
				Near:   "select sum(v / 4) from (select x.v from p join (select 1 as a, 5000000000000000000 as v union all select 1, -5000000000000000000 union all select 2, 5000000000000000000) as x on x.a = p.k union all select -1)",
			},
			Planted: "sumsOneOrder",
		},
		{
			ID: "running-total", Class: AnswerForError,
			When:   "the running total of a sum overflows in SQLite's order of the rows and not in s4ql's, or the other way round",
			Record: "todo/aggregates.md", Words: "An aggregate reads forward",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: func(o Observed) bool { return (o.Ours.Err == GivenOverflow) != (o.Theirs.Err == GivenOverflow) },
			Shown: Shown{
				Setup:  []string{"create table g (k int primary key, h int) strict, without rowid", "create index gh on g (h desc)", "insert into g values (1, 1), (2, -1), (3, 9223372036854775807)"},
				Src:    "select sum(h) from g",
				Ours:   "[9223372036854775807]",
				Theirs: "1/1: integer overflow",
				Near:   "select max(h) from g",
			},
			Decided: "Markus, 2026-12-18: an aggregate reads forward",
		},
		{
			ID: "unique-by-access", Class: AnswerForError,
			When:   "an update moves the values of a unique column, and the order of its rows decides whether two meet",
			Record: "todo/schema.md", Words: "succeeds in s4ql, which reads the rows by the index on `v`",
			Excuses: []string{
				"an update of a unique column that the order of its rows decides, checked row by row in each order",
			},
			Holds: func(o Observed) bool {
				return strings.HasPrefix(o.Ours.Err, "19/") != strings.HasPrefix(o.Theirs.Err, "19/")
			},
			Shown: Shown{
				Setup:  []string{"create table q (k int primary key, n int unique, v int) strict, without rowid", "create index qv on q (v desc)", "insert into q values (1, 1, 1), (2, 2, 2)"},
				Src:    "update q set n = n - 1",
				After:  "select k, n from q order by k",
				Ours:   "[1,0; 2,1]",
				Theirs: "19/2067: UNIQUE constraint failed: q.n [1,1; 2,2]",
				Near:   "update q set n = n - 5",
			},
			Planted: "uniqueKeyOrder",
			Decided: "Markus, 2026-12-24",
		},
		{
			ID: "zero-of-distinct", Class: OtherRows,
			When:   "rows that a DISTINCT or a GROUP BY takes for one have a zero of each sign",
			Record: "roadmap.md", Words: "Of equal rows, the first one read shows",
			Excuses: []string{
				"a zero of the sign that SQLite gives on another path",
			},
			Holds: otherZero,
			Shown: Shown{
				Setup:  []string{"create table z (k int primary key, x real) strict, without rowid", "create index zx on z (x desc)", "insert into z values (1, -1.0), (2, 1.0)"},
				Src:    "select distinct x * 0.0 from z",
				Ours:   "[real -0]",
				Theirs: "[real 0]",
				Near:   "select distinct x * 1.0 from z",
			},
			Decided: "Markus, 2026-12-25: SQLite's rule for the order in which s4ql reads",
		},
		{
			ID: "zero-of-extremum", Class: OtherRows,
			When:   "a min or a max has a zero of each sign to choose from",
			Record: "todo/aggregates.md", Words: "which of 0.0 and -0.0 a `min` or `max` keeps",
			Holds: otherZero,
			Shown: Shown{
				Setup:  []string{"create table z (k int primary key, x real) strict, without rowid", "create index zx on z (x desc)", "insert into z values (1, -1.0), (2, 1.0)"},
				Src:    "select max(x * 0.0) from z",
				Ours:   "[real -0]",
				Theirs: "[real 0]",
				Near:   "select max(x) from z",
			},
			Decided: "Markus, 2026-12-18: an aggregate reads forward",
		},
		{
			ID: "sum-of-reals", Class: OtherRows,
			When:   "a sum or an avg adds reals, whose last bits follow the order of the rows",
			Record: "todo/aggregates.md", Words: "the last bits of a `sum` or `avg` of reals",
			Excuses: []string{
				"a sum that SQLite gives on another path",
				"a sum over a body that SQLite orders by its window",
			},
			Holds: func(o Observed) bool {
				return o.Ours.Err == "" && o.Theirs.Err == "" && !sameRows(o.Ours.Rows, o.Theirs.Rows)
			},
			Shown: Shown{
				Setup:  []string{"create table f (k int primary key, x real) strict, without rowid", "create index fx on f (x desc)", "insert into f values (1, 0.1), (2, 1e100), (3, 0.3), (4, -1e100), (5, 1e16), (6, 0.7), (7, 1e84), (8, -1e84)"},
				Src:    "select sum(x) from f",
				Ours:   "[real 1.0000000000000002e+16]",
				Theirs: "[real 0]",
				Near:   "select max(x) from f",
			},
			Decided: "Markus, 2026-12-25: nothing is refused, the checks compare the bits, and the last bits may differ on data made to cancel",
		},
		{
			ID: "clock", Class: OtherRows,
			When:   "a statement reads the clock more than once",
			Record: "todo/date-functions.md", Words: "SQLite reads its clock at each step",
			Test:    "engine.TestDifference_clock",
			Decided: "the spec",
		},
		{
			ID: "order-without-order-by", Class: OtherOrder,
			When:   "the statement has no ORDER BY",
			Record: "roadmap.md", Words: "reads its access forward or backward, drawn for each query",
			Holds: otherOrder,
			Shown: Shown{
				Setup:  []string{"create table z (k int primary key, x real) strict, without rowid", "create index zx on z (x)", "insert into z values (1, 2.0), (2, 1.0)"},
				Src:    "select k, x from z where x > -9.0",
				Ours:   "[1,real 2; 2,real 1]",
				Theirs: "[2,real 1; 1,real 2]",
				Near:   "select k, x from z where x > -9.0 order by k",
			},
		},
		{
			ID: "order-of-ties", Class: OtherOrder,
			When:   "rows tie in the ORDER BY",
			Record: "roadmap.md", Words: "it draws one direction for the rows that tie",
			Holds: otherOrder,
			Shown: Shown{
				Setup:  []string{"create table z (k int primary key, x real, v int) strict, without rowid", "insert into z values (1, 2.0, 1), (2, 1.0, 1)"},
				Src:    "select k from z order by v",
				Ours:   "[2; 1]",
				Theirs: "[1; 2]",
				Near:   "select k from z order by v, k",
			},
		},
		{
			ID: "order-of-returning", Class: OtherOrder,
			When:   "RETURNING gives several rows",
			Record: "roadmap.md", Words: "come in the order of the primary key of the rows that the statement changed, or in its reverse",
			Holds: otherOrder,
			Shown: Shown{
				Setup:  []string{"create table z (k int primary key, x real) strict, without rowid", "insert into z values (1, 2.0), (2, 1.0)"},
				Src:    "delete from z returning k",
				Ours:   "[2; 1]",
				Theirs: "[1; 2]",
				Near:   "delete from z where k = 1 returning k",
			},
		},
		{
			ID: "order-of-distinct", Class: OtherOrder,
			When:   "a DISTINCT, a GROUP BY, or a window has no ORDER BY",
			Record: "todo/distinct.md", Words: "The order without `order by`",
			Holds: otherOrder,
			Shown: Shown{
				Setup:  []string{"create table o (k int primary key, a int) strict, without rowid", "insert into o values (1, 2), (2, 1), (3, 2)"},
				Src:    "select distinct a from o",
				Ours:   "[1; 2]",
				Theirs: "[2; 1]",
				Near:   "select distinct a from o order by a",
			},
		},
		{
			ID: "foreign-key", Class: ErrorForAnswer,
			When:   "a foreign key whose parent is not there, not unique, or of another type, or a DROP that takes the parent of one away",
			Record: "todo/schema.md", Words: "is refused, as are a key to columns that are not unique together",
			Excuses: []string{"a statement that s4ql refuses for a foreign key, checked against its rule"},
			Driver:  []string{"a statement refused for a foreign key, checked against s4ql's rule"},
			Holds:   refusedFor("FOREIGN KEY"),
			Shown: Shown{
				Setup:  []string{"create table p (k int primary key, u int) strict, without rowid"},
				Src:    "create table c (k int primary key, a int references p (u)) strict, without rowid",
				Ours:   "s4ql: not supported: FOREIGN KEY to columns of the table p that are not unique together (at offset 52)",
				Theirs: "[]",
				Near:   "create table c (k int primary key, a int references p (k)) strict, without rowid",
			},
		},
		{
			ID: "foreign-key-recount", Class: OtherRows,
			When:   "changes() after DROP TABLE of a table that references itself",
			Record: "todo/schema.md", Words: "SQLite gives the number of its rows",
			Excuses: []string{"foreign keys: DROP TABLE of a table that references itself, after which SQLite counts its rows"},
			Holds: func(o Observed) bool {
				return o.Ours.Err == "" && o.Theirs.Err == "" && o.Ours.String() != o.Theirs.String()
			},
			Test: "engine.TestDifference_dropCounted",
			Open: "nobody has decided whether changes() counts the rows of a dropped table",
		},
		{
			ID: "later-syntax-error", Class: OtherMessage,
			When:   "the text has an error that SQLite finds in the schema while it parses, and a syntax error behind it",
			Record: "todo/sql-front-end.md", Words: "a syntax error never depends on the database",
			Excuses: []string{
				"error about the database before a syntax error, a known gap",
				"syntax error where SQLite does not say, a known gap",
			},
			Driver: []string{
				"error about the database before a syntax error, a known gap",
				"syntax error where SQLite does not say, a known gap",
			},
			Holds: func(o Observed) bool {
				return strings.Contains(o.Ours.Err, "syntax error") && o.Theirs.Err != o.Ours.Err
			},
			Shown: Shown{
				Setup:  shownTables,
				Src:    "alter table nosuch add v1 int primary key x y",
				Ours:   `1/1: near "x": syntax error`,
				Theirs: "1/1: no such table: nosuch",
				Near:   "alter table nosuch add v1 int",
			},
		},
		{
			ID: "exists-before-syntax", Class: OtherMessage,
			When:   "a CREATE TABLE has the name of a table that exists, and a syntax error behind it",
			Record: "todo/sql-front-end.md", Words: "already exists` before a later syntax error",
			Excuses: []string{
				"already exists after the start of a table, accepted",
			},
			Driver: []string{
				"already exists after the start of a table, accepted",
			},
			Holds: func(o Observed) bool {
				return strings.Contains(o.Ours.Err, "syntax error") && o.Theirs.Err != o.Ours.Err
			},
			Shown: Shown{
				Setup:  shownTables,
				Src:    "create table t (v1 int primary key) x y",
				Ours:   `1/1: near "y": syntax error`,
				Theirs: "1/1: table t already exists",
				Near:   "create table t (v1 int primary key) strict, without rowid",
			},
		},
		{
			ID: "window-misuse", Class: OtherMessage,
			When:   "a window function stands outside the select list",
			Record: "todo/aggregates.md", Words: "A window function outside the select list",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("window"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where row_number() over (order by k) = 1",
				Ours:   "s4ql: not supported: window function outside the select list (at offset 22)",
				Theirs: "1/1: misuse of window function row_number()",
				Near:   "select k from t where nosuch = 1",
			},
		},
		{
			ID: "which-write-error", Class: OtherMessage,
			When:   "two rows of a write have two errors, and SQLite reads them in another order",
			Record: "todo/update-order.md", Words: "SQLite's planner decides",
			Excuses: []string{
				"an update whose rows SQLite's planner reads by another access than the rules, checked row by row in each order",
			},
			Holds: func(o Observed) bool {
				return strings.HasPrefix(o.Ours.Err, "19/") && strings.HasPrefix(o.Theirs.Err, "19/") && o.Ours.Err != o.Theirs.Err
			},
			Shown: Shown{
				Setup:  []string{"create table w (k int primary key, p int, q int, x int not null, y int not null) strict, without rowid", "create index wp on w (p desc)", "insert into w values (1, null, 1, 1, 1), (2, 1, null, 1, 1)"},
				Src:    "update w set x = p, y = q",
				Ours:   "19/1299: NOT NULL constraint failed: w.x",
				Theirs: "19/1299: NOT NULL constraint failed: w.y",
				Near:   "update w set x = 1, y = q",
			},
		},
		{
			ID: "parser-limits", Class: OtherMessage,
			When:   "an expression is deeper than SQLite's limit",
			Record: "../internal/sql/stmt/README.md", Words: "WHERE deeper than SQLite's limit",
			Excuses: []string{
				"a refusal, judged by the model of the statement or by the rules, where SQLite answers",
			},
			Holds: refusedFor("limit", "deep"),
			Shown: Shown{
				Setup:  shownTables,
				Src:    "select k from t where a = 1" + strings.Repeat(" + 1", 1200),
				Ours:   "s4ql: not supported: WHERE deeper than SQLite's limit (at offset 4024)",
				Theirs: "1/1: Expression tree is too large (maximum depth 1000)",
				Near:   "select k from t where a = 1 + 1",
			},
		},
		{
			ID: "rows-before-error", Class: OtherTime,
			When:   "an error comes at a later row, where one side sorts and the other streams",
			Record: "todo/distinct.md", Words: "Rows before an error",
			Holds: func(o Observed) bool {
				return o.Ours.Err != "" && o.Ours.Err == o.Theirs.Err && !slices.Equal(o.Ours.Rows, o.Theirs.Rows)
			},
			Shown: Shown{
				Limit:  1000,
				Setup:  []string{"create table l (k int primary key, s text) strict, without rowid", "insert into l values (1, 'a'), (2, 'b')", "insert into l values (3, '" + longText(600) + "')"},
				Src:    "select distinct hex(s) from l",
				Before: true,
				Ours:   "18/18: string or blob too big",
				Theirs: `18/18: string or blob too big ["61"; "62"]`,
				Near:   "select distinct s from l",
			},
		},
		{
			ID: "error-beside-too-big", Class: OtherTime,
			When:   "a division by zero or an overflow stands beside a text over the limit",
			Record: "todo/or.md", Words: "An evaluation error beside a long text without a column",
			Excuses: []string{
				"an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer",
			},
			Holds: func(o Observed) bool { return o.Ours.Err == GivenEvaluation && o.Theirs.Err == GivenTooBig },
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where a = 9 / ? and s = ? || ?",
				Args:   []any{int64(0), longText(600), longText(600)},
				Ours:   "s4ql: division by zero in / (at offset 26)",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from t where a = 9",
			},
		},
		{
			ID: "query-or-next", Class: OtherTime,
			When:   "the first row of a query of the driver has an error",
			Record: "todo/driver.md", Words: "SQLite gives `no such table`, `already exists`, and `has no column named` when it prepares the text",
			Driver: []string{
				"SQLite's error at prepare, s4ql's at the run of the statement",
				"a statement prepared outside the transaction, whose names only the transaction has, compared as prepared in it",
			},
			Test: "drivercheck.TestGenerated",
		},
		{
			ID: "text-propagated", Class: AnswerForError,
			When:   "a WHERE sets a column equal to a constant that a text over the limit reads, and no row has it",
			Record: "todo/text-functions.md", Words: "SQLite propagates a constant of an equality of the WHERE",
			Excuses: []string{
				"text that SQLite makes a constant by an equality of its WHERE and finds too long before any row, which the engine computes for each row",
				"rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails",
			},
			Holds: rowsForTooBig,
			Shown: Shown{
				Limit:  1000,
				Setup:  shownTables,
				Src:    "select k from t where s = 'q' and s || ? = 'x'",
				Args:   []any{longText(1000)},
				Ours:   "[]",
				Theirs: "18/18: string or blob too big",
				Near:   "select k from t where s = 'q'",
			},
			Decided: "the spec: s4ql's written order decides, and not SQLite's plan",
		},
		{
			ID: "isolation-level", Class: ErrorForAnswer,
			When:   "a begin of the driver names an isolation level other than the default and serializable",
			Record: "todo/driver.md", Words: "an isolation level that is not supported gives",
			Driver: []string{
				"an isolation level that s4ql does not support, checked against s4ql's rule",
			},
			Test: "drivercheck.TestPair",
		},
		{
			ID: "rows-open", Class: ErrorForAnswer,
			When:   "a statement of the driver runs in a transaction while rows of the transaction are open",
			Record: "roadmap.md", Words: "A statement while rows of the same transaction are open stays refused",
			Driver: []string{
				"a statement while the rows of the transaction are open, checked against s4ql's rule",
			},
			Test: "drivercheck.TestPair",
		},
		{
			ID: "transaction-open", Class: OtherMessage,
			When:   "a begin of the driver on a connection whose transaction is open",
			Record: "todo/slice-03.md", Words: "Both fail with `ErrTxOpen` while a transaction is open on the connection",
			Driver: []string{
				"a begin on a connection whose transaction is open, refused by both with their own errors",
			},
			Test: "drivercheck.TestPair",
		},
		{
			ID: "mattn-double-quotes", Class: OtherDriver,
			When:   "a name in double quotes is no column, and mattn's SQLite reads it as a string",
			Record: "todo/several-statements.md", Words: "the pinned build's error of a name in double quotes",
			Driver: []string{
				"a select, an update, a delete, a create index, an upsert, or an insert with RETURNING with a name in double quotes that is no column, which mattn's SQLite reads as a string, checked against the pinned build's error",
				"a statement with a subquery with a name in double quotes that is no column, which mattn's SQLite reads as a string, checked to fail on its names",
			},
			Test: "drivercheck.TestPair",
		},
		{
			ID: "mattn-spaces", Class: OtherDriver,
			When:   "mattn trims a space that SQLite reads as a part of a token",
			Record: "todo/several-statements.md", Words: "that Go's `strings.TrimSpace` removes and SQLite does not read as spaces",
			Driver: []string{
				"spaces that mattn trims and SQLite does not take for spaces",
			},
			Test: "drivercheck.TestSeveral",
		},
		{
			ID: "mattn-changes", Class: OtherDriver,
			When:   "the count of changes of a text of several statements that ends in RETURNING",
			Record: "todo/several-statements.md", Words: "where s4ql gives SQLite's count and not mattn's",
			Driver: []string{
				"mattn's result of the statement before a last statement with RETURNING, where s4ql gives SQLite's count",
			},
			Test: "drivercheck.TestSeveral",
		},
	}
}
