package dropbox

import (
	"encoding/json"
	"strings"
	"testing"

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
