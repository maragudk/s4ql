package bench

import (
	"errors"
	"testing"

	"maragu.dev/is"
)

func TestAlone(t *testing.T) {
	t.Run("should run each operation with a weight by itself on both engines, and nothing without one", func(t *testing.T) {
		var got []string
		err := Alone(t.Context(), Options{
			Scale: ScaleTiny, Dir: t.TempDir(), Workloads: []string{cloakroom.name}, Weights: map[string]int{"cloakroom/hang": 0},
		}, 2, 3, func(engine, operation string, run func() error) error {
			got = append(got, engine+" "+operation)
			return run()
		})
		is.NotError(t, err)
		is.EqualSlice(t, []string{
			"s4ql cloakroom/find", "SQLite cloakroom/find", "s4ql cloakroom/move", "SQLite cloakroom/move", "s4ql cloakroom/hand-back", "SQLite cloakroom/hand-back",
		}, got)
	})

	t.Run("should run every operation of every workload", func(t *testing.T) {
		runs := 0
		err := Alone(t.Context(), Options{Scale: ScaleTiny, Dir: t.TempDir()}, 1, 2, func(_, _ string, run func() error) error {
			runs++
			return run()
		})
		is.NotError(t, err)
		operations := 0
		for _, w := range workloads {
			operations += len(w.operations)
		}
		is.Equal(t, 2*operations, runs)
	})

	t.Run("should fail with the error of around", func(t *testing.T) {
		cloakroomIsClosed := errors.New("the cloakroom is closed")
		err := Alone(t.Context(), Options{Scale: ScaleTiny, Dir: t.TempDir()}, 1, 1, func(string, string, func() error) error { return cloakroomIsClosed })
		is.Error(t, cloakroomIsClosed, err)
	})
}
