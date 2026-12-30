package sharepoint

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPageThatIsNotPublishedIsLeftOut(t *testing.T) {
	for name, state := range map[string]string{
		"draft": `, "publishingState": {"level": "draft", "versionId": "2.1"}`, "checked out": `, "publishingState": {"level": "checkout"}`,
		"not known here": `, "publishingState": {"level": "scheduled"}`, "not sent": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.tenant()
			f.on("GET /sites/"+testSite+"/pages/microsoft.graph.sitePage", 200, `{"value": [{"id": "`+testPage+`", "name": "Plans.aspx", "title": "Plans for spring"`+state+`}]}`)
			result, err := f.source().Discover(t.Context(), tenantConfig(nil))
			require.NoError(t, err)
			assert.Contains(t, byMRN(result), siteMRN)
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), testPage)
			assert.NotContains(t, string(raw), "Plans for spring")
			assert.Empty(t, result.Documentation)
		})
	}
}

func TestAChannelThatIsNotForTheWholeTeamIsLeftOut(t *testing.T) {
	for name, membership := range map[string]string{
		"private": `, "membershipType": "private"`, "shared": `, "membershipType": "shared"`,
		"not known here": `, "membershipType": "unknownFutureValue"`, "not sent": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.tenant()
			f.on("GET /teams/"+testTeam+"/channels", 200, `{"value": [
				{"id": "`+testChannel+`", "displayName": "General", "membershipType": "standard"},
				{"id": "19:ffeeddccbbaa@thread.tacv2", "displayName": "Acquisition"`+membership+`}]}`)
			result, err := f.source().Discover(t.Context(), tenantConfig(nil))
			require.NoError(t, err)
			assert.Contains(t, byMRN(result), channelMRN)
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "ffeeddccbbaa")
			assert.NotContains(t, string(raw), "Acquisition")
		})
	}
}

func TestAtMaxFilesAnEmptiedFolderIsUnread(t *testing.T) {
	f := newFake(t)
	f.tenant()
	result, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tenantConfig(map[string]any{"max_files": 1}))
	require.NoError(t, err)
	kinds := map[string][]string{}
	for _, n := range result.NotRead {
		kinds[n.Under] = append(kinds[n.Under], n.Type)
	}
	assert.Equal(t, []string{folderType, fileType}, kinds[folderMRN])

	result, err = f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tenantConfig(nil))
	require.NoError(t, err)
	assert.Empty(t, result.NotRead)
}
