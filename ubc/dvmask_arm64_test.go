//go:build !noasm && gc && arm64

package ubc

import "testing"

func TestNEONMatchesUpstream(t *testing.T) {
	t.Parallel()
	checkForms(t, []form{{"neon", calculateDvMaskNEON}}, 300000)
}

func BenchmarkCalculateDvMask(b *testing.B) {
	benchmarkForms(b, []form{{"generic", calculateDvMaskGeneric}, {"neon", calculateDvMaskNEON}})
}
