package bench

import (
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestWriteDiff(t *testing.T) {
	diff := func(t *testing.T, a, b Result) string {
		t.Helper()
		var out strings.Builder
		is.NotError(t, WriteDiff(&out, a, b))
		return out.String()
	}

	t.Run("should show a change of the ratio that is significant, and none that is not", func(t *testing.T) {
		out := diff(t, sampleResult("aaaaaaaaa", 4), sampleResult("bbbbbbbbb", 2))
		is.True(t, strings.Contains(out, "-50.0%"), out)
		is.True(t, strings.Contains(out, "No count changed."), out)

		out = diff(t, sampleResult("aaaaaaaaa", 4), sampleResult("bbbbbbbbb", 4))
		is.True(t, strings.Contains(out, "~"), out)
	})

	t.Run("should list every count that changed, but for the bytes that the time of a commit makes", func(t *testing.T) {
		a, b := sampleResult("aaaaaaaaa", 4), sampleResult("bbbbbbbbb", 4)
		b.Workloads[0].Results[0].Counts.RowsRead = 49
		b.Workloads[0].Results[0].Counts.CommitBytes += 5
		b.Workloads[0].Results[0].Counts.StoreBytes -= 6
		out := diff(t, a, b)
		is.True(t, strings.Contains(out, "w/o: rows_read went from 50 to 49 (-2.0%)"), out)
		is.True(t, !strings.Contains(out, "commit_bytes"), out)
		is.True(t, strings.Contains(out, "w/o: store_bytes went from 900 to 894"), out)
	})

	t.Run("should refuse results of another machine, scale, seed, or work", func(t *testing.T) {
		for _, change := range []func(r *Result){
			func(r *Result) { r.Machine.CPU = "another" },
			func(r *Result) { r.Scale = ScaleMedium },
			func(r *Result) { r.Seed = 2 },
			func(r *Result) { r.Workloads[0].Results[0].Count = 6 },
			func(r *Result) { r.Workloads[0].Work = "def" },
			func(r *Result) { r.Workloads = nil },
		} {
			b := sampleResult("bbbbbbbbb", 4)
			change(&b)
			is.True(t, WriteDiff(&strings.Builder{}, sampleResult("aaaaaaaaa", 4), b) != nil)
		}
	})

	t.Run("should warn of a busy machine, and of another version of Go", func(t *testing.T) {
		b := sampleResult("bbbbbbbbb", 4)
		b.LoadAverage, b.Go = 9, "go2"
		out := diff(t, sampleResult("aaaaaaaaa", 4), b)
		is.Equal(t, 2, strings.Count(out, "WARNING"))
	})

	t.Run("should say that too few repetitions cannot show a difference", func(t *testing.T) {
		a, b := sampleResult("aaaaaaaaa", 4), sampleResult("bbbbbbbbb", 2)
		a.Repetitions, b.Repetitions = 4, 4
		is.True(t, strings.Contains(diff(t, a, b), "WARNING: with so few repetitions"))
		a.Repetitions, b.Repetitions = 5, 5
		is.True(t, !strings.Contains(diff(t, a, b), "WARNING"))
	})
}
