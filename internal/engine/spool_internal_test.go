package engine

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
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

func TestWideRowKey(t *testing.T) {
	key := []*s4qlpb.Value{
		s4qlpb.Value_builder{Integer: new(int64(0))}.Build(),
		s4qlpb.Value_builder{Text: new("a\x00")}.Build(),
		s4qlpb.Value_builder{Blob: []byte{0, 0}}.Build(),
	}
	dirs := []bool{false, true, false}
	// Include presence bytes, both terminators, and three escaped zero bytes.
	v, err := wideRowKey(key, dirs, 22)
	is.NotError(t, err)
	is.Equal(t, 22, len(v.GetBlob()))
	_, err = wideRowKey(key, dirs, 21)
	is.Error(t, core.ErrSpoolLimit, err)
}
