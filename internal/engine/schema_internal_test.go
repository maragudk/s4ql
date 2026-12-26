package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// listedTx is a transaction whose schema has the objects, or that gives the error err, and that ends with the error
// ended before the row of the number left.
type listedTx struct {
	objects    []core.Object
	err, ended error
	left       int
}

func (l *listedTx) Objects(context.Context) ([]core.Object, error) { return l.objects, l.err }

func (l *listedTx) Aborted() error {
	if l.left--; l.left == 0 {
		return l.ended
	}
	return nil
}

func TestScanSchema(t *testing.T) {
	objects := []core.Object{{Name: "b", Table: "b"}, {Index: true, Name: "i", Table: "b"}, {Name: "a", Table: "a"}, {Index: true, Name: "B", Table: "a"}}
	list := &listedTx{objects: objects}
	text := func(s string) *s4qlpb.Value { return s4qlpb.Value_builder{Text: new(s)}.Build() }
	for _, test := range []struct {
		name string
		scan core.IndexScan
		want string
	}{
		{"should give the rows by their names", core.IndexScan{}, "B a b i"},
		{"should give the rows by their names backward", core.IndexScan{Backward: true}, "i b a B"},
		{"should give the row of a name", core.IndexScan{Equal: []*s4qlpb.Value{text("b")}}, "b"},
		{"should give no row for a name in another case", core.IndexScan{Equal: []*s4qlpb.Value{text("I")}}, ""},
		{"should give no row for a value of another type", core.IndexScan{Equal: []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}}, ""},
		{"should give the rows within closed bounds", core.IndexScan{Lower: core.Bound{Value: text("a")}, Upper: core.Bound{Value: text("b")}}, "a b"},
		{"should give the rows above an open bound", core.IndexScan{Lower: core.Bound{Value: text("a"), Open: true}}, "b i"},
		{"should give the rows below an open bound", core.IndexScan{Upper: core.Bound{Value: text("b"), Open: true}, Backward: true}, "a B"},
		{"should give the rows by their types", core.IndexScan{Index: "sqlite_master_type"}, "B i a b"},
		{"should give the rows of a type backward", core.IndexScan{Index: "sqlite_master_type", Equal: []*s4qlpb.Value{text("table")}, Backward: true}, "b a"},
		{"should give the rows of a type within a bound of the name", core.IndexScan{Index: "sqlite_master_type", Equal: []*s4qlpb.Value{text("index")}, Lower: core.Bound{Value: text("a")}}, "i"},
		{"should give the rows by their tables", core.IndexScan{Index: "sqlite_master_tbl_name"}, "B a b i"},
		{"should reverse the first column of a key alone", core.IndexScan{Index: "sqlite_master_tbl_name", ReverseTo: 1}, "b i B a"},
		{"should reverse the second column of a key alone", core.IndexScan{Index: "sqlite_master_tbl_name", ReverseFrom: 1, ReverseTo: 2}, "a B i b"},
		{"should sort by an order, and the rows that tie by their names", core.IndexScan{Order: []core.KeyColumn{{Position: 0, Descending: true}}}, "a b B i"},
		{"should sort by an order, and the rows that tie by their names backward", core.IndexScan{Order: []core.KeyColumn{{Position: 0, Descending: true}}, Backward: true}, "b a i B"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var names []string
			for row, err := range scanSchema(t.Context(), list, test.scan) {
				is.NotError(t, err)
				names = append(names, row[1].GetText())
			}
			is.Equal(t, test.want, strings.Join(names, " "))
		})
	}

	t.Run("should stop where its caller does", func(t *testing.T) {
		n := 0
		for _, err := range scanSchema(t.Context(), list, core.IndexScan{}) {
			is.NotError(t, err)
			n++
			break
		}
		is.Equal(t, 1, n)
	})

	t.Run("should end at its next row with the error of the transaction", func(t *testing.T) {
		var got []string
		for row, err := range scanSchema(t.Context(), &listedTx{objects: objects, ended: core.ErrTxLeaseLost, left: 3}, core.IndexScan{}) {
			if err != nil {
				is.Error(t, core.ErrTxLeaseLost, err)
				got = append(got, "ended")
				continue
			}
			got = append(got, row[1].GetText())
		}
		is.Equal(t, "B a ended", strings.Join(got, " "))
	})

	t.Run("should give an internal error for an index that is not there, and the error of the list", func(t *testing.T) {
		broken := errors.New("broken")
		for _, test := range []struct {
			list *listedTx
			scan core.IndexScan
			want string
		}{
			{list, core.IndexScan{Index: "nosuch"}, "a scan of sqlite_master by the index nosuch"},
			{&listedTx{err: broken}, core.IndexScan{}, "broken"},
		} {
			n := 0
			for row, err := range scanSchema(t.Context(), test.list, test.scan) {
				n++
				is.True(t, row == nil)
				is.True(t, strings.Contains(err.Error(), test.want), err.Error())
			}
			is.Equal(t, 1, n)
		}
	})
}
