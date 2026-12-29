//go:build !linux || !cgo || !(amd64 || arm64)

package main

import (
	"errors"
	"runtime"
)

// framesOfC fails: Go's CPU profiler asks for the frames of C on Linux only, so each call of C is one
// lump here.
func framesOfC() error {
	return errors.New("the CPU profile has no frames of C on " + runtime.GOOS + "/" + runtime.GOARCH)
}

func countFiles(bool) {}

func fileCalls() fileCounts { return fileCounts{} }
