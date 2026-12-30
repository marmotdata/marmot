package metabase

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	fake := newFakeMetabase()
	fake.archiveFails = true
	result := discover(t, fake, pluginsdk.RawConfig{"include_archived": true})
	kinds := map[string]bool{}
	for _, n := range result.NotRead {
		kinds[n.Type] = true
	}
	assert.Equal(t, map[string]bool{"Chart": true, "Data Model Object": true, "Dashboard": true}, kinds)
}
