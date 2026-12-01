package chromium

import (
	"errors"
	"os"
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestFind_lookupOrder(t *testing.T) {
	noEnv := func(string) string { return "" }
	noLook := func(name string) (string, error) { return "", errors.New("not found: " + name) }
	noStat := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }

	t.Run("should check PATH names in priority order", func(t *testing.T) {
		var tried []string
		look := func(name string) (string, error) {
			tried = append(tried, name)
			if name == "google-chrome-stable" {
				return "/usr/bin/google-chrome-stable", nil
			}
			return "", errors.New("not found")
		}

		got, err := find("linux", noEnv, look, noStat)
		is.NotError(t, err)
		is.Equal(t, "/usr/bin/google-chrome-stable", got)
		is.EqualSlice(t, []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"}, tried)
	})

	t.Run("should check macOS application bundles on darwin after PATH fails", func(t *testing.T) {
		var stated []string
		stat := func(path string) (os.FileInfo, error) {
			stated = append(stated, path)
			if path == "/Applications/Chromium.app/Contents/MacOS/Chromium" {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		got, err := find("darwin", noEnv, noLook, stat)
		is.NotError(t, err)
		is.Equal(t, "/Applications/Chromium.app/Contents/MacOS/Chromium", got)
		is.EqualSlice(t, []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}, stated)
	})

	t.Run("should not check /Applications on non-darwin", func(t *testing.T) {
		called := false
		stat := func(string) (os.FileInfo, error) {
			called = true
			return nil, nil
		}

		_, err := find("linux", noEnv, noLook, stat)
		is.True(t, err != nil)
		is.True(t, strings.Contains(err.Error(), "no Chromium found; set S4QL_CHROMIUM to its path"), err)
		is.True(t, !called)
	})

	t.Run("should return error on darwin when no binary is found", func(t *testing.T) {
		_, err := find("darwin", noEnv, noLook, noStat)
		is.True(t, err != nil)
		is.True(t, strings.Contains(err.Error(), "no Chromium found; set S4QL_CHROMIUM to its path"), err)
	})
}
