//go:build unix

package sandbox

import (
	"errors"

	"golang.org/x/sys/unix"
)

// onReadOnlyFilesystem reports whether path sits on a filesystem mounted read-only, such as a Kubernetes volume mounted with readOnly, where no write can succeed whatever the plugin is allowed.
func onReadOnlyFilesystem(path string) bool {
	return errors.Is(unix.Access(path, unix.W_OK), unix.EROFS)
}
