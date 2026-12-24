package engine

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// TestNestedLoop_delivers has primary keys of two columns, which no statement creates yet. The rows
// of a and b are those of (g, h) at the positions 0 to 1 and 2 to 3 of the joined row.
func TestNestedLoop_delivers(t *testing.T) {
	table := func(name string) *s4qlpb.CreateTable {
		column := func(name string) *s4qlpb.Column { return s4qlpb.Column_builder{Name: new(name)}.Build() }
		return s4qlpb.CreateTable_builder{Table: new(name), Columns: []*s4qlpb.Column{column("g"), column("h")}, PrimaryKey: []uint32{0, 1}}.Build()
	}
	asc := func(position int) core.KeyColumn { return core.KeyColumn{Position: position} }
	desc := func(position int) core.KeyColumn { return core.KeyColumn{Position: position, Descending: true} }
	for _, tc := range []struct {
		name         string
		by           []core.KeyColumn
		ok           bool
		outer, inner bool
	}{
		{name: "should deliver the whole outer key", by: []core.KeyColumn{asc(0), asc(1)}, ok: true},
		{name: "should deliver both whole keys, each in its direction", by: []core.KeyColumn{asc(0), asc(1), desc(2), desc(3)}, ok: true, inner: true},
		{name: "should deliver both whole keys in the other directions", by: []core.KeyColumn{desc(0), desc(1), asc(2), asc(3)}, ok: true, outer: true},
		{name: "should not deliver a part of the outer key", by: []core.KeyColumn{asc(0)}},
		{name: "should not deliver a part of the outer key before the inner key", by: []core.KeyColumn{asc(0), asc(2), asc(3)}},
		{name: "should not deliver the outer key in another order", by: []core.KeyColumn{asc(1), asc(0)}},
		{name: "should not deliver mixed directions of the outer key", by: []core.KeyColumn{asc(0), desc(1)}},
		{name: "should not deliver a part of the inner key", by: []core.KeyColumn{asc(0), asc(1), asc(2)}},
		{name: "should not deliver the inner key in another order", by: []core.KeyColumn{asc(0), asc(1), asc(3), asc(2)}},
		{name: "should not deliver mixed directions of the inner key", by: []core.KeyColumn{asc(0), asc(1), asc(2), desc(3)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &nestedLoop{number: 1, outer: scan{table: table("a")}, inner: scan{table: table("b")}}
			is.Equal(t, tc.ok, j.delivers(tc.by))
			is.Equal(t, tc.outer, j.outer.access.backward)
			is.Equal(t, tc.inner, j.inner.access.backward)
		})
	}
}
