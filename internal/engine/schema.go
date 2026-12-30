package engine

import (
	"context"
	"iter"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// schemaName is the name of the table of the tables and the indexes of the database.
const schemaName = "sqlite_master"

// isSchema reports whether the table of the name is [schemaTable].
func isSchema(name string) bool {
	return fold(name) == schemaName
}

// schemaTable is sqlite_master as the operators read it: a table without the columns rootpage and sql,
// whose key is the name, since no table and index have one name. Nothing writes it.
var schemaTable = s4qlpb.CreateTable_builder{
	Table: new(schemaName),
	Columns: []*s4qlpb.Column{
		s4qlpb.Column_builder{Name: new("type"), Type: s4qlpb.Type_TYPE_TEXT.Enum()}.Build(),
		s4qlpb.Column_builder{Name: new("name"), Type: s4qlpb.Type_TYPE_TEXT.Enum()}.Build(),
		s4qlpb.Column_builder{Name: new("tbl_name"), Type: s4qlpb.Type_TYPE_TEXT.Enum()}.Build(),
	},
	PrimaryKey: []uint32{1},
}.Build()

// schemaIndexes of [schemaTable], by which a select looks up a type or the name of a table, as it does by
// the indexes of another table.
var schemaIndexes = []*s4qlpb.CreateIndex{
	s4qlpb.CreateIndex_builder{Index: new("sqlite_master_type"), Table: new(schemaName), Columns: []*s4qlpb.IndexColumn{s4qlpb.IndexColumn_builder{Column: new(uint32(0))}.Build()}}.Build(),
	s4qlpb.CreateIndex_builder{Index: new("sqlite_master_tbl_name"), Table: new(schemaName), Columns: []*s4qlpb.IndexColumn{s4qlpb.IndexColumn_builder{Column: new(uint32(2))}.Build()}}.Build(),
}

// schemaRow of [schemaTable] for the object o.
func schemaRow(o core.Object) []*s4qlpb.Value {
	kind := "table"
	if o.Index {
		kind = "index"
	}
	text := func(s string) *s4qlpb.Value { return s4qlpb.Value_builder{Text: new(s)}.Build() }
	return []*s4qlpb.Value{text(kind), text(o.Name), text(o.Table)}
}

// objectsTx is a transaction that lists the objects of the schema. Aborted gives the error with which a loop
// over them stops at its next row, or nil.
type objectsTx interface {
	Objects(ctx context.Context) ([]core.Object, error)
	Aborted() error
}

// scanSchema gives the rows of [schemaTable] in the transaction tx that s says, as [reader.scan] does. Each
// scan lists every object of the schema once.
func scanSchema(ctx context.Context, tx objectsTx, s core.IndexScan) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		objects, err := tx.Objects(ctx)
		if err != nil {
			yield(nil, fromCore(err))
			return
		}
		key := []int{1}
		if i := slices.IndexFunc(schemaIndexes, func(ix *s4qlpb.CreateIndex) bool { return ix.GetIndex() == s.Index }); i >= 0 {
			key = []int{int(schemaIndexes[i].GetColumns()[0].GetColumn()), 1}
		} else if s.Index != "" {
			yield(nil, internalError("a scan of %v by the index %v, which it does not have", schemaName, s.Index))
			return
		}
		var rows [][]*s4qlpb.Value
		for _, o := range objects {
			if row := schemaRow(o); within(row, key, s) {
				rows = append(rows, row)
			}
		}
		slices.SortFunc(rows, func(a, b []*s4qlpb.Value) int { return compareSchema(a, b, key, s) })
		for _, row := range rows {
			for position := range row {
				if s.Columns != nil && !slices.Contains(s.Columns, position) {
					row[position] = nil
				}
			}
			if err := tx.Aborted(); err != nil {
				yield(nil, fromCore(err))
				return
			}
			if !yield(row, nil) {
				return
			}
		}
	}
}

// within reports whether the row has the values and is within the bounds of the scan s by the columns key.
func within(row []*s4qlpb.Value, key []int, s core.IndexScan) bool {
	if len(s.Ranges) > 0 {
		return slices.ContainsFunc(s.Ranges, func(r core.KeyRange) bool {
			return within(row, key, core.IndexScan{Equal: r.Equal, Lower: r.Lower, Upper: r.Upper})
		})
	}
	for i, v := range s.Equal {
		if !v.HasText() || row[key[i]].GetText() != v.GetText() {
			return false
		}
	}
	if s.Lower.Value == nil && s.Upper.Value == nil {
		return true
	}
	text := row[key[len(s.Equal)]].GetText()
	if v := s.Lower.Value; v != nil {
		if c := strings.Compare(text, v.GetText()); c < 0 || c == 0 && s.Lower.Open {
			return false
		}
	}
	if v := s.Upper.Value; v != nil {
		if c := strings.Compare(text, v.GetText()); c > 0 || c == 0 && s.Upper.Open {
			return false
		}
	}
	return true
}

// compareSchema compares two rows of [schemaTable] in the order of the scan s by the columns key.
func compareSchema(a, b []*s4qlpb.Value, key []int, s core.IndexScan) int {
	compare := func(position int, descending bool) int {
		c := strings.Compare(a[position].GetText(), b[position].GetText())
		if descending {
			return -c
		}
		return c
	}
	for _, o := range s.Order {
		if c := compare(o.Position, o.Descending); c != 0 {
			return c
		}
	}
	if len(s.Order) > 0 {
		return compare(1, s.Backward)
	}
	for _, position := range key {
		if c := compare(position, s.Backward); c != 0 {
			return c
		}
	}
	return 0
}

// getSchema is the row of [schemaTable] of the key, or nil if there is none, as [reader.get] gives it.
func getSchema(ctx context.Context, tx objectsTx, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	for row, err := range scanSchema(ctx, tx, core.IndexScan{Equal: key}) {
		return row, err
	}
	return nil, nil
}
