package chromium_test

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/chromium"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("S4QL_CHROMIUM_TEST_HELPER"); mode != "" {
		runHelper(mode)
	}
	os.Exit(m.Run())
}

// runHelper acts as a fake Chromium subprocess controlled by S4QL_CHROMIUM_TEST_HELPER.
func runHelper(mode string) {
	switch mode {
	case "echo-exit":
		for _, arg := range os.Args[1:] {
			fmt.Println("ARG:" + arg)
			if dir, ok := strings.CutPrefix(arg, "--user-data-dir="); ok {
				if _, err := os.Stat(dir); err != nil {
					fmt.Fprintln(os.Stderr, "missing profile dir:", err)
					os.Exit(2)
				}
			}
		}
		fmt.Fprintln(os.Stderr, "ERR:done")
		os.Exit(0)
	case "fail-exit":
		fmt.Fprintln(os.Stderr, "ERR:boom")
		os.Exit(7)
	case "flood":
		chunk := bytes.Repeat([]byte("x"), 1024)
		for range 80 {
			_, _ = os.Stdout.Write(chunk)
		}
		_, _ = os.Stdout.WriteString("TAIL_MARKER\n")
		os.Exit(0)
	case "hang":
		if len(os.Args) < 2 {
			fmt.Fprintln(os.Stderr, "missing listen address arg")
			os.Exit(2)
		}
		conn, err := net.Dial("tcp", os.Args[len(os.Args)-1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "dial:", err)
			os.Exit(2)
		}
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
		os.Exit(0)
	}
	os.Exit(2)
}

func TestFind(t *testing.T) {
	t.Run("should prefer S4QL_CHROMIUM over PATH", func(t *testing.T) {
		dir := t.TempDir()
		pathBin := filepath.Join(dir, "chromium")
		is.NotError(t, os.WriteFile(pathBin, []byte("#!/bin/sh\n"), 0o755))
		t.Setenv("PATH", dir)
		t.Setenv("S4QL_CHROMIUM", "/custom/chromium")

		got, err := chromium.Find()
		is.NotError(t, err)
		is.Equal(t, "/custom/chromium", got)
	})

	t.Run("should find an executable on PATH when S4QL_CHROMIUM is empty", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "google-chrome")
		is.NotError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
		t.Setenv("S4QL_CHROMIUM", "")
		t.Setenv("PATH", dir)

		got, err := chromium.Find()
		is.NotError(t, err)
		is.Equal(t, bin, got)
	})
}

func TestFlags(t *testing.T) {
	t.Run("should include base flags, profile dir, extra flags, and S4QL_CHROMIUM_FLAGS in order", func(t *testing.T) {
		t.Setenv("S4QL_CHROMIUM_FLAGS", "  --no-sandbox\t--disable-gpu  ")
		extra := []string{"--window-size=1600,1200", "--autoplay-policy=no-user-gesture-required"}

		got := chromium.Flags("/tmp/profile", extra...)
		expected := []string{
			"--headless", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
			"--disable-background-timer-throttling", "--disable-renderer-backgrounding",
			"--disable-backgrounding-occluded-windows", "--user-data-dir=/tmp/profile",
			"--window-size=1600,1200", "--autoplay-policy=no-user-gesture-required",
			"--no-sandbox", "--disable-gpu",
		}
		is.EqualSlice(t, expected, got)
	})

	t.Run("should omit --user-data-dir when profile is empty", func(t *testing.T) {
		t.Setenv("S4QL_CHROMIUM_FLAGS", "")

		got := chromium.Flags("")
		for _, f := range got {
			is.True(t, !strings.HasPrefix(f, "--user-data-dir="), f)
		}
	})

	t.Run("should preserve extra flags slice without mutating it", func(t *testing.T) {
		t.Setenv("S4QL_CHROMIUM_FLAGS", "--one --two")
		extra := make([]string, 1, 4)
		extra[0] = "--window-size=800,600"
		origCap := slices.Clone(extra[:4])

		got := chromium.Flags("/p", extra...)
		is.EqualSlice(t, []string{
			"--headless", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
			"--disable-background-timer-throttling", "--disable-renderer-backgrounding",
			"--disable-backgrounding-occluded-windows", "--user-data-dir=/p",
			"--window-size=800,600", "--one", "--two",
		}, got)
		is.EqualSlice(t, origCap, extra[:4])
	})
}

func TestLogBuffer(t *testing.T) {
	t.Run("should preserve small writes and return empty on zero value", func(t *testing.T) {
		var buf chromium.LogBuffer
		is.Equal(t, "", buf.String())

		n, err := buf.Write([]byte("hello "))
		is.NotError(t, err)
		is.Equal(t, 6, n)

		n, err = buf.Write([]byte("world"))
		is.NotError(t, err)
		is.Equal(t, 5, n)

		is.Equal(t, "hello world", buf.String())
	})

	t.Run("should keep only the last 64 KiB across multiple writes", func(t *testing.T) {
		var buf chromium.LogBuffer
		first := bytes.Repeat([]byte("a"), 40<<10)
		second := bytes.Repeat([]byte("b"), 40<<10)

		_, err := buf.Write(first)
		is.NotError(t, err)
		_, err = buf.Write(second)
		is.NotError(t, err)

		got := buf.String()
		is.Equal(t, 64<<10, len(got))
		expected := strings.Repeat("a", (64<<10)-(40<<10)) + strings.Repeat("b", 40<<10)
		is.Equal(t, expected, got)
	})

	t.Run("should keep only the last 64 KiB of a single larger write", func(t *testing.T) {
		var buf chromium.LogBuffer
		_, err := buf.Write([]byte("prefix"))
		is.NotError(t, err)

		large := append(bytes.Repeat([]byte("x"), 70<<10), []byte("TAIL")...)
		n, err := buf.Write(large)
		is.NotError(t, err)
		is.Equal(t, len(large), n)

		got := buf.String()
		is.Equal(t, 64<<10, len(got))
		is.True(t, strings.HasSuffix(got, "TAIL"))
		is.True(t, !strings.Contains(got, "prefix"))
	})

	t.Run("should handle concurrent writes and reads safely", func(t *testing.T) {
		var buf chromium.LogBuffer
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				line := fmt.Sprintf("worker-%d-", i) + strings.Repeat("z", 1024) + "\n"
				for range 20 {
					_, _ = buf.Write([]byte(line))
					_ = buf.String()
				}
			}()
		}
		wg.Wait()
		is.Equal(t, 64<<10, len(buf.String()))
	})
}

func TestStart(t *testing.T) {
	helperExe := func(t *testing.T, mode string) string {
		t.Helper()
		exe, err := os.Executable()
		is.NotError(t, err)
		t.Setenv("S4QL_CHROMIUM_TEST_HELPER", mode)
		return exe
	}

	t.Run("should pass flags, extra flags, S4QL_CHROMIUM_FLAGS, profile dir, and page, capture output, and clean up profile", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		t.Setenv("S4QL_CHROMIUM_FLAGS", "--from-env")
		exe := helperExe(t, "echo-exit")

		proc, err := chromium.Start(exe, "http://127.0.0.1:1234/", chromium.Options{
			ProfilePrefix: "s4ql-test-prof-",
			Flags:         []string{"--extra-flag"},
		})
		is.NotError(t, err)
		<-proc.Stopped()
		is.NotError(t, proc.Err())

		out := proc.Output()
		is.True(t, strings.Contains(out, "ARG:--headless\n"), out)
		is.True(t, strings.Contains(out, "ARG:--extra-flag\n"), out)
		is.True(t, strings.Contains(out, "ARG:--from-env\n"), out)
		is.True(t, strings.Contains(out, "ARG:http://127.0.0.1:1234/\n"), out)
		is.True(t, strings.Contains(out, "ARG:--user-data-dir="+filepath.Join(tmp, "s4ql-test-prof-")), out)
		is.True(t, strings.Contains(out, "ERR:done\n"), out)

		// Profile directory exists until Stop is called, then is removed; Stop is idempotent.
		entries, err := os.ReadDir(tmp)
		is.NotError(t, err)
		is.Equal(t, 1, len(entries))
		is.True(t, strings.HasPrefix(entries[0].Name(), "s4ql-test-prof-"))

		proc.Stop()
		proc.Stop()

		entries, err = os.ReadDir(tmp)
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))
	})

	t.Run("should report wait error and output when subprocess exits non-zero", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())
		t.Setenv("S4QL_CHROMIUM_FLAGS", "")
		exe := helperExe(t, "fail-exit")

		proc, err := chromium.Start(exe, "http://127.0.0.1/", chromium.Options{})
		is.NotError(t, err)
		defer proc.Stop()

		<-proc.Stopped()
		is.True(t, proc.Err() != nil)
		is.True(t, strings.Contains(proc.Output(), "ERR:boom\n"), proc.Output())
	})

	t.Run("should bound captured subprocess output to 64 KiB", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())
		t.Setenv("S4QL_CHROMIUM_FLAGS", "")
		exe := helperExe(t, "flood")

		proc, err := chromium.Start(exe, "http://127.0.0.1/", chromium.Options{})
		is.NotError(t, err)
		defer proc.Stop()

		<-proc.Stopped()
		is.NotError(t, proc.Err())
		out := proc.Output()
		is.Equal(t, 64<<10, len(out))
		is.True(t, strings.HasSuffix(out, "TAIL_MARKER\n"), out)
	})

	t.Run("should stop a running subprocess and remove its default-prefixed profile", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		t.Setenv("S4QL_CHROMIUM_FLAGS", "")
		exe := helperExe(t, "hang")

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		is.NotError(t, err)
		t.Cleanup(func() { _ = ln.Close() })

		proc, err := chromium.Start(exe, ln.Addr().String(), chromium.Options{})
		is.NotError(t, err)
		t.Cleanup(proc.Stop)

		acceptDone := make(chan struct{})
		var acceptWG sync.WaitGroup
		acceptWG.Go(func() {
			select {
			case <-proc.Stopped():
				_ = ln.Close()
			case <-acceptDone:
			}
		})
		conn, err := ln.Accept()
		close(acceptDone)
		acceptWG.Wait()
		is.NotError(t, err, proc.Output())
		t.Cleanup(func() { _ = conn.Close() })

		entries, err := os.ReadDir(tmp)
		is.NotError(t, err)
		is.Equal(t, 1, len(entries))
		is.True(t, strings.HasPrefix(entries[0].Name(), "s4ql-chromium-"))

		// Err returns nil while still running.
		is.NotError(t, proc.Err())

		proc.Stop()
		<-proc.Stopped()
		is.True(t, proc.Err() != nil)
		is.True(t, !strings.Contains(proc.Output(), "deadlock"), proc.Output())

		entries, err = os.ReadDir(tmp)
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))
	})

	t.Run("should remove the profile directory when starting fails", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)

		_, err := chromium.Start(filepath.Join(tmp, "missing-chromium"), "http://127.0.0.1/", chromium.Options{})
		is.True(t, err != nil)

		entries, err := os.ReadDir(tmp)
		is.NotError(t, err)
		is.Equal(t, 0, len(entries))
	})
}
