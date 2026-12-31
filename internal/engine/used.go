package engine

import (
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/token"
)

// textNames are the names that stand in the text of a statement, by their folds, whatever they name there: a table, a
// column, an alias, or a keyword. So a column that is not among them is used nowhere in the statement, and a scan that
// asks for the columns of these names has all that the statement uses of a table, without following a name through its
// select lists, its subqueries, and its CTEs. A column that shares its name with something else counts as used, which
// costs a scan a value it could have done without, and sometimes a lookup by primary key.
type textNames struct {
	names map[string]struct{}
	// star is whether a `*` stands for all columns of a table, which uses each of them without its name.
	star bool
}

// namesInText the text of one statement or of several.
func namesInText(src string) *textNames {
	n := &textNames{names: map[string]struct{}{}}
	// first is whether a `*` at this place stands for columns: it is not after an operand, where it multiplies, nor after
	// the parenthesis of count(*).
	first := false
	for len(src) > 0 {
		kind, size := token.Next(src)
		if size == 0 {
			break
		}
		word := src[:size]
		src = src[size:]
		switch kind {
		case token.Space, token.Comment:
			continue
		case token.Star:
			n.star = n.star || first
			first = false
		case token.Comma, token.Dot, token.Select, token.Distinct, token.All, token.Returning:
			first = true
			n.add(word)
		default:
			first = false
			n.add(word)
		}
	}
	return n
}

// add the word, a token, if it can be a name: one in quotes of any kind, or one that starts as a name does. A keyword is
// one too, since SQLite takes many of them for names.
func (n *textNames) add(word string) {
	switch c := word[0]; {
	case c == '"', c == '\'', c == '`', c == '[':
		if len(word) < 2 {
			return
		}
		word = unquoted(word)
	case c < 'A':
		return
	}
	n.names[fold(word)] = struct{}{}
}

// unquoted is the name of the token in quotes, of any kind, as SQLite takes it out of them.
func unquoted(word string) string {
	quote := word[0]
	inside := word[1 : len(word)-1]
	if quote == '[' {
		return inside
	}
	name := make([]byte, 0, len(inside))
	for i := 0; i < len(inside); i++ {
		name = append(name, inside[i])
		if inside[i] == quote {
			i++
		}
	}
	return string(name)
}

// asked fails if v, the value of the column at the position, is none, which a row has in a column that its scan did not
// ask for. Without this, a mistake in the columns of a scan would show as a NULL where the engine tests for one.
func asked(v *s4qlpb.Value, position int) error {
	// A hole in a row that passed through a protobuf spool is an empty message.
	if !v.HasKind() {
		return internalError("the column at %v, which the scan did not ask for", position)
	}
	return nil
}

// of the table t: the positions of the columns that the text can use and of those of the primary key, which every index
// holds and by which rows are told apart where the text does not say so, in the order of the table, or nil for the names
// of no text, which leave that open.
func (n *textNames) of(t *s4qlpb.CreateTable) []int {
	return n.withKey(t, nil)
}

// withKey also asks for the columns that order the changes of an update.
func (n *textNames) withKey(t *s4qlpb.CreateTable, key []core.KeyColumn) []int {
	if n == nil {
		return nil
	}
	used := make([]int, 0, len(t.GetColumns()))
	for i, c := range t.GetColumns() {
		if n.star || slices.Contains(t.GetPrimaryKey(), uint32(i)) || slices.ContainsFunc(key, func(k core.KeyColumn) bool { return k.Position == i }) {
			used = append(used, i)
		} else if _, ok := n.names[fold(displayName(c.GetName()))]; ok {
			used = append(used, i)
		}
	}
	return used
}
