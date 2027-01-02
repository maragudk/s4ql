package stmttest

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestGroupSequence(t *testing.T) {
	t.Run("should mark only statement pass refusals unsupported", func(t *testing.T) {
		var grouped, refused int
		sizes := map[int]bool{}
		var plain, correlated, point bool
		for k := range uint64(64) {
			for _, c := range groupSequence(newStream(Aggregates.Seed(k), areaAggregates, "groups")) {
				if c.Each {
					_, rows, _ := strings.Cut(c.Src, "insert into batches values ")
					sizes[strings.Count(rows, "), (")] = true
					parts, err := stmt.Split(c.Src)
					is.NotError(t, err)
					is.Equal(t, c.Statements, len(parts))
					continue
				}
				plain = plain || strings.Contains(c.Src, "(select g from batches group by g")
				correlated = correlated || strings.Contains(c.Src, "from detail")
				point = point || strings.Contains(c.Src, "from batches where k = ") && strings.Contains(c.Src, " group by ") && !strings.Contains(c.Src, "(select")
				_, err := stmt.Check(c.Src)
				if c.Supported {
					is.NotError(t, err, c.Src)
				} else {
					is.True(t, err != nil, c.Src)
					refused++
				}
				if strings.Contains(c.Src, " group by ") {
					grouped++
				}
			}
		}
		is.True(t, grouped > 0 && refused > 0)
		is.True(t, len(sizes) > 1)
		is.True(t, plain && correlated && point)
	})
}
