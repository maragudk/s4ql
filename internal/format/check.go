package format

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// marshalOptions for sizing and writing records of a commit object or a snapshot, so that the same object
// is always the same bytes with the same version of the Protocol Buffers library.
var marshalOptions = proto.MarshalOptions{Deterministic: true}

// CheckCreateTable returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if ct cannot be
// written as a create-table change of a commit object within [MaxRecordSize].
func CheckCreateTable(ct *s4qlpb.CreateTable) error {
	return checkValidChange(s4qlpb.Change_builder{CreateTable: ct}.Build(), MaxRecordSize)
}

// CheckCreateIndex returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if ci cannot be
// written as a create-index change of a commit object within [MaxRecordSize].
func CheckCreateIndex(ci *s4qlpb.CreateIndex) error {
	return checkValidChange(s4qlpb.Change_builder{CreateIndex: ci}.Build(), MaxRecordSize)
}

// CheckAddColumn returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if ac cannot be
// written as an add-column change of a commit object within [MaxRecordSize].
func CheckAddColumn(ac *s4qlpb.AddColumn) error {
	return checkValidChange(s4qlpb.Change_builder{AddColumn: ac}.Build(), MaxRecordSize)
}

// CheckRenameColumn returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if rc cannot be
// written as a rename-column change of a commit object within [MaxRecordSize].
func CheckRenameColumn(rc *s4qlpb.RenameColumn) error {
	return checkValidChange(s4qlpb.Change_builder{RenameColumn: rc}.Build(), MaxRecordSize)
}

// CheckRenameTable returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if rt cannot be
// written as a rename-table change of a commit object within [MaxRecordSize].
func CheckRenameTable(rt *s4qlpb.RenameTable) error {
	return checkValidChange(s4qlpb.Change_builder{RenameTable: rt}.Build(), MaxRecordSize)
}

// CheckAnnotation returns an error wrapping [ErrMalformed] or [ErrNewerVersion] if a cannot be
// written as an annotation of a commit object within [MaxRecordSize].
func CheckAnnotation(a *s4qlpb.Annotation) error {
	return checkValidAnnotation(a, MaxRecordSize)
}

// MarshalExpression gives the bytes of the expression e as a commit object holds them, to keep an
// expression outside a commit object. The same expression is the same bytes with
// the same version of the Protocol Buffers library. It does not check e, and follows its tree down
// by recursion, so e must be no deeper than [MaxExpressionDepth], as [CheckCreateTable] ensures of
// the defaults of a create table.
func MarshalExpression(e *s4qlpb.Expression) ([]byte, error) {
	return marshalOptions.Marshal(e)
}

// UnmarshalDefault reads the default of a column of the type typ from b, the bytes of
// [MarshalExpression], and checks it as a [CommitReader] checks the default of a column of a create
// table: its error wraps [ErrMalformed] or [ErrNewerVersion].
func UnmarshalDefault(typ s4qlpb.Type, b []byte) (*s4qlpb.Expression, error) {
	e := &s4qlpb.Expression{}
	if err := unmarshalOptions.Unmarshal(b, e); err != nil {
		return nil, fmt.Errorf("%w: default: %v", ErrMalformed, err)
	}
	if err := checkKnown(e.ProtoReflect()); err != nil {
		return nil, in(err, "default")
	}
	if err := checkDefault(typ, e); err != nil {
		return nil, in(err, "default")
	}
	return e, nil
}

// checkValidChange that [CommitWriter] can write within limit.
func checkValidChange(c *s4qlpb.Change, limit int) error {
	if err := checkChange(c); err != nil {
		return in(err, "change")
	}
	_, err := checkRecordSize(c, limit)
	return err
}

// checkValidAnnotation that [CommitWriter] can write within limit.
func checkValidAnnotation(a *s4qlpb.Annotation, limit int) error {
	if err := checkAnnotation(a); err != nil {
		return in(err, "annotation")
	}
	_, err := checkRecordSize(a, limit)
	return err
}

// checkRecordSize of m against limit, returning its marshalled size in bytes.
func checkRecordSize(m proto.Message, limit int) (int, error) {
	size := marshalOptions.Size(m)
	if size > limit {
		return 0, refuse(ErrMalformed, "record is %v bytes, above the limit of %v", size, limit)
	}
	return size, nil
}

// commitVersion is the version of the commit object format that this package reads and writes.
const commitVersion = 0

// checkError is a refusal of a commit object: whether it is malformed or from a newer version, where
// it is, and what is wrong. The checks build the path to where it is only when they refuse, from the
// innermost message outward, so that a check that passes builds no strings.
type checkError struct {
	kind error
	// where it is, innermost first.
	where []string
	what  string
}

// maxPath is the most fields and elements of its path that the message of a [checkError] names. Of
// a longer path, as of a refusal deep in the tree of an expression, it names the outermost and the
// innermost halves and the count of those between them, so that the message stays short.
const maxPath = 16

func (e *checkError) Error() string {
	var b strings.Builder
	b.WriteString(e.kind.Error())
	b.WriteString(": ")
	for i := len(e.where) - 1; i >= 0; i-- {
		if len(e.where) > maxPath && i == len(e.where)-maxPath/2-1 {
			fmt.Fprintf(&b, "<%v more>.", len(e.where)-maxPath)
			i = maxPath/2 - 1
		}
		b.WriteString(e.where[i])
		if i > 0 {
			b.WriteByte('.')
		}
	}
	if len(e.where) > 0 {
		b.WriteByte(' ')
	}
	b.WriteString(e.what)
	return b.String()
}

func (e *checkError) Unwrap() error {
	return e.kind
}

// refuse with an error of the given kind, [ErrMalformed] or [ErrNewerVersion], that says what is
// wrong.
func refuse(kind error, format string, args ...any) error {
	return &checkError{kind: kind, what: fmt.Sprintf(format, args...)}
}

// in the message or field named where: add it to the front of the path of err.
func in(err error, where string) error {
	var ce *checkError
	if errors.As(err, &ce) {
		ce.where = append(ce.where, where)
		return ce
	}
	return fmt.Errorf("%v: %w", where, err)
}

// inElement i of the repeated field: add it to the front of the path of err.
func inElement(err error, field string, i int) error {
	return in(err, fmt.Sprintf("%v[%v]", field, i))
}

// checkKnown that m and every message in it hold only fields and enum values that this version
// knows. A field or an enum value it does not know is from a newer version of s4ql, and the error
// wraps [ErrNewerVersion]. It follows messages no deeper than a reader decodes them, with m as the
// first, and refuses a deeper message as malformed, so that a tree built in memory, which no
// decoder has bounded, is not walked deeper than one that is read.
func checkKnown(m protoreflect.Message) error {
	return checkKnownAt(m, 1)
}

// checkKnownAt is [checkKnown] of the message m, which is depth messages deep, counting m.
func checkKnownAt(m protoreflect.Message, depth int) error {
	if depth > unmarshalOptions.RecursionLimit {
		return refuse(ErrMalformed, "is nested deeper than %v messages", unmarshalOptions.RecursionLimit)
	}
	if unknown := m.GetUnknown(); len(unknown) > 0 {
		num, _, _ := protowire.ConsumeTag(unknown)
		return refuse(ErrNewerVersion, "holds field %v, which this version of s4ql does not know", num)
	}

	var err error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.IsList() {
			list := v.List()
			for i := 0; i < list.Len(); i++ {
				if err = checkKnownValue(fd, list.Get(i), depth); err != nil {
					err = inElement(err, string(fd.Name()), i)
					return false
				}
			}
			return true
		}
		if err = checkKnownValue(fd, v, depth); err != nil {
			err = in(err, string(fd.Name()))
			return false
		}
		return true
	})
	return err
}

// checkKnownValue of the field fd, which is a single value: of a field that is not repeated, or one
// element of a repeated field, of a message that is depth messages deep.
func checkKnownValue(fd protoreflect.FieldDescriptor, v protoreflect.Value, depth int) error {
	switch fd.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return checkKnownAt(v.Message(), depth+1)
	case protoreflect.EnumKind:
		if fd.Enum().Values().ByNumber(v.Enum()) == nil {
			return refuse(ErrNewerVersion, "is %v, which this version of s4ql does not know", v.Enum())
		}
	}
	return nil
}

// checkHeader of a commit object: its fields are known, its version is the one this package reads,
// its parent is a name, its commit time is set and valid, and its random value is [Random].
func checkHeader(h *s4qlpb.Header) error {
	if err := checkKnown(h.ProtoReflect()); err != nil {
		return in(err, "header")
	}
	if !h.HasVersion() {
		return in(refuse(ErrMalformed, "has no version"), "header")
	}
	if h.GetVersion() != commitVersion {
		return in(refuse(ErrNewerVersion, "has version %v, and this version of s4ql reads version %v", h.GetVersion(), commitVersion), "header")
	}
	if !h.HasParent() {
		return in(refuse(ErrMalformed, "has no parent"), "header")
	}
	if len(h.GetParent()) != len(Name{}) {
		return in(refuse(ErrMalformed, "is %v bytes, not 32", len(h.GetParent())), "header.parent")
	}
	if !h.HasCommitTime() {
		return in(refuse(ErrMalformed, "has no commit time"), "header")
	}
	if err := h.GetCommitTime().CheckValid(); err != nil {
		return in(refuse(ErrMalformed, "is not valid: %v", err), "header.commit_time")
	}
	if !h.HasRandom() {
		return in(refuse(ErrMalformed, "has no random value"), "header")
	}
	if len(h.GetRandom()) != len(Random{}) {
		return in(refuse(ErrMalformed, "is %v bytes, not %v", len(h.GetRandom()), len(Random{})), "header.random")
	}
	return nil
}

// checkChange holds only what this version knows, and is one of the known kinds of change, each
// complete and consistent in itself.
func checkChange(c *s4qlpb.Change) error {
	if err := checkKnown(c.ProtoReflect()); err != nil {
		return err
	}

	switch c.WhichKind() {
	case s4qlpb.Change_CreateTable_case:
		if err := checkCreateTable(c.GetCreateTable()); err != nil {
			return in(err, "create_table")
		}
		return nil

	case s4qlpb.Change_DropTable_case:
		if err := checkIdentifier(c.GetDropTable().GetTable()); err != nil {
			return in(err, "drop_table.table")
		}
		return nil

	case s4qlpb.Change_UpsertRows_case:
		if err := checkUpsertRows(c.GetUpsertRows()); err != nil {
			return in(err, "upsert_rows")
		}
		return nil

	case s4qlpb.Change_DeleteRows_case:
		if err := checkDeleteRows(c.GetDeleteRows()); err != nil {
			return in(err, "delete_rows")
		}
		return nil

	case s4qlpb.Change_CreateIndex_case:
		if err := checkCreateIndex(c.GetCreateIndex()); err != nil {
			return in(err, "create_index")
		}
		return nil

	case s4qlpb.Change_DropIndex_case:
		if err := checkIdentifier(c.GetDropIndex().GetIndex()); err != nil {
			return in(err, "drop_index.index")
		}
		return nil

	case s4qlpb.Change_AddColumn_case:
		if err := checkAddColumn(c.GetAddColumn()); err != nil {
			return in(err, "add_column")
		}
		return nil

	case s4qlpb.Change_DropColumn_case:
		if err := checkIdentifier(c.GetDropColumn().GetTable()); err != nil {
			return in(err, "drop_column.table")
		}
		if !c.GetDropColumn().HasColumn() {
			return in(refuse(ErrMalformed, "has no column"), "drop_column")
		}
		return nil

	case s4qlpb.Change_RenameColumn_case:
		if err := checkRenameColumn(c.GetRenameColumn()); err != nil {
			return in(err, "rename_column")
		}
		return nil

	case s4qlpb.Change_RenameTable_case:
		if err := checkRenameTable(c.GetRenameTable()); err != nil {
			return in(err, "rename_table")
		}
		return nil

	default:
		// checkKnown found no field it does not know, so the change holds nothing.
		return refuse(ErrMalformed, "has no kind")
	}
}

// checkOrder of the change c in its commit object, where rows is whether a change before it holds rows: a
// column is dropped before all rows, whose positions would otherwise count with it, and a table or a column is
// renamed before them, so that all rows are those of the tables by their last names. It gives rows for the
// next change.
func checkOrder(c *s4qlpb.Change, rows bool) (bool, error) {
	if rows && c.HasDropColumn() {
		return rows, refuse(ErrMalformed, "drop_column comes after a change of rows")
	}
	if rows && (c.HasRenameColumn() || c.HasRenameTable()) {
		return rows, refuse(ErrMalformed, "renames after a change of a row")
	}
	return rows || c.HasUpsertRows() || c.HasDeleteRows(), nil
}

// checkCreateTable has a name, at least one column, columns with names and types, a primary key of
// distinct positions in its columns, none of which takes NULL, constraints of uniqueness as
// [checkUnique] says, and foreign keys as [checkForeignKeys] says.
func checkCreateTable(ct *s4qlpb.CreateTable) error {
	if err := checkIdentifier(ct.GetTable()); err != nil {
		return in(err, "table")
	}

	columns := ct.GetColumns()
	if len(columns) == 0 {
		return refuse(ErrMalformed, "has no columns")
	}
	// SQLite compares the names of columns without regard to the case of ASCII letters.
	names := make(map[string]int, len(columns))
	for i, column := range columns {
		if err := checkColumnName(column); err != nil {
			return inElement(err, "columns", i)
		}
		folded := asciiLower(column.GetName())
		if j, ok := names[folded]; ok {
			return inElement(refuse(ErrMalformed, "has the name %q, as column %v does", column.GetName(), j), "columns", i)
		}
		names[folded] = i
		if err := checkColumnType(column); err != nil {
			return inElement(err, "columns", i)
		}
	}

	key := ct.GetPrimaryKey()
	if len(key) == 0 {
		return refuse(ErrMalformed, "has no primary key")
	}
	seen := make(map[uint32]bool, len(key))
	for i, position := range key {
		if position >= uint32(len(columns)) {
			return inElement(refuse(ErrMalformed, "is column %v of %v", position, len(columns)), "primary_key", i)
		}
		if seen[position] {
			return inElement(refuse(ErrMalformed, "lists column %v twice", position), "primary_key", i)
		}
		seen[position] = true
		if columns[position].GetNullable() {
			return inElement(refuse(ErrMalformed, "is column %v, which takes NULL", position), "primary_key", i)
		}
	}
	if err := checkUnique(ct); err != nil {
		return err
	}
	return checkForeignKeys(ct)
}

// checkForeignKeys of the create table ct, whose columns are checked: each is as [checkForeignKey] says
// with distinct positions in the columns, at least one, which all take NULL where its action sets them,
// and is a constraint of the table where it has more than one.
func checkForeignKeys(ct *s4qlpb.CreateTable) error {
	for i, k := range ct.GetForeignKeys() {
		columns := k.GetColumns()
		if len(columns) == 0 {
			return inElement(refuse(ErrMalformed, "has no columns"), "foreign_keys", i)
		}
		seen := make(map[uint32]bool, len(columns))
		for j, position := range columns {
			switch {
			case position >= uint32(len(ct.GetColumns())):
				return inElement(inElement(refuse(ErrMalformed, "is column %v of %v", position, len(ct.GetColumns())), "columns", j), "foreign_keys", i)
			case seen[position]:
				return inElement(inElement(refuse(ErrMalformed, "lists column %v twice", position), "columns", j), "foreign_keys", i)
			case k.GetOnDelete() == s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL && !ct.GetColumns()[position].GetNullable():
				return inElement(inElement(refuse(ErrMalformed, "is column %v, which does not take NULL, and is set to it", position), "columns", j), "foreign_keys", i)
			}
			seen[position] = true
		}
		if len(columns) > 1 && !k.GetTableConstraint() {
			return inElement(refuse(ErrMalformed, "has %v columns, and is not a constraint of the table", len(columns)), "foreign_keys", i)
		}
		if err := checkForeignKey(k, len(columns)); err != nil {
			return inElement(err, "foreign_keys", i)
		}
	}
	return nil
}

// checkForeignKey of n child columns: it has the name of a parent table, as many names of its columns,
// none twice by the case of ASCII letters, and an action for a delete.
func checkForeignKey(k *s4qlpb.ForeignKey, n int) error {
	if err := checkIdentifier(k.GetParent()); err != nil {
		return in(err, "parent")
	}
	if len(k.GetParentColumns()) != n {
		return refuse(ErrMalformed, "has %v parent columns for %v columns", len(k.GetParentColumns()), n)
	}
	names := make(map[string]bool, n)
	for i, name := range k.GetParentColumns() {
		if err := checkIdentifier(name); err != nil {
			return inElement(err, "parent_columns", i)
		}
		folded := asciiLower(name)
		if names[folded] {
			return inElement(refuse(ErrMalformed, "lists the column %q twice", name), "parent_columns", i)
		}
		names[folded] = true
	}
	if k.GetOnDelete() == s4qlpb.DeleteAction_DELETE_ACTION_UNSPECIFIED {
		return refuse(ErrMalformed, "has no action for a delete")
	}
	return nil
}

// checkUnique constraints of the create table ct, whose columns and primary key are checked: each has
// distinct positions in the columns, at least one, and none has the positions of the primary key or of
// a constraint before it in the same order; and as many as the table has, or fewer, come before the
// primary key, but all of them where the key is one column of the type INTEGER.
func checkUnique(ct *s4qlpb.CreateTable) error {
	sets := [][]uint32{ct.GetPrimaryKey()}
	for i, u := range ct.GetUnique() {
		columns := u.GetColumns()
		if len(columns) == 0 {
			return inElement(refuse(ErrMalformed, "has no columns"), "unique", i)
		}
		seen := make(map[uint32]bool, len(columns))
		for j, position := range columns {
			switch {
			case position >= uint32(len(ct.GetColumns())):
				return inElement(inElement(refuse(ErrMalformed, "is column %v of %v", position, len(ct.GetColumns())), "columns", j), "unique", i)
			case seen[position]:
				return inElement(inElement(refuse(ErrMalformed, "lists column %v twice", position), "columns", j), "unique", i)
			}
			seen[position] = true
		}
		for j, set := range sets {
			switch {
			case !slices.Equal(set, columns):
			case j == 0:
				return inElement(refuse(ErrMalformed, "has the columns of the primary key"), "unique", i)
			default:
				return inElement(refuse(ErrMalformed, "has the columns of constraint %v", j-1), "unique", i)
			}
		}
		sets = append(sets, columns)
	}
	before, n := ct.GetUniqueBeforePrimaryKey(), uint32(len(ct.GetUnique()))
	if before > n {
		return in(refuse(ErrMalformed, "is %v of %v", before, n), "unique_before_primary_key")
	}
	key := ct.GetPrimaryKey()
	if len(key) == 1 && ct.GetColumns()[key[0]].GetType() == s4qlpb.Type_TYPE_INTEGER && before != n {
		return in(refuse(ErrMalformed, "is %v of %v for a primary key of one INTEGER column", before, n), "unique_before_primary_key")
	}
	return nil
}

// checkColumnName of a column, which has a name.
func checkColumnName(c *s4qlpb.Column) error {
	if err := checkIdentifier(c.GetName()); err != nil {
		return in(err, "name")
	}
	return nil
}

// checkColumnType of a column: it has a type, and a default only of that type.
func checkColumnType(c *s4qlpb.Column) error {
	if c.GetType() == s4qlpb.Type_TYPE_UNSPECIFIED {
		return refuse(ErrMalformed, "has no type")
	}
	if c.HasDefault() {
		if err := checkDefault(c.GetType(), c.GetDefault()); err != nil {
			return in(err, "default")
		}
	}
	return nil
}

// checkAddColumn has the name of a table, and a column with a name, a type, and a default only of
// that type. What needs the table, such as whether the name is free, is not checked here.
func checkAddColumn(ac *s4qlpb.AddColumn) error {
	if err := checkIdentifier(ac.GetTable()); err != nil {
		return in(err, "table")
	}
	if !ac.HasColumn() {
		return refuse(ErrMalformed, "has no column")
	}
	if err := checkColumnName(ac.GetColumn()); err != nil {
		return in(err, "column")
	}
	if err := checkColumnType(ac.GetColumn()); err != nil {
		return in(err, "column")
	}
	for i, k := range ac.GetForeignKeys() {
		if len(k.GetColumns()) > 0 {
			return inElement(refuse(ErrMalformed, "lists columns, and is of the added column"), "foreign_keys", i)
		}
		if k.GetTableConstraint() {
			return inElement(refuse(ErrMalformed, "is a constraint of the table, and is of the added column"), "foreign_keys", i)
		}
		if err := checkForeignKey(k, 1); err != nil {
			return inElement(err, "foreign_keys", i)
		}
		if k.GetOnDelete() == s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL && !ac.GetColumn().GetNullable() {
			return inElement(refuse(ErrMalformed, "sets the column to NULL, which it does not take"), "foreign_keys", i)
		}
	}
	return nil
}

// checkRenameColumn has the name of a table, a position, and a new name. What needs the table, such as
// whether it has the position, is not checked here.
func checkRenameColumn(rc *s4qlpb.RenameColumn) error {
	if err := checkIdentifier(rc.GetTable()); err != nil {
		return in(err, "table")
	}
	if !rc.HasColumn() {
		return refuse(ErrMalformed, "has no column")
	}
	if err := checkIdentifier(rc.GetName()); err != nil {
		return in(err, "name")
	}
	return nil
}

// checkRenameTable has the name of a table and another new name.
func checkRenameTable(rt *s4qlpb.RenameTable) error {
	if err := checkIdentifier(rt.GetTable()); err != nil {
		return in(err, "table")
	}
	if err := checkIdentifier(rt.GetName()); err != nil {
		return in(err, "name")
	}
	if asciiLower(rt.GetTable()) == asciiLower(rt.GetName()) {
		return refuse(ErrMalformed, "gives the table %q its own name, %q", rt.GetTable(), rt.GetName())
	}
	return nil
}

// MaxExpressionNodes is the most nodes, literals, operations, and calls together, that the tree of
// an [s4qlpb.Expression] of a commit object has. A reader and the writer refuse a larger one as
// malformed, so that the work of computing a tree is bounded.
const MaxExpressionNodes = 10_000

// MaxExpressionDepth is the most nodes that the tree of an [s4qlpb.Expression] of a commit object is
// deep, where a literal alone is 1 deep. A reader and the writer refuse a deeper one as malformed.
// It is SQLite's limit on the depth of an expression, SQLITE_MAX_EXPR_DEPTH at its default, so that
// a default is never refused for a depth that SQLite takes. A tree is read, checked, and computed by
// recursion, so the bound also bounds the call stack of each of those, as [MaxExpressionNodes]
// bounds their work.
const MaxExpressionDepth = 1000

// valueType of the values of an expression, by SQLite's storage classes: a set of them, since an
// expression that chooses one of several values may have several. The zero value is no type, that of an
// expression whose every value is NULL.
type valueType int

const (
	typeInteger valueType = 1 << iota
	typeReal
	typeText
	typeBlob
	// typeCondition is the type of a condition, which no operand and no column has.
	typeCondition

	typeNumber = typeInteger | typeReal
	typeAny    = typeNumber | typeText | typeBlob
)

// one reports whether t is one type or none.
func (t valueType) one() bool {
	return t&(t-1) == 0
}

// String of the type, as a refusal names it.
func (t valueType) String() string {
	switch t {
	case typeInteger:
		return "integer"
	case typeReal:
		return "real"
	case typeText:
		return "text"
	case typeBlob:
		return "blob"
	case typeCondition:
		return "condition"
	case typeNumber:
		return "integer or real"
	}
	if t != 0 {
		return "several"
	}
	return "none"
}

// typeOfColumn is the type of the values other than NULL that a column of the declared type typ
// holds, by the rule of exact types: an integer for INT and INTEGER.
func typeOfColumn(typ s4qlpb.Type) valueType {
	switch typ {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		return typeInteger
	case s4qlpb.Type_TYPE_REAL:
		return typeReal
	case s4qlpb.Type_TYPE_TEXT:
		return typeText
	case s4qlpb.Type_TYPE_BLOB:
		return typeBlob
	}
	return 0
}

// typeOfValue is the type of the value v, or 0 for NULL and for a value of no kind.
func typeOfValue(v *s4qlpb.Value) valueType {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return typeInteger
	case s4qlpb.Value_Real_case:
		return typeReal
	case s4qlpb.Value_Text_case:
		return typeText
	case s4qlpb.Value_Blob_case:
		return typeBlob
	}
	return 0
}

// signature of a function of an expression: for each of its arguments, in the order of the call,
// the types that the function takes there, and the type of the values that it gives; or, for a function
// that gives the value of one of its arguments, the shape of them.
type signature struct {
	arguments []valueType
	result    valueType
	choice    *choice
	// optional is how many of the last arguments a call may leave out, and more reports whether it may
	// have any number of arguments after the last, each as that one is.
	optional int
	more     bool
	// null reports whether an argument may be the literal NULL, first whether the result has the type
	// of the first argument, and alike whether all arguments have one type, or none.
	null, first, alike bool
}

// textPart is the signature of substr and substring, and trimmed that of trim, ltrim, and rtrim.
var (
	textPart = signature{arguments: []valueType{typeText | typeBlob, typeInteger, typeInteger}, optional: 1, first: true}
	trimmed  = signature{arguments: []valueType{typeText, typeText}, optional: 1, result: typeText}
)

// extremeChoice is the shape of min and max.
var extremeChoice = &choice{least: 2, role: func(int, int) role { return chosenCompared }}

// choice is the shape of the operands of an operator or a function that gives the value of one of
// them: the least and, if not 0, the most that it takes, and what each of them is.
type choice struct {
	least, most int
	// role of the operand at the index i of n.
	role func(i, n int) role
}

// role of an operand of a [choice].
type role int

const (
	// chosen is an operand whose value the node may give.
	chosen role = iota
	// condition is a condition.
	condition
	// compared is an operand that is compared with others of this role and with chosenCompared.
	compared
	// chosenCompared is both chosen and compared.
	chosenCompared
)

// caseChoice is the shape of a CASE without an operand, and of iif and if.
var caseChoice = &choice{least: 2, role: func(i, n int) role {
	if i%2 == 0 && i < n-1 {
		return condition
	}
	return chosen
}}

// functions of [s4qlpb.Function], each with its signature, which is part of what its value means
// and never changes. Every value of the enumeration but FUNCTION_UNSPECIFIED has one. A type is that
// of the values other than NULL: strftime is text, and may give NULL when it is computed, which the
// functions of text take, as the comment of [s4qlpb.Expression] says.
var functions = map[s4qlpb.Function]signature{
	s4qlpb.Function_FUNCTION_LOWER:      {arguments: []valueType{typeText}, result: typeText},
	s4qlpb.Function_FUNCTION_HEX:        {arguments: []valueType{typeText | typeBlob}, result: typeText},
	s4qlpb.Function_FUNCTION_STRFTIME:   {arguments: []valueType{typeText}, result: typeText},
	s4qlpb.Function_FUNCTION_RANDOMBLOB: {arguments: []valueType{typeInteger}, result: typeBlob},
	s4qlpb.Function_FUNCTION_DATE:       {result: typeText},
	s4qlpb.Function_FUNCTION_TIME:       {result: typeText},
	s4qlpb.Function_FUNCTION_DATETIME:   {result: typeText},
	s4qlpb.Function_FUNCTION_UNIXEPOCH:  {result: typeInteger},
	s4qlpb.Function_FUNCTION_JULIANDAY:  {result: typeReal},
	s4qlpb.Function_FUNCTION_COALESCE:   {choice: &choice{least: 2, role: func(int, int) role { return chosen }}},
	s4qlpb.Function_FUNCTION_IFNULL:     {choice: &choice{least: 2, most: 2, role: func(int, int) role { return chosen }}},
	s4qlpb.Function_FUNCTION_NULLIF: {choice: &choice{least: 2, most: 2, role: func(i, _ int) role {
		if i == 0 {
			return chosenCompared
		}
		return compared
	}}},
	s4qlpb.Function_FUNCTION_IIF: {choice: caseChoice},
	s4qlpb.Function_FUNCTION_IF:  {choice: caseChoice},

	s4qlpb.Function_FUNCTION_LENGTH:       {arguments: []valueType{typeText | typeBlob}, result: typeInteger},
	s4qlpb.Function_FUNCTION_UPPER:        {arguments: []valueType{typeText}, result: typeText},
	s4qlpb.Function_FUNCTION_SUBSTR:       textPart,
	s4qlpb.Function_FUNCTION_SUBSTRING:    textPart,
	s4qlpb.Function_FUNCTION_REPLACE:      {arguments: []valueType{typeText, typeText, typeText}, result: typeText},
	s4qlpb.Function_FUNCTION_TRIM:         trimmed,
	s4qlpb.Function_FUNCTION_LTRIM:        trimmed,
	s4qlpb.Function_FUNCTION_RTRIM:        trimmed,
	s4qlpb.Function_FUNCTION_INSTR:        {arguments: []valueType{typeText | typeBlob, typeText | typeBlob}, alike: true, result: typeInteger},
	s4qlpb.Function_FUNCTION_ABS:          {arguments: []valueType{typeNumber}, first: true},
	s4qlpb.Function_FUNCTION_ROUND:        {arguments: []valueType{typeNumber, typeInteger}, optional: 1, result: typeReal},
	s4qlpb.Function_FUNCTION_UNICODE:      {arguments: []valueType{typeText}, result: typeInteger},
	s4qlpb.Function_FUNCTION_CHAR:         {arguments: []valueType{typeInteger}, more: true, result: typeText},
	s4qlpb.Function_FUNCTION_TYPEOF:       {arguments: []valueType{typeAny}, null: true, result: typeText},
	s4qlpb.Function_FUNCTION_OCTET_LENGTH: {arguments: []valueType{typeText | typeBlob}, result: typeInteger},
	s4qlpb.Function_FUNCTION_CAST_INTEGER: {arguments: []valueType{typeAny}, null: true, result: typeInteger},
	s4qlpb.Function_FUNCTION_CAST_REAL:    {arguments: []valueType{typeAny}, null: true, result: typeReal},
	s4qlpb.Function_FUNCTION_CAST_TEXT:    {arguments: []valueType{typeAny}, null: true, result: typeText},
	s4qlpb.Function_FUNCTION_CAST_BLOB:    {arguments: []valueType{typeAny}, null: true, result: typeBlob},
	s4qlpb.Function_FUNCTION_MIN:          {choice: extremeChoice},
	s4qlpb.Function_FUNCTION_MAX:          {choice: extremeChoice},
}

// checkDefault of a column of the type typ, which is one of two things. A literal alone is a value
// that a column of the type holds, as [checkStoredValue] checks it, of the column's storage class or
// NULL. NULL is a default of any column, also of one that does not take NULL and of a primary-key
// column, as SQLite takes it: such a default stores nothing, since a row without a value for the
// column is refused. An operation or a call is a tree as [checkExpression] checks it, whose type is
// the column's storage class. A default of another storage class could never be stored in a column
// of the type by the rule of exact types, and a value longer than the limit of the instance that
// reads it is the storage core's to refuse.
func checkDefault(typ s4qlpb.Type, e *s4qlpb.Expression) error {
	want := typeOfColumn(typ)
	if e.WhichKind() == s4qlpb.Expression_Literal_case {
		v := e.GetLiteral()
		if err := checkStoredValue(v); err != nil {
			return in(err, "literal")
		}
		if kind := v.WhichKind(); kind != s4qlpb.Value_Null_case && typeOfValue(v) != want {
			return in(refuse(ErrMalformed, "is a value of kind %v, which a column of type %v does not hold", kind, typ), "literal")
		}
		return nil
	}
	nodes := 0
	got, err := checkExpression(e, 1, &nodes)
	if err != nil {
		return err
	}
	if got != want {
		return refuse(ErrMalformed, "is an expression of type %v, which a column of type %v does not hold", got, typ)
	}
	return nil
}

// checkExpression e, the node at the given depth, from 1, of a tree that has nodes nodes before it,
// to which it adds its own: it is a literal, an operation, or a call, at most [MaxExpressionDepth]
// deep, and its tree has at most [MaxExpressionNodes] nodes; a literal is an integer, a real, text,
// or a blob, valid as [checkValue] checks it, and not NULL, but as an operand of a comparison, of a
// test for NULL, or of IN, as an argument of typeof or of a cast, or as one of [checkChoice] that is
// chosen or compared; and an operator and a
// function have as many operands as they take, each of a type that they take. It gives the type of the values of e.
// [checkKnown] runs on the tree first, so an operator or a function that this version does not know
// is refused there, as from a newer version.
func checkExpression(e *s4qlpb.Expression, depth int, nodes *int) (valueType, error) {
	if depth > MaxExpressionDepth {
		return 0, refuse(ErrMalformed, "is deeper than %v nodes", MaxExpressionDepth)
	}
	if *nodes++; *nodes > MaxExpressionNodes {
		return 0, refuse(ErrMalformed, "is node %v of its tree, above the limit of %v", *nodes, MaxExpressionNodes)
	}

	switch e.WhichKind() {
	case s4qlpb.Expression_Literal_case:
		v := e.GetLiteral()
		if err := checkValue(v); err != nil {
			return 0, in(err, "literal")
		}
		if v.WhichKind() == s4qlpb.Value_Null_case {
			return 0, in(refuse(ErrMalformed, "is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"), "literal")
		}
		return typeOfValue(v), nil

	case s4qlpb.Expression_Operation_case:
		o := e.GetOperation()
		operator := o.GetOperator()
		// least and most operands, and the types that each may have.
		least, most, takes := 2, 2, typeNumber
		switch operator {
		case s4qlpb.Operator_OPERATOR_UNSPECIFIED:
			return 0, in(refuse(ErrMalformed, "has no operator"), "operation")
		case s4qlpb.Operator_OPERATOR_NEGATE:
			least, most = 1, 1
		case s4qlpb.Operator_OPERATOR_ADD, s4qlpb.Operator_OPERATOR_SUBTRACT, s4qlpb.Operator_OPERATOR_MULTIPLY,
			s4qlpb.Operator_OPERATOR_DIVIDE:
		case s4qlpb.Operator_OPERATOR_CONCATENATE:
			takes = typeText
		case s4qlpb.Operator_OPERATOR_EQUAL, s4qlpb.Operator_OPERATOR_NOT_EQUAL, s4qlpb.Operator_OPERATOR_LESS,
			s4qlpb.Operator_OPERATOR_LESS_OR_EQUAL, s4qlpb.Operator_OPERATOR_GREATER, s4qlpb.Operator_OPERATOR_GREATER_OR_EQUAL:
			takes = typeNumber | typeText | typeBlob
		case s4qlpb.Operator_OPERATOR_IS_NULL, s4qlpb.Operator_OPERATOR_IS_NOT_NULL:
			least, most, takes = 1, 1, typeNumber|typeText|typeBlob
		case s4qlpb.Operator_OPERATOR_IN, s4qlpb.Operator_OPERATOR_NOT_IN:
			most, takes = 0, typeNumber|typeText|typeBlob
		case s4qlpb.Operator_OPERATOR_AND:
			most, takes = 0, typeCondition
		case s4qlpb.Operator_OPERATOR_CASE:
			t, err := checkChoice(caseChoice, "operands", operator, o.GetOperands(), depth, nodes)
			if err != nil {
				return 0, in(err, "operation")
			}
			return t, nil
		case s4qlpb.Operator_OPERATOR_CASE_OF:
			t, err := checkChoice(&choice{least: 3, role: func(i, n int) role {
				if i == 0 || i%2 == 1 && i < n-1 {
					return compared
				}
				return chosen
			}}, "operands", operator, o.GetOperands(), depth, nodes)
			if err != nil {
				return 0, in(err, "operation")
			}
			return t, nil
		default:
			// An operator of the schema that this function does not know yet is never taken for
			// another.
			return 0, in(refuse(ErrNewerVersion, "is of the operator %v, which this version of s4ql does not check", operator), "operation")
		}
		operands := o.GetOperands()
		if err := checkCount(len(operands), "operands", operator, least, most); err != nil {
			return 0, in(err, "operation")
		}
		var types, all valueType
		real := false
		for i, operand := range operands {
			compares := operator >= s4qlpb.Operator_OPERATOR_EQUAL && operator <= s4qlpb.Operator_OPERATOR_NOT_IN
			t, err := checkOperand(operand, compares, depth+1, nodes)
			if err != nil {
				return 0, in(inElement(err, "operands", i), "operation")
			}
			all |= t
			if t&^takes != 0 || takes == typeCondition && t == 0 || compares && least > 1 && !all.one() {
				return 0, in(inElement(refuse(ErrMalformed, "is of type %v, which %v does not take", t, operator), "operands", i), "operation")
			}
			types |= t
			real = real || t == typeReal
		}
		switch {
		case takes == typeText:
			return typeText, nil
		case takes != typeNumber:
			return typeCondition, nil
		case real:
			// Arithmetic of a real is real, whatever the other operand is.
			return typeReal, nil
		case types == 0:
			return typeInteger, nil
		}
		return types, nil

	case s4qlpb.Expression_Call_case:
		c := e.GetCall()
		function := c.GetFunction()
		if function == s4qlpb.Function_FUNCTION_UNSPECIFIED {
			return 0, in(refuse(ErrMalformed, "has no function"), "call")
		}
		// checkKnown has refused a function that the schema does not have, and every function of the
		// schema has a signature. One without a signature is never taken for another.
		sig, ok := functions[function]
		if !ok {
			return 0, in(refuse(ErrNewerVersion, "is of the function %v, which this version of s4ql does not check", function), "call")
		}
		arguments := c.GetArguments()
		if sig.choice != nil {
			t, err := checkChoice(sig.choice, "arguments", function, arguments, depth, nodes)
			if err != nil {
				return 0, in(err, "call")
			}
			return t, nil
		}
		least, most := len(sig.arguments)-sig.optional, len(sig.arguments)
		if n := len(arguments); n < least || n > most && !sig.more {
			takes := fmt.Sprint(most)
			switch {
			case sig.more:
				takes = fmt.Sprintf("%v or more", least)
			case least != most:
				takes = fmt.Sprintf("%v or %v", least, most)
			}
			return 0, in(refuse(ErrMalformed, "has %v arguments, and %v takes %v", n, function, takes), "call")
		}
		var result, all valueType
		for i, argument := range arguments {
			t, err := checkOperand(argument, sig.null, depth+1, nodes)
			if err != nil {
				return 0, in(inElement(err, "arguments", i), "call")
			}
			all |= t
			if t&^sig.arguments[min(i, most-1)] != 0 || sig.alike && !all.one() {
				return 0, in(inElement(refuse(ErrMalformed, "is of type %v, which %v does not take", t, function), "arguments", i), "call")
			}
			if i == 0 {
				result = t
			}
		}
		switch {
		case !sig.first:
			return sig.result, nil
		case result == 0 && sig.arguments[0] == typeNumber:
			// As arithmetic of nothing but NULL.
			return typeInteger, nil
		}
		return result, nil

	default:
		// checkKnown found no field it does not know, so the expression holds nothing.
		return 0, refuse(ErrMalformed, "has no kind")
	}
}

// checkCount of the operands or arguments, by the name of their field, of the operator or the function
// of: n is at least least, and at most most if that is not 0.
func checkCount(n int, field string, of fmt.Stringer, least, most int) error {
	switch {
	case n < least && most != least:
		return refuse(ErrMalformed, "has %v %v, and %v takes %v or more", n, field, of, least)
	case n < least, most != 0 && n > most:
		return refuse(ErrMalformed, "has %v %v, and %v takes %v", n, field, of, most)
	}
	return nil
}

// checkOperand is [checkExpression] of an operand e, which may also be the literal NULL, of no type,
// where null is set.
func checkOperand(e *s4qlpb.Expression, null bool, depth int, nodes *int) (valueType, error) {
	if null && e.WhichKind() == s4qlpb.Expression_Literal_case && e.GetLiteral().WhichKind() == s4qlpb.Value_Null_case && depth <= MaxExpressionDepth && *nodes < MaxExpressionNodes {
		*nodes++
		return 0, nil
	}
	return checkExpression(e, depth, nodes)
}

// checkChoice of the operands, the elements of the field, of a node at the given depth of the operator
// or the function of, of the shape c: as many as it takes, each a condition where the shape has one, and
// those that are compared of one type or none. It gives the types of all that may be chosen.
func checkChoice(c *choice, field string, of fmt.Stringer, operands []*s4qlpb.Expression, depth int, nodes *int) (valueType, error) {
	if err := checkCount(len(operands), field, of, c.least, c.most); err != nil {
		return 0, err
	}
	var result, all valueType
	for i, operand := range operands {
		role := c.role(i, len(operands))
		t, err := checkOperand(operand, role != condition, depth+1, nodes)
		if err != nil {
			return 0, inElement(err, field, i)
		}
		if role == compared || role == chosenCompared {
			all |= t
		}
		if (t == typeCondition) != (role == condition) || !all.one() {
			return 0, inElement(refuse(ErrMalformed, "is of type %v, which %v does not take there", t, of), field, i)
		}
		if role == chosen || role == chosenCompared {
			result |= t
		}
	}
	return result, nil
}

// checkCreateIndex has a name, the name of a table, which is another name, as SQLite compares names,
// since a table and an index share their names, and at least one column, each with a position, and
// none twice.
func checkCreateIndex(ci *s4qlpb.CreateIndex) error {
	if err := checkIdentifier(ci.GetIndex()); err != nil {
		return in(err, "index")
	}
	if err := checkIdentifier(ci.GetTable()); err != nil {
		return in(err, "table")
	}
	if asciiLower(ci.GetIndex()) == asciiLower(ci.GetTable()) {
		return in(refuse(ErrMalformed, "%q is the name of its table", ci.GetIndex()), "index")
	}
	columns := ci.GetColumns()
	if len(columns) == 0 {
		return refuse(ErrMalformed, "has no columns")
	}
	seen := make(map[uint32]bool, len(columns))
	for i, column := range columns {
		if !column.HasColumn() {
			return inElement(refuse(ErrMalformed, "has no column"), "columns", i)
		}
		if seen[column.GetColumn()] {
			return inElement(refuse(ErrMalformed, "lists column %v twice", column.GetColumn()), "columns", i)
		}
		seen[column.GetColumn()] = true
	}
	return nil
}

// checkUpsertRows has a table name, columns, and at least one row, and each row is valid for the
// columns.
func checkUpsertRows(ur *s4qlpb.UpsertRows) error {
	if err := checkIdentifier(ur.GetTable()); err != nil {
		return in(err, "table")
	}
	if err := checkColumnPositions(ur.GetColumns()); err != nil {
		return err
	}
	if len(ur.GetRows()) == 0 {
		return refuse(ErrMalformed, "has no rows")
	}
	for i, row := range ur.GetRows() {
		if err := checkRow(len(ur.GetColumns()), row.GetValues()); err != nil {
			return inElement(err, "rows", i)
		}
	}
	return nil
}

// checkDeleteRows has a table name and at least one primary key, and each key is valid and has as
// many values as the first.
func checkDeleteRows(dr *s4qlpb.DeleteRows) error {
	if err := checkIdentifier(dr.GetTable()); err != nil {
		return in(err, "table")
	}
	keys := dr.GetPrimaryKeys()
	if len(keys) == 0 {
		return refuse(ErrMalformed, "has no primary keys")
	}
	for i, key := range keys {
		if err := checkPrimaryKey(len(keys[0].GetValues()), key.GetValues()); err != nil {
			return inElement(err, "primary_keys", i)
		}
	}
	return nil
}

// checkColumnPositions of an [s4qlpb.UpsertRows]: at least one, and none twice.
func checkColumnPositions(columns []uint32) error {
	if len(columns) == 0 {
		return in(refuse(ErrMalformed, "is empty"), "columns")
	}
	seen := make(map[uint32]bool, len(columns))
	for i, position := range columns {
		if seen[position] {
			return inElement(refuse(ErrMalformed, "lists column %v twice", position), "columns", i)
		}
		seen[position] = true
	}
	return nil
}

// checkRow has a value for each of the columns of its batch, and each value is valid.
func checkRow(columns int, values []*s4qlpb.Value) error {
	if len(values) != columns {
		return refuse(ErrMalformed, "has %v values for %v columns", len(values), columns)
	}
	return checkStored(values)
}

// checkPrimaryKey has at least one value, as many as the first key of its batch, and each value is
// valid and not NULL, which no primary-key column takes.
func checkPrimaryKey(want int, values []*s4qlpb.Value) error {
	if len(values) == 0 {
		return refuse(ErrMalformed, "has no values")
	}
	if len(values) != want {
		return refuse(ErrMalformed, "has %v values, and the first key of its batch has %v", len(values), want)
	}
	if err := checkStored(values); err != nil {
		return err
	}
	for i, v := range values {
		if v.WhichKind() == s4qlpb.Value_Null_case {
			return inElement(refuse(ErrMalformed, "is NULL, which no primary-key column takes"), "values", i)
		}
	}
	return nil
}

// checkStored values of a row or a primary key: each is valid, and a real is not -0.0, which SQLite
// stores in a column as 0.0, so that a commit object holds what a cache holds.
func checkStored(values []*s4qlpb.Value) error {
	for i, v := range values {
		if err := checkStoredValue(v); err != nil {
			return inElement(err, "values", i)
		}
	}
	return nil
}

// checkStoredValue is a value that a column holds: it is valid, and a real is not -0.0, which
// SQLite stores in a column as 0.0.
func checkStoredValue(v *s4qlpb.Value) error {
	if err := checkValue(v); err != nil {
		return err
	}
	if v.WhichKind() == s4qlpb.Value_Real_case && v.GetReal() == 0 && math.Signbit(v.GetReal()) {
		return refuse(ErrMalformed, "is a real that is -0.0, which a column holds as 0.0")
	}
	return nil
}

// checkValue is one of the values that s4ql stores: it has a known kind, a real is neither NaN,
// which SQLite stores as NULL, nor infinite, and text is valid UTF-8 and does not hold the character
// NUL, at which SQLite's functions end text. The caller runs [checkKnown] on it first.
func checkValue(v *s4qlpb.Value) error {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case, s4qlpb.Value_Blob_case, s4qlpb.Value_Null_case:
		return nil
	case s4qlpb.Value_Real_case:
		switch r := v.GetReal(); {
		case math.IsNaN(r):
			return refuse(ErrMalformed, "is a real that is NaN")
		case math.IsInf(r, 0):
			return refuse(ErrMalformed, "is a real that is infinite")
		}
		return nil
	case s4qlpb.Value_Text_case:
		switch text := v.GetText(); {
		case !utf8.ValidString(text):
			return refuse(ErrMalformed, "is text that is not valid UTF-8")
		case strings.IndexByte(text, 0) >= 0:
			return refuse(ErrMalformed, "is text that holds the character NUL")
		}
		return nil
	default:
		// The caller has run checkKnown, which found no field it does not know, so the value holds
		// nothing.
		return refuse(ErrMalformed, "has no kind")
	}
}

// checkIdentifier, the name of a table, a column, or an index: not empty, valid UTF-8, and without the
// character NUL, at which SQLite's C interface ends a name.
func checkIdentifier(name string) error {
	switch {
	case name == "":
		return refuse(ErrMalformed, "is empty")
	case !utf8.ValidString(name):
		return refuse(ErrMalformed, "is not valid UTF-8")
	case strings.ContainsRune(name, 0):
		return refuse(ErrMalformed, "%q holds the character NUL", name)
	}
	return nil
}

// checkAnnotation for writing: it holds only what this version knows, it has a known kind, and its
// statement has valid text. A reader is more lenient, and skips what it does not know.
func checkAnnotation(a *s4qlpb.Annotation) error {
	if err := checkKnown(a.ProtoReflect()); err != nil {
		return err
	}
	switch a.WhichKind() {
	case s4qlpb.Annotation_Statement_case:
		s := a.GetStatement()
		if !utf8.ValidString(s.GetSql()) {
			return in(refuse(ErrMalformed, "is not valid UTF-8"), "statement.sql")
		}
		return nil
	default:
		return refuse(ErrMalformed, "has no kind")
	}
}

// asciiLower changes the ASCII letters in s to lowercase, and nothing else, as SQLite does when it
// compares identifiers.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
