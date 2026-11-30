//go:build !noasm && gc && (amd64 || arm64)

package sha1cd

import (
	"math/rand"
	"testing"

	shared "github.com/pjbgf/sha1cd/internal"
	"github.com/pjbgf/sha1cd/ubc"
)

func TestHardwareRecompressionMatchesHasCollided(t *testing.T) {
	t.Parallel()
	collided, ok := hardwareCollided()
	if !ok {
		t.Skip("CPU does not support the SHA-1 instructions")
	}

	rng := rand.New(rand.NewSource(1))
	dvs := ubc.SHA1_dvs()
	for bit := 0; bit < 32; bit++ {
		dv := &dvs[bit]
		for n := 0; n < 200; n++ {
			var p [shared.Chunk]byte
			rng.Read(p[:])
			m1 := messageSchedule(p[:])

			var cs [shared.PreStepState][shared.WordBuffers]uint32
			for i := range cs[1] {
				cs[1][i], cs[2][i] = rng.Uint32(), rng.Uint32()
			}
			at := cs[1]
			for i := 56; i < 58; i++ {
				refStep(&at, i, m1[i])
			}
			if dv.TestT == 65 {
				at = cs[2]
				refStep(&at, 64, m1[64])
			}

			h := partnerOutput(int(dv.TestT), &m1, &dv.Dm, at)
			if !hasCollided(dv.TestT, &m1, &dv.Dm, &at, &h) {
				t.Fatalf("DV %d: hasCollided misses the partner's own output", bit)
			}
			if !collided(&m1, &cs, &h, 1<<bit) {
				t.Fatalf("DV %d: hardware recompression misses the partner's own output", bit)
			}

			h[rng.Intn(5)] ^= 1 << rng.Intn(32)
			if hasCollided(dv.TestT, &m1, &dv.Dm, &at, &h) {
				t.Fatalf("DV %d: hasCollided accepts a perturbed output", bit)
			}
			if collided(&m1, &cs, &h, 1<<bit) {
				t.Fatalf("DV %d: hardware recompression accepts a perturbed output", bit)
			}
		}
	}
}
