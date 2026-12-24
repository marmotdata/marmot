package redash

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	fake := newFakeRedash()
	fake.archiveFails = true
	assert.Empty(t, discoverAgainst(t, fake, nil).NotRead, "nobody asked for the archived ones")

	result := discoverAgainst(t, fake, pluginsdk.RawConfig{"include_archived": true})
	assert.Equal(t, []pluginsdk.NotRead{{Type: "Data Model Object", Reason: "The archived queries could not be listed. The login may lack the right to list them."}}, result.NotRead)
}
