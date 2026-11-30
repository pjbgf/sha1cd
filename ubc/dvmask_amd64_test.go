//go:build !noasm && gc && amd64

package ubc

import (
	"testing"
)

func vectorForms() []form {
	var forms []form
	if useAVX2 {
		forms = append(forms, form{"avx2", calculateDvMaskAVX2})
	}
	return forms
}

func TestVectorFormsMatchUpstream(t *testing.T) {
	t.Parallel()
	forms := vectorForms()
	if len(forms) == 0 {
		t.Skip("CPU does not support AVX2")
	}
	checkForms(t, forms, 300000)
}

func BenchmarkCalculateDvMask(b *testing.B) {
	benchmarkForms(b, append([]form{{"generic", calculateDvMaskGeneric}}, vectorForms()...))
}
