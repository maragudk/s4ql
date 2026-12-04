package fixedrandom_test

import (
	"bytes"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

func TestFill(t *testing.T) {
	t.Run("should give the same bytes for the same length", func(t *testing.T) {
		a, b := make([]byte, 33), make([]byte, 33)
		fixedrandom.Fill(a)
		fixedrandom.Fill(b)
		is.True(t, bytes.Equal(a, b))
	})

	t.Run("should give two short lengths bytes that differ in every byte that both have", func(t *testing.T) {
		for _, n := range []int{1, 7, 8, 9, 16, 63} {
			a, b := make([]byte, n), make([]byte, n+1)
			fixedrandom.Fill(a)
			fixedrandom.Fill(b)
			for i := range a {
				is.True(t, a[i] != b[i], n, i)
			}
		}
	})

	t.Run("should fill every byte of a length that is no multiple of 8", func(t *testing.T) {
		p := make([]byte, 13)
		fixedrandom.Fill(p)
		is.True(t, !bytes.Equal(p[8:], make([]byte, 5)))
	})
}

func TestAddTestRandomblob(t *testing.T) {
	t.Run("should be innocuous so default expressions work with trusted_schema off", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		is.NotError(t, c.AddTestRandomblob())
		is.NotError(t, c.Exec("pragma trusted_schema = off"))
		is.NotError(t, c.Exec("create table t (x blob default (randomblob(4)))"))
		is.NotError(t, c.Exec("insert into t default values"))

		s, err := c.Prepare("select x from t")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok)
		want := make([]byte, 4)
		fixedrandom.Fill(want)
		is.EqualSlice(t, want, s.ColumnBlob(0))
	})
}
