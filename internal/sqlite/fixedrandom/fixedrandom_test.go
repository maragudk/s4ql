package fixedrandom_test

import (
	"bytes"
	"testing"

	"maragu.dev/is"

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

func TestHost_Random(t *testing.T) {
	t.Run("should fill as Fill does", func(t *testing.T) {
		want, got := make([]byte, 16), make([]byte, 16)
		fixedrandom.Fill(want)
		fixedrandom.Host{}.Random(got)
		is.True(t, bytes.Equal(want, got))
	})
}
