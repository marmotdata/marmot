package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWhatReplacesATableGoesRightBeforeIt(t *testing.T) {
	newer := func(ids ...string) *Replaced { return &Replaced{Newer: ids} }
	for name, c := range map[string]struct {
		list, want string
		replaced   map[string]*Replaced
	}{
		"nothing is replaced":  {"abc", "abc", nil},
		"it takes its place":   {"xaby", "xbay", map[string]*Replaced{"a": newer("b")}},
		"it is before already": {"bxa", "bxa", map[string]*Replaced{"a": newer("b")}},
		"it is not listed":     {"ax", "ax", map[string]*Replaced{"a": newer("b")}},
		"a chain":              {"axbc", "cbax", map[string]*Replaced{"a": newer("c", "b"), "b": newer("c")}},
		"a gap in a chain":     {"axc", "cax", map[string]*Replaced{"a": newer("c", "b")}},
		"two by one":           {"abc", "cab", map[string]*Replaced{"a": newer("c"), "b": newer("c")}},
		"each other":           {"ab", "ba", map[string]*Replaced{"a": newer("b"), "b": newer("a")}},
		"nobody has confirmed": {"ab", "ab", map[string]*Replaced{"a": newer()}},
		"the same one twice":   {"aab", "baa", map[string]*Replaced{"a": newer("b")}},
	} {
		t.Run(name, func(t *testing.T) {
			got := ""
			for _, r := range NewFirst([]rune(c.list), func(r rune) string { return string(r) }, c.replaced) {
				got += string(r)
			}
			assert.Equal(t, c.want, got)
		})
	}
	assert.Empty(t, (*Replaced)(nil).Line())
	assert.Empty(t, (*Replaced)(nil).Advice())
}
