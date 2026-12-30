//go:build !windows && !linux

package localrunner

func mountRoot(path string) bool { return onOtherDevice(path) }
