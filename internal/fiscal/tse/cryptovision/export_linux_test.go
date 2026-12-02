//go:build tsecryptovision && linux && !android

package cryptovision

import (
	"io"
	"strings"
)

// NewMountinfoSource lets the external test package drive the Linux source
// with an injected mountinfo text and an injected by-uuid directory.
func NewMountinfoSource(mountinfo, uuidDir string) VolumeSource {
	return mountinfoSource{
		open:    func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(mountinfo)), nil },
		uuidDir: uuidDir,
	}
}
