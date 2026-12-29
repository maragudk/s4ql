package bench

import (
	"errors"
	"fmt"
	"testing"

	"maragu.dev/is"
)

func TestAlone(t *testing.T) {
	t.Run("should run each operation with a weight by itself on both engines, as often on each, and nothing without one", func(t *testing.T) {
		var got []string
		err := Alone(t.Context(), Options{
			Scale: ScaleTiny, Dir: t.TempDir(), Workloads: []string{cloakroom.name}, Weights: map[string]int{"cloakroom/hang": 0},
		}, 2, 3, func(engine, operation string, run func(func() bool) (int, error)) error {
			n, err := run(func() bool { return operation == "cloakroom/move" })
			got = append(got, fmt.Sprint(engine, " ", operation, " ", n))
			return err
		})
		is.NotError(t, err)
		is.EqualSlice(t, []string{
			"s4ql cloakroom/find 3", "SQLite cloakroom/find 3", "s4ql cloakroom/move 1", "SQLite cloakroom/move 1", "s4ql cloakroom/hand-back 3", "SQLite cloakroom/hand-back 3",
		}, got)
	})

	t.Run("should run every operation of every workload", func(t *testing.T) {
		runs := 0
		err := Alone(t.Context(), Options{Scale: ScaleTiny, Dir: t.TempDir()}, 1, 2, func(_, _ string, run func(func() bool) (int, error)) error {
			n, err := run(func() bool { return false })
			runs += n
			return err
		})
		is.NotError(t, err)
		operations := 0
		for _, w := range workloads {
			operations += len(w.operations)
		}
		is.Equal(t, 2*2*operations, runs)
	})

	t.Run("should fail with the error of around", func(t *testing.T) {
		cloakroomIsClosed := errors.New("the cloakroom is closed")
		err := Alone(t.Context(), Options{Scale: ScaleTiny, Dir: t.TempDir()}, 1, 1, func(string, string, func(func() bool) (int, error)) error { return cloakroomIsClosed })
		is.Error(t, cloakroomIsClosed, err)
	})
}
