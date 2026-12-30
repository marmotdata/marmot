package zendesk

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestOnlyWhatIsSaidToBeForEveryoneIsKept(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"user_segment_id":null}`:                        false,
		`{"user_segment_id":null,"user_segment_ids":[]}`:  false,
		`{"user_segment_id":7}`:                           true,
		`{"user_segment_id":null,"user_segment_ids":[7]}`: true,
		`{"title":"An answer without the field"}`:         true,
	} {
		var a article
		require.NoError(t, json.Unmarshal([]byte(raw), &a))
		assert.Equal(t, want, a.restricted(), raw)
	}
	for raw, want := range map[string]bool{
		`{"restriction":null}`:                         false,
		`{"restriction":{"type":"User","id":1}}`:       true,
		`{"restriction":{"type":"Group","ids":[1,2]}}`: true,
		`{"restriction":{"type":"Something new"}}`:     true,
		`{"title":"An answer without the field"}`:      true,
	} {
		var r rule
		require.NoError(t, json.Unmarshal([]byte(raw), &r))
		assert.Equal(t, want, r.restricted(), raw)
	}
}

// Marmot keeps what a section held when a run sends it empty, so the articles left out are named, without their title, when one is empty: any of them may have been in it.
func TestArticlesLeftOutAreTakenBackWhenASectionIsEmpty(t *testing.T) {
	b := newBuilder(&Config{}, account{subdomain: "acme"})
	seven := json.RawMessage("7")
	b.addHelpCenter(helpCenter{
		brand:    brand{ID: 1, Name: "Acme"},
		sections: []section{{ID: 21, Name: "Mixed"}, {ID: 22, Name: "Staff"}},
		articles: []article{
			{ID: 31, SectionID: 21, Title: "For all", UserSegmentID: json.RawMessage("null")},
			{ID: 32, SectionID: 21, Title: "Hidden", Body: "Hidden", UserSegmentID: seven},
			{ID: 33, SectionID: 22, Title: "Hidden", Body: "Hidden", UserSegmentID: seven},
		},
	}, nil)
	plain := len(b.result.Assets)
	takeBack(t.Context(), b.result, b.left, sectionType)
	assert.Len(t, b.result.Assets, plain, "an older Marmot removes what is no longer sent")
	takeBack(pluginsdk.AcceptNotRead(t.Context()), b.result, b.left, sectionType)
	var back []pluginsdk.Asset
	for _, a := range b.result.Assets {
		if a.AttachOnly {
			back = append(back, a)
		}
	}
	require.Len(t, back, 2)
	assert.Equal(t, []string{mrnOf("article", "32"), mrnOf("article", "33")}, []string{*back[0].MRN, *back[1].MRN})
	assert.Nil(t, back[0].Name)
	all, err := json.Marshal(b.result)
	require.NoError(t, err)
	assert.NotContains(t, string(all), "Hidden")
}
