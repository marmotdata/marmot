package dropbox

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restrictLegal makes the shared folder Legal, which is in Policies, one with members of its own.
func (f *fake) restrictLegal(inheritance string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := `sharing/list_folders ` + compact(`{"limit":1000}`)
	r := f.routes[key]
	r.body = strings.Replace(r.body, `"access_inheritance":{".tag":"inherit"}`, inheritance, 1)
	f.routes[key] = r
}

func TestAFolderWithItsOwnMembersIsLeftOutUnlessNamed(t *testing.T) {
	for name, tc := range map[string]struct {
		inheritance string
		folders     []any
		want        []string
	}{
		"left out":           {`"access_inheritance":{".tag":"no_inherit"}`, []any{"/Policies"}, []string{mPolicies, mGuide, mNotes, mHandbook, mWelcome}},
		"not known here":     {`"access_inheritance":{".tag":"other"}`, []any{"/Policies"}, []string{mPolicies, mGuide, mNotes, mHandbook, mWelcome}},
		"named":              {`"access_inheritance":{".tag":"no_inherit"}`, []any{"/Policies", "/policies/LEGAL"}, []string{mPolicies, mGuide, mNotes, mHandbook, mWelcome, mLegal, mArchive, mTerms, mContract, mOld}},
		"inherit, not named": {`"folder_id":"id:x"`, []any{"/Policies"}, []string{mPolicies, mGuide, mNotes, mHandbook, mWelcome, mLegal, mArchive, mTerms, mContract, mOld}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.account()
			f.restrictLegal(tc.inheritance)
			f.on(`files/get_metadata {"path":"/policies/LEGAL"}`, 200, f.routes[`files/get_metadata `+compact(`{"path":"/policies/legal"}`)].body)
			result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": tc.folders}))
			require.NoError(t, err)
			var got []string
			for m := range assetsByMRN(result) {
				got = append(got, m)
			}
			assert.ElementsMatch(t, tc.want, got)
			if len(tc.want) == 5 {
				raw, err := json.Marshal(result)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), "Legal")
				assert.Empty(t, f.callsTo("files/export"), "its text is not even read")
			}
		})
	}
}

func TestAFolderNamedInsideOneLeftOutIsRead(t *testing.T) {
	f := newFake(t)
	f.account()
	f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	f.on(`files/get_metadata {"path":"/Policies/Legal/Archive"}`, 200, `{".tag":"folder","name":"Archive","path_lower":"/policies/legal/archive","path_display":"/Policies/Legal/Archive","id":"id:archive00000000000001"}`)
	f.on(`files/list_folder {"path":"/Policies/Legal/Archive"`+listArg, 200, `{"entries":[
		{".tag":"file","name":"old.docx","path_lower":"/policies/legal/archive/old.docx","path_display":"/Policies/Legal/Archive/old.docx","id":"id:old0000000000000000001","rev":"0161","size":1024,"is_downloadable":true}],"cursor":"a","has_more":false}`)
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies/Legal/Archive"}, "include_shared_folders": false}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 2)
	assert.Contains(t, assetsByMRN(result), mOld)
}

// The sharing lists may leave out a folder the account can't open, while its parent's listing still shows it.
func TestAFolderTheAccountMayNotOpenIsLeftOut(t *testing.T) {
	for _, mark := range []string{"no_access", "traverse_only"} {
		f := newFake(t)
		f.account()
		f.mu.Lock()
		for key, r := range f.routes {
			if strings.HasPrefix(key, "files/list_folder") {
				r.body = strings.Replace(r.body, `"parent_shared_folder_id":"84528192421","traverse_only":false,"no_access":false`, `"parent_shared_folder_id":"84528192421","`+mark+`":true`, 1)
				f.routes[key] = r
			}
		}
		f.mu.Unlock()
		result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
		require.NoError(t, err)
		assert.Contains(t, assetsByMRN(result), mLegal)
		assert.NotContains(t, assetsByMRN(result), mArchive)
		assert.NotContains(t, assetsByMRN(result), mOld)
	}
}

func TestAtMaxItemsAnEmptiedFolderIsUnreadButNotWhatIsLeftOut(t *testing.T) {
	f := newFake(t)
	f.account()
	f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	config := tokenConfig(map[string]any{"folders": []any{"/Policies"}, "include_shared_folders": false, "max_items": 1})
	result, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), config)
	require.NoError(t, err)
	require.Len(t, result.NotRead, 2)
	for i, kind := range []string{folderType, fileType} {
		assert.Equal(t, mPolicies, result.NotRead[i].Under)
		assert.Equal(t, kind, result.NotRead[i].Type)
	}
	var named []string
	for m, a := range assetsByMRN(result) {
		if a.AttachOnly {
			named = append(named, m)
			assert.Nil(t, a.Name)
		}
	}
	assert.ElementsMatch(t, []string{mLegal, mArchive, mTerms, mContract, mOld}, named)

	result, err = runDiscover(t, f, config)
	require.NoError(t, err)
	assert.Empty(t, result.NotRead, "a Marmot that does not know unread parts is not told")
	assert.Len(t, result.Assets, 1)
}

func TestAFolderLeftOutPastMaxItemsIsNamed(t *testing.T) {
	f := newFake(t)
	f.account()
	key := `sharing/list_folders/continue {"cursor":"sf2"}`
	f.mu.Lock()
	r := f.routes[key]
	r.body = strings.Replace(r.body, `"folder_id":"id:hb`, `"access_inheritance":{".tag":"no_inherit"},"folder_id":"id:hb`, 1)
	f.routes[key] = r
	f.mu.Unlock()
	result, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(map[string]any{"folders": []any{"/Policies"}, "max_items": 1}))
	require.NoError(t, err)
	require.NotEmpty(t, result.NotRead)
	handbook, ok := assetsByMRN(result)[mHandbook]
	require.True(t, ok)
	assert.True(t, handbook.AttachOnly)
	assert.Nil(t, handbook.Name)
}

func TestASharedFolderNothingIsKnownOfIsLeftOutUnlessNamed(t *testing.T) {
	for _, named := range []bool{false, true} {
		f := newFake(t)
		f.account()
		f.mu.Lock()
		key := `sharing/list_folders ` + compact(`{"limit":1000}`)
		r := f.routes[key]
		r.body = `{"entries":[],"cursor":"sf2"}`
		f.routes[key] = r
		f.mu.Unlock()
		folders := []any{"/Policies"}
		if named {
			folders = append(folders, "/Policies/Legal")
			f.on(`files/list_folder {"path":"/Policies/Legal"`+listArg, 200, `{"entries":[
				{".tag":"file","name":"old.docx","path_lower":"/policies/legal/old.docx","path_display":"/Policies/Legal/old.docx","id":"id:old0000000000000000001","rev":"0161","size":1024,"is_downloadable":true}],"cursor":"a","has_more":false}`)
			f.on(`files/get_metadata {"path":"/Policies/Legal"}`, 200, f.routes[`files/get_metadata `+compact(`{"path":"/policies/legal"}`)].body)
		}
		result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": folders, "include_shared_folders": false}))
		require.NoError(t, err)
		got := assetsByMRN(result)
		assert.Contains(t, got, mGuide)
		assert.Equal(t, named, slices.Contains(slices.Collect(maps.Keys(got)), mLegal))
		assert.Equal(t, named, slices.Contains(slices.Collect(maps.Keys(got)), mOld))
	}
}
