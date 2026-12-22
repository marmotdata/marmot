//go:build !unix

package plugin

import "os"

const (
	unixSockets   = false
	maxSocketPath = 0
)

func lockDir(string) (*os.File, bool, error) { return nil, false, nil }

func ownDir(string) bool { return false }
