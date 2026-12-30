package salesforce

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIncludeLimitedOpensEveryArticle(t *testing.T) {
	f := newFake(t)
	f.knowledge()
	res, err := f.source().Discover(t.Context(), f.config(pluginsdk.RawConfig{"standard_objects": []any{}, "include_custom_objects": false, "include_knowledge": true, "include_limited": true}))
	require.NoError(t, err)
	require.Len(t, res.Documentation, 2)
	assert.Len(t, res.Statistics, 2)
	for _, a := range res.Assets {
		assert.NotContains(t, a.Metadata, "text_closed_reason")
	}
}

func TestSignInThatMayNotReadThePublicFieldKeepsTheTextsClosed(t *testing.T) {
	assert.Nil(t, (&objectDescribe{}).field(publicField))
	b := newBuilder(&Config{}, nil)
	assert.False(t, b.public["an article the answer says nothing of"])
}
