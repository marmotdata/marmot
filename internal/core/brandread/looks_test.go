package brandread

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheColourOfTheLogoComesFirst(t *testing.T) {
	of := func(logo string, colors ...string) []string {
		f := &Found{Colors: colors}
		f.Prefer(logo)
		return f.Colors
	}
	assert.Equal(t, []string{"#1746a2", "#68b631"}, of("#1b4aa5", "#68b631", "#1746a2"), "the page's own shade of it")
	assert.Equal(t, []string{"#68b631", "#a6192e"}, of("#a6192e", "#68b631"))
	assert.Equal(t, []string{"#a6192e"}, of("#a6192e"))
	assert.Equal(t, []string{"#68b631"}, of("", "#68b631"))
}
