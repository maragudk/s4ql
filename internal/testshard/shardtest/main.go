// Command shardtest runs the long tests of CI in shards that take about as long as each other, and
// writes down what each test took.
//
//	go run ./internal/testshard/shardtest run <job> [i/n]
//	go run ./internal/testshard/shardtest costs <run>...
//
// Run it at the top of the repository. The first runs the i-th of the n shards of a job of [jobs], or
// all of its tests without a shard. It prints what go test prints without -v, and then the time of
// each long test, and of each subtest that the shards share out. The second reads these times from
// the logs of runs of GitHub Actions, by their numbers, with gh, and writes them into the files of
// costs from which the shards are made: see [testshard.Costs].
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	if err := start(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "shardtest:", err)
		os.Exit(1)
	}
}

func start(args []string, w io.Writer) error {
	switch {
	case len(args) == 2 && args[0] == "run":
		return runJob(args[1], "", w)
	case len(args) == 3 && args[0] == "run":
		return runJob(args[1], args[2], w)
	case len(args) >= 2 && args[0] == "costs":
		return writeCosts(args[1:], w)
	}
	return fmt.Errorf("give run <job> [i/n], or costs <run>..., not %q", args)
}
