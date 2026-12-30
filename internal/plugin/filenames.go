package plugin

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// inPath is what a path is taken to be made of, and endOfPath what its last character may be. inName and lastOfName are the same without the slash.
const (
	inPath    = "[^\\s:;,\"'`()\\[\\]<>{}|]"
	endOfPath = "[^\\s:;,\"'`()\\[\\]<>{}|.]"

	inName     = "[^/\\s:;,\"'`()\\[\\]<>{}|]"
	lastOfName = "[^/\\s:;,\"'`()\\[\\]<>{}|.]"
)

// rootedPath is an absolute path where a word may start or in the address of a file or a socket, and not the path of any other URL: after a colon, one slash starts a path and two do not.
var rootedPath = regexp.MustCompile("(^/*|[\\s\"'`(=\\[<{|,]/*|:|(?i:\\b(?:file|unix)://[^\\s/]*))(/(?:" + inName + inPath + "*" + endOfPath + "|" + lastOfName + "))")

// FileNames returns text with each absolute path cut down to its last part, for messages people see over the API: where a server keeps its files is for its log. dirs are directories the text may name besides Marmot's own for plugins, which are found even when they hold spaces.
func FileNames(text string, dirs ...string) string {
	dirs = append(slices.Clone(dirs), PluginsDir(), CacheDir())
	for _, dir := range slices.Clone(dirs) {
		if abs, err := filepath.Abs(dir); err == nil && dir != "" {
			dirs = append(dirs, abs)
			if resolved, err := filepath.EvalSymlinks(abs); err == nil {
				dirs = append(dirs, resolved)
			}
		}
	}
	slices.SortFunc(dirs, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, dir := range slices.Compact(dirs) {
		if !filepath.IsAbs(dir) || dir == filepath.Dir(dir) || !strings.Contains(text, dir) {
			continue
		}
		below := regexp.MustCompile(regexp.QuoteMeta(dir) + "(?:[/\\\\]" + inPath + "*" + endOfPath + ")?")
		text = below.ReplaceAllStringFunc(text, filepath.Base)
	}
	return rootedPath.ReplaceAllStringFunc(text, func(m string) string {
		parts := rootedPath.FindStringSubmatch(m)
		before := parts[1]
		if scheme, _, ok := strings.Cut(before, "://"); ok {
			before = scheme + "://"
		} else {
			before = strings.TrimRight(before, "/")
		}
		return before + filepath.Base(parts[2])
	})
}
