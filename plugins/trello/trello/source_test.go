package trello

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mrnInc    = "mrn://asset/board/trello/" + bInc
	mrnData   = "mrn://asset/board/trello/" + bData
	mrnCal    = "mrn://asset/board/trello/" + bCal
	mrnOld    = "mrn://asset/board/trello/" + bOld
	mrnDataWS = "mrn://asset/workspace/trello/" + wsData
	mrnMktWS  = "mrn://asset/workspace/trello/" + wsMarket
)

func discover(t *testing.T, f *fake, config map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	r, err := f.source().Discover(context.Background(), f.config(config))
	require.NoError(t, err)
	return r
}

func assetByMRN(t *testing.T, r *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func hasAsset(r *pluginsdk.DiscoveryResult, mrn string) bool {
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return true
		}
	}
	return false
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"api_key": testKey, "token": testToken, "workspaces": []any{wsData, "marketing"}, "tools": map[string]any{"boards": []any{bInc}}})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"api_key": testKey, "token": testToken, "workspaces": []any{"Data Platform"}})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"api_key": testKey, "token": testToken, "tools": map[string]any{"boards": []any{"incidents"}}})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"api_key": testKey})
	assert.Error(t, err, "the token is required")

	config, err := loadConfig(pluginsdk.RawConfig{"api_key": testKey, "token": testToken})
	require.NoError(t, err)
	assert.False(t, config.EnablePreview, "the preview defaults to off")
	assert.False(t, config.IncludeClosed, "closed boards are skipped by default")
	assert.False(t, config.IncludeMembers, "members are left out by default")
}

func TestMetaConfigFields(t *testing.T) {
	spec := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		spec[f.Name] = f
	}
	assert.True(t, spec["token"].Sensitive)
	assert.Contains(t, spec, "api_key")
	assert.Equal(t, "Discovery", spec["include_members"].Group)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"tags": []any{"trello"}})

	assert.Equal(t, []string{
		"GET /members/me/organizations",
		"GET /organizations/" + wsData + "/boards",
		"GET /boards/" + bInc + "/lists", "GET /boards/" + bInc + "/labels", "GET /boards/" + bInc + "/customFields",
		"GET /boards/" + bData + "/lists", "GET /boards/" + bData + "/labels", "GET /boards/" + bData + "/customFields",
		"GET /organizations/" + wsMarket + "/boards",
		"GET /boards/" + bCal + "/lists", "GET /boards/" + bCal + "/labels", "GET /boards/" + bCal + "/customFields",
	}, f.paths())
	first := f.requests[0]
	assert.Equal(t, `OAuth oauth_consumer_key="trello-test-key", oauth_token="trello-test-token"`, first.Auth)
	assert.Equal(t, "marmot-plugin-trello", first.Agent)
	for _, req := range f.requests {
		assert.NotContains(t, req.URL, testToken, "the token never goes in a URL")
		assert.NotContains(t, req.URL, testKey, "the key never goes in a URL")
	}
	assert.Equal(t, "open", f.last("GET", "/organizations/"+wsData+"/boards").Query.Get("filter"))

	// 2 workspaces and 3 open boards; the closed board is skipped.
	require.Len(t, r.Assets, 5)
	assert.False(t, hasAsset(r, mrnOld))

	ws := assetByMRN(t, r, mrnDataWS)
	assert.Equal(t, "Data Platform", *ws.Name)
	assert.Equal(t, "Workspace", ws.Type)
	assert.Nil(t, ws.Description, "only its members may see it")
	assert.Equal(t, map[string]any{"workspace_id": wsData, "workspace_name": "dataplatform", "url": "https://trello.com/w/dataplatform", "text_closed_reason": closedText}, ws.Metadata)
	assert.Equal(t, []string{"trello"}, ws.Tags)
	assert.Nil(t, assetByMRN(t, r, mrnMktWS).Description)

	inc := assetByMRN(t, r, mrnInc)
	assert.Equal(t, "Board", inc.Type)
	assert.Nil(t, inc.Description, "only the workspace may see it")
	assert.Equal(t, "Launch dates", *assetByMRN(t, r, mrnCal).Description, "everybody may see a public board")
	assert.Equal(t, map[string]any{
		"board_id": bInc, "closed": false, "workspace": "Data Platform", "workspace_id": wsData, "permission_level": "org",
		"url":   "https://trello.com/b/AbCd1234/pipeline-incidents",
		"lists": []string{"Triage", "Open", "Resolved"}, "labels": []string{"Bug", "Urgent"},
		"text_closed_reason": closedText,
	}, inc.Metadata)
	assert.Equal(t, []map[string]any{
		{"column_name": "Priority", "data_type": "list", "is_nullable": true, "field_id": cfPrio, "options": []any{"High", "Low"}, "show_on_card_front": true},
		{"column_name": "Severity", "data_type": "number", "is_nullable": true, "field_id": cfSev},
	}, columnsOf(t, inc))

	data := assetByMRN(t, r, mrnData)
	assert.Nil(t, data.Description)
	assert.Equal(t, []map[string]any{
		{"column_name": "Tier", "data_type": "list", "is_nullable": true, "field_id": cfTier, "options": []any{"Gold"}, "show_on_card_front": true},
	}, columnsOf(t, data), "the OpenAPI document's form, with name and options under display, is read too")
	_, hasSchema := assetByMRN(t, r, mrnCal).Schema["columns"]
	assert.False(t, hasSchema, "a board with no custom fields has no columns")

	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: mrnDataWS, Target: mrnInc, Type: "CONTAINS"},
		{Source: mrnDataWS, Target: mrnData, Type: "CONTAINS"},
		{Source: mrnMktWS, Target: mrnCal, Type: "CONTAINS"},
	}, r.Lineage)
	texts := map[string]string{}
	for _, d := range r.Documentation {
		texts[d.MRN] = d.Content
	}
	assert.Equal(t, map[string]string{mrnDataWS: "Pipelines and datasets.", mrnInc: "Every pipeline incident.\nOne card per incident."}, texts, "people still see what is closed to search and models")

	// Idempotent: a second run over the same answers produces the same assets.
	again := discover(t, f, map[string]any{"tags": []any{"trello"}})
	for i := range r.Assets {
		assert.Equal(t, r.Assets[i].Metadata, again.Assets[i].Metadata)
	}
}

// TestDiscoveryReadsNoContent is the privacy check: discovery asks only for structure, so cards, comments and people's email addresses cannot reach the catalog.
func TestDiscoveryReadsNoContent(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"include_members": true})
	for _, p := range f.paths() {
		for _, banned := range []string{"/cards", "/checklists", "/attachments", "/actions", "/comments"} {
			assert.NotContains(t, p, banned)
		}
	}
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{"trap@private.example", "TRAP", "Orders load failed", `"ada"`} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverMembersOptIn(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"include_members": true})
	assert.Equal(t, "fullName", f.last("GET", "/boards/"+bInc+"/members").Query.Get("fields"))
	assert.Equal(t, []string{"Ada Lovelace"}, assetByMRN(t, r, mrnInc).Metadata["members"])
	_, ok := assetByMRN(t, r, mrnData).Metadata["members"]
	assert.False(t, ok)
}

func TestDiscoverWorkspaceFilter(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"workspaces": []any{"marketing"}})
	assert.Equal(t, []string{"GET /organizations/marketing", "GET /organizations/" + wsMarket + "/boards", "GET /boards/" + bCal + "/lists", "GET /boards/" + bCal + "/labels", "GET /boards/" + bCal + "/customFields"}, f.paths())
	require.Len(t, r.Assets, 2)

	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"workspaces": []any{"nowhere"}}))
	assert.ErrorContains(t, err, "workspace nowhere is not one the Trello token can see")
}

func TestDiscoverIncludeClosed(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"include_closed": true})
	assert.Equal(t, "all", f.last("GET", "/organizations/"+wsMarket+"/boards").Query.Get("filter"))
	assert.Equal(t, true, assetByMRN(t, r, mrnOld).Metadata["closed"])
}

func TestDiscoverCapsLabelsAndLists(t *testing.T) {
	f := newFake(t)
	var labels, lists []map[string]any
	for i := range 60 {
		labels = append(labels, map[string]any{"id": "9e00000000000000000001" + string(rune('a'+i/26)) + string(rune('a'+i%26)), "name": "Label " + string(rune('A'+i/26)) + string(rune('A'+i%26))})
	}
	for i := range 205 {
		lists = append(lists, map[string]any{"id": "x", "name": "List", "pos": i, "closed": false})
	}
	f.labels[bCal] = labels
	f.lists[bCal] = lists
	md := assetByMRN(t, discover(t, f, nil), mrnCal).Metadata
	assert.Len(t, md["labels"], maxLabels)
	assert.Equal(t, true, md["labels_truncated"])
	assert.Len(t, md["lists"], maxLists)
	assert.Equal(t, true, md["lists_truncated"])
}

func TestDiscoverFailsOnAnyRead(t *testing.T) {
	f := newFake(t)
	f.fail["/boards/"+bData+"/customFields"] = 403
	_, err := f.source().Discover(context.Background(), f.config(nil))
	assert.ErrorContains(t, err, "unauthorized permission requested")
	assert.Equal(t, 403, statusOf(err))

	f = newFake(t)
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"api_key": testKey, "token": "wrong-token"})
	assert.Equal(t, 401, statusOf(err))
	assert.ErrorContains(t, err, "invalid token")
	assert.NotContains(t, err.Error(), "wrong-token", "the token never appears in an error")
}
