package dropbox

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// marked returns the assets whose texts the run says everybody around them may read, and checks that every other text it sends says why it isn't one.
func marked(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	marks, texts := []string{}, []string{}
	for _, s := range result.Statistics {
		if s.MetricName == "marmot.text.open" {
			assert.InDelta(t, 1, s.Value, 0)
			marks = append(marks, s.AssetMRN)
		}
	}
	closed := map[string]bool{}
	for _, a := range result.Assets {
		closed[*a.MRN] = a.Metadata["text_closed_reason"] != nil
	}
	for _, d := range result.Documentation {
		if !closed[d.MRN] {
			texts = append(texts, d.MRN)
		}
	}
	require.ElementsMatch(t, texts, marks, "a text is marked, or its asset says why not")
	return marks
}

// members sets who the shared folder with an ID is shared with, or what Dropbox answers instead.
func (f *fake) members(id string, status int, body string) {
	f.on(`sharing/list_folder_members {"shared_folder_id":"`+id+`","limit":1000}`, status, body)
}

const (
	legalID    = "84528192421"
	handbookID = "84528192500"
	everybody  = `{"users":[],"groups":[{"access_type":{".tag":"viewer"},"group":{"group_name":"Everyone at Acme","group_management_type":{".tag":"system_managed"},"group_type":{".tag":"team"},"same_team":true}}],"invitees":[]}`
)

func markedIn(t *testing.T, f *fake, config map[string]any) []string {
	t.Helper()
	result, err := runDiscover(t, f, tokenConfig(config))
	require.NoError(t, err)
	assert.Len(t, result.Documentation, 4, "the texts are sent either way")
	return marked(t, result)
}

// Whoever names a folder only narrows what is read, and may be one of three people it is shared with.
func TestNamingAFolderOpensNoText(t *testing.T) {
	f := newFake(t)
	f.account()
	assert.Empty(t, markedIn(t, f, map[string]any{"folders": []any{"/Policies", "/handbook/"}}))
}

func TestATextInAFolderSharedWithTheWholeTeamIsMarked(t *testing.T) {
	config := map[string]any{"folders": []any{"/Policies"}}
	f := newFake(t)
	f.account()
	f.members(handbookID, 200, everybody)
	assert.Equal(t, []string{mWelcome}, markedIn(t, f, config))
	f.members(legalID, 200, everybody)
	assert.ElementsMatch(t, []string{mWelcome, mTerms}, markedIn(t, f, config), "/Policies itself is not shared")

	for name, group := range map[string]string{
		"a group somebody named so": strings.Replace(everybody, "system_managed", "user_managed", 1),
		"another team's":            strings.Replace(everybody, `"same_team":true`, `"same_team":false`, 1),
		"only passed through":       strings.Replace(everybody, "viewer", "traverse", 1),
		"not known here":            strings.Replace(everybody, "viewer", "other", 1),
		"nobody":                    `{"users":[],"groups":[]}`,
	} {
		f = newFake(t)
		f.account()
		f.members(handbookID, 200, group)
		assert.Empty(t, markedIn(t, f, config), name)
	}
}

func TestARefusalToSayWhoAFolderIsSharedWithClosesItsTexts(t *testing.T) {
	config := map[string]any{"folders": []any{"/Policies"}}
	f := newFake(t)
	f.account()
	f.members(legalID, 200, everybody)
	f.members(handbookID, 409, `{"error_summary":"access_error/no_permission/..","error":{".tag":"access_error"}}`)
	assert.Equal(t, []string{mTerms}, markedIn(t, f, config))
	f.members(handbookID, 500, `{}`)
	_, err := runDiscover(t, f, tokenConfig(config))
	require.Error(t, err, "an outage says nothing about who may see the folder")
}

// A folder has the members of the one it is in, unless Dropbox says that it has its own.
func TestAFolderInOneSharedWithTheWholeTeamIsOpenOnlyWhenItHasItsMembers(t *testing.T) {
	file := &entry{SharingInfo: &sharingInfo{ParentSharedFolderID: "2"}}
	f := newFake(t)
	f.members("1", 200, everybody)
	f.members("2", 200, `{"users":[],"groups":[]}`)
	open := func(inner *sharedFolder) bool {
		config, err := parseConfig(tokenConfig(nil))
		require.NoError(t, err)
		c, err := newClient(t.Context(), config, f.source(), "test")
		require.NoError(t, err)
		d := newDiscovery(config, c)
		d.shared["1"] = &sharedFolder{SharedFolderID: "1"}
		if inner != nil {
			d.shared["2"] = inner
		}
		got, err := d.open(t.Context(), file)
		require.NoError(t, err)
		return got
	}
	assert.True(t, open(&sharedFolder{ParentSharedFolderID: "1"}))
	assert.False(t, open(&sharedFolder{ParentSharedFolderID: "1", AccessInheritance: &tagged{"no_inherit"}}))
	assert.False(t, open(&sharedFolder{ParentSharedFolderID: "1", AccessInheritance: &tagged{"other"}}))
	assert.False(t, open(nil), "nothing is known of the folder")
}

func TestIncludeLimitedOpensEveryTextAndCataloguesNothingMore(t *testing.T) {
	f := newFake(t)
	f.account()
	config := map[string]any{"folders": []any{"/Policies"}, "include_limited": true}
	assert.ElementsMatch(t, []string{mGuide, mNotes, mTerms, mWelcome}, markedIn(t, f, config))
	f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	result, err := runDiscover(t, f, tokenConfig(config))
	require.NoError(t, err)
	assert.NotContains(t, marked(t, result), mTerms, "a folder with members of its own stays out")
}
