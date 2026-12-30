package plugin

import (
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
)

// withheld are the variables KeepFromPlugins named.
var withheld atomic.Pointer[[]string]

// KeepFromPlugins names environment variables that no process started from here on is handed, besides the MARMOT_ ones, because they hold secrets of the server's own such as a model's API key. It replaces the names given before.
func KeepFromPlugins(names []string) {
	names = slices.Clone(names)
	withheld.Store(&names)
}

// EnvForPlugins drops from env the MARMOT_ variables, which configure the server with things such as its encryption key and database password, and those named with KeepFromPlugins. Nothing the server starts has any business reading either. This only keeps them from being handed over: what stops a plugin looking for them in the server itself is sandbox.HideMemory, on Linux.
func EnvForPlugins(env []string) []string {
	var names []string
	if p := withheld.Load(); p != nil {
		names = *p
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "MARMOT_") || slices.ContainsFunc(names, func(n string) bool { return sameEnvName(runtime.GOOS, n, name) }) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// sameEnvName compares two variables' names as the operating system does: Windows ignores case.
func sameEnvName(goos, a, b string) bool {
	if goos == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
