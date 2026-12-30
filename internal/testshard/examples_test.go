package testshard_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

func TestExamples(t *testing.T) {
	text := "TestDifferential\tforward\t314\t1\trefused\nTestDifferential\tforward\t314\t2\taccepted\nTestDifferential\tforward\t346\t1\tother\n"
	t.Run("should keep one copy of each seed when the sample shrinks", func(t *testing.T) {
		ex, err := testshard.Examples(text)
		is.NotError(t, err)
		is.Equal(t, 2, len(ex))
		is.Equal(t, 2, ex[0].Least["accepted"])
		is.EqualSlice(t, []uint64{346}, ex.Extra("TestDifferential", "forward", 346))
		is.Equal(t, 0, len(ex.Extra("TestDifferential", "forward", 378)))
		is.Equal(t, 0, len(ex.Extra("TestSimulation", "forward", 0)))
	})
	t.Run("should refuse a missing example, a repeated kind, or a zero minimum", func(t *testing.T) {
		for _, bad := range []string{"", text + text, "a\tb\t1\t0\tc\n"} {
			_, err := testshard.Examples(bad)
			is.True(t, err != nil)
		}
	})
}
