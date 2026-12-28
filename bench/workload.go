package bench

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
)

// Scale of a run: how many rows the tables hold and how many operations a repetition runs.
type Scale string

const (
	// ScaleTiny is as small as it can be for every operation to run. Its times mean nothing.
	ScaleTiny Scale = "tiny"
	// ScaleSmall fits in the page cache of SQLite, 2 MB, and so in that of s4ql's cache.
	ScaleSmall Scale = "small"
	// ScaleMedium does not fit in the page cache.
	ScaleMedium Scale = "medium"
)

// Scales that there are.
var Scales = []Scale{ScaleTiny, ScaleSmall, ScaleMedium}

// size of a workload at a scale: rows of its main table, and operations of a repetition.
type size struct {
	rows, operations int
}

// operation of a workload, and its weight in the stream: an operation of weight 2 comes twice as
// often as one of weight 1, and one of weight 0 never.
type operation struct {
	name   string
	weight int
}

// workload is a schema, a load, and a stream of operations.
type workload struct {
	name string
	// tables whose whole content is compared at the end of each pass.
	tables     []string
	schema     []string
	statements []*statement
	operations []operation
	sizes      map[Scale]size
	// generate the load and the stream of the workload with the given number of rows in its main
	// table. Everything random comes from r.
	generate func(r *rand.Rand, rows int) generator
}

// generator draws the tasks of a workload. The tasks are drawn in the order in which they run: first
// the whole load, then the stream.
type generator interface {
	// load gives the tasks that fill the tables.
	load() iter.Seq[task]
	// next task for the operation of the name, or nil if the tables have no row left for it.
	next(operation string) task
	// check what must hold for the content of the tables after any number of tasks, on one engine.
	check(ctx context.Context, s *session) error
}

// workloads of the suite, in the order in which they run.
var workloads = []*workload{cloakroom, trails, ladders, rabbits, ranges, aggregates}

// Workloads gives the names of the workloads.
func Workloads() []string {
	names := make([]string, len(workloads))
	for i, w := range workloads {
		names[i] = w.name
	}
	return names
}

// noCheck is for a generator whose workload has nothing to check.
type noCheck struct{}

func (noCheck) check(context.Context, *session) error { return nil }

// drawn is one operation of a stream.
type drawn struct {
	operation int
	task      task
}

// stream of n operations, drawn by their weights.
func stream(r *rand.Rand, g generator, operations []operation, n int) ([]drawn, error) {
	total := 0
	for _, o := range operations {
		total += o.weight
	}
	all := make([]drawn, n)
	for i := range all {
		at, k := r.IntN(total), 0
		for at >= operations[k].weight {
			at -= operations[k].weight
			k++
		}
		t := g.next(operations[k].name)
		if t == nil {
			return nil, fmt.Errorf("no row is left for %v after %v operations: with these weights, the stream deletes more than it inserts", operations[k].name, i)
		}
		all[i] = drawn{operation: k, task: t}
	}
	return all, nil
}

// insertRows gives tasks that insert the rows with st, 500 in a transaction.
func insertRows(st *statement, rows iter.Seq[[]any]) iter.Seq[task] {
	return func(yield func(task) bool) {
		var batch [][]any
		flush := func() bool {
			if len(batch) == 0 {
				return true
			}
			rows := batch
			batch = nil
			return yield(func(ctx context.Context, s *session) error {
				return s.inTx(ctx, func() error {
					for _, row := range rows {
						if _, err := s.exec(ctx, st, row...); err != nil {
							return err
						}
					}
					return nil
				})
			})
		}
		for row := range rows {
			if batch = append(batch, row); len(batch) == 500 && !flush() {
				return
			}
		}
		flush()
	}
}

// both sequences of tasks, one after the other.
func both(sequences ...iter.Seq[task]) iter.Seq[task] {
	return func(yield func(task) bool) {
		for _, sequence := range sequences {
			for t := range sequence {
				if !yield(t) {
					return
				}
			}
		}
	}
}

// writeOne is a task of one write outside a transaction.
func writeOne(st *statement, args ...any) task {
	return func(ctx context.Context, s *session) error {
		_, err := s.exec(ctx, st, args...)
		return err
	}
}

// readOne is a task of one query outside a transaction.
func readOne(st *statement, args ...any) task {
	return func(ctx context.Context, s *session) error {
		_, err := s.query(ctx, st, args...)
		return err
	}
}

// integer of a row that a statement gave, in the column i.
func integer(row []any, i int) (int64, error) {
	v, ok := row[i].(int64)
	if !ok {
		return 0, fmt.Errorf("the column %v is a %T, not an integer", i, row[i])
	}
	return v, nil
}

// integers of a row that has nothing else.
func integers(row []any) (all []int64, err error) {
	all = make([]int64, len(row))
	for i := range row {
		if all[i], err = integer(row, i); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// scattered gives the n-th of 2^40 different keys, which are spread over their range, so that rows
// that are written one after another are not neighbours in the table.
func scattered(n int) int64 {
	// An odd factor gives each n below the power of two another product, modulo it.
	return int64(uint64(n) * 0x5851f42d4c957f2d & (1<<40 - 1))
}

// text of n lowercase letters and spaces.
func text(r *rand.Rand, n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz    "
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[r.IntN(len(letters))]
	}
	return string(b)
}
