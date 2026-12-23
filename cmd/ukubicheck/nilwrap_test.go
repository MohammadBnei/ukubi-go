package main

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// TestNilWrap: the two orders of the condition are refused; a proven, reassigned or %v-printed error passes.
func TestNilWrap(t *testing.T) {
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nilwrap"), nilWrap(), "./...")
}
