package bench

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"maragu.dev/s4ql/internal/store/s3test"
)

// Around a run of one operation by itself on one engine, for [Alone]. It must call run once, which runs
// the operation up to the number of times that Alone was given, until enough is true after one, and gives
// how often it ran. On the second engine, run does not ask enough, and runs as often as on the first.
type Around func(engine, operation string, run func(enough func() bool) (int, error)) error

// Alone runs each operation of the workloads that has a weight by itself, first warm times and then up to
// count times, on one engine and then on the other, and compares their answers. It leaves the second part
// to around, for what cannot be told apart in the mixed stream of [Run]. It measures nothing, and reads
// neither the repetitions nor the labels of o.
func Alone(ctx context.Context, o Options, warm, count int, around Around) error {
	o.Clock = func() time.Duration { return 0 }
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	plans, err := o.plans()
	if err != nil {
		return err
	}
	for _, p := range plans {
		if err := o.alone(ctx, p, warm, count, around); err != nil {
			return fmt.Errorf("%v: %w", p.workload.name, err)
		}
	}
	return nil
}

func (o Options) alone(ctx context.Context, p plan, warm, count int, around Around) (err error) {
	dir, err := os.MkdirTemp(o.Dir, "s4ql-bench-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	store := s3test.StartServer()
	defer store.Close()

	r := o.random(p.workload.name)
	g := p.workload.generate(r, p.size.rows)
	d := databases{dir: filepath.Join(dir, "base"), store: store}
	if err := os.Mkdir(d.dir, 0o700); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(o.Progress, "%v: load\n", p.workload.name)
	if _, err := o.load(ctx, p, g, d, io.Discard); err != nil {
		return fmt.Errorf("load: %w", err)
	}
	return d.with(ctx, &tracing{now: o.Clock}, func(s4, lite *sql.DB) error {
		return withSessions(ctx, p.workload, s4, lite, func(a, b *session) error {
			for _, op := range p.operations {
				if op.weight == 0 {
					continue
				}
				name := p.workload.name + "/" + op.name
				_, _ = fmt.Fprintf(o.Progress, "%v: up to %v times alone\n", name, count)
				tasks, err := stream(r, g, []operation{op}, warm+count)
				if err != nil {
					return err
				}
				for _, s := range []*session{a, b} {
					run := func(tasks []drawn, enough func() bool) (int, error) {
						for i, t := range tasks {
							var cost spent
							if err := errors.Join(ctx.Err(), t.task(withSpent(context.WithoutCancel(ctx), &cost), s)); err != nil {
								return i, fmt.Errorf("%v, number %v: %w", name, i+1, err)
							}
							if enough() {
								return i + 1, nil
							}
						}
						return len(tasks), nil
					}
					never := func() bool { return false }
					if _, err := run(tasks[:warm], never); err != nil {
						return err
					}
					err := around(s.name, name, func(enough func() bool) (int, error) {
						if s == b {
							enough = never
						}
						n, err := run(tasks[warm:], enough)
						tasks = tasks[:warm+n]
						return n, err
					})
					if err != nil {
						return err
					}
				}
				if err := compare(a.name, b.name, a.take(), b.take()); err != nil {
					return fmt.Errorf("%v: %w", name, err)
				}
			}
			_, err := compareTables(ctx, p.workload.tables, a, b)
			return err
		})
	})
}
