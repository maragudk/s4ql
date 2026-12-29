package main

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// event of go test -json: see go doc test2json.
type event struct {
	Action, Test, Output, ImportPath string
	Elapsed                          float64
}

// reported is what a go test said.
type reported struct {
	times times
	// elapsed is the time of each test that passed, by its name, as go test gives it.
	elapsed map[string]float64
	// passed reports whether the package passed, none whether it ran no test, and seconds is the time
	// of the package.
	passed, none bool
	seconds      float64
}

// report reads the events of go test -json from r, and prints to w what go test prints without -v:
// what a test that failed printed, and what is of no test, such as a panic or a build that failed.
// What a test printed that had not ended when the run did is printed too. A line that is no event is
// printed as it is.
func report(r io.Reader, w io.Writer) (reported, error) {
	result := reported{times: times{}, elapsed: map[string]float64{}}
	// shuffle is the line with the seed of the order of the tests, which replays a failure that depends on it.
	shuffle := ""
	// open are the tests that have not ended, in the order of their first line, and printed what they printed.
	var open []string
	printed := map[string]*strings.Builder{}
	end := func(name string, show bool) {
		if b := printed[name]; b != nil && show {
			_, _ = fmt.Fprint(w, b.String())
		}
		delete(printed, name)
		open = slices.DeleteFunc(open, func(o string) bool { return o == name })
	}
	lines := bufio.NewReader(r)
	for {
		line, err := lines.ReadString('\n')
		if line != "" {
			var e event
			switch {
			case json.Unmarshal([]byte(line), &e) != nil || e.Action == "":
				_, _ = fmt.Fprint(w, line)
			case e.Action == "build-output", e.Action == "output" && e.Test == "":
				if strings.Contains(e.Output, "[no tests to run]") {
					result.none = true
				}
				if strings.HasPrefix(e.Output, "-test.shuffle ") {
					shuffle = e.Output
				} else if e.Output != "PASS\n" || e.Action == "build-output" {
					_, _ = fmt.Fprint(w, e.Output)
				}
			case e.Action == "output":
				if strings.HasPrefix(e.Output, "=== ") {
					break
				}
				if printed[e.Test] == nil {
					printed[e.Test] = &strings.Builder{}
					open = append(open, e.Test)
				}
				printed[e.Test].WriteString(e.Output)
			case e.Test == "" && (e.Action == "pass" || e.Action == "fail"):
				result.passed, result.seconds = e.Action == "pass", e.Elapsed
			case e.Action == "pass", e.Action == "skip":
				end(e.Test, false)
				result.times.add(e.Test, e.Elapsed)
				// Two packages of a directory may have a test of the name.
				result.elapsed[e.Test] += e.Elapsed
			case e.Action == "fail":
				end(e.Test, true)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return result, err
		}
	}
	for _, name := range slices.Clone(open) {
		end(name, true)
	}
	if !result.passed {
		_, _ = fmt.Fprint(w, shuffle)
	}
	return result, nil
}
