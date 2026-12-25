package stmt_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// schemaRefusal gives the name what of a refusal as the README has it, if it is one of the schema: without the
// name of the statement's table or index, the names before the columns in place of a *, and what a statement adds
// that has a position in ORDER BY, a common table expression called sqlite_master, or a name without a table.
func schemaRefusal(what string) string {
	const value = `(?:'(?:[^']|\'\')*'|\?)`
	for _, r := range []struct{ form, readme string }{
		{`(?s)(lower\((?:tbl_)?name\) = lower)\((?:` + value + `|[^'?].*)\)`, "$1(?)"},
		{`(?s)(?:left )?join sqlite_master .* ON .*\.type = 'index' AND .* in its place`, "join sqlite_master i ON i.type = 'index' AND lower(i.tbl_name) = lower(m.name) in its place"},
		{`(?s)^(\* of sqlite_master; write) .* (in its place, since its columns)`, "$1 type, name, tbl_name $2"},
		{`^(?:pragma_|PRAGMA )(table|index|foreign_key)_x?(list|info);`, "PRAGMA ${1}_$2;"},
		{`(i\.tbl_name\) = lower\(m\.name\) in its place), with AND and the condition that it has now in brackets, where only the name of the index can be read`, "$1"},
		{`^(?:oid|_rowid_) of sqlite_master;`, "rowid of sqlite_master;"},
		{`(of sqlite_master;.*); if it is a column of (?:another table, write the name of that table before it|a table in the subquery, give that table another alias)$`, "$1"},
		{`(rootpage are not kept), and count each position in ORDER BY and GROUP BY anew$`, "$1"},
		{`(write sqlite_master .*), and give the common table expression of that name another$`, "$1"},
		{`(sqlite_master, which is the same table), and give the common table expression of that name another$`, "$1"},
	} {
		what = regexp.MustCompile(r.form).ReplaceAllString(what, r.readme)
	}
	return what
}

// schemaWord is the name of the table of the tables and the indexes, in any case of its letters. The flag i would
// take the letter ſ for an s too, and SQLite does not.
var schemaWord = regexp.MustCompile(`[sS][qQ][lL][iI][tT][eE]_[mM][aA][sS][tT][eE][rR]`)

// checkSchemaMeaning checks the statement s of the text src, which names sqlite_master: it says what the same
// text says of an ordinary table with a name as long, whose meaning [checkMeaning] checks.
func checkSchemaMeaning(t testing.TB, src string, s stmt.Statement) {
	t.Helper()
	plain := "plain_masters"
	for i := 0; strings.Contains(strings.ToLower(src), plain); i++ {
		plain = fmt.Sprintf("plain_%07d", i)
	}
	replaced := schemaWord.ReplaceAllString(src, plain)
	p, err := stmt.Check(replaced)
	is.NotError(t, err, replaced)
	pointer := regexp.MustCompile(`0x[0-9a-f]{6,}`)
	show := func(s stmt.Statement) string {
		return schemaWord.ReplaceAllString(pointer.ReplaceAllString(fmt.Sprintf("%+v", s), "pointer"), plain)
	}
	is.Equal(t, show(p), show(s), src)
	checkMeaning(t, replaced, p)
}

func TestCheck_schema(t *testing.T) {
	const (
		text   = "; the text of a statement is not kept, and type, name, and tbl_name are what can be read"
		pages  = "; pages are not numbered, and type, name, and tbl_name are what can be read"
		number = " of sqlite_master; its rows have no number, and name is their key"
		other  = "; if it is a column of another table, write the name of that table before it"
		kept   = " in its place, since its columns sql and rootpage are not kept"
		anew   = ", and count each position in ORDER BY and GROUP BY anew"
		tables = "write SELECT name FROM sqlite_master WHERE type = 'table'"
		exists = "the columns of a table t are those of the result of SELECT * FROM t WHERE 1 = 0, which gives no row, and its key, NOT NULL, and defaults cannot be read; for whether the table exists, write SELECT count(*) FROM sqlite_master WHERE type = 'table' AND lower(name) = lower("
		noKey  = ", which leaves out the index of a primary key"
		temp   = "no table is temporary, and every table and index is in sqlite_master, so read that alone"
	)
	for _, test := range []struct{ src, what string }{
		// What runs: any select, by any spelling of the name, but for the columns that are not kept.
		{"select type, name, tbl_name from sqlite_master", ""},
		{`select "NAME" from "SQLite_Master" where type = 'table' order by name`, ""},
		{"select exists (select * from sqlite_master where type = 'table' and name = ?)", ""},
		{"select t.name, i.name from sqlite_master t left join sqlite_master i on i.tbl_name = t.name", ""},
		{"select name from t where name in (select name from sqlite_master)", ""},
		{"select name from sqlite_master where name = 'ſqlite_master'", ""},
		{"with sqlite_master as (select k as sql from t) select sql from sqlite_master", ""},
		{"with sqlite_master as (select k as sql from t) select * from sqlite_master", ""},
		{"select t.sql from t join sqlite_master m on m.name = t.name", ""},
		{"select t.*, m.name from t join sqlite_master m on m.name = t.name", ""},
		{"select sql from (select name, 1 as sql from sqlite_master)", ""},
		{"delete from t where name not in (select name from sqlite_master)", ""},

		// Its columns that are not kept, the first of the text first.
		{"select * from sqlite_master", "* of sqlite_master; write type, name, tbl_name" + kept},
		{"select m.*, sql from sqlite_master m", "* of sqlite_master; write m.type, m.name, m.tbl_name" + kept},
		{"select sql, * from sqlite_master", "column sql of sqlite_master" + text + other},
		{"select * from sqlite_master a join sqlite_master b on b.name = a.name", "* of sqlite_master; write a.type, a.name, a.tbl_name, b.type, b.name, b.tbl_name" + kept},
		{"select * from t join sqlite_master m on m.name = t.name", "* of sqlite_master; write t.*, m.type, m.name, m.tbl_name" + kept},
		{`select "SQL" from sqlite_master`, "column sql of sqlite_master" + text + other},
		{"select name from sqlite_master m where m.sql like '%x%'", "column sql of sqlite_master" + text},
		{"select name from sqlite_master order by rootpage", "column rootpage of sqlite_master" + pages + other},
		{"select sqlite_master.rootpage from sqlite_master", "column rootpage of sqlite_master" + pages},
		{"select rowid from sqlite_master", "rowid" + number + other},
		{"select m.oid from sqlite_master m", "oid" + number},
		{"select name from sqlite_master where _rowid_ = 1", "_rowid_" + number + other},
		{"select k from t where exists (select 1 from sqlite_master m where m.sql = t.s)", "column sql of sqlite_master" + text},
		{"select sqlite_schema.name from sqlite_master", "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"},

		// A name that is of another table, or of a result column.
		{"select name as sql from sqlite_master order by sql", ""},
		{"select name as sql from sqlite_master group by sql", "column sql of sqlite_master" + text + other},
		{"select name as sql, row_number() over (order by sql) from sqlite_master", "column sql of sqlite_master" + text + other},
		{"select name from sqlite_master m where exists (select 1 from t m where m.sql = 1)", "column sql of sqlite_master" + text + "; if it is a column of a table in the subquery, give that table another alias"},
		{"select name from sqlite_master where exists (select 1 from t sqlite_schema where sqlite_schema.k = 1)", "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"},
		{"select name from sqlite_master m where exists (select 1 from t m where m.k = 1)", ""},
		{"select sqlite_schema.* from sqlite_master join t sqlite_schema on t.k = 1", "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"},
		{"select name as sql from sqlite_master union select name from t order by sql", "name of a column in the ORDER BY of a compound that reads sqlite_master; write the position that it has in the list, as in ORDER BY 2"},
		{"select name from sqlite_master m union select name from t order by m.name", ""},
		{"select name from sqlite_master m where exists (select 1 from t where m.sql = 1)", "column sql of sqlite_master" + text},
		{"select k from t sqlite_schema where exists (select 1 from sqlite_master where name = sqlite_schema.k)", "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"},
		{"select sqlite_schema.name from sqlite_master join sqlite_master sqlite_schema on sqlite_master.name = 't'", "sqlite_schema before a column beside sqlite_master; give each table an alias of its own, and write that before the column"},
		{"select name from sqlite_master union select name from sqlite_master m order by sqlite_schema.name", "name of a column in the ORDER BY of a compound that reads sqlite_master; write the position that it has in the list, as in ORDER BY 2"},
		{"select name from sqlite_master union select name from t sqlite_schema order by sqlite_schema.name", "name of a column in the ORDER BY of a compound that reads sqlite_master; write the position that it has in the list, as in ORDER BY 2"},
		{"select name from sqlite_master m union select name from t sqlite_schema order by sqlite_schema.name", ""},

		// A * that EXISTS counts, and the positions that it moves.
		{"select exists (select * from sqlite_master order by 4)", "* of sqlite_master; write type, name, tbl_name" + kept + anew},
		{"select exists (select *, 1 from sqlite_master)", "* of sqlite_master; write type, name, tbl_name" + kept},
		{"select *, count(*) from sqlite_master group by 1", "* of sqlite_master; write type, name, tbl_name" + kept + anew},

		// Its other names, and the other tables of SQLite about its schema.
		{"select name from sqlite_schema", "sqlite_schema; write sqlite_master, which is the same table"},
		{`select name from "SQLITE_SCHEMA"`, "sqlite_schema; write sqlite_master, which is the same table"},
		{"select name from main.sqlite_master", "schema name before sqlite_master; write sqlite_master alone"},
		{"select name from main.sqlite_schema", "schema name before sqlite_schema; write sqlite_master alone"},
		{"select name from temp.sqlite_master", "schema name before sqlite_master; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select name from temp.sqlite_schema", "schema name before sqlite_schema; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"with sqlite_master as (select 1 as name) select name from main.sqlite_master", "schema name before sqlite_master; write sqlite_master alone, and give the common table expression of that name another"},
		{"with sqlite_master as (select 1 as name) select name from sqlite_schema", "sqlite_schema; write sqlite_master, which is the same table, and give the common table expression of that name another"},
		{"with sqlite_schema as (select 1 as name) select name from sqlite_schema", "reserved table name"},
		{"with pragma_table_info as (select 1 as name) select name from pragma_table_info", "name of a virtual table of SQLite"},
		{"select name from main.t", "schema name"},
		{"select name from sqlite_temp_master", "sqlite_temp_master; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select name from sqlite_temp_schema", "sqlite_temp_schema; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select seq from sqlite_sequence", "sqlite_sequence; no table has AUTOINCREMENT, so there is no such table, and sqlite_master lists the tables that there are"},
		{"select * from sqlite_stat1", "reserved table name"},

		// The PRAGMAs that read the schema, as statements and as tables.
		{"pragma table_list", "PRAGMA table_list; " + tables + ", which leaves out the tables of SQLite itself"},
		{"pragma main.table_list('t')", "PRAGMA table_list; " + tables + " AND lower(name) = lower('t'), which leaves out the tables of SQLite itself"},
		{"select name from pragma_table_list", "pragma_table_list; " + tables + ", which leaves out the tables of SQLite itself"},
		{"pragma table_info(t)", "PRAGMA table_info; " + exists + "'t')"},
		{`PRAGMA table_xinfo = "it's"`, "PRAGMA table_xinfo; " + exists + "'it''s')"},
		{"pragma table_info", "PRAGMA table_info; " + exists + "?)"},
		{"pragma table_info(-1)", "PRAGMA table_info; " + exists + "?)"},
		{"select name from pragma_table_info('t')", "pragma_table_info; " + exists + "'t')"},
		{"select name from pragma_table_info(?)", "pragma_table_info; " + exists + "?)"},
		{"select name from pragma_table_info", "pragma_table_info; " + exists + "?)"},
		{"pragma index_list(t)", "PRAGMA index_list; write SELECT name FROM sqlite_master WHERE type = 'index' AND lower(tbl_name) = lower('t'), which leaves out the index of a primary key; whether an index is unique cannot be read"},
		{"pragma index_xinfo(i)", "PRAGMA index_xinfo; the columns of an index cannot be read; for whether the index exists, write SELECT count(*) FROM sqlite_master WHERE type = 'index' AND lower(name) = lower('i')" + noKey},
		{"pragma foreign_key_list(t)", "PRAGMA foreign_key_list; the foreign keys of a table cannot be read"},
		{"select * from pragma_foreign_key_list('t')", "pragma_foreign_key_list; the foreign keys of a table cannot be read"},
		{"pragma temp.table_info(t)", "PRAGMA table_info; " + temp},
		{"pragma temp.foreign_key_list(t)", "PRAGMA foreign_key_list; " + temp},
		{"pragma other.table_info(t)", "PRAGMA"},
		{"select name from pragma_table_info('t', 'TEMP')", "pragma_table_info; " + temp},
		{"select name from pragma_table_info('t', 'main')", "pragma_table_info; " + exists + "'t')"},
		{"select name from pragma_table_info('t', ?)", "table-valued function"},
		{"select name from pragma_table_info(lower('T'))", "pragma_table_info; " + exists + "?)"},
		{"select 1 from sqlite_master m join pragma_table_info(m.name) p", "pragma_table_info; " + exists + "?)"},
		{`select 1 from sqlite_master "M" join pragma_index_list("M".name) p`, "pragma_index_list; join sqlite_master p ON p.type = 'index' AND lower(p.tbl_name) = lower(\"M\".name) in its place" + noKey + "; whether an index is unique cannot be read; write the name of the table before each column of the statement"},
		{"select 1 from sqlite_master m left outer join pragma_index_list(m.name) on 1 = 1", "pragma_index_list; left join sqlite_master i ON i.type = 'index' AND lower(i.tbl_name) = lower(m.name) in its place, with AND and the condition that it has now in brackets, where only the name of the index can be read" + noKey + "; whether an index is unique cannot be read; write the name of the table before each column of the statement"},
		{"select * from sqlite_master m join pragma_index_list(m.name)", "* of sqlite_master; write m.type, m.name, m.tbl_name, and the columns of the subquery or the function without an alias," + kept},
		{"select * from (select 1 as a) join sqlite_master m on 1 = 1 join t on 1 = 1", "* of sqlite_master; write m.type, m.name, m.tbl_name, t.*, and the columns of the subquery or the function without an alias," + kept},
		{"select 1 from sqlite_master join pragma_index_list(name) p", "pragma_index_list; write SELECT name FROM sqlite_master WHERE type = 'index' AND lower(tbl_name) = lower(?)" + noKey + "; whether an index is unique cannot be read"},
		{"pragma user_version", "PRAGMA"},
		{"explain pragma table_list", "EXPLAIN"},

		// Everything that would write to them.
		{"insert into sqlite_master (name) values ('t')", "reserved table name"},
		{"update sqlite_master set name = 't'", "reserved table name"},
		{"delete from sqlite_master", "reserved table name"},
		{"drop table sqlite_master", "reserved table name"},
		{"create table sqlite_master (name text primary key) strict, without rowid", "reserved table name"},
		{"create table Sqlite_x (name text primary key) strict, without rowid", "reserved table name"},
		{"create index i on sqlite_master (name)", "reserved table name"},
		{"alter table sqlite_master add column n int", "reserved table name"},
	} {
		t.Run("should run it, or refuse it with what to write: "+test.src, func(t *testing.T) {
			_, s := verify(t, test.src)
			if test.what == "" {
				is.True(t, s != nil, test.src)
				return
			}
			_, err := stmt.Check(test.src)
			is.Error(t, stmt.ErrNotSupported, err)
			got := messageForm.FindStringSubmatch(err.Error())
			is.True(t, got != nil, err.Error())
			is.Equal(t, test.what, got[1])
		})
	}
}
