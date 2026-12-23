// Package support is test support: it takes a *testing.T, so its state is a test's.
package support

import "testing"

var cache = map[string]int{}

func Set(t *testing.T, k string) { t.Helper(); cache[k]++ }
