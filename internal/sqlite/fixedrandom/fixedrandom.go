// Package fixedrandom gives the bytes of randomblob as a pure function of their number, for tests that
// compare a statement with randomblob exactly: in Go, by [Fill] and a host whose random bytes they
// are, [Host]; and in C, in the fixedrandom.h of the binding, as a function that the oracles of the
// tests register as randomblob in place of SQLite's, which
// [maragu.dev/s4ql/internal/sqlite.Conn.AddTestRandomblob] does for the binding. Both give the same bytes for the same number, so s4ql and SQLite give one
// value for every call. The function mixes the number into every byte, so that blobs of two lengths
// differ, and is no source of randomness.
package fixedrandom

import (
	"encoding/binary"

	"maragu.dev/s4ql/internal/host"
)

// Fill p with the bytes of a blob of len(p) bytes, as s4ql_fixed_bytes of fixedrandom.h gives them:
// byte i is byte i % 8, the least significant first, of the number of the chunk i / 8, which mixes
// the length and the chunk as splitmix64 mixes its state.
func Fill(p []byte) {
	n := uint64(len(p))
	for chunk := uint64(0); chunk*8 < n; chunk++ {
		z := n*0x9E3779B97F4A7C15 + chunk*0xD1B54A32D192ED03
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		z ^= z >> 31
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], z)
		copy(p[chunk*8:], b[:])
	}
}

// Host is a [host.Host] whose random bytes are those of [Fill], and whose other methods are those of
// the host that it holds.
type Host struct {
	host.Host
}

// Random fills p as [Fill] does.
func (Host) Random(p []byte) {
	Fill(p)
}
