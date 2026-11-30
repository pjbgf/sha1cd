package ubc

import (
	"math/bits"
	"math/rand"
	"testing"
)

type form struct {
	name string
	fn   func(*[80]uint32) uint32
}

// witness returns a schedule on which every condition of DV d holds, with
// every bit the conditions do not tie drawn from rng.
func witness(rng *rand.Rand, d int) [80]uint32 {
	var w [80]uint32
	for i := range w {
		w[i] = rng.Uint32()
	}

	type edge struct {
		to int
		c  uint32
	}
	adj := map[int][]edge{}
	for _, c := range conds {
		if c.dvs&(1<<d) == 0 {
			continue
		}
		x, y := int(c.i)*32+int(c.a), int(c.j)*32+int(c.b)
		adj[x] = append(adj[x], edge{y, uint32(c.c)})
		adj[y] = append(adj[y], edge{x, uint32(c.c)})
	}

	get := func(n int) uint32 { return w[n/32] >> (n % 32) & 1 }
	set := func(n int, v uint32) { w[n/32] = w[n/32]&^(1<<(n%32)) | v<<(n%32) }
	seen := map[int]bool{}
	for n := 0; n < 80*32; n++ {
		if _, ok := adj[n]; !ok || seen[n] {
			continue
		}
		seen[n] = true
		queue := []int{n}
		for len(queue) > 0 {
			x := queue[0]
			queue = queue[1:]
			for _, e := range adj[x] {
				if !seen[e.to] {
					seen[e.to] = true
					set(e.to, get(x)^e.c)
					queue = append(queue, e.to)
				}
			}
		}
	}
	return w
}

// tiedBits lists the bits the conditions of DV d read.
func tiedBits(d int) []int {
	seen := map[int]bool{}
	var out []int
	for _, c := range conds {
		if c.dvs&(1<<d) == 0 {
			continue
		}
		for _, n := range []int{int(c.i)*32 + int(c.a), int(c.j)*32 + int(c.b)} {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// checkForms compares every form against the port of ubc_check.c, on random
// schedules and next to schedules that keep each DV standing: the witness
// itself and the witness with each bit its conditions read flipped. Random
// schedules hardly ever reach a form's tail, which the witnesses do.
func checkForms(t *testing.T, forms []form, random int) {
	t.Helper()
	rng := rand.New(rand.NewSource(1))
	check := func(w *[80]uint32) uint32 {
		t.Helper()
		want := calculateDvMaskUpstream(w)
		for _, f := range forms {
			if got := f.fn(w); got != want {
				t.Fatalf("%s = %08x, want %08x for %#v", f.name, got, want, *w)
			}
		}
		return want
	}

	var w [80]uint32
	for n := 0; n < random; n++ {
		for i := range w {
			w[i] = rng.Uint32()
		}
		check(&w)
	}

	var seen uint32
	for d := 0; d < 32; d++ {
		tied := tiedBits(d)
		for n := 0; n < 64; n++ {
			w := witness(rng, d)
			got := check(&w)
			if got&(1<<d) == 0 {
				t.Fatalf("the witness for DV %d leaves mask %08x", d, got)
			}
			seen |= got
			for _, b := range tied {
				w[b/32] ^= 1 << (b % 32)
				if check(&w)&(1<<d) != 0 {
					t.Fatalf("flipping W[%d] bit %d keeps DV %d standing", b/32, b%32, d)
				}
				w[b/32] ^= 1 << (b % 32)
			}
		}
	}
	if seen != ^uint32(0) {
		t.Errorf("only DVs %08x were reached", seen)
	}
}

func TestGenericMatchesUpstream(t *testing.T) {
	t.Parallel()
	checkForms(t, []form{{"generic", calculateDvMaskGeneric}, {"CalculateDvMask", CalculateDvMask}}, 200000)
}

func TestTailSpansCoverTables(t *testing.T) {
	t.Parallel()
	tables := []struct {
		name   string
		checks []tailCheck
		spans  *[32]tailSpan
	}{
		{"scalar", tailChecksScalar[:], &tailSpansScalar},
		{"avx2", tailChecksAVX2[:], &tailSpansAVX2},
		{"neon", tailChecksNEON[:], &tailSpansNEON},
	}
	for _, tb := range tables {
		next := 0
		for d, s := range tb.spans {
			if int(s.start) != next {
				t.Errorf("%s: DV %d starts at %d, want %d", tb.name, d, s.start, next)
			}
			next += int(s.n)
		}
		if next != len(tb.checks) {
			t.Errorf("%s: spans cover %d checks, the table holds %d", tb.name, next, len(tb.checks))
		}
	}
}

func TestNilSchedule(t *testing.T) {
	t.Parallel()
	if got := CalculateDvMask(nil); got != 0 {
		t.Errorf("CalculateDvMask(nil) = %08x, want 0", got)
	}
}

func expand(p []byte) [80]uint32 {
	var w [80]uint32
	for i := 0; i < 16; i++ {
		w[i] = uint32(p[4*i])<<24 | uint32(p[4*i+1])<<16 | uint32(p[4*i+2])<<8 | uint32(p[4*i+3])
	}
	for i := 16; i < 80; i++ {
		w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
	}
	return w
}

var benchmarkMask uint32

func benchmarkForms(b *testing.B, forms []form) {
	rng := rand.New(rand.NewSource(1))
	ws := make([][80]uint32, 128)
	for i := range ws {
		var p [64]byte
		rng.Read(p[:])
		ws[i] = expand(p[:])
	}
	forms = append(forms, form{"upstream", calculateDvMaskUpstream})
	for _, f := range forms {
		b.Run(f.name, func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				benchmarkMask |= f.fn(&ws[i&127])
			}
		})
	}
}
