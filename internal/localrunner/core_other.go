//go:build !unix

package localrunner

func noCoreDumps() error { return nil }
