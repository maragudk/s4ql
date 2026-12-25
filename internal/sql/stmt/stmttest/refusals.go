package stmttest

import (
	"regexp"
	"strings"
	"sync"
)

// refusalForms are the whole messages of the refusals that a model of this package gives by their start, without
// "s4ql: not supported: " and the offset. <name> is a name as a statement can write it, <column> one that can have
// that of its table, <columns> a list of those, <terms> a list of columns and expressions, and <table> the name
// of a table as it was created.
var refusalForms = []string{
	`LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of <table>, such as its primary key <columns>`,
	`LIMIT under an ORDER BY that can tie; add <columns> to the ORDER BY, so that it holds the primary key <columns> of <table>`,
	`LIMIT under an ORDER BY that can tie; add the columns of a unique key of <table> to the ORDER BY, such as its primary key <columns>`,
	`LIMIT on a join without ORDER BY on (both|all) primary keys; include <columns>`,
	`LIMIT without ORDER BY on every GROUP BY column`,
	`LIMIT on a compound SELECT without ORDER BY; add ORDER BY \d+(, \d+)*`,
	`LIMIT on a compound SELECT whose rows can tie in the ORDER BY; order by \d+(, \d+)* too`,
	`LIMIT on SELECT DISTINCT without ORDER BY; (write <terms> before the \*, and )?add ORDER BY <terms>(, with x as the alias of the subquery)?`,
	`LIMIT on SELECT DISTINCT under an ORDER BY that can tie; (write <terms> before the \*, and )?add <terms> to the ORDER BY(, with x as the alias of the subquery)?`,
	`ORDER BY <terms> outside the list of SELECT DISTINCT; <terms>`,
	`(LIMIT|row_number) over a CTE or a subquery in FROM whose rows can tie in the ORDER BY( of its window)?; <terms>`,
	`row_number under an ORDER BY that can tie; add <columns> to the ORDER BY of its window`,

	`column named twice in (GROUP|ORDER) BY; leave out the later one(, and write its literals everywhere as the first one does)?`,

	`(left )?join without a lookup on <table>; create an index on <name>\(<name>\)( or write (the|the first two) tables in the other order)?`,
	`(left )?join without a lookup on <table>; an expression of (the outer|the left|an earlier) row cannot supply the key; compare <column> with a column of (the outer|the left|an earlier) table alone or a constant`,
	`(left )?join without a lookup on <table>; pin the first column of a key or index by equality( in ON)? with a column of (the outer|the left|an earlier) table or a constant`,
	`join without a lookup on <table>; an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once`,
	`left join without a lookup on <table>; an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own`,
	`left join without a lookup on <table>; (WHERE|the ON of a later join) does not find rows of the right table; (move the equality on <column> into (its own )?ON, where it decides which rows match, or )?write JOIN for the same rows`,

	`ON( of a left join)? that names <name>, a table after its join; ` +
		`((create an index on <name>\(<name>\)( and one on <name>\(<name>\))?, and )?` +
		`(move the condition into WHERE(, and <repeat>)?(<find>|,? for the same rows)` +
		`|join <name> before <name>(, and write <terms>)?(; <repeat>)?(; of the conditions in their two ONs, write each that names <name> in the ON of <name>, each other that names <name> in the ON of <name>, and the rest in WHERE)?` +
		`|move the condition into the ON of <name>, where it decides which rows of <name> match(<find>)?)` +
		`|find the rows of <name> by <equality>)`,

	`alias of the select list in a subquery; write the column or the expression that it names in its place`,
	`DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1, or LIMIT 0 where it has that`,
	`column outside a subquery in its ORDER BY; leave it out, as it orders nothing`,
	`column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero`,
	`correlated subquery in the select list beside an aggregate or a GROUP BY; write the SELECT without it, DISTINCT, ORDER BY, and LIMIT as a subquery in FROM`,
	`correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT, ORDER BY, and LIMIT as a subquery in FROM`,
	`correlated subquery in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM`,
	`correlated subquery in SET that reads the table of the update, where SQLite sees the rows that the update has changed so far, which no rewrite gives; to compute from the rows as they were before it, select the primary keys and the values first, and write SET c = CASE k WHEN \? THEN \? ... END WHERE k IN \(\?, ...\)`,
}

// refusalPattern matches the messages of [refusalForms], with the offset.
var refusalPattern = sync.OnceValue(func() *regexp.Regexp {
	forms := strings.Join(refusalForms, "|")
	for _, part := range [][2]string{
		{"<find>", `, and find the rows of <name> by <equality>`},
		{"<equality>", `an equality( in its ON)? of the first column of a key or index with a column of an earlier table or a constant, which can give other rows`},
		{"<repeat>", `repeat the equality that finds the rows of <name> in its ON`},
		{"<columns>", `<column>(, <column>)*`},
		{"<column>", `<name>(\.<name>)?`},
		{"<name>", `("([^"]|"")*"|[^\s,;().]+)`},
		{"<table>", `.+?`},
		{"<terms>", `.+?`},
	} {
		forms = strings.ReplaceAll(forms, part[0], part[1])
	}
	return regexp.MustCompile(`(?s)^(` + forms + `) \(at offset \d+\)$`)
})

// refusedWith reports whether got is the message of the refusal that begins with start, but for the case of the
// names and their quotes: the whole of got has one of [refusalForms].
func refusedWith(got, start string) bool {
	plain := func(s string) string { return asciiFold(strings.ReplaceAll(s, `"`, "")) }
	got = strings.TrimPrefix(got, "s4ql: not supported: ")
	return strings.HasPrefix(plain(got), plain(start)) && refusalPattern().MatchString(got)
}
