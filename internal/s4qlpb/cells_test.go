package s4qlpb_test

import (
	"math"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestCells(t *testing.T) {
	// each value as a message of its own, and as a cell.
	tests := []struct {
		value *s4qlpb.Value
		set   func(c s4qlpb.Cells, i int)
	}{
		{s4qlpb.Value_builder{Integer: new(int64(math.MinInt64))}.Build(), func(c s4qlpb.Cells, i int) { c.SetInteger(i, math.MinInt64) }},
		{s4qlpb.Value_builder{Integer: new(int64(0))}.Build(), func(c s4qlpb.Cells, i int) { c.SetInteger(i, 0) }},
		{s4qlpb.Value_builder{Real: new(math.Copysign(0, -1))}.Build(), func(c s4qlpb.Cells, i int) { c.SetReal(i, math.Copysign(0, -1)) }},
		{s4qlpb.Value_builder{Text: new("")}.Build(), func(c s4qlpb.Cells, i int) { c.SetText(i, "") }},
		{s4qlpb.Value_builder{Text: new("sequin")}.Build(), func(c s4qlpb.Cells, i int) { c.SetText(i, "sequin") }},
		{s4qlpb.Value_builder{Blob: []byte{}}.Build(), func(c s4qlpb.Cells, i int) { c.SetBlob(i, []byte{}) }},
		{s4qlpb.Value_builder{Blob: []byte{0, 255}}.Build(), func(c s4qlpb.Cells, i int) { c.SetBlob(i, []byte{0, 255}) }},
		{s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build(), func(c s4qlpb.Cells, i int) { c.SetNull(i) }},
	}
	cells := s4qlpb.NewCells(len(tests))
	row := cells.Values()
	for i, test := range tests {
		is.True(t, !row[i].HasKind())
		test.set(cells, i)
	}

	t.Run("should be the messages that hold the same values", func(t *testing.T) {
		for i, test := range tests {
			is.True(t, proto.Equal(test.value, row[i]), test.value.String())
			is.Equal(t, test.value.WhichKind(), row[i].WhichKind())
			expected, err := proto.Marshal(test.value)
			is.NotError(t, err)
			got, err := proto.Marshal(row[i])
			is.NotError(t, err)
			is.Equal(t, string(expected), string(got))
			is.True(t, proto.Equal(test.value, proto.CloneOf(row[i])))
		}
	})

	t.Run("should change alone when a setter of the message changes one, and a cell beside it when that is set again", func(t *testing.T) {
		cells := s4qlpb.NewCells(3)
		row := cells.Values()
		for i := range row {
			cells.SetNull(i)
		}
		row[1].SetInteger(7)
		is.True(t, row[0].HasNull() && row[2].HasNull())
		is.Equal(t, int64(7), row[1].GetInteger())
		cells.SetText(1, "again")
		is.Equal(t, "again", row[1].GetText())
	})

	t.Run("should be one allocation for the values of a row, and one for the row", func(t *testing.T) {
		var row []*s4qlpb.Value
		is.Equal(t, 2, testing.AllocsPerRun(100, func() {
			cells := s4qlpb.NewCells(4)
			cells.SetInteger(0, 1)
			cells.SetReal(1, 1)
			cells.SetText(2, "one")
			cells.SetNull(3)
			row = cells.Values()
		}))
		is.Equal(t, 4, len(row))
	})
}
