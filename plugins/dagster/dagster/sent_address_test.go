package dagster

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMetadataEntriesAreSentWithoutSecrets(t *testing.T) {
	for _, entry := range []MetadataEntry{
		{Typename: "UrlMetadataEntry", Label: "a", URL: "https://u:p4ss@h.example.com:8443/x?t=p4ss"},
		{Typename: "TextMetadataEntry", Label: "a", Text: "https://u:p4ss@h.example.com:8443/x?t=p4ss"},
		{Typename: "PathMetadataEntry", Label: "a", Path: "https://u:p4ss@h.example.com:8443/x?t=p4ss"},
	} {
		_, value, ok := flattenMetadataEntry(entry)
		assert.True(t, ok)
		assert.Equal(t, "https://h.example.com:8443/x", value, entry.Typename)
	}
	_, _, ok := flattenMetadataEntry(MetadataEntry{Typename: "UrlMetadataEntry", Label: "a", URL: "http://u:p4 ss@h"})
	assert.False(t, ok)
}
