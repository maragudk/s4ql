package testshard

import "testing"

// Cleanup calls f when the test ends, as [testing.TB.Cleanup] does, and then lets go of it. The testing package holds
// the cleanups of a parallel subtest until the test around it ends, and with each what its function holds: a closed
// database holds megabytes of statements that it kept, and a test can open thousands.
func Cleanup(tb testing.TB, f func()) {
	tb.Helper()
	tb.Cleanup(func() {
		call := f
		f = nil
		call()
	})
}
