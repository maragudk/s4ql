package testshard_test

import (
	"fmt"
	"runtime"
	"testing"
	"weak"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

func TestCleanup(t *testing.T) {
	t.Run("should run each function once at the end of its test, the last one first", func(t *testing.T) {
		var ran []int
		t.Run("test", func(t *testing.T) {
			for i := range 3 {
				testshard.Cleanup(t, func() { ran = append(ran, i) })
			}
			is.Equal(t, 0, len(ran))
		})
		is.EqualSlice(t, []int{2, 1, 0}, ran)
	})

	t.Run("should hold nothing of a parallel subtest that has ended, while the test around it runs", func(t *testing.T) {
		held := 0
		t.Run("subtests", func(t *testing.T) {
			values := make([]weak.Pointer[[1 << 10]byte], 8)
			t.Cleanup(func() {
				// The subtests have ended, and this test holds them until it does.
				runtime.GC()
				for _, v := range values {
					if v.Value() != nil {
						held++
					}
				}
			})
			for i := range values {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					t.Parallel()
					v := &[1 << 10]byte{1}
					values[i] = weak.Make(v)
					testshard.Cleanup(t, func() { is.Equal(t, 1, v[0]) })
				})
			}
		})
		is.Equal(t, 0, held)
	})
}
