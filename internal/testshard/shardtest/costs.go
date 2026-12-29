package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"maragu.dev/s4ql/internal/testshard"
)

// observed are the times of a test in each run and shard that ran it, by package, kind, and name.
type observed map[[3]string][]float64

// module of the packages whose tests run in shards, and of the module of the cross-checks, whose
// packages are below it too.
const module = "maragu.dev/s4ql/"

// writeCosts reads the times of the tests from the logs of the runs of GitHub Actions, and writes
// the mean of each into the file of costs of its package. A number of a kind that no run has stays.
// It takes no subtest that has no row in the file, since [testshard.CheckCosts] decides which need
// one, nor the time of such a test itself, or of another below a second.
func writeCosts(runs []string, w io.Writer) error {
	all := observed{}
	for _, run := range runs {
		if _, err := strconv.Atoi(run); err != nil {
			return fmt.Errorf("%q is not the number of a run", run)
		}
		out, err := gh("--paginate", "repos/{owner}/{repo}/actions/runs/"+run+"/jobs?per_page=100", "--jq", `.jobs[] | select(.conclusion == "success") | .id`)
		if err != nil {
			return err
		}
		for id := range strings.FieldsSeq(out) {
			log, err := gh("--allow-escape-sequences", "repos/{owner}/{repo}/actions/jobs/"+id+"/logs")
			if err != nil {
				return err
			}
			if err := readLog(strings.NewReader(log), all); err != nil {
				return fmt.Errorf("the log of job %v of run %v: %w", id, run, err)
			}
		}
	}
	if len(all) == 0 {
		return errors.New("no log of the runs has the times of a test")
	}
	packages := map[string]bool{}
	for key := range all {
		packages[key[0]] = true
	}
	for pkg := range packages {
		path := filepath.Join(filepath.FromSlash(strings.TrimPrefix(pkg, module)), testshard.CostsPath)
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		costs, err := testshard.ParseCosts(string(text))
		if err != nil {
			return fmt.Errorf("%v: %w", path, err)
		}
		n := all.write(pkg, costs)
		if err := os.WriteFile(path, []byte(costs.String()), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(w, "shardtest: %v: %v numbers of %v rows\n", path, n, len(costs))
	}
	return estimates(w)
}

// estimates prints what the longest go test of each job takes by the files of costs.
func estimates(w io.Writer) error {
	for _, j := range jobs {
		names, err := j.declared(".")
		if err != nil {
			return err
		}
		costs, err := j.costs(".")
		if err != nil {
			return err
		}
		longest, slow, err := j.estimate(names, costs)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(w, "shardtest: %v in %v shards: the longest go test %v, and %v on a slow runner, of %v\n", j.name, j.shards, longest.Round(time.Second), slow.Round(time.Second), j.limit)
	}
	return nil
}

func gh(args ...string) (string, error) {
	cmd := exec.Command("gh", append([]string{"api"}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh api %v: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

var testLine = regexp.MustCompile(`^\s*--- PASS: (\S+) \(([0-9.]+)s\)$`)

// readLog adds the times in the log of a job, from each line that begins with [timesOf] on, to all.
func readLog(r io.Reader, all observed) error {
	lines := bufio.NewReader(r)
	var pkg, kind string
	of := times{}
	flush := func() {
		for name, t := range of {
			all[[3]string{pkg, kind, name}] = append(all[[3]string{pkg, kind, name}], t.seconds())
		}
		of = times{}
	}
	for {
		line, err := lines.ReadString('\n')
		// Each line of a log begins with the time that it was printed at.
		if _, text, ok := strings.Cut(strings.TrimRight(line, "\r\n"), " "); ok {
			if rest, ok := strings.CutPrefix(text, timesOf); ok {
				flush()
				if pkg, kind, ok = strings.Cut(rest, ", "); !ok || !strings.HasPrefix(pkg, module) || !slices.Contains(testshard.Kinds, kind) {
					return fmt.Errorf("the line %q names no package and kind", text)
				}
			} else if m := testLine.FindStringSubmatch(text); m != nil && pkg != "" {
				seconds, err := strconv.ParseFloat(m[2], 64)
				if err != nil {
					return err
				}
				of.add(m[1], seconds)
			}
		}
		if errors.Is(err, io.EOF) {
			flush()
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// write the means of the times of the package into the costs, and give the number of them.
func (o observed) write(pkg string, costs testshard.Costs) int {
	n := 0
	for key, seconds := range o {
		name := key[2]
		sum := 0.0
		for _, s := range seconds {
			sum += s
		}
		if key[0] != pkg {
			continue
		}
		if strings.Contains(name, "/") && costs[name] == nil {
			continue
		}
		if !strings.Contains(name, "/") && (sum < float64(len(seconds)) || costs.Shared(key[1], name)) {
			continue
		}
		if costs[name] == nil {
			costs[name] = map[string]float64{}
		}
		costs[name][key[1]] = sum / float64(len(seconds))
		n++
	}
	return n
}
