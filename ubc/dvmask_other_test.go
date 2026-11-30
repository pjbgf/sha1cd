//go:build noasm || !gc || !(amd64 || arm64)

package ubc

import "testing"

func BenchmarkCalculateDvMask(b *testing.B) {
	benchmarkForms(b, []form{{"generic", calculateDvMaskGeneric}})
}
