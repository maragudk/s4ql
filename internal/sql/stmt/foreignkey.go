package stmt

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/sqlerr"
)

// ForeignKey of a table, the child: REFERENCES of a column, or FOREIGN KEY of the table. A row whose child
// columns are all other than NULL has their values in the parent columns of a row of the parent, which can
// be the child itself.
type ForeignKey struct {
	// Columns are the child columns: the column that says REFERENCES, or those of the table constraint, one
	// or more and at most 250, of which no two have one name, as [Name.Fold] compares names.
	Columns []Name
	// Parent is the name of the parent, and ParentColumns those of its columns, one or more, of which no two
	// have one name. Where there are not as many as Columns, SQLite refuses the table, as
	// [CreateTable.ColumnsError] says.
	Parent        Name
	ParentColumns []Name
	// OnDelete says what a DELETE of a row of the parent does to the rows that reference it.
	OnDelete DeleteAction
	// OnUpdate says what an UPDATE of the parent columns of a row of the parent does to them.
	OnUpdate UpdateAction
	// Offset of the constraint in the text: of REFERENCES for that of a column, which OfColumn reports, and
	// of FOREIGN for that of a table.
	Offset   int
	OfColumn bool
}

// DeleteAction of a [ForeignKey].
type DeleteAction int

const (
	// NoAction leaves the rows that reference the row as they are, and the statement fails if they are still
	// there at its end. It is the action where the text names none.
	NoAction DeleteAction = iota
	// Cascade deletes them.
	Cascade
	// SetNull sets their child columns to NULL.
	SetNull
)

// String of the action in upper case, as after ON DELETE.
func (a DeleteAction) String() string {
	switch a {
	case Cascade:
		return "CASCADE"
	case SetNull:
		return "SET NULL"
	}
	return "NO ACTION"
}

// UpdateAction of a [ForeignKey].
type UpdateAction int

const (
	// UpdateNoAction leaves the rows that reference the values as they are, and the statement fails if they are
	// still there at its end, and no row of the parent has the values. It is the action where the text names none.
	UpdateNoAction UpdateAction = iota
	// UpdateCascade gives their child columns the new values.
	UpdateCascade
)

// String of the action in upper case, as after ON UPDATE.
func (a UpdateAction) String() string {
	if a == UpdateCascade {
		return "CASCADE"
	}
	return "NO ACTION"
}

// foreignKeyName is the name of a reject for a name of a constraint of a foreign key.
const foreignKeyName = "CONSTRAINT name of a FOREIGN KEY; leave it out, since a name changes nothing"

// columnReferences: REFERENCES parent (column) as a constraint of the column with the given name of the table
// s, which it adds to [CreateTable.ForeignKeys].
func (r *recognizer) columnReferences(k *ast.ReferencesConstraint, column Name, s *CreateTable) {
	r.accept(k)
	key := ForeignKey{Columns: []Name{column}, Offset: r.at(), OfColumn: true}
	r.references(k.References, &key)
	s.ForeignKeys = append(s.ForeignKeys, key)
}

// tableForeignKey: FOREIGN KEY (columns) REFERENCES parent (columns) as a constraint of the table s, which it
// adds to [CreateTable.ForeignKeys].
func (r *recognizer) tableForeignKey(k *ast.TableForeignKey, s *CreateTable) {
	r.accept(k)
	key := ForeignKey{Offset: r.at()}
	r.take(k.Foreign)
	r.take(k.Key)
	key.Columns = r.foreignKeyColumns(k.Columns)
	r.references(k.References, &key)
	if k.Defer != nil {
		r.deferrable(k.Defer)
	}
	s.ForeignKeys = append(s.ForeignKeys, key)
}

// references: REFERENCES, the name of the parent, one or more of its columns in parentheses, and at most one
// ON DELETE, with NO ACTION, CASCADE, or SET NULL, and at most one ON UPDATE, with NO ACTION or CASCADE, for
// the key. SQLite also takes REFERENCES without columns, for the primary key of the parent, any number of
// actions, of which the last of each kind counts, and MATCH and ON INSERT, which change nothing.
func (r *recognizer) references(f *ast.References, key *ForeignKey) {
	r.accept(f)
	r.take(f.References)
	// The grammar takes one name after REFERENCES, without a schema.
	key.Parent = r.tableName(ast.QualifiedName{Name: f.Table})
	if f.Columns == nil {
		r.reject("REFERENCES without the columns of the parent; name them, as in REFERENCES p (id)")
	}
	key.ParentColumns = r.foreignKeyColumns(f.Columns)
	seen := map[string]bool{}
	for _, a := range f.Args {
		if r.isNext(a.Match) {
			r.reject("MATCH; leave it out, since it changes nothing")
		}
		action := ""
		for i, t := range a.Action {
			if i > 0 {
				action += " "
			}
			action += asciiLower(t.Text)
		}
		event := ""
		if r.isNext(a.On) {
			event = asciiLower(a.Event.Text)
			switch {
			case event == "insert":
				r.reject("ON INSERT of a FOREIGN KEY; leave it out, since it changes nothing")
			case seen[event]:
				r.reject("second ON " + strings.ToUpper(event) + " of a FOREIGN KEY; write the last one alone, since it is the one that counts")
			}
		}
		r.accept(a)
		start := r.take(a.On).Offset
		r.take(a.Event)
		switch event + " " + action {
		case "delete cascade":
			key.OnDelete = Cascade
		case "delete set null":
			key.OnDelete = SetNull
		case "delete restrict":
			r.rejectAt("ON DELETE RESTRICT; write ON DELETE NO ACTION, which also refuses to delete a row that others reference, but looks for them at the end of the statement, so that a DELETE may take a row together with all that reference it", start)
		case "delete set default":
			r.rejectAt("ON DELETE SET DEFAULT; leave it out, and before a DELETE that does not read the referencing columns, in the same transaction, set the columns of the rows that reference the row to their defaults with an UPDATE", start)
		case "update cascade":
			key.OnUpdate = UpdateCascade
		case "update restrict":
			r.rejectAt("ON UPDATE RESTRICT; leave it out, which also refuses to change a value that others reference, but looks for them at the end of the statement, so that an UPDATE may change a value together with all that reference it, or give the value to another row", start)
		case "update set null":
			r.rejectAt("ON UPDATE SET NULL; leave it out, and before an UPDATE that gives the value a new one, and neither sets nor reads the referencing columns itself, in the same transaction, set the columns of the rows that reference the value to NULL", start)
		case "update set default":
			r.rejectAt("ON UPDATE SET DEFAULT; leave it out, and for an UPDATE that gives the value a new one, and neither sets nor reads the referencing columns itself, in one transaction read the keys of the rows that reference the value, set their columns to NULL, UPDATE the value, and set the columns to their defaults, where a row that references itself may have a new key by then; where they are NOT NULL, set them to their defaults before the UPDATE, which fails for a default that only the UPDATE gives to the parent", start)
		}
		for _, t := range a.Action {
			r.take(t)
		}
		seen[event] = true
	}
}

// deferrable rejects the DEFERRABLE d of a foreign key. SQLite defers a key only for DEFERRABLE INITIALLY
// DEFERRED, and takes every other form for none.
func (r *recognizer) deferrable(d *ast.Deferrable) {
	if !r.isNext(d.Not) && !r.isNext(d.Deferrable) {
		r.unexpected()
	}
	if !d.Not.Present() && isWord(d.Mode, "deferred") {
		r.reject("DEFERRABLE INITIALLY DEFERRED; leave it out, and in a transaction insert a row before those that reference it and delete it after them, and where two rows reference each other, insert both in one INSERT, or if they are of two tables, insert the first with NULL in its key, which must then take NULL, and set the key once the second is there")
	}
	if d.Not.Present() {
		r.reject("NOT DEFERRABLE; leave it out, since it changes nothing")
	}
	r.reject("DEFERRABLE without INITIALLY DEFERRED; leave it out, since it changes nothing")
}

// foreignKeyColumns: one or more names in parentheses, of which no two are of one column, and at most 250, as
// of a primary key.
func (r *recognizer) foreignKeyColumns(c *ast.ColumnNames) []Name {
	r.accept(c)
	r.take(c.LParen)
	var names []Name
	seen := map[string]bool{}
	for i, n := range c.Columns {
		if i > 0 {
			r.take(c.Commas[i-1])
		}
		if i == 250 {
			r.reject("more than 250 columns in a FOREIGN KEY")
		}
		r.accept(n)
		if r.isNext(n.Name) && quotingName(n.Name) == "" && seen[asciiLower(dequote(n.Name))] {
			r.reject("column named twice in a FOREIGN KEY; give the second a column of its own with the same value")
		}
		name := r.name(n.Name)
		seen[name.Fold()] = true
		names = append(names, name)
	}
	r.take(c.RParen)
	return names
}

// foreignKeyActions rejects a foreign key of the table s, or of the column that an ALTER TABLE adds, whose
// ON DELETE SET NULL sets a column that takes no NULL, for which every DELETE of a row that another
// references fails in SQLite with `NOT NULL constraint failed`, and two foreign keys with a column in common
// of which one sets it to NULL and the other acts too, where SQLite's order of the actions, which it does not
// document, decides whether a row stays.
func (r *recognizer) foreignKeyActions(s *CreateTable) {
	for i, k := range s.ForeignKeys {
		if k.OnDelete == NoAction {
			continue
		}
		for _, n := range k.Columns {
			c := s.column(n)
			if k.OnDelete == SetNull && c >= 0 && (s.Columns[c].NotNull || s.Columns[c].PrimaryKey) {
				r.rejectAt("ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; leave it out, since a row that others reference then stays too, unless the same DELETE takes all of them", k.Offset)
			}
		}
		for _, other := range s.ForeignKeys[:i] {
			if other.OnDelete == NoAction || other.OnDelete == Cascade && k.OnDelete == Cascade {
				continue
			}
			if slices.ContainsFunc(k.Columns, func(n Name) bool {
				return slices.ContainsFunc(other.Columns, func(o Name) bool { return o.Fold() == n.Fold() })
			}) {
				r.rejectAt("ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column; leave ON DELETE SET NULL out, and if no DELETE reaches a row by both, before a DELETE that does not read its columns, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", k.Offset)
			}
		}
	}
}

// columnsError of the key of the table s: the error that SQLite gives for its columns when it reads the
// constraint, once it has added the columns of the table before it, or nil.
func (k ForeignKey) columnsError(s *CreateTable) *sqlerr.Error {
	if len(k.ParentColumns) != len(k.Columns) {
		if k.OfColumn {
			e := addError(fmt.Sprint("foreign key on ", k.Columns[0].Value, " should reference only one column of table ", k.Parent.Raw))
			e.Offset = k.Parent.Offset
			return e
		}
		return addError("number of columns in foreign key does not match the number of columns in the referenced table")
	}
	for _, n := range k.Columns {
		if s.column(n) < 0 {
			return addError(`unknown column "` + n.Value + `" in foreign key definition`)
		}
	}
	return nil
}
