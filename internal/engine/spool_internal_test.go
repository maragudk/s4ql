package engine

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
)

func TestBuild_groupedRows(t *testing.T) {
	b := build{
		list:  &resultList{inputs: &groupInputs{}},
		order: orderBy{columns: []core.KeyColumn{{Descending: true}}, explicit: 1},
	}
	b.groupedRows(&scan{})
	b.order.columns[0].Descending = false
	b.groupedRows(&scan{})
	is.EqualSlice(t, []bool{false}, b.list.inputs.dirs)
}
