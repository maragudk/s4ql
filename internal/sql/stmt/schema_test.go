package stmt_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The parts of the refusals of the schema that follow the statement: the value that a condition compares, the
// columns in place of a *, the names of the PRAGMAs, and what a name without a table adds.
var (
	schemaValue  = regexp.MustCompile(`(?s)(AND (?:tbl_)?name =) (?:'(?:[^']|\'\')*'|\?)`)
	schemaStar   = regexp.MustCompile(`(?s)^(\* of sqlite_master; write) .* (in its place, since its columns)`)
	schemaPragma = regexp.MustCompile(`^(?:pragma_|PRAGMA )(table|index)_x?(list|info);`)
	schemaKey    = regexp.MustCompile(`^(?:oid|_rowid_) of sqlite_master;`)
)

// schemaRefusal gives the name what of a refusal as the README has it, if it is one of the schema.
func schemaRefusal(what string) string {
	what = schemaPragma.ReplaceAllString(what, "PRAGMA ${1}_$2;")
	what = strings.Replace(what, "pragma_foreign_key_list;", "PRAGMA foreign_key_list;", 1)
	what = schemaKey.ReplaceAllString(what, "rowid of sqlite_master;")
	if strings.Contains(what, "of sqlite_master;") {
		what = strings.TrimSuffix(what, "; if it is a column of another table, write the name of that table before it")
	}
	return schemaStar.ReplaceAllString(schemaValue.ReplaceAllString(what, "$1 ?"), "$1 type, name, tbl_name $2")
}

// schemaWord is the name of the table of the tables and the indexes, in any case of its letters.
var schemaWord = regexp.MustCompile(`(?i)sqlite_master`)

// checkSchemaMeaning checks the statement s of the text src, which names sqlite_master: it says what the same
// text says of an ordinary table with a name as long, whose meaning [checkMeaning] checks.
func checkSchemaMeaning(t testing.TB, src string, s stmt.Statement) {
	t.Helper()
	const plain = "plain_masters"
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
		tables = "write SELECT name FROM sqlite_master WHERE type = 'table'"
		exists = "the columns of a table cannot be read; for whether the table exists, write SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = "
	)
	for _, test := range []struct{ src, what string }{
		// What runs: any select, by any spelling of the name, but for the columns that are not kept.
		{"select type, name, tbl_name from sqlite_master", ""},
		{`select "NAME" from "SQLite_Master" where type = 'table' order by name`, ""},
		{"select exists (select * from sqlite_master where type = 'table' and name = ?)", ""},
		{"select t.name, i.name from sqlite_master t left join sqlite_master i on i.tbl_name = t.name", ""},
		{"select name from t where name in (select name from sqlite_master)", ""},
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
		{"select * from t join sqlite_master m on m.name = t.name", "* of sqlite_master; write m.type, m.name, m.tbl_name, and the columns of the other tables," + kept},
		{`select "SQL" from sqlite_master`, "column sql of sqlite_master" + text + other},
		{"select name from sqlite_master m where m.sql like '%x%'", "column sql of sqlite_master" + text},
		{"select name from sqlite_master order by rootpage", "column rootpage of sqlite_master" + pages + other},
		{"select sqlite_master.rootpage from sqlite_master", "column rootpage of sqlite_master" + pages},
		{"select rowid from sqlite_master", "rowid" + number + other},
		{"select m.oid from sqlite_master m", "oid" + number},
		{"select name from sqlite_master where _rowid_ = 1", "_rowid_" + number + other},
		{"select k from t where exists (select 1 from sqlite_master m where m.sql = t.s)", "column sql of sqlite_master" + text},
		{"select sqlite_schema.name from sqlite_master", "sqlite_schema before a column of sqlite_master; write sqlite_master"},

		// Its other names, and the other tables of SQLite about its schema.
		{"select name from sqlite_schema", "sqlite_schema; write sqlite_master, which is the same table"},
		{`select name from "SQLITE_SCHEMA"`, "sqlite_schema; write sqlite_master, which is the same table"},
		{"select name from main.sqlite_master", "schema name before sqlite_master; write sqlite_master alone"},
		{"select name from main.sqlite_schema", "schema name before sqlite_schema; write sqlite_master alone"},
		{"select name from temp.sqlite_master", "schema name before sqlite_master; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select name from temp.sqlite_schema", "schema name before sqlite_schema; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select name from main.t", "schema name"},
		{"select name from sqlite_temp_master", "sqlite_temp_master; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select name from sqlite_temp_schema", "sqlite_temp_schema; no table is temporary, and every table and index is in sqlite_master, so read that alone"},
		{"select seq from sqlite_sequence", "sqlite_sequence; no table has AUTOINCREMENT, so there is no such table, and sqlite_master lists the tables that there are"},
		{"select * from sqlite_stat1", "reserved table name"},

		// The PRAGMAs that read the schema, as statements and as tables.
		{"pragma table_list", "PRAGMA table_list; " + tables},
		{"pragma main.table_list('t')", "PRAGMA table_list; " + tables},
		{"select name from pragma_table_list", "pragma_table_list; " + tables},
		{"pragma table_info(t)", "PRAGMA table_info; " + exists + "'t'"},
		{`PRAGMA table_xinfo = "it's"`, "PRAGMA table_xinfo; " + exists + "'it''s'"},
		{"pragma table_info", "PRAGMA table_info; " + exists + "?"},
		{"pragma table_info(-1)", "PRAGMA table_info; " + exists + "?"},
		{"select name from pragma_table_info('t')", "pragma_table_info; " + exists + "'t'"},
		{"select name from pragma_table_info(?)", "pragma_table_info; " + exists + "?"},
		{"select name from pragma_table_info", "pragma_table_info; " + exists + "?"},
		{"pragma index_list(t)", "PRAGMA index_list; write SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 't', which leaves out the index of a primary key; whether an index is unique cannot be read"},
		{"pragma index_xinfo(i)", "PRAGMA index_xinfo; the columns of an index cannot be read; for whether the index exists, write SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'i'"},
		{"pragma foreign_key_list(t)", "PRAGMA foreign_key_list; the foreign keys of a table cannot be read"},
		{"select * from pragma_foreign_key_list('t')", "pragma_foreign_key_list; the foreign keys of a table cannot be read"},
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
