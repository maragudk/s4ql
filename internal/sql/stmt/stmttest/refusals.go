package stmttest

import (
	_ "embed"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// refusalForms are the whole messages of the refusals that a model of this package gives by their start, without
// "s4ql: not supported: " and the offset. <name> is a name as a statement can write it, <column> one that can have
// that of its table, <columns> a list of those, and <terms> a list of columns and expressions, which must parse as that of an ORDER BY. <beside> is
// what a message says of the other unique columns of the tables.
var refusalForms = []string{
	`LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of <name>, such as its primary key <columns><beside>`,
	`LIMIT under an ORDER BY that can tie; add <columns> to the ORDER BY, so that it holds the primary key <columns> of <name><beside>`,
	`LIMIT under an ORDER BY that can tie; add the columns of a unique key of <name> to the ORDER BY, such as its primary key <columns><beside>`,
	`LIMIT on a join without ORDER BY on (both|all) primary keys; include <columns><beside>`,
	`LIMIT without ORDER BY on every GROUP BY column`,
	`LIMIT on a compound SELECT without ORDER BY; add ORDER BY \d+(, \d+)*`,
	`LIMIT on a compound SELECT whose rows can tie in the ORDER BY; order by \d+(, \d+)* too`,
	`LIMIT on SELECT DISTINCT without ORDER BY; (write <terms> before the \*, and )?add ORDER BY <terms>(, with x as the alias of the subquery)?`,
	`LIMIT on SELECT DISTINCT under an ORDER BY that can tie; (write <terms> before the \*, and )?add <terms> to the ORDER BY(, with x as the alias of the subquery)?`,
	`ORDER BY( <column>)? outside the list of SELECT DISTINCT; ` +
		`(leave out ORDER BY, which decides nothing (for one row|in a subquery without LIMIT)` +
		`|<add>|<group>|<add>, or <group>` +
		`|read the values? in a statement of its own, and (write them in the list|bind it), or, if it names a column of the statement around it, run it for each row with the values of the row as arguments)`,
	`(LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; <tie>order by|row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; <tie>order its window by) (<columns>|it( and <columns>)?) too(, with x as the alias of the subquery)?<beside>`,
	`(LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY; <adds>order by|row_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; <adds>order its window by) (it|them)( and <columns>)? too<aliases>`,
	`(left )?join without a lookup on <name>; a CTE or a subquery in FROM of more than one row needs an equality( in ON)? of one of its columns with a column of (the outer|the left|an earlier) table or a constant, and where none holds for every pair, a result column one\d* of the value 1, and <name>\.one\d* = 1 in the ON(, with every column under its name, such as x\.k AS k, in place of a \* that would show it)?<aliases>`,
	`row_number under an ORDER BY that can tie; add <columns> to the ORDER BY of its window<beside>`,

	`column named twice in (GROUP|ORDER) BY; leave out the later one(, and write its literals everywhere as the first one does)?`,

	`left join without a lookup on <name>; create an index on <name>\(<name>\)`,
	`join without a lookup on <name>; create an index on <name>\(<name>\)( or write (the|the first two) tables in the other order)?`,
	`(left )?join without a lookup on <name>; an expression of (the outer|the left|an earlier) row cannot supply the key; compare <column> with a column of (the outer|the left|an earlier) table alone or a constant`,
	`(left )?join without a lookup on <name>; pin the first column of a key or index by equality( in ON)? with a column of (the outer|the left|an earlier) table or a constant`,
	`join without a lookup on <name>; an OR does not find rows; write one join for each side of the OR, and take a pair that two of them give once`,
	`left join without a lookup on <name>; an OR does not find rows of the right table; write one JOIN for each side of the OR, take a pair that two of them give once, and select the left rows that no pair has on their own`,
	`left join without a lookup on <name>; (WHERE|the ON of a later join) does not find rows of the right table; (move the equality on <column> into (its own )?ON, where it decides which rows match, or )?write JOIN for the same rows`,

	`ON( of a left join)? that names <name>, a table after its join; ` +
		`((create an index on <name>\(<name>\)( and one on <name>\(<name>\))?, and )?` +
		`(move the condition into WHERE(, and <repeat>)?(<find>|,? for the same rows)` +
		`|join <name> before <name>(, and write (the columns in the order that they have now|<name>\.\*(, <name>\.\*)*) in place of \*)?(; <repeat>)?(; of the conditions in their two ONs, write each that names <name> in the ON of <name>, each other that names <name> in the ON of <name>, and the rest in WHERE)?` +
		`|move the condition into the ON of <name>, where it decides which rows of <name> match(<find>)?)` +
		`|find the rows of <name> by <equality>)`,

	`alias of the select list in a subquery; write the column or the expression that it names in its place`,
	`DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1, or LIMIT 0 where it has that`,
	`column outside a subquery in its ORDER BY; leave it out, as it orders nothing`,
	`column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero`,
	`correlated subquery in the select list beside an aggregate or a GROUP BY; write the SELECT without it, DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with those in the SELECT around it, as in SELECT x\.g, x\.n, \(SELECT \.\.\. = x\.g\) FROM \(SELECT g, count\(\*\) AS n \.\.\. GROUP BY g\) AS x`,
	`correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with an alias for the subquery, and those clauses in the SELECT around it, as in SELECT DISTINCT \* FROM \(SELECT \.\.\., \(SELECT \.\.\.\) AS v FROM \.\.\.\) AS x`,
	`correlated subquery in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT \* FROM \(SELECT \.\.\. GROUP BY \.\.\.\) AS x WHERE x\.v IN \(SELECT \.\.\.\)`,
	`correlated subquery in SET that reads the table of the update, where SQLite sees the rows that the update has changed so far, which no rewrite gives; to compute from the rows as they were before it, select the primary keys and the values first, and write SET c = CASE k WHEN \? THEN \? ... END WHERE k IN \(\?, ...\)`,
}

// adviceText holds the whole messages of the refusals that a [Sequence] draws with a part of their advice in
// [Call.Advice], one a line, as [refusalForms] has them but in the text itself: only a <part> stands for others.
//
//go:embed advice.txt
var adviceText string

// advisedPattern matches the messages of [adviceText], with the offset if there is one.
var advisedPattern = sync.OnceValue(func() *regexp.Regexp {
	parts := strings.NewReplacer(
		"<name>", `("([^"]|"")*"|\S+)`, "<type>", "[A-Z]+", "<function>", "[a-z_]+",
		"<value>", "(column of type [A-Z]+|integer|real|text|blob)", "<kinds>", "[a-z, ]+", "<loss>", "(, which [^;]+)?", "<kind>", "(an integer|a real|text|a blob)", "<number>", `\d+`, "<parameter>", `[?:@$]\w*`, "<literal>", `'([^']|'')*'`, "<columns>", `(\S+\.)?type, (\S+\.)?name, (\S+\.)?tbl_name`, "<path>", `'\$[^']*'`, "<statement>", `\n.+`,
		"<operands>", "[^;]+", "<clause>", "(UNION|DISTINCT|ORDER BY)", "<other>", "(, and give each other type a result column of its own, with NULL in the SELECTs without it)?",
		"<sorted>", "(, and in ORDER BY write the column of the [a-z]+( before that of the [a-z]+)+, each in the same direction)?",
		"<arguments>", `(, with the arguments in the order \d+(, \d+)*)?`, "<limit>", "(; LIMIT needs the primary key of each table in ORDER BY)?",
	)
	var forms []string
	for line := range strings.Lines(adviceText) {
		forms = append(forms, parts.Replace(regexp.QuoteMeta(strings.TrimSuffix(line, "\n"))))
	}
	return regexp.MustCompile(`(?s)^(` + strings.Join(forms, "|") + `)( \(at offset \d+\))?$`)
})

// refusalPattern matches the messages of [refusalForms], with the offset. Its groups are the <terms>.
var refusalPattern = sync.OnceValue(func() *regexp.Regexp {
	forms := strings.Join(refusalForms, "|")
	for _, part := range [][2]string{
		{"<add>", `add (<column>|the term(, with the expression in place of each alias that is no column,)?) to the list(, before any \*, with an alias to order by)?(, leave out LIMIT, and drop the duplicates and limit the rows in the application|, and drop the duplicates in the application)`},
		{"<group>", `write GROUP BY in place of DISTINCT and ORDER BY (min\(\) of the term and then the column of the list|<terms>)`},
		{"<find>", `, and find the rows of <name> by <equality>`},
		{"<equality>", `an equality( in its ON)? of the first column of a key or index with a column of an earlier table or a constant, which can give other rows`},
		{"<repeat>", `repeat the equality that finds the rows of <name> in its ON`},
		{"<tie>", `(add (<column>|the expression of its GROUP BY)(, (<column>|the expression of its GROUP BY))* to its list( and to that of each body inside it that lacks it)?(, under a name of its own)?, and )?`},
		{"<beside>", `(; <columns>(, which( with <columns>)? (are|is) unique and NOT NULL,)? (does|do) in place of <columns>|; <columns> (are|is) unique too, but several rows can have NULL there|; <columns> (does|do) not count, since NULL is allowed there)*`},
		{"<adds>", `add <columns> to the list of <name>( and <columns> to the list of <name>)*( and to that of each body inside it that lacks it)?,( each)? under a name of its own, and `},
		{"<aliases>", `(, with x\d*( and x\d*)* as the (alias of the subquery|aliases of the subqueries))?`},
		{"<columns>", `<column>(, <column>)*`},
		{"<column>", `<name>(\.<name>)?`},
		{"<name>", `("([^"]|"")*"|[^\s,;().]+)`},
	} {
		forms = strings.ReplaceAll(forms, part[0], part[1])
	}
	// Every other group captures nothing.
	forms = regexp.MustCompile(`\[[^]]*\]|\\\(|\(`).ReplaceAllStringFunc(forms, func(s string) string {
		return map[bool]string{true: "(?:", false: s}[s == "("]
	})
	return regexp.MustCompile(`(?s)^(?:` + strings.ReplaceAll(forms, "<terms>", `(.+?)`) + `) \(at offset \d+\)$`)
})

// wholeRefusal reports whether message, without "s4ql: not supported: ", is one of [refusalForms].
func wholeRefusal(message string) bool {
	groups := refusalPattern().FindStringSubmatch(message)
	if groups == nil {
		return false
	}
	return !slices.ContainsFunc(groups[1:], func(terms string) bool {
		if terms == "" {
			return false
		}
		_, err := stmt.Check("SELECT (SELECT 1 FROM t ORDER BY " + terms + ", 1 LIMIT 1)")
		var refused *stmt.NotSupportedError
		return err != nil && !errors.As(err, &refused)
	})
}

// refusedWith reports whether got is the message of the refusal that begins with start, but for the case of the
// names and their quotes: the whole of got has one of [refusalForms]. A start for a join without a lookup that names
// no index allows none.
func refusedWith(got, start string) bool {
	plain := func(s string) string { return asciiFold(strings.ReplaceAll(s, `"`, "")) }
	got, start = strings.TrimPrefix(got, "s4ql: not supported: "), strings.TrimPrefix(start, "s4ql: not supported: ")
	if strings.HasSuffix(start, " (at offset ") {
		// The rules give the whole message.
		offset, ok := strings.CutPrefix(plain(got), plain(start))
		_, err := strconv.ParseUint(strings.TrimSuffix(offset, ")"), 10, 64)
		return ok && err == nil && strings.HasSuffix(offset, ")")
	}
	if strings.HasSuffix(start, "; ") && strings.Contains(start, refusedLookup) && strings.Contains(got, "; create an index on ") {
		return false
	}
	return strings.HasPrefix(plain(got), plain(start)) && wholeRefusal(got)
}
