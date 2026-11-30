package sha1cd

import (
	"math/bits"
	"math/rand"
	"testing"

	shared "github.com/pjbgf/sha1cd/internal"
	"github.com/pjbgf/sha1cd/ubc"
)

func roundF(t int, b, c, d uint32) (uint32, uint32) {
	switch {
	case t < 20:
		return b&c | ^b&d, shared.K0
	case t < 40:
		return b ^ c ^ d, shared.K1
	case t < 60:
		return (b|c)&d | b&c, shared.K2
	}
	return b ^ c ^ d, shared.K3
}

func refStep(s *[5]uint32, t int, w uint32) {
	f, k := roundF(t, s[1], s[2], s[3])
	a := bits.RotateLeft32(s[0], 5) + f + s[4] + k + w
	s[0], s[1], s[2], s[3], s[4] = a, s[0], bits.RotateLeft32(s[1], 30), s[2], s[3]
}

func refUnstep(s *[5]uint32, t int, w uint32) {
	a, b, c, d := s[1], bits.RotateLeft32(s[2], 2), s[3], s[4]
	f, k := roundF(t, b, c, d)
	e := s[0] - (bits.RotateLeft32(a, 5) + f + k + w)
	s[0], s[1], s[2], s[3], s[4] = a, b, c, d, e
}

// partnerOutput is the chaining value the partner block m1 XOR dm ends on,
// when its state before step testT is at, worked out step by step.
func partnerOutput(testT int, m1, dm *[shared.Rounds]uint32, at [5]uint32) [5]uint32 {
	ihv := at
	for t := testT - 1; t >= 0; t-- {
		refUnstep(&ihv, t, m1[t]^dm[t])
	}
	s := at
	for t := testT; t < shared.Rounds; t++ {
		refStep(&s, t, m1[t]^dm[t])
	}
	for i := range ihv {
		ihv[i] += s[i]
	}
	return ihv
}

// TestHasCollidedFindsPartnerForEveryDV builds, for every DV, a state and
// chaining value that the partner block really reaches, and checks that
// hasCollided accepts it and rejects any other chaining value.
func TestHasCollidedFindsPartnerForEveryDV(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(1))
	for bit, dv := range ubc.SHA1_dvs()[:32] {
		for n := 0; n < 100; n++ {
			var m1 [shared.Rounds]uint32
			for i := range m1 {
				m1[i] = rng.Uint32()
			}
			var at [shared.WordBuffers]uint32
			for i := range at {
				at[i] = rng.Uint32()
			}

			h := partnerOutput(int(dv.TestT), &m1, &dv.Dm, at)
			if !hasCollided(dv.TestT, &m1, &dv.Dm, &at, &h) {
				t.Fatalf("DV %d (testT %d): the partner's own output is not found", bit, dv.TestT)
			}
			h[rng.Intn(5)] ^= 1 << rng.Intn(32)
			if hasCollided(dv.TestT, &m1, &dv.Dm, &at, &h) {
				t.Fatalf("DV %d (testT %d): a perturbed output is accepted", bit, dv.TestT)
			}
		}
	}
}

func TestDVTableIsOrderedByMaskBit(t *testing.T) {
	t.Parallel()
	for i, dv := range ubc.SHA1_dvs()[:32] {
		if dv.MaskI != 0 || int(dv.MaskB) != i {
			t.Errorf("DV %d has mask bit %d.%d, want 0.%d", i, dv.MaskI, dv.MaskB, i)
		}
	}
}
