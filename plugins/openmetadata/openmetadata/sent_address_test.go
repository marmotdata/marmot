package openmetadata

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSourceLinkIsSentWithoutSecrets(t *testing.T) {
	c := newCollector(&Config{})
	for in, want := range map[string]string{
		"https://u:p4ss@h/x":     "https://h/x",
		"https://h/x?project=me": "https://h/x?project=me",
	} {
		links := c.linksFor(entityBase{SourceURL: in}, "table")
		assert.Equal(t, want, links[len(links)-1].URL)
	}
	for _, link := range c.linksFor(entityBase{SourceURL: "https://u:p4 ss@h/x"}, "table") {
		assert.NotContains(t, link.URL, "p4")
	}
}
