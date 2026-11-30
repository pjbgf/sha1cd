//go:build !noasm && gc && amd64 && !arm64
// +build !noasm,gc,amd64,!arm64

package sha1cd

import (
	"math/bits"

	shared "github.com/pjbgf/sha1cd/internal"
	"github.com/pjbgf/sha1cd/internal/cpu"
	"github.com/pjbgf/sha1cd/ubc"
)

// hasSHANI reports whether blockAMD64 can run. It uses legacy SSE encodings
// only, so it does not need AVX and also runs on the Goldmont, Goldmont Plus
// and Tremont Atoms, which implement SHA-NI without AVX.
var hasSHANI = cpu.X86.HasSHA && cpu.X86.HasSSSE3 && cpu.X86.HasSSE41

// blockAMD64 hashes a single chunk of p into the current state in h.
// p must hold at least one whole chunk. Anything beyond the first chunk is
// ignored, as the collision detection the caller runs afterwards inspects m1
// and cs for one chunk only.
// Both m1 and cs are used to store intermediate results which are used by the collision detection logic.
//
//go:noescape
func blockAMD64(h []uint32, p []byte, m1 []uint32, cs [][5]uint32)

func block(dig *digest, p []byte) {
	switch {
	case forceGeneric:
		blockGeneric(dig, p)
	case hasSHANI:
		blockSHANI(dig, p)
	case hasAVX2:
		blockAVX2(dig, p)
	default:
		blockGeneric(dig, p)
	}
}

func blockSHANI(dig *digest, p []byte) {
	m1 := [shared.Rounds]uint32{}
	cs := [shared.PreStepState][shared.WordBuffers]uint32{}

	for len(p) >= shared.Chunk {
		// The assembly code only supports processing a block at a time,
		// so adjust the chunk accordingly.
		chunk := p[:shared.Chunk]

		blockAMD64(dig.h[:], chunk, m1[:], cs[:])
		if mask := ubc.CalculateDvMask(&m1); mask != 0 {
			if collidedSHANI(&m1, &cs, &dig.h, mask) {
				dig.col = true

				blockAMD64(dig.h[:], chunk, m1[:], cs[:])
				blockAMD64(dig.h[:], chunk, m1[:], cs[:])
			}
		}

		p = p[shared.Chunk:]
	}
}

// recompressSHANI reports whether the partner block m1 XOR dm, whose state
// before step from (60 or 64) is at, reaches the chaining value h. It runs
// on the SHA instructions, and answers what hasCollided answers.
//
//go:noescape
func recompressSHANI(m1, dm *[shared.Rounds]uint32, from uint32, at, h *[shared.WordBuffers]uint32) bool

// collidedSHANI reports whether one of the DVs in mask describes an attack
// that the block, compressed by blockAMD64 into h, belongs to.
//
// blockAMD64 stores the states before steps 56 and 64, as the instructions
// run four steps at a time. The partner block shares the state before step
// 58 or 65 with this one, so its state at the nearest four step boundary is a
// step or two away, and the recompression runs on the instructions from there.
//
//go:noinline
func collidedSHANI(m1 *[shared.Rounds]uint32, cs *[shared.PreStepState][shared.WordBuffers]uint32,
	h *[shared.WordBuffers]uint32, mask uint32) bool {
	dvs := ubc.SHA1_dvs()
	var at58 [shared.WordBuffers]uint32
	have58 := false

	for rest := mask; rest != 0; rest &= rest - 1 {
		dv := &dvs[bits.TrailingZeros32(rest)]
		var at [shared.WordBuffers]uint32
		var from uint32

		switch dv.TestT {
		case 58:
			if !have58 {
				at58 = cs[1]
				for i := 56; i < 58; i++ {
					stepMaj(&at58, m1[i])
				}
				have58 = true
			}
			at = at58
			for i := 58; i < 60; i++ {
				stepMaj(&at, m1[i]^dv.Dm[i])
			}
			from = 60
		case 65:
			// Undoing step 64 with the partner's word instead of this
			// block's leaves A to D as they are and moves E by the
			// difference between the two words.
			at = cs[2]
			at[4] += m1[64] - (m1[64] ^ dv.Dm[64])
			from = 64
		default:
			panic("sha1cd: DV with an unsupported testT")
		}

		if recompressSHANI(m1, &dv.Dm, from, &at, h) {
			return true
		}
	}
	return false
}

// stepMaj runs one of steps 40 to 59 on the state s.
func stepMaj(s *[shared.WordBuffers]uint32, w uint32) {
	a, b, c, d, e := s[0], s[1], s[2], s[3], s[4]
	f := ((b | c) & d) | (b & c)
	t := bits.RotateLeft32(a, 5) + f + e + w + shared.K2
	s[0], s[1], s[2], s[3], s[4] = t, a, bits.RotateLeft32(b, 30), c, d
}
