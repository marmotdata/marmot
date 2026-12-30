package openmetadata

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWebLink(t *testing.T) {
	assert.Equal(t, "https://h/x?project=me#a", webLink("https://h/x?project=me#a"))
	assert.Equal(t, "https://h/x", webLink("https://u:p4ss@h/x?project=me"))
	assert.Empty(t, webLink("https://u:p4 ss@h/x"))
	assert.Empty(t, webLink(""))
}
