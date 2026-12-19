//go:build !unix

package sandbox

// onReadOnlyFilesystem is never true where Marmot cannot tell; a write there fails when the plugin tries it.
func onReadOnlyFilesystem(string) bool { return false }
