package testshard_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

func TestReplays(t *testing.T) {
	row := "2026-12-29\t458\t52579988261\tTestSimulation_plantedBugs\tcrossed\t4611686018427405874\tdefault\tconditionsAll\tonce\t-\tactive\tWrong first error\n"
	t.Run("should keep every digit of a seed and reject duplicate replays", func(t *testing.T) {
		r, err := testshard.Replays(row)
		is.NotError(t, err)
		is.Equal(t, uint64(4611686018427405874), r[0].Seed)
		is.Equal(t, row, r[0].String())
		for _, bad := range []string{"", row + row, strings.Replace(row, "once", "bad", 1), strings.Replace(row, "TestSimulation_plantedBugs", "TestSimulation", 1), "1\t2\t3\n"} {
			_, err = testshard.Replays(bad)
			is.True(t, err != nil)
		}
	})
	t.Run("should ignore only the ID of an attempt", func(t *testing.T) {
		is.Equal(t, testshard.Digest("select 1"), testshard.Digest("select /* id 29 */  1"))
		is.True(t, testshard.Digest("select ' /* id 29 */ '") != testshard.Digest("select ''"))
		is.Equal(t, testshard.Digest("; /*-*/ seLEcT  1"), testshard.Digest("; /*-*/ seLEcT /* id 2 */   1"))
		is.True(t, testshard.Digest("select 2") != testshard.Digest("select 1"))
	})
}
