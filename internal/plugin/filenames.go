package plugin

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// rootedPath is an absolute path where a word may start, which a URL's is not.
var rootedPath = regexp.MustCompile("(^|[\\s\"'`(=])(/[^\\s:;,\"'`()]*[^\\s:;,\"'`().])")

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
		below := regexp.MustCompile(regexp.QuoteMeta(dir) + "(?:[/\\\\][^\\s:;,\"'`()]*[^\\s:;,\"'`().])?")
		text = below.ReplaceAllStringFunc(text, filepath.Base)
	}
	return rootedPath.ReplaceAllStringFunc(text, func(m string) string {
		i := strings.Index(m, "/")
		return m[:i] + filepath.Base(m[i:])
	})
}
