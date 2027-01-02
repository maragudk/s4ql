package s4qlpb_test

import (
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestValue_Overwrite(t *testing.T) {
	// kinds are the kinds of a value, each with a way to overwrite one and a value that is equal then.
	kinds := []struct {
		name      string
		overwrite func(v *s4qlpb.Value)
		expected  *s4qlpb.Value
	}{
		{"integer", func(v *s4qlpb.Value) { v.OverwriteInteger(1) }, s4qlpb.Value_builder{Integer: new(int64(1))}.Build()},
		{"another integer", func(v *s4qlpb.Value) { v.OverwriteInteger(-2) }, s4qlpb.Value_builder{Integer: new(int64(-2))}.Build()},
		{"real", func(v *s4qlpb.Value) { v.OverwriteReal(1.5) }, s4qlpb.Value_builder{Real: new(1.5)}.Build()},
		{"another real", func(v *s4qlpb.Value) { v.OverwriteReal(0) }, s4qlpb.Value_builder{Real: new(0.0)}.Build()},
		{"text", func(v *s4qlpb.Value) { v.OverwriteText("a") }, s4qlpb.Value_builder{Text: new("a")}.Build()},
		{"empty text", func(v *s4qlpb.Value) { v.OverwriteText("") }, s4qlpb.Value_builder{Text: new("")}.Build()},
		{"NULL", func(v *s4qlpb.Value) { v.OverwriteNull() }, s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()},
	}
	for _, first := range kinds {
		for _, second := range kinds {
			t.Run("should make "+first.name+" "+second.name+" and leave what was read and another value as they are", func(t *testing.T) {
				v, other := &s4qlpb.Value{}, &s4qlpb.Value{}
				first.overwrite(v)
				first.overwrite(other)
				is.True(t, proto.Equal(first.expected, v))
				text, blob := v.GetText(), v.GetBlob()
				second.overwrite(v)
				is.True(t, proto.Equal(second.expected, v))
				is.True(t, proto.Equal(first.expected, other))
				is.Equal(t, first.expected.GetText(), text)
				is.Equal(t, 0, len(blob))
			})
		}
	}

	t.Run("should allocate nothing for a value of the same kind", func(t *testing.T) {
		n, r, s, null := &s4qlpb.Value{}, &s4qlpb.Value{}, &s4qlpb.Value{}, &s4qlpb.Value{}
		n.SetInteger(1)
		r.SetReal(1)
		s.SetText("a")
		is.Equal(t, 0.0, testing.AllocsPerRun(10, func() {
			n.OverwriteInteger(1000)
			r.OverwriteReal(2.5)
			s.OverwriteText("b")
			null.OverwriteNull()
		}))
	})
}
