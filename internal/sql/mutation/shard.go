package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// parseShard parses a shard written as i/n, the i-th of n, counted from 1.
func parseShard(s string) (i, n int, err error) {
	a, b, ok := strings.Cut(s, "/")
	if ok {
		i, err = strconv.Atoi(a)
	}
	if ok && err == nil {
		n, err = strconv.Atoi(b)
	}
	if !ok || err != nil || n < 1 || i < 1 || i > n {
		return 0, 0, fmt.Errorf("the shard %q is not i/n with 1 <= i <= n", s)
	}
	return i, n, nil
}

// shardOf gives the mutants of ms that the i-th of n shards runs, counted from 1. The shards are
// disjoint and together hold every mutant of ms, and the share of each depends only on the keys of
// ms and on which of them eq lists, not on the order of ms or the machine, so that shards that run
// apart agree on it.
//
// The mutants are dealt out one by one, like cards, in the order of their keys, those that eq lists
// first. A run of mutants in that order goes to the shards in turn, so each shard gets its share,
// within one, of the mutants of every file, and so of every package, and of the listed ones of every
// file. That balances the shards by expected cost without measuring it: a mutant of the engine costs
// many times one of the statement pass, and a listed equivalent mutant survives, so it runs every
// stage of its package. A shard measures the time of each stage on its own machine, and machines
// differ, so a split by measured times would not be the same in every shard.
//
// The shard's mutants come in the order of [drawOf] by seed, so that those that a shard with a budget
// has run when it stops are spread over its whole share, and not only of its first files.
func shardOf(ms []mutant, eq map[string]string, i, n int, seed uint64) []mutant {
	order := slices.Clone(ms)
	slices.SortFunc(order, func(a, b mutant) int {
		_, aEq := eq[a.Key]
		_, bEq := eq[b.Key]
		if aEq != bEq {
			if aEq {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	var share []mutant
	for j, m := range order {
		if j%n == i-1 {
			share = append(share, m)
		}
	}
	sortByDraw(share, seed)
	return share
}

// choice of the mutants of a run among those of its packages.
type choice struct {
	since  string
	skip   *regexp.Regexp
	listed bool
	sample float64
	seed   uint64
	shard  string
}

// selection of a run, for the report: the sample, as a fraction up to 1 or a number of mutants above
// it, the mutants that it was drawn from, and those that were left out before the draw.
type selection struct {
	sample float64
	seed   uint64
	of     int
	// skipped are the mutants that skip matches, and listed the other ones that the list of
	// equivalent mutants explains.
	skip            string
	skipped, listed int
}

// narrow the selection ms to the mutants of the files that the build of the tests compiles, then,
// if c.since is not empty, to those of the declarations that changed since that commit, or since the
// commit of [roundFile] if it is round, then to those that c.skip does not match, and, without
// c.listed, that eq does not list, then to the sample c.sample drawn by c.seed, and then, if c.shard is
// not empty, to the share of that shard.
func narrow(root string, ms []mutant, eq map[string]string, c choice) ([]mutant, selection, error) {
	sel := selection{sample: c.sample, seed: c.seed}
	if !(c.sample > 0 && c.sample <= 1) && !(c.sample > 1 && c.sample <= 1<<30 && c.sample == math.Trunc(c.sample)) {
		return nil, sel, fmt.Errorf("the sample %v is neither a fraction above 0 and at most 1 nor a number of mutants", c.sample)
	}
	ms, err := built(root, ms)
	if err != nil {
		return nil, sel, err
	}
	if c.since != "" {
		rev := c.since
		if rev == "round" {
			if rev, err = readRound(filepath.Join(root, roundFile)); err != nil {
				return nil, sel, err
			}
		}
		if ms, err = changedSince(root, rev, ms); err != nil {
			return nil, sel, err
		}
		fmt.Fprintf(os.Stderr, "%v mutants in the declarations that changed since %v\n", len(ms), rev)
	}
	var kept []mutant
	for _, m := range ms {
		_, isEq := eq[m.Key]
		switch {
		case c.skip != nil && c.skip.MatchString(m.Key):
			sel.skipped++
		case !c.listed && isEq:
			sel.listed++
		default:
			kept = append(kept, m)
		}
	}
	ms = kept
	if c.skip != nil {
		sel.skip = c.skip.String()
	}
	if sel.skipped+sel.listed > 0 {
		fmt.Fprintf(os.Stderr, "%v mutants after %v that match -skip and %v listed ones\n", len(ms), sel.skipped, sel.listed)
	}
	sel.of = len(ms)
	if c.sample != 1 {
		ms = sampleOf(ms, c.sample, c.seed)
		fmt.Fprintf(os.Stderr, "%v mutants in the sample %v\n", len(ms), c.sample)
	}
	if c.shard != "" {
		i, n, err := parseShard(c.shard)
		if err != nil {
			return nil, sel, err
		}
		ms = shardOf(ms, eq, i, n, c.seed)
	}
	return ms, sel, nil
}

// drawOf the mutant with the key by seed, a number from 0 up to 1 that is the same in every shard and
// on every machine.
func drawOf(key string, seed uint64) float64 {
	h := sha256.Sum256(fmt.Appendf(nil, "%v\x00%v", seed, key))
	return float64(binary.BigEndian.Uint64(h[:])>>11) / (1 << 53)
}

// sortByDraw sorts ms by [drawOf].
func sortByDraw(ms []mutant, seed uint64) {
	draws := map[string]float64{}
	for _, m := range ms {
		draws[m.Key] = drawOf(m.Key, seed)
	}
	slices.SortFunc(ms, func(a, b mutant) int {
		return cmp.Or(cmp.Compare(draws[a.Key], draws[b.Key]), strings.Compare(a.Key, b.Key))
	})
}

// sampleOf gives the mutants of ms with the lowest draws by seed: those below sample if it is a
// fraction, or sample of them if it is more than 1. A mutant that is in a sample is in every larger one
// of the same seed.
func sampleOf(ms []mutant, sample float64, seed uint64) []mutant {
	if sample > 1 {
		kept := slices.Clone(ms)
		sortByDraw(kept, seed)
		return kept[:min(len(kept), int(sample))]
	}
	var kept []mutant
	for _, m := range ms {
		if drawOf(m.Key, seed) < sample {
			kept = append(kept, m)
		}
	}
	return kept
}

// pkgsOf the mutants ms, sorted.
func pkgsOf(ms []mutant) []string {
	var pkgs []string
	for _, m := range ms {
		pkgs = append(pkgs, m.Pkg)
	}
	slices.Sort(pkgs)
	return slices.Compact(pkgs)
}
