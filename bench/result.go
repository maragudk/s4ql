package bench

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// Result of a run, as its file holds it. All times are in nanoseconds.
type Result struct {
	// Commit of s4ql and of this suite, which are one repository, in full.
	Commit string `json:"commit"`
	// Started is the time at the start of the run, in UTC.
	Started time.Time `json:"started"`
	Machine Machine   `json:"machine"`
	Go      string    `json:"go"`
	SQLite  string    `json:"sqlite"`

	Scale       Scale  `json:"scale"`
	Seed        uint64 `json:"seed"`
	Repetitions int    `json:"repetitions"`

	// LoadAverage of the last minute at the start and at the end of the run, and MaxLoad above which
	// that at the start is too high for the times to be trusted.
	LoadAverage    float64 `json:"load_average"`
	LoadAverageEnd float64 `json:"load_average_end"`
	MaxLoad        float64 `json:"max_load"`

	Workloads []WorkloadResult `json:"workloads"`
}

// Machine that a run was on.
type Machine struct {
	CPU    string `json:"cpu"`
	Cores  int    `json:"cores"`
	System string `json:"system"`
	Arch   string `json:"arch"`
}

// WorkloadResult of one workload.
type WorkloadResult struct {
	Name string `json:"name"`
	// Work is a digest of the schema, the rows, the operations, and every answer, so that two runs with
	// the same one did the same.
	Work string `json:"work"`
	// Rows of all tables after the load.
	Rows int `json:"rows"`
	// Operations of one repetition.
	Operations int `json:"operations"`
	// Total of all operations together, and the Results of each.
	Total   OperationResult   `json:"total"`
	Results []OperationResult `json:"results"`
}

// OperationResult of one operation of a workload.
type OperationResult struct {
	Name string `json:"name"`
	// Weight in the stream.
	Weight int `json:"weight"`
	// Count of the operation in one repetition, and Counts of the work of s4ql for all of them
	// together, from a pass of its own in which nothing is timed.
	Count  int    `json:"count"`
	Counts Counts `json:"counts"`

	// Samples of each time below, over all repetitions, without the warm-up.
	Samples int `json:"samples,omitzero"`
	// S4QL is the time of s4ql without its requests to the store, Store that of those requests, and
	// SQLite that of SQLite.
	S4QL   *Times `json:"s4ql,omitempty"`
	Store  *Times `json:"store,omitempty"`
	SQLite *Times `json:"sqlite,omitempty"`
	// Ratio of the mean of S4QL to that of SQLite in each repetition.
	Ratio []float64 `json:"ratio,omitempty"`
}

// Times of an operation, in nanoseconds.
type Times struct {
	// Mean of each repetition.
	Mean []float64 `json:"mean_ns"`
	// The percentiles of the samples of all repetitions together. One with fewer than ten samples
	// above it is left out.
	P50 *float64 `json:"p50_ns,omitempty"`
	P95 *float64 `json:"p95_ns,omitempty"`
	P99 *float64 `json:"p99_ns,omitempty"`
}

// summarize the passes over the stream of a workload.
func summarize(p plan, rows int, all []drawn, counted pass, measured []pass) WorkloadResult {
	result := WorkloadResult{Name: p.workload.name, Rows: rows, Operations: len(all)}
	summary := func(name string, weight int, of func(drawn) bool) OperationResult {
		one := OperationResult{Name: name, Weight: weight}
		for i, d := range all {
			if of(d) {
				one.Count++
				one.Counts.add(counted.counts[i])
			}
		}
		if len(measured) > 0 {
			measure(&one, all, counted, measured, of)
		}
		return one
	}
	weights := 0
	for k, o := range p.operations {
		weights += o.weight
		result.Results = append(result.Results, summary(o.name, o.weight, func(d drawn) bool { return d.operation == k }))
	}
	result.Total = summary("total", weights, func(drawn) bool { return true })
	return result
}

// warmUp is the number of operations at the start of a repetition of n whose times are thrown away.
func warmUp(n int) int { return n / 10 }

// measure the times of the operations that of picks into one.
func measure(one *OperationResult, all []drawn, counted pass, measured []pass, of func(drawn) bool) {
	var s4, store, lite samples
	for _, m := range measured {
		s4.next()
		store.next()
		lite.next()
		// The times of the first tenth of each repetition are thrown away, as those of a warm-up. Its
		// answers are compared all the same.
		for i := warmUp(len(all)); i < len(all); i++ {
			if !of(all[i]) {
				continue
			}
			s4.add(m.s4ql[i] - m.store[i])
			if counted.counts[i].StoreRequests > 0 {
				store.add(m.store[i])
			}
			lite.add(m.sqlite[i])
		}
	}
	one.Samples = len(s4.all)
	if one.Samples == 0 {
		return
	}
	one.S4QL, one.SQLite = s4.times(), lite.times()
	if one.Counts.StoreRequests > 0 {
		one.Store = store.times()
	}
	// A clock that did not move gives no ratio.
	if slices.Min(one.SQLite.Mean) > 0 {
		for i := range one.S4QL.Mean {
			one.Ratio = append(one.Ratio, one.S4QL.Mean[i]/one.SQLite.Mean[i])
		}
	}
}

// samples of one time, of all repetitions together and of each.
type samples struct {
	all         []float64
	repetitions [][]float64
}

func (s *samples) next() { s.repetitions = append(s.repetitions, nil) }

func (s *samples) add(d time.Duration) {
	last := len(s.repetitions) - 1
	s.repetitions[last] = append(s.repetitions[last], float64(d))
	s.all = append(s.all, float64(d))
}

func (s *samples) times() *Times {
	var t Times
	for _, r := range s.repetitions {
		t.Mean = append(t.Mean, mean(r))
	}
	sorted := sortedCopy(s.all)
	t.P50, t.P95, t.P99 = percentile(sorted, 0.5), percentile(sorted, 0.95), percentile(sorted, 0.99)
	return &t
}

// LoadWarning if the machine was too busy for the times to be trusted, and otherwise nothing. The run
// itself adds up to about two to the load average at its end.
func (r Result) LoadWarning() string {
	load, limit, when := r.LoadAverage, r.MaxLoad, "start"
	if load <= limit {
		load, limit, when = r.LoadAverageEnd, r.MaxLoad+2, "end"
	}
	if load <= limit {
		return ""
	}
	return fmt.Sprintf("WARNING: the load average was %.2f at the %v, above %.2f, so other work disturbed the times: do not compare them.", load, when, limit)
}

// Write the result into dir, as a JSON file and as a table for a person beside it, and give the path
// of the JSON file. The name holds the date, the first eight digits of the commit, and the scale, and a
// number from the second result of the same name on. No file is overwritten.
func (r Result) Write(dir string) (string, error) {
	data, err := json.Marshal(r, jsontext.WithIndent("  "))
	if err != nil {
		return "", err
	}
	var table strings.Builder
	if err := r.WriteTable(&table); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%v-%v-%v", r.Started.Format(time.DateOnly), shortCommit(r.Commit), r.Scale)
	for n := 1; ; n++ {
		path := filepath.Join(dir, name)
		if n > 1 {
			path += fmt.Sprint("-", n)
		}
		// The table first, so that a JSON file always has one.
		err := create(path+".txt", []byte(table.String()))
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		err = create(path+".json", append(data, '\n'))
		if os.IsExist(err) {
			if err := os.Remove(path + ".txt"); err != nil {
				return "", err
			}
			continue
		}
		return path + ".json", err
	}
}

// create the file at the path, which must not exist.
func create(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func shortCommit(commit string) string { return commit[:min(8, len(commit))] }

// ReadResult that [Result.Write] wrote.
func ReadResult(path string) (Result, error) {
	var r Result
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r, json.RejectUnknownMembers(true)); err != nil {
		return r, fmt.Errorf("%v: %w", path, err)
	}
	return r, nil
}

// WriteTable of the result for a person.
func (r Result) WriteTable(w io.Writer) error {
	var b strings.Builder
	if warning := r.LoadWarning(); warning != "" {
		b.WriteString(warning + "\n\n")
	}
	fmt.Fprintf(&b, "s4ql %v, %v, scale %v, seed %v, %v repetitions\n", shortCommit(r.Commit), r.Started.Format("2006-01-02 15:04 MST"), r.Scale, r.Seed, r.Repetitions)
	fmt.Fprintf(&b, "%v, %v cores, %v %v, %v, SQLite %v, load average %.2f at the start and %.2f at the end\n",
		r.Machine.CPU, r.Machine.Cores, r.Machine.System, r.Machine.Arch, r.Go, r.SQLite, r.LoadAverage, r.LoadAverageEnd)
	for _, wl := range r.Workloads {
		fmt.Fprintf(&b, "\n%v: %v rows, %v operations", wl.Name, wl.Rows, wl.Operations)
		if len(wl.Total.Ratio) > 0 {
			fmt.Fprintf(&b, ", %.1f times SQLite", median(wl.Total.Ratio))
		}
		b.WriteString("\n\n")
		if err := wl.writeTables(&b); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func (r WorkloadResult) writeTables(w io.Writer) error {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	lines := append(slices.Clone(r.Results), r.Total)
	if len(r.Total.Ratio) > 0 {
		_, _ = fmt.Fprintln(t, "time\tx SQLite\ts4ql p50\tp95\tp99\tSQLite p50\tp95\tp99\tstore p50\tp95\tsamples\t")
		for _, o := range lines {
			if o.S4QL == nil {
				continue
			}
			store := &Times{}
			if o.Store != nil {
				store = o.Store
			}
			_, _ = fmt.Fprintf(t, "%v\t%.1f\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t\n", o.Name, median(o.Ratio),
				micros(o.S4QL.P50), micros(o.S4QL.P95), micros(o.S4QL.P99), micros(o.SQLite.P50), micros(o.SQLite.P95), micros(o.SQLite.P99),
				micros(store.P50), micros(store.P95), o.Samples)
		}
		if err := t.Flush(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintln(t, "for each operation\tstatements\trows read\tby key\tby index\tfull scans\tjoin lookups\tspooled B\tcommits\tprepared\tC calls\toperations\t| for each commit\tcommit B\trequests\tstore B\t")
	for _, o := range lines {
		if o.Count == 0 {
			continue
		}
		each := func(n int64) string { return fmt.Sprintf("%.4g", float64(n)/float64(o.Count)) }
		c := o.Counts
		perCommit := func(n int64) string {
			if c.Commits == 0 {
				return "-"
			}
			return fmt.Sprintf("%.4g", float64(n)/float64(c.Commits))
		}
		_, _ = fmt.Fprintf(t, "%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t%v\t|\t%v\t%v\t%v\t\n", o.Name, each(c.Statements), each(c.RowsRead), each(c.KeyReads), each(c.IndexReads),
			each(c.FullScans), each(c.JoinLookups), each(c.SpoolBytes+c.SortBytes), each(c.Commits), each(c.Prepared), each(c.CCalls), o.Count, perCommit(c.CommitBytes), perCommit(c.StoreRequests), perCommit(c.StoreBytes))
	}
	return t.Flush()
}

// micros of a time in nanoseconds, with its unit, or a dash for none.
func micros(ns *float64) string {
	if ns == nil {
		return "-"
	}
	return fmt.Sprintf("%.1fµs", *ns/1000)
}
