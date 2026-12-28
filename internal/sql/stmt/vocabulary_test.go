package stmt_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/parsetest"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// allowed node types and fields for the statements in the README. A type goes by its name, and a field by the name of its type and
// its path, as "CreateTable.Name.Name". A field is present when its token is, when its node is not
// nil, or when its list is not empty.
var allowed = map[string]bool{
	"Statement": true, "Statement.Cmd": true, "Statement.Semi": true,

	"CreateTable": true, "CreateTable.Create": true, "CreateTable.Table": true, "CreateTable.Name.Name": true,
	"CreateTable.IfNotExists.If": true, "CreateTable.IfNotExists.Not": true, "CreateTable.IfNotExists.Exists": true,
	"CreateTable.LParen": true, "CreateTable.Columns": true, "CreateTable.Commas": true, "CreateTable.RParen": true,
	"CreateTable.Options": true, "CreateTable.OptionCommas": true,
	"ColumnDef": true, "ColumnDef.Name": true, "ColumnDef.Type": true, "ColumnDef.Constraints": true,
	"TypeName": true, "TypeName.Names": true,
	"PrimaryKeyConstraint": true, "PrimaryKeyConstraint.Primary": true, "PrimaryKeyConstraint.Key": true,
	"CreateTable.Constraints": true, "TablePrimaryKey": true, "TablePrimaryKey.Primary": true, "TablePrimaryKey.Key": true,
	"TablePrimaryKey.LParen": true, "TablePrimaryKey.Columns": true, "TablePrimaryKey.Commas": true, "TablePrimaryKey.RParen": true,
	"UniqueConstraint": true, "UniqueConstraint.Unique": true,
	"TableUnique": true, "TableUnique.Unique": true, "TableUnique.LParen": true, "TableUnique.Columns": true, "TableUnique.Commas": true, "TableUnique.RParen": true,
	"NullConstraint": true, "NullConstraint.Not": true, "NullConstraint.Null": true,
	"DefaultConstraint": true, "DefaultConstraint.Default": true, "DefaultConstraint.Sign": true, "DefaultConstraint.X": true,
	"DefaultConstraint.LParen": true, "DefaultConstraint.RParen": true,
	"TableOption": true, "TableOption.Without": true, "TableOption.Name": true,

	"Insert": true, "Insert.Insert": true, "Insert.Into": true, "Insert.Table": true, "Insert.LParen": true,
	"Insert.Columns": true, "Insert.RParen": true, "Insert.Select": true, "Insert.With": true,
	"TargetTable": true, "TargetTable.Name.Name": true,
	"IDList": true, "IDList.Names": true, "IDList.Commas": true,
	"Select": true, "Select.First": true,
	"Values": true, "Values.Values": true, "Values.Rows": true, "Values.Commas": true,
	"ValuesRow": true, "ValuesRow.LParen": true, "ValuesRow.Exprs": true, "ValuesRow.Commas": true, "ValuesRow.RParen": true,
	"Unary": true, "Unary.Op": true, "Unary.X": true,
	"Literal": true, "Literal.Value": true,
	"Variable": true, "Variable.Name": true,

	"SelectCmd": true, "SelectCmd.Select": true,
	"SimpleSelect": true, "SimpleSelect.Select": true, "SimpleSelect.Distinct": true, "SimpleSelect.Columns": true, "SimpleSelect.Commas": true, "SimpleSelect.From": true,
	"ResultColumn": true, "ResultColumn.Star": true, "ResultColumn.Expr": true, "ColumnRef": true, "ColumnRef.Column": true,
	"From": true, "From.From": true, "From.Items": true,
	"FromItem.Join": true, "FromItem.As": true, "FromItem.Alias": true, "FromItem.Constraint": true,
	"JoinOn": true, "JoinOn.On": true, "JoinOn.X": true,
	"JoinOp": true, "JoinOp.Join": true, "JoinOp.Words": true,
	"ResultColumn.Table": true, "ResultColumn.Dot": true,
	"FromItem": true, "FromItem.Source": true,
	"TableSource": true, "TableSource.Name.Name": true,
	"SimpleSelect.Where": true, "Where": true, "Where.Where": true, "Where.X": true,
	"SimpleSelect.GroupBy": true, "GroupBy": true, "GroupBy.Group": true, "GroupBy.By": true, "GroupBy.Exprs": true, "GroupBy.Commas": true,
	"SimpleSelect.Having": true, "Having": true, "Having.Having": true, "Having.X": true,
	"Binary": true, "Binary.X": true, "Binary.Op": true, "Binary.Y": true,
	"Is": true, "Is.X": true, "Is.Is": true, "Is.Not": true, "Is.Y": true,

	"Update": true, "Update.Update": true, "Update.Table": true, "Update.Set": true, "Update.Assignments": true,
	"Update.Commas": true, "Update.Where": true,
	"Assignment": true, "Assignment.Column": true, "Assignment.Eq": true, "Assignment.X": true,
	"Delete": true, "Delete.Delete": true, "Delete.From": true, "Delete.Table": true, "Delete.Where": true,

	"Drop": true, "Drop.Drop": true, "Drop.Object": true, "Drop.Name.Name": true, "Drop.IfExists.If": true,
	"Drop.IfExists.Exists": true,

	"CreateIndex": true, "CreateIndex.Create": true, "CreateIndex.Unique": true, "CreateIndex.Index": true, "CreateIndex.Name.Name": true,
	"CreateIndex.IfNotExists.If": true, "CreateIndex.IfNotExists.Not": true, "CreateIndex.IfNotExists.Exists": true,
	"CreateIndex.On": true, "CreateIndex.Table": true, "CreateIndex.LParen": true, "CreateIndex.Columns": true,
	"CreateIndex.Commas": true, "CreateIndex.RParen": true,
	"OrderingTerm": true, "OrderingTerm.X": true, "OrderingTerm.Order": true,

	"AlterTable": true, "AlterTable.Alter": true, "AlterTable.Table": true, "AlterTable.Name.Name": true,
	"AlterTable.Action": true, "AddColumn": true, "AddColumn.Add": true, "AddColumn.Column": true, "AddColumn.Def": true,
	"DropColumn": true, "DropColumn.Drop": true, "DropColumn.Column": true, "DropColumn.Name": true,
	"RenameTable": true, "RenameTable.Rename": true, "RenameTable.To": true, "RenameTable.Name": true,
	"RenameColumn": true, "RenameColumn.Rename": true, "RenameColumn.Column": true, "RenameColumn.Old": true, "RenameColumn.To": true,
	"RenameColumn.New": true,

	"SimpleSelect.OrderBy": true, "OrderBy": true, "OrderBy.Order": true, "OrderBy.By": true, "OrderBy.Terms": true,
	"OrderBy.Commas": true, "SimpleSelect.Limit": true, "Limit": true, "Limit.Limit": true, "Limit.X": true,

	"Insert.Returning": true, "Update.Returning": true, "Delete.Returning": true, "Returning": true, "Returning.Returning": true,
	"Returning.Columns": true, "Returning.Commas": true,

	"Subquery": true, "Subquery.LParen": true, "Subquery.Select": true, "Subquery.RParen": true,
	"Exists": true, "Exists.Exists": true, "Exists.LParen": true, "Exists.Select": true, "Exists.RParen": true,
	"InList": true, "InList.X": true, "InList.Not": true, "InList.In": true, "InList.LParen": true, "InList.List": true,
	"InList.Commas": true, "InList.RParen": true,
	"InSelect": true, "InSelect.X": true, "InSelect.Not": true, "InSelect.In": true, "InSelect.LParen": true, "InSelect.Select": true,
	"InSelect.RParen": true,
	"Like":            true, "Like.X": true, "Like.Not": true, "Like.Op": true, "Like.Y": true, "Like.Escape": true, "Like.EscapeX": true,

	"Select.With": true, "With": true, "With.With": true, "With.CTEs": true, "With.Commas": true,
	"CTE": true, "CTE.Name": true, "CTE.Columns": true, "CTE.As": true, "CTE.LParen": true, "CTE.Select": true, "CTE.RParen": true,
	"ColumnNames": true, "ColumnNames.LParen": true, "ColumnNames.Columns": true, "ColumnNames.Commas": true, "ColumnNames.RParen": true,
	"ColumnName": true, "ColumnName.Name": true,
	"Select.Compounds": true, "Compound": true, "Compound.Op": true, "Compound.All": true, "Compound.Core": true,
	"SubquerySource": true, "SubquerySource.LParen": true, "SubquerySource.Select": true, "SubquerySource.RParen": true,

	"Paren": true, "Paren.LParen": true, "Paren.X": true, "Paren.RParen": true,

	"FuncCall": true, "FuncCall.Name": true, "FuncCall.LParen": true, "FuncCall.Distinct": true, "FuncCall.Star": true, "FuncCall.Args": true, "FuncCall.Commas": true, "FuncCall.RParen": true, "FuncCall.OrderBy": true, "FuncCall.Over": true,
	"Over": true, "Over.Over": true, "Over.LParen": true, "Over.Window": true, "Over.RParen": true,
	"Window": true, "Window.Partition": true, "Window.PartitionBy": true, "Window.PartitionExprs": true, "Window.PartitionCommas": true, "Window.OrderBy": true,

	"Case": true, "Case.Case": true, "Case.Operand": true, "Case.Whens": true, "Case.Else": true, "Case.ElseX": true, "Case.End": true,
	"Cast": true, "Cast.Cast": true, "Cast.LParen": true, "Cast.X": true, "Cast.As": true, "Cast.Type": true, "Cast.RParen": true,
	"When": true, "When.When": true, "When.Condition": true, "When.Then": true, "When.Result": true,

	"Insert.Upserts": true, "Upsert": true, "Upsert.On": true, "Upsert.Conflict": true, "Upsert.LParen": true,
	"Upsert.Target": true, "Upsert.TargetCommas": true, "Upsert.RParen": true, "Upsert.Do": true, "Upsert.Nothing": true,
	"Upsert.Update": true, "Upsert.Set": true, "Upsert.Assignments": true, "Upsert.Commas": true, "Upsert.Where": true,
	"ColumnRef.Table": true, "ColumnRef.Dot2": true,

	"ResultColumn.As": true, "ResultColumn.Alias": true,
}

// features of the tree from n that are present: the name of the type of every node, and every field
// of a node that is present, as [allowed] names them. types collects the type of every node.
func features(n ast.Node, types map[string]reflect.Type) map[string]bool {
	f := map[string]bool{}
	ast.Walk(n, func(m ast.Node) bool {
		v := reflect.ValueOf(m).Elem()
		name := v.Type().Name()
		types[name] = v.Type()
		f[name] = true
		var fields func(v reflect.Value, path string)
		fields = func(v reflect.Value, path string) {
			for i := range v.NumField() {
				sf := v.Type().Field(i)
				if !sf.IsExported() {
					continue
				}
				key := path + "." + sf.Name
				fv := v.Field(i)
				switch {
				case fv.Type() == reflect.TypeFor[ast.Token]():
					if fv.Interface().(ast.Token).Present() {
						f[key] = true
					}
				case fv.Kind() == reflect.Slice:
					if fv.Len() > 0 {
						f[key] = true
					}
				case fv.Kind() == reflect.Struct:
					fields(fv, key)
				case fv.Kind() == reflect.Interface || fv.Kind() == reflect.Pointer:
					if !fv.IsNil() {
						f[key] = true
					}
				}
			}
		}
		fields(v, name)
		return true
	})
	return f
}

// featureKeys of the fields of the type t, as [features] names them.
func featureKeys(t reflect.Type) []string {
	var keys []string
	var fields func(t reflect.Type, path string)
	fields = func(t reflect.Type, path string) {
		for i := range t.NumField() {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			if sf.Type.Kind() == reflect.Struct && sf.Type != reflect.TypeFor[ast.Token]() {
				fields(sf.Type, path+"."+sf.Name)
				continue
			}
			keys = append(keys, path+"."+sf.Name)
		}
	}
	fields(t, t.Name())
	return keys
}

// neverPresent are the fields that the parser never sets: DROP has IF EXISTS, never IF NOT EXISTS.
var neverPresent = map[string]bool{"Drop.IfExists.Not": true}

// allowListExtra holds statements for the fields that the corpus and the generators use too rarely.
var allowListExtra = []string{
	"with recursive c as not materialized (select 1), d(a collate nocase desc) as materialized (select 1) select * from c",
	"with c(a, b) as (select 1, 2), d as (select a from c) select * from d",
	"select a.* from t as a inner join u b on a.k=b.k",
	"explain query plan select * from t",
	"create table t (v int primary key autoincrement) strict, without rowid",
	"insert into t (v) default values",
	"insert or ignore into t (v) values (1)",
	"with c as (select 1 as k) insert into t (k) select k from c",
	"select g, j, sum(i) from t group by g, j having count(*) > 1",
}

// TestAllowList checks that supported statements use only allowed node types and fields.
// It also checks that the test covers every node type in ast and each field of the allowed types.
func TestAllowList(t *testing.T) {
	sqls := corpusSQL()
	if slow() {
		sqls = every(sqls, 10)
	}
	for _, c := range checkCases {
		sqls = append(sqls, c.src)
	}
	sqls = append(sqls, allowListExtra...)
	g := newGenerator(t, *seed+2)
	n := 2000
	if slow() {
		n /= 10
	}
	for i := range n {
		src, _ := g.Statement()
		sqls = append(sqls, src)
		sqls = append(sqls, parsetest.Mutants(src, *seed+uint64(i), 5)...)
	}
	gen := parsetest.NewGenerator(readGrammar(t), *seed)
	for range n {
		sqls = append(sqls, gen.Sentence("input", 4+gen.IntN(40)))
	}

	types := map[string]reflect.Type{}
	seen := map[string]bool{}
	seenSupported := map[string]bool{}
	for _, sql := range sqls {
		tree, _, err := parser.Parse(sql)
		if err != nil || tree == nil {
			continue
		}
		f := features(tree, types)
		maps.Copy(seen, f)
		if s, err := stmt.Check(sql); err == nil && s != nil {
			if s, ok := s.(*stmt.Select); ok && s.WithError() != nil {
				// The pass gives SQLite's error, and reads nothing else of the text.
				continue
			}
			for k := range f {
				if !allowed[k] {
					t.Errorf("%q is supported, and has %v, which is absent from the allowlist", sql, k)
				}
			}
			maps.Copy(seenSupported, f)
		}
	}

	for _, name := range stmt.NodeTypes(t) {
		if !seen[name] {
			t.Errorf("no statement of the test has a node of type %v", name)
			continue
		}
		if !allowed[name] {
			continue
		}
		for _, k := range featureKeys(types[name]) {
			if !allowed[k] && !seen[k] && !neverPresent[k] {
				t.Errorf("no statement of the test has the field %v", k)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(allowed)) {
		if !seenSupported[k] {
			t.Errorf("no supported statement of the test has %v", k)
		}
	}
}
