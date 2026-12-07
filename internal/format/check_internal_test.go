package format

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestCheckValidChange_maxRecordSize(t *testing.T) {
	ct := s4qlpb.CreateTable_builder{
		Table:      new(strings.Repeat("t", 100)),
		Columns:    []*s4qlpb.Column{s4qlpb.Column_builder{Name: new("k"), Type: new(s4qlpb.Type_TYPE_INT)}.Build()},
		PrimaryKey: []uint32{0},
	}.Build()
	ctChange := s4qlpb.Change_builder{CreateTable: ct}.Build()
	ctSize := marshalOptions.Size(ctChange)

	t.Run("should accept a create table at the limit", func(t *testing.T) {
		is.NotError(t, checkValidChange(ctChange, ctSize))
	})

	t.Run("should refuse a create table above the limit with exact message", func(t *testing.T) {
		err := checkValidChange(ctChange, ctSize-1)
		is.Error(t, ErrMalformed, err)
		is.True(t, !errors.Is(err, ErrNewerVersion), "error also wraps ErrNewerVersion")
		is.Equal(t, fmt.Sprintf("malformed: record is %v bytes, above the limit of %v", ctSize, ctSize-1), err.Error())
	})

	t.Run("should report malformed create table content before size limit", func(t *testing.T) {
		bad := s4qlpb.Change_builder{
			CreateTable: s4qlpb.CreateTable_builder{
				Table:      new(""),
				Columns:    ct.GetColumns(),
				PrimaryKey: []uint32{0},
			}.Build(),
		}.Build()
		err := checkValidChange(bad, 1)
		is.Error(t, ErrMalformed, err)
		is.Equal(t, "malformed: change.create_table.table is empty", err.Error())
	})

	ci := s4qlpb.CreateIndex_builder{
		Index:   new(strings.Repeat("i", 100)),
		Table:   new("t"),
		Columns: []*s4qlpb.IndexColumn{s4qlpb.IndexColumn_builder{Column: new(uint32(0))}.Build()},
	}.Build()
	ciChange := s4qlpb.Change_builder{CreateIndex: ci}.Build()
	ciSize := marshalOptions.Size(ciChange)

	t.Run("should accept a create index at the limit", func(t *testing.T) {
		is.NotError(t, checkValidChange(ciChange, ciSize))
	})

	t.Run("should refuse a create index above the limit with exact message", func(t *testing.T) {
		err := checkValidChange(ciChange, ciSize-1)
		is.Error(t, ErrMalformed, err)
		is.True(t, !errors.Is(err, ErrNewerVersion), "error also wraps ErrNewerVersion")
		is.Equal(t, fmt.Sprintf("malformed: record is %v bytes, above the limit of %v", ciSize, ciSize-1), err.Error())
	})
}

func TestCheckValidAnnotation_maxRecordSize(t *testing.T) {
	a := s4qlpb.Annotation_builder{
		Statement: s4qlpb.Statement_builder{Sql: new("select " + strings.Repeat("x", 100))}.Build(),
	}.Build()
	size := marshalOptions.Size(a)

	t.Run("should accept an annotation at the limit", func(t *testing.T) {
		is.NotError(t, checkValidAnnotation(a, size))
	})

	t.Run("should refuse an annotation above the limit with exact message", func(t *testing.T) {
		err := checkValidAnnotation(a, size-1)
		is.Error(t, ErrMalformed, err)
		is.True(t, !errors.Is(err, ErrNewerVersion), "error also wraps ErrNewerVersion")
		is.Equal(t, fmt.Sprintf("malformed: record is %v bytes, above the limit of %v", size, size-1), err.Error())
	})

	t.Run("should report malformed annotation content before size limit", func(t *testing.T) {
		bad := s4qlpb.Annotation_builder{
			Statement: s4qlpb.Statement_builder{Sql: new("select '\xff'")}.Build(),
		}.Build()
		err := checkValidAnnotation(bad, 1)
		is.Error(t, ErrMalformed, err)
		is.Equal(t, "malformed: annotation.statement.sql is not valid UTF-8", err.Error())
	})
}

func TestCheckExpression(t *testing.T) {
	one := s4qlpb.Expression_builder{Literal: s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}.Build()

	t.Run("should have a signature for every function of the schema, and no other", func(t *testing.T) {
		values := s4qlpb.Function_FUNCTION_UNSPECIFIED.Descriptor().Values()
		for i := range values.Len() {
			f := s4qlpb.Function(values.Get(i).Number())
			_, ok := functions[f]
			is.Equal(t, f != s4qlpb.Function_FUNCTION_UNSPECIFIED, ok, f.String())
		}
		is.Equal(t, values.Len()-1, len(functions))
	})

	t.Run("should check every operator of the schema, and refuse another as newer, never as one it knows", func(t *testing.T) {
		values := s4qlpb.Operator_OPERATOR_UNSPECIFIED.Descriptor().Values()
		for i := range values.Len() {
			o := s4qlpb.Operator(values.Get(i).Number())
			nodes := 0
			_, err := checkExpression(s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: &o}.Build()}.Build(), 1, &nodes)
			// Without operands, every operator of the schema is malformed, and none is newer.
			is.Error(t, ErrMalformed, err)
			is.True(t, !errors.Is(err, ErrNewerVersion), o.String())
		}

		nodes := 0
		_, err := checkExpression(s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator(values.Len())), Operands: []*s4qlpb.Expression{one, one}}.Build()}.Build(), 1, &nodes)
		is.Error(t, ErrNewerVersion, err)
		is.True(t, strings.HasSuffix(err.Error(), "which this version of s4ql does not check"), err.Error())
	})

	t.Run("should refuse a function without a signature as newer, never as one it knows", func(t *testing.T) {
		nodes := 0
		f := s4qlpb.Function(len(functions) + 1)
		_, err := checkExpression(s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: &f, Arguments: []*s4qlpb.Expression{one}}.Build()}.Build(), 1, &nodes)
		is.Error(t, ErrNewerVersion, err)
		is.True(t, strings.HasSuffix(err.Error(), "which this version of s4ql does not check"), err.Error())
	})
}
