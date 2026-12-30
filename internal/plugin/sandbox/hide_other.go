//go:build !linux

package sandbox

// HideMemory does nothing here: on macOS and Windows a process of the same user, such as a plugin that is not sandboxed, may be able to read this one's starting environment.
func HideMemory() error { return nil }
