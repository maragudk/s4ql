package testshard

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Replay of a failed sequence or simulation. A dash means the field does not apply or the SQL was not logged.
type Replay struct {
	Date, PR, Source, Test, Profile         string
	Seed                                    uint64
	Workload, Bug, Mode, SQL, State, Reason string
}

func (r Replay) String() string {
	return strings.Join([]string{r.Date, r.PR, r.Source, r.Test, r.Profile, fmt.Sprint(r.Seed), r.Workload, r.Bug, r.Mode, r.SQL, r.State, r.Reason}, "\t") + "\n"
}

// Name of the replay as a subtest.
func (r Replay) Name() string {
	return fmt.Sprintf("%s/%s/%s/%s/%s/%d", r.Test, r.Profile, r.Workload, r.Bug, r.Mode, r.Seed)
}

// Replays reads a file of failed seeds. Two runs that found the same failure need only one entry.
func Replays(text string) ([]Replay, error) {
	var rows []Replay
	seen := map[string]bool{}
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 12 {
			return nil, fmt.Errorf("want 12 columns in %q", line)
		}
		seed, err := strconv.ParseUint(f[5], 10, 64)
		if err != nil {
			return nil, err
		}
		r := Replay{f[0], f[1], f[2], f[3], f[4], seed, f[6], f[7], f[8], f[9], f[10], f[11]}
		if _, err := time.Parse(time.DateOnly, r.Date); err != nil {
			return nil, err
		}
		if n, err := strconv.Atoi(r.PR); err != nil || n < 1 {
			return nil, fmt.Errorf("invalid pull request %q", r.PR)
		}
		if !r.validRun() {
			return nil, fmt.Errorf("invalid replay run %q", line)
		}
		if r.SQL != "-" {
			if b, err := hex.DecodeString(r.Digest()); err != nil || len(b) != 12 {
				return nil, fmt.Errorf("invalid digest %q", r.SQL)
			}
		}
		if r.State != "active" && (r.State != "retired" && r.State != "miss" || r.Bug == "-") || r.Reason == "" || r.Source == "" {
			return nil, fmt.Errorf("invalid replay %q", line)
		}
		if seen[r.Name()] {
			return nil, fmt.Errorf("duplicate replay %s", r.Name())
		}
		seen[r.Name()] = true
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("no replays")
	}
	return rows, nil
}

// A leading ! marks a statement absent when the record was last checked.
// Check it again at every run, since the generator can change either way.
func (r Replay) Digest() string { return strings.TrimPrefix(r.SQL, "!") }

func (r Replay) validRun() bool {
	switch r.Test {
	case "TestDifferential", "TestConn_differential", "TestDifferential_defaults":
		return r.Profile != "-" && r.Workload == "-" && r.Bug == "-" && r.Mode == "-"
	case "TestSimulation", "TestSimulation_plantedBugs":
		if r.Profile == "-" {
			if r.Test == "TestSimulation" {
				return r.Workload != "-" && r.Bug == "-" && r.Mode == "-"
			}
			return r.Workload == "-" && r.Bug != "-" && (r.Mode == "-" || r.Mode == "control" || r.Mode == "clean" || r.Mode == "trace")
		}
		if r.Test == "TestSimulation" {
			return r.Workload != "-" && r.Bug == "-" && (r.Mode == "both" || r.Mode == "trace")
		}
		return r.Workload != "-" && (r.Mode == "both" || r.Mode == "once" || r.Mode == "once-no-crash" && r.Bug != "-")
	default:
		return false
	}
}

var attemptID = regexp.MustCompile(`^((?:[\s;]|--[^\n]*\n|/\*(?:[^*]|\*+[^*/])*\*+/)*[a-zA-Z]+) /\* id [0-9]+ \*/ `)

// Digest of the SQL without the attempt number after the first keyword.
func Digest(sql string) string {
	h := sha256.Sum256([]byte(attemptID.ReplaceAllString(sql, "$1")))
	return hex.EncodeToString(h[:12])
}
