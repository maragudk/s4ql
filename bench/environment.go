package bench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// SQLiteVersion that the run compares with.
func SQLiteVersion() string {
	version, _, _ := sqlite3.Version()
	return version
}

// output of a command, without the space around it.
func output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
		return "", fmt.Errorf("%v %v: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ErrDirty is the error of [Commit] for a working tree with changes.
var ErrDirty = errors.New("the working tree has changes, so no commit names what would be measured")

// Commit that the working tree of the current directory is at. It fails with [ErrDirty] if the tree
// has changes that are not committed, or files that git does not know, but for results of this suite.
func Commit(ctx context.Context) (string, error) {
	root, err := output(ctx, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	status, err := output(ctx, "git", "-C", root, "status", "--porcelain", "--untracked-files=all", "--", ".", ":(exclude,top)bench/results")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", fmt.Errorf("%w:\n%v", ErrDirty, status)
	}
	commit, err := output(ctx, "git", "-C", root, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	info, _ := debug.ReadBuildInfo()
	return commit, builtAt(commit, info)
}

// builtAt fails if the program with the build info was built from another commit, where it says.
func builtAt(commit string, info *debug.BuildInfo) error {
	if info == nil {
		return nil
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && s.Value != commit {
			return fmt.Errorf("this program was built from %v, and the working tree is at %v", s.Value, commit)
		}
	}
	return nil
}

// ThisMachine describes the machine.
func ThisMachine(ctx context.Context) (Machine, error) {
	m := Machine{Cores: runtime.NumCPU(), Arch: runtime.GOARCH}
	var err error
	if m.System, err = output(ctx, "uname", "-sr"); err != nil {
		return m, err
	}
	if runtime.GOOS == "darwin" {
		m.CPU, err = output(ctx, "sysctl", "-n", "machdep.cpu.brand_string")
		return m, err
	}
	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return m, err
	}
	m.CPU = "unknown"
	for line := range strings.Lines(string(info)) {
		if name, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
			m.CPU = strings.TrimSpace(value)
			break
		}
	}
	return m, nil
}

// LoadAverage of the last minute.
func LoadAverage(ctx context.Context) (float64, error) {
	var text string
	if runtime.GOOS == "darwin" {
		out, err := output(ctx, "sysctl", "-n", "vm.loadavg")
		if err != nil {
			return 0, err
		}
		text = strings.Trim(out, "{} ")
	} else {
		data, err := os.ReadFile("/proc/loadavg")
		if err != nil {
			return 0, err
		}
		text = string(data)
	}
	first, _, _ := strings.Cut(text, " ")
	load, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return 0, fmt.Errorf("the load average %q: %w", text, err)
	}
	return load, nil
}
