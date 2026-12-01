// Package chromium finds and runs headless Chromium with a temporary profile directory and bounded
// output capture.
package chromium

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Find a Chromium binary to run: the path in S4QL_CHROMIUM, or the first of chromium,
// chromium-browser, google-chrome, google-chrome-stable, and chrome on PATH, or Google Chrome or
// Chromium in /Applications on macOS.
func Find() (string, error) {
	return find(runtime.GOOS, os.Getenv, exec.LookPath, os.Stat)
}

// find a Chromium binary using the given GOOS and lookup functions.
func find(goos string, getenv func(string) string, lookPath func(string) (string, error), stat func(string) (os.FileInfo, error)) (string, error) {
	if p := getenv("S4QL_CHROMIUM"); p != "" {
		return p, nil
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome"} {
		if p, err := lookPath(name); err == nil {
			return p, nil
		}
	}
	if goos == "darwin" {
		for _, p := range []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		} {
			if _, err := stat(p); err == nil {
				return p, nil
			}
		}
	}
	return "", errors.New("no Chromium found; set S4QL_CHROMIUM to its path")
}

// Flags for headless Chromium using profile as --user-data-dir, followed by extra and the
// whitespace-separated fields of S4QL_CHROMIUM_FLAGS.
func Flags(profile string, extra ...string) []string {
	flags := []string{
		"--headless", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--disable-background-timer-throttling", "--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
	}
	if profile != "" {
		flags = append(flags, "--user-data-dir="+profile)
	}
	flags = append(flags, extra...)
	return append(flags, strings.Fields(os.Getenv("S4QL_CHROMIUM_FLAGS"))...)
}

// LogBuffer is a thread-safe [io.Writer] that keeps at most the last 64 KiB written to it. Its
// zero value is ready to use.
type LogBuffer struct {
	mu sync.Mutex
	b  []byte
}

var _ io.Writer = (*LogBuffer)(nil)

// Write p to the buffer, discarding older bytes if the total exceeds 64 KiB. It always returns
// len(p) and a nil error.
func (l *LogBuffer) Write(p []byte) (int, error) {
	const limit = 64 << 10
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(p) >= limit {
		l.b = append(l.b[:0], p[len(p)-limit:]...)
		return len(p), nil
	}
	if excess := len(l.b) + len(p) - limit; excess > 0 {
		copy(l.b, l.b[excess:])
		l.b = l.b[:len(l.b)-excess]
	}
	l.b = append(l.b, p...)
	return len(p), nil
}

// String of the buffered bytes.
func (l *LogBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

// Options for [Start].
type Options struct {
	// ProfilePrefix is passed to [os.MkdirTemp] for the temporary user data directory. When empty,
	// "s4ql-chromium-" is used.
	ProfilePrefix string
	// Flags are appended after the base headless flags and before S4QL_CHROMIUM_FLAGS.
	Flags []string
}

// Process is a running headless Chromium instance with a temporary profile directory and bounded
// capture of its standard output and standard error.
type Process struct {
	cancel  context.CancelFunc
	profile string
	log     LogBuffer
	stopped chan struct{}
	waitErr error
	once    sync.Once
}

// Start Chromium at binary on page with a new temporary profile directory and [Flags].
func Start(binary, page string, opts Options) (*Process, error) {
	prefix := opts.ProfilePrefix
	if prefix == "" {
		prefix = "s4ql-chromium-"
	}
	profile, err := os.MkdirTemp("", prefix)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	flags := Flags(profile, opts.Flags...)
	if page != "" {
		flags = append(flags, page)
	}
	cmd := exec.CommandContext(ctx, binary, flags...)
	p := &Process{
		cancel:  cancel,
		profile: profile,
		stopped: make(chan struct{}),
	}
	cmd.Stdout = &p.log
	cmd.Stderr = &p.log
	// The processes that Chromium starts inherit its output, and may outlive it.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		_ = os.RemoveAll(profile)
		return nil, err
	}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.stopped)
	}()
	return p, nil
}

// Stopped returns a channel that is closed when Chromium has exited.
func (p *Process) Stopped() <-chan struct{} {
	return p.stopped
}

// Err returns the error from waiting on Chromium once [Process.Stopped] has closed, or nil while it
// is still running.
func (p *Process) Err() error {
	select {
	case <-p.stopped:
		return p.waitErr
	default:
		return nil
	}
}

// Output returns up to the last 64 KiB written to Chromium's standard output and standard error.
func (p *Process) Output() string {
	return p.log.String()
}

// Stop Chromium, wait until it has exited, and remove its temporary profile directory. Calls after
// the first do nothing.
func (p *Process) Stop() {
	p.once.Do(func() {
		p.cancel()
		<-p.stopped
		_ = os.RemoveAll(p.profile)
	})
}
