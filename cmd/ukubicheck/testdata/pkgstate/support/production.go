package support

import "testing"

var state = map[string]int{} // want `state`

// Benchmarks imports testing and is no test's.
func Benchmarks() bool { state["x"]++; return testing.Testing() } // want `state`

func helper(t *testing.T) { t.Helper() }
