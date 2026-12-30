package stmt_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/stmt"
)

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
	const ()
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
		{"select * from sqlite_master", "* of sqlite_master"},
		{"select m.*, sql from sqlite_master m", "* of sqlite_master"},
		{"select sql, * from sqlite_master", "column sql of sqlite_master"},
		{"select * from sqlite_master a join sqlite_master b on b.name = a.name", "* of sqlite_master"},
		{"select * from t join sqlite_master m on m.name = t.name", "* of sqlite_master"},
		{`select "SQL" from sqlite_master`, "column sql of sqlite_master"},
		{"select name from sqlite_master m where m.sql like '%x%'", "column sql of sqlite_master"},
		{"select name from sqlite_master order by rootpage", "column rootpage of sqlite_master"},
		{"select sqlite_master.rootpage from sqlite_master", "column rootpage of sqlite_master"},
		{"select rowid from sqlite_master", "column rowid of sqlite_master"},
		{"select m.oid from sqlite_master m", "column oid of sqlite_master"},
		{"select name from sqlite_master where _rowid_ = 1", "column _rowid_ of sqlite_master"},
		{"select k from t where exists (select 1 from sqlite_master m where m.sql = t.s)", "column sql of sqlite_master"},
		{"select sqlite_schema.name from sqlite_master", "sqlite_schema before a column beside sqlite_master"},

		// A name that is of another table, or of a result column.
		{"select name as sql from sqlite_master order by sql", ""},
		{"select name as sql from sqlite_master group by sql", "column sql of sqlite_master"},
		{"select name as sql, row_number() over (order by sql) from sqlite_master", "column sql of sqlite_master"},
		{"select name from sqlite_master m where exists (select 1 from t m where m.sql = 1)", "column sql of sqlite_master"},
		{"select name from sqlite_master where exists (select 1 from t sqlite_schema where sqlite_schema.k = 1)", "sqlite_schema before a column beside sqlite_master"},
		{"select name from sqlite_master m where exists (select 1 from t m where m.k = 1)", ""},
		{"select sqlite_schema.* from sqlite_master join t sqlite_schema on t.k = 1", "sqlite_schema before a column beside sqlite_master"},
		{"select name as sql from sqlite_master union select name from t order by sql", "name of a column in the ORDER BY of a compound that reads sqlite_master"},
		{"select name from sqlite_master m union select name from t order by m.name", ""},
		{"select name from sqlite_master m where exists (select 1 from t where m.sql = 1)", "column sql of sqlite_master"},
		{"select k from t sqlite_schema where exists (select 1 from sqlite_master where name = sqlite_schema.k)", "sqlite_schema before a column beside sqlite_master"},
		{"select sqlite_schema.name from sqlite_master join sqlite_master sqlite_schema on sqlite_master.name = 't'", "sqlite_schema before a column beside sqlite_master"},
		{"select name from sqlite_master union select name from sqlite_master m order by sqlite_schema.name", "name of a column in the ORDER BY of a compound that reads sqlite_master"},
		{"select name from sqlite_master union select name from t sqlite_schema order by sqlite_schema.name", "name of a column in the ORDER BY of a compound that reads sqlite_master"},
		{"select name from sqlite_master m union select name from t sqlite_schema order by sqlite_schema.name", ""},

		// A * that EXISTS counts, and the positions that it moves.
		{"select exists (select * from sqlite_master order by 4)", "* of sqlite_master"},
		{"select exists (select *, 1 from sqlite_master)", "* of sqlite_master"},
		{"select *, count(*) from sqlite_master group by 1", "* of sqlite_master"},

		// Its other names, and the other tables of SQLite about its schema.
		{"select name from sqlite_schema", "sqlite_schema"},
		{`select name from "SQLITE_SCHEMA"`, "sqlite_schema"},
		{"select name from main.sqlite_master", "schema name before sqlite_master"},
		{"select name from main.sqlite_schema", "schema name before sqlite_schema"},
		{"select name from temp.sqlite_master", "schema name before sqlite_master"},
		{"select name from temp.sqlite_schema", "schema name before sqlite_schema"},
		{"with sqlite_master as (select 1 as name) select name from main.sqlite_master", "schema name before sqlite_master"},
		{"with sqlite_master as (select 1 as name) select name from sqlite_schema", "sqlite_schema"},
		{"with sqlite_schema as (select 1 as name) select name from sqlite_schema", "reserved table name"},
		{"with pragma_table_info as (select 1 as name) select name from pragma_table_info", "name of a virtual table of SQLite"},
		{"select name from main.t", "schema name"},
		{"select name from sqlite_temp_master", "sqlite_temp_master"},
		{"select name from sqlite_temp_schema", "sqlite_temp_schema"},
		{"select seq from sqlite_sequence", "sqlite_sequence"},
		{"select * from sqlite_stat1", "reserved table name"},

		// The PRAGMAs that read the schema, as statements and as tables.
		{"pragma table_list", "PRAGMA table_list"},
		{"pragma main.table_list('t')", "PRAGMA table_list"},
		{"select name from pragma_table_list", "pragma_table_list"},
		{"pragma table_info(t)", "PRAGMA table_info"},
		{`PRAGMA table_xinfo = "it's"`, "PRAGMA table_xinfo"},
		{"pragma table_info", "PRAGMA table_info"},
		{"pragma table_info(-1)", "PRAGMA table_info"},
		{"select name from pragma_table_info('t')", "pragma_table_info"},
		{"select name from pragma_table_info(?)", "pragma_table_info"},
		{"select name from pragma_table_info", "pragma_table_info"},
		{"pragma index_list(t)", "PRAGMA index_list"},
		{"pragma index_xinfo(i)", "PRAGMA index_xinfo"},
		{"pragma foreign_key_list(t)", "PRAGMA foreign_key_list"},
		{"select * from pragma_foreign_key_list('t')", "pragma_foreign_key_list"},
		{"pragma temp.table_info(t)", "PRAGMA table_info"},
		{"pragma temp.foreign_key_list(t)", "PRAGMA foreign_key_list"},
		{"pragma other.table_info(t)", "unknown database other"},
		{"select name from pragma_table_info('t', 'TEMP')", "pragma_table_info"},
		{"select name from pragma_table_info('t', 'main')", "pragma_table_info"},
		{"select name from pragma_table_info('t', ?)", "table-valued function"},
		{"select name from pragma_table_info(lower('T'))", "pragma_table_info"},
		{"select 1 from sqlite_master m join pragma_table_info(m.name) p", "pragma_table_info"},
		{`select 1 from sqlite_master "M" join pragma_index_list("M".name) p`, "pragma_index_list"},
		{"select 1 from sqlite_master m left outer join pragma_index_list(m.name) on 1 = 1", "pragma_index_list"},
		{"select * from sqlite_master m join pragma_index_list(m.name)", "* of sqlite_master"},
		{"select * from (select 1 as a) join sqlite_master m on 1 = 1 join t on 1 = 1", "* of sqlite_master"},
		{"select 1 from sqlite_master join pragma_index_list(name) p", "pragma_index_list"},
		{"pragma user_version", "PRAGMA"},
		{"explain pragma table_list", "EXPLAIN"},

		// Everything that would write to them.
		{"insert into sqlite_master (name) values ('t')", "reserved table name"},
		{"update sqlite_master set name = 't'", "reserved table name"},
		{"delete from sqlite_master", "reserved table name"},
		{"drop table sqlite_master", "reserved table name"},
		{"create table sqlite_master (name text primary key) strict, without rowid", "object name reserved for internal use: sqlite_master"},
		{"create table Sqlite_x (name text primary key) strict, without rowid", "object name reserved for internal use: Sqlite_x"},
		{"create index i on sqlite_master (name)", "reserved table name"},
		{"alter table sqlite_master add column n int", "reserved table name"},
	} {
		t.Run("should run it, or refuse it: "+test.src, func(t *testing.T) {
			_, s := verify(t, test.src)
			if test.what == "" {
				is.True(t, s != nil, test.src)
				return
			}
			_, err := stmt.Check(test.src)
			if oracle.IsActionMessage(test.what) {
				is.Equal(t, test.what, err.Error())
				return
			}
			is.Error(t, stmt.ErrNotSupported, err)
			got := messageForm.FindStringSubmatch(err.Error())
			is.True(t, got != nil, err.Error())
			is.Equal(t, test.what, got[1])
		})
	}
}
