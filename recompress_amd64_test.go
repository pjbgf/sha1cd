//go:build !noasm && gc && amd64

package sha1cd

import shared "github.com/pjbgf/sha1cd/internal"

type collidedFunc func(m1 *[shared.Rounds]uint32, cs *[shared.PreStepState][shared.WordBuffers]uint32,
	h *[shared.WordBuffers]uint32, mask uint32) bool

func hardwareCollided() (collidedFunc, bool) {
	return collidedHW, hasSHANI
}
