package format

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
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

// TestCheckKnown_beforeAddColumn shows what an s4ql from before the changes that add and drop a column makes of
// one of each: it decodes the change by the schema of its time, the present one without those members, and
// refuses it as needing a newer version, as it refuses every kind that it does not know.
func TestCheckKnown_beforeAddColumn(t *testing.T) {
	fd := protodesc.ToFileDescriptorProto(s4qlpb.File_s4ql_v1_commit_proto)
	for _, m := range fd.GetMessageType() {
		if m.GetName() == "Change" {
			m.Field = slices.DeleteFunc(m.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "add_column" || f.GetName() == "drop_column"
			})
		}
	}
	before, err := protodesc.NewFile(fd, protoregistry.GlobalFiles)
	is.NotError(t, err)

	for _, change := range []*s4qlpb.Change{
		s4qlpb.Change_builder{AddColumn: s4qlpb.AddColumn_builder{Table: new("t"), Column: s4qlpb.Column_builder{Name: new("c"), Type: new(s4qlpb.Type_TYPE_INT), Nullable: new(true)}.Build()}.Build()}.Build(),
		s4qlpb.Change_builder{DropColumn: s4qlpb.DropColumn_builder{Table: new("t"), Column: new(uint32(1))}.Build()}.Build(),
		s4qlpb.Change_builder{DropTable: s4qlpb.DropTable_builder{Table: new("t")}.Build()}.Build(),
	} {
		is.NotError(t, checkChange(change))
		b, err := marshalOptions.Marshal(change)
		is.NotError(t, err)
		old := dynamicpb.NewMessage(before.Messages().ByName("Change"))
		is.NotError(t, unmarshalOptions.Unmarshal(b, old))
		err = checkKnown(old)
		if change.HasDropTable() {
			is.NotError(t, err)
			continue
		}
		is.Error(t, ErrNewerVersion, err)
		field := 7
		if change.HasDropColumn() {
			field = 10
		}
		is.Equal(t, fmt.Sprintf("needs a newer version of s4ql: holds field %v, which this version of s4ql does not know", field), err.Error())
	}
}

// TestCheckKnown_beforeForeignKeys shows what an s4ql from before foreign keys makes of one: it decodes
// the change by the schema of its time, the present one without the fields that hold a key, and refuses
// it as needing a newer version, and takes a table and a column without one as before.
func TestCheckKnown_beforeForeignKeys(t *testing.T) {
	fd := protodesc.ToFileDescriptorProto(s4qlpb.File_s4ql_v1_commit_proto)
	for _, m := range fd.GetMessageType() {
		m.Field = slices.DeleteFunc(m.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool { return f.GetName() == "foreign_keys" })
	}
	before, err := protodesc.NewFile(fd, protoregistry.GlobalFiles)
	is.NotError(t, err)

	column := func(name string) *s4qlpb.Column {
		return s4qlpb.Column_builder{Name: &name, Type: new(s4qlpb.Type_TYPE_INT)}.Build()
	}
	key := func(columns ...uint32) []*s4qlpb.ForeignKey {
		return []*s4qlpb.ForeignKey{s4qlpb.ForeignKey_builder{Columns: columns, Parent: new("p"), ParentColumns: []string{"x"}, OnDelete: new(s4qlpb.DeleteAction_DELETE_ACTION_CASCADE)}.Build()}
	}
	for _, test := range []struct {
		name   string
		change *s4qlpb.Change
		why    string
	}{
		{name: "should take a create table without a foreign key", change: s4qlpb.Change_builder{CreateTable: s4qlpb.CreateTable_builder{Table: new("c"), Columns: []*s4qlpb.Column{column("a")}, PrimaryKey: []uint32{0}}.Build()}.Build()},
		{name: "should refuse a create table with a foreign key", change: s4qlpb.Change_builder{CreateTable: s4qlpb.CreateTable_builder{Table: new("c"), Columns: []*s4qlpb.Column{column("a")}, PrimaryKey: []uint32{0}, ForeignKeys: key(0)}.Build()}.Build(),
			why: "needs a newer version of s4ql: create_table holds field 6, which this version of s4ql does not know"},
		{name: "should take an add column without a foreign key", change: s4qlpb.Change_builder{AddColumn: s4qlpb.AddColumn_builder{Table: new("c"), Column: column("b")}.Build()}.Build()},
		{name: "should refuse an add column with a foreign key", change: s4qlpb.Change_builder{AddColumn: s4qlpb.AddColumn_builder{Table: new("c"), Column: column("b"), ForeignKeys: key()}.Build()}.Build(),
			why: "needs a newer version of s4ql: add_column holds field 3, which this version of s4ql does not know"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.NotError(t, checkChange(test.change))
			b, err := marshalOptions.Marshal(test.change)
			is.NotError(t, err)
			old := dynamicpb.NewMessage(before.Messages().ByName("Change"))
			is.NotError(t, unmarshalOptions.Unmarshal(b, old))
			err = checkKnown(old)
			if test.why == "" {
				is.NotError(t, err)
				return
			}
			is.Error(t, ErrNewerVersion, err)
			is.Equal(t, test.why, err.Error())
		})
	}
}

// TestCheckKnown_beforeOnUpdate shows that an s4ql from before the action of a foreign key for an update takes
// a key without one as before, and refuses a key with one as needing a newer version.
func TestCheckKnown_beforeOnUpdate(t *testing.T) {
	fd := protodesc.ToFileDescriptorProto(s4qlpb.File_s4ql_v1_commit_proto)
	for _, m := range fd.GetMessageType() {
		m.Field = slices.DeleteFunc(m.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool { return f.GetName() == "on_update" })
	}
	before, err := protodesc.NewFile(fd, protoregistry.GlobalFiles)
	is.NotError(t, err)
	for _, cascades := range []bool{false, true} {
		k := s4qlpb.ForeignKey_builder{Columns: []uint32{0}, Parent: new("p"), ParentColumns: []string{"x"}, OnDelete: new(s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION)}
		if cascades {
			k.OnUpdate = new(s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE)
		}
		change := s4qlpb.Change_builder{CreateTable: s4qlpb.CreateTable_builder{Table: new("c"), Columns: []*s4qlpb.Column{s4qlpb.Column_builder{Name: new("a"), Type: new(s4qlpb.Type_TYPE_INT)}.Build()}, PrimaryKey: []uint32{0}, ForeignKeys: []*s4qlpb.ForeignKey{k.Build()}}.Build()}.Build()
		is.NotError(t, checkChange(change))
		b, err := marshalOptions.Marshal(change)
		is.NotError(t, err)
		old := dynamicpb.NewMessage(before.Messages().ByName("Change"))
		is.NotError(t, unmarshalOptions.Unmarshal(b, old))
		err = checkKnown(old)
		if !cascades {
			is.NotError(t, err)
			continue
		}
		is.Error(t, ErrNewerVersion, err)
		is.Equal(t, "needs a newer version of s4ql: create_table.foreign_keys[0] holds field 6, which this version of s4ql does not know", err.Error())
	}
}
