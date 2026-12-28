package bench

import (
	"math"
	"testing"

	"maragu.dev/is"
)

func TestCompareRows(t *testing.T) {
	tests := []struct {
		name      string
		a, b      [][]any
		unordered bool
		same      bool
	}{
		{name: "should take equal rows", a: [][]any{{int64(1), "a", nil}}, b: [][]any{{int64(1), "a", nil}}, same: true},
		{name: "should tell an integer from a real", a: [][]any{{int64(1)}}, b: [][]any{{1.0}}},
		{name: "should tell a text from a blob", a: [][]any{{"a"}}, b: [][]any{{[]byte("a")}}},
		{name: "should tell NULL from an empty text", a: [][]any{{nil}}, b: [][]any{{""}}},
		{name: "should tell the two zeros apart", a: [][]any{{0.0}}, b: [][]any{{math.Copysign(0, -1)}}},
		{name: "should tell reals that differ in the last bit apart", a: [][]any{{0.3}}, b: [][]any{{math.Nextafter(0.3, 1)}}},
		{name: "should tell where one value ends and the next begins", a: [][]any{{`a", text "b`}}, b: [][]any{{"a", "b"}}},
		{name: "should tell another order apart", a: [][]any{{int64(1)}, {int64(2)}}, b: [][]any{{int64(2)}, {int64(1)}}},
		{name: "should take another order of a set", a: [][]any{{int64(1)}, {int64(2)}}, b: [][]any{{int64(2)}, {int64(1)}}, unordered: true, same: true},
		{name: "should count the rows of a set that are there twice", a: [][]any{{int64(1)}, {int64(1)}, {int64(2)}}, b: [][]any{{int64(1)}, {int64(2)}, {int64(2)}}, unordered: true},
		{name: "should tell fewer rows apart", a: [][]any{{int64(1)}, {int64(2)}}, b: [][]any{{int64(1)}}, unordered: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.same, compareRows("a", "b", test.a, test.b, test.unordered) == nil)
		})
	}
}

func TestCompare(t *testing.T) {
	t.Run("should fail if one session ran another statement, or fewer", func(t *testing.T) {
		x, y := answer{statement: findCoat, changed: -1}, answer{statement: readPlayer, changed: -1}
		is.NotError(t, compare("a", "b", []answer{x, y}, []answer{x, y}))
		is.True(t, compare("a", "b", []answer{x}, []answer{y}) != nil)
		is.True(t, compare("a", "b", []answer{x, y}, []answer{x}) != nil)
	})

	t.Run("should fail if the sessions had other arguments", func(t *testing.T) {
		x, y := answer{statement: findCoat, args: []any{int64(1)}}, answer{statement: findCoat, args: []any{int64(2)}}
		is.True(t, compare("a", "b", []answer{x}, []answer{y}) != nil)
	})

	t.Run("should fail if the columns have other names, also without a row", func(t *testing.T) {
		x, y := answer{statement: findCoat, columns: []string{"id"}}, answer{statement: findCoat, columns: []string{"ID"}}
		is.True(t, compare("a", "b", []answer{x}, []answer{y}) != nil)
	})
}
