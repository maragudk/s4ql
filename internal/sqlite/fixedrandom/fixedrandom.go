// Package fixedrandom gives the bytes of a blob of randomblob as a pure function of its length, for
// tests that compare a statement with randomblob exactly. The fixedrandom.h of
// [maragu.dev/s4ql/internal/sqlite] gives the same bytes in C, and the two must stay the same. The
// function mixes the length into every byte, so that blobs of two lengths differ, and is no source of
// randomness.
package fixedrandom

import "encoding/binary"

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
