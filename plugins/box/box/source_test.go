package box

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "asset %s sent twice", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, tc := range map[string]struct {
		config pluginsdk.RawConfig
		err    string
	}{
		"client credentials":  {config: ccgConfig(map[string]any{"folders": []any{"100"}})},
		"developer token":     {config: pluginsdk.RawConfig{"token": testDevToken, "folders": []any{"0"}}},
		"missing secret":      {config: pluginsdk.RawConfig{"client_id": testClientID, "enterprise_id": testEnterprise}, err: "client_id"},
		"bad enterprise":      {config: ccgConfig(map[string]any{"enterprise_id": "acme"}), err: "enterprise_id"},
		"bad folder":          {config: ccgConfig(map[string]any{"folders": []any{"../1"}}), err: "folder ID"},
		"bad extension":       {config: ccgConfig(map[string]any{"text_extensions": []any{"p df"}}), err: "file extension"},
		"bad tools folder":    {config: ccgConfig(map[string]any{"tools": map[string]any{"folders": []any{"x"}}}), err: "tools.folders"},
		"classification tool": {config: ccgConfig(map[string]any{"tools": map[string]any{"templates": []any{classificationTemplate}}}), err: "tools.templates"},
		"depth too deep":      {config: ccgConfig(map[string]any{"max_depth": 500}), err: "max_depth"},
		"connection alone":    {config: pluginsdk.RawConfig{"connection": "conn_1"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(tc.config)
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}

func TestDefaults(t *testing.T) {
	c, err := parseConfig(ccgConfig(nil))
	require.NoError(t, err)
	assert.True(t, c.IncludeFiles && c.IncludeTemplates && c.IncludeClassifications && c.IncludeMetadata && c.IncludeGroups && c.IncludeText)
	assert.Equal(t, defaultMaxItems, c.MaxItems)
	assert.Equal(t, defaultMaxDepth, c.MaxDepth)
	assert.Equal(t, defaultTextExtensions, c.TextExtensions)

	c, err = parseConfig(ccgConfig(map[string]any{"include_text": false, "text_extensions": []any{".PDF"}}))
	require.NoError(t, err)
	assert.False(t, c.IncludeText)
	assert.Equal(t, []string{"pdf"}, c.TextExtensions)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	r, err := f.source().Discover(context.Background(), enterpriseConfig(nil))
	require.NoError(t, err)
	assets := byMRN(t, r)

	contract := assets["mrn://asset/metadatatemplate/box/contractinfo"]
	require.NotNil(t, contract.MRN)
	assert.Equal(t, "Contract Info", *contract.Name)
	assert.Equal(t, templateType, contract.Type)
	assert.Equal(t, map[string]any{"template_key": "contractInfo", "template_id": "58063d82-4128-7b43-bba9-92f706befcdf", "scope": "enterprise_1234567", "field_count": 5}, contract.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(contract.Schema["columns"]), &cols))
	require.Len(t, cols, 5)
	assert.Equal(t, map[string]any{"column_name": "status", "display_name": "Status", "data_type": "enum", "ordinal_position": float64(1), "is_nullable": true, "comment": "Where the contract stands", "options": []any{"Draft", "Signed"}}, cols[0])
	assert.Equal(t, map[string]any{"column_name": "internalRef", "data_type": "string", "ordinal_position": float64(5), "is_nullable": true, "hidden": true}, cols[4])

	retention := assets["mrn://asset/metadatatemplate/box/retention"]
	require.NotNil(t, retention.MRN, "the second page of templates is read")
	assert.Equal(t, true, retention.Metadata["hidden"])
	assert.Empty(t, retention.Schema)
	_, ok := assets["mrn://asset/metadatatemplate/box/securityclassification-6vmvochwuwo"]
	assert.False(t, ok, "the classification template is catalogued as labels, not as a template")

	conf := assets["mrn://asset/classification/box/5f3e9a4b-1111-4222-8333-444455556666"]
	require.NotNil(t, conf.MRN)
	assert.Equal(t, "Confidential", *conf.Name)
	assert.Equal(t, "Finance and legal only", *conf.Description)
	assert.Equal(t, map[string]any{"classification_id": "5f3e9a4b-1111-4222-8333-444455556666", "key": "Confidential"}, conf.Metadata)

	finance := assets["mrn://asset/folder/box/100"]
	require.NotNil(t, finance.MRN)
	assert.Equal(t, "Finance team files", *finance.Description)
	assert.Equal(t, map[string]any{
		"folder_id": "100", "path": "/All Files/Finance", "owner": "Ana Lopez", "owners": []string{"Ana Lopez"},
		"classification": "Public", "shared_link_access": "company", "groups": []string{"Finance Team"}, "url": "https://app.box.com/folder/100",
	}, finance.Metadata)
	assert.Equal(t, []string{"box"}, finance.Tags)

	contracts := assets["mrn://asset/folder/box/200"]
	assert.Equal(t, "/All Files/Finance/Contracts", contracts.Metadata["path"])
	assert.Equal(t, []string{"Contract Info"}, contracts.Metadata["metadata_templates"])

	policy := assets["mrn://asset/document/box/300"]
	require.NotNil(t, policy.MRN)
	assert.Equal(t, documentType, policy.Type)
	assert.Equal(t, map[string]any{
		"file_id": "300", "extension": "docx", "path": "/All Files/Finance/policy.docx", "owner": "Ana Lopez", "owners": []string{"Ana Lopez"},
		"shared_link_access": "open", "url": "https://app.box.com/file/300",
	}, policy.Metadata)

	msa := assets["mrn://asset/document/box/400"]
	assert.Equal(t, map[string]any{
		"file_id": "400", "extension": "pdf", "path": "/All Files/Finance/Contracts/acme-msa.pdf", "owner": "Ana Lopez", "owners": []string{"Ana Lopez"},
		"classification": "Confidential", "metadata_templates": []string{"Contract Info"},
		"template_values": map[string]map[string]any{"contractInfo": {"status": "Signed", "amount": float64(1200), "signedOn": "2026-03-01T00:00:00.000Z", "regions": []any{"EMEA"}}},
		"url":             "https://app.box.com/file/400",
	}, msa.Metadata)

	ledger := assets["mrn://asset/document/box/301"]
	assert.Equal(t, "Ben Ode", ledger.Metadata["owner"])
	for _, gone := range []string{"mrn://asset/document/box/302", "mrn://asset/document/box/303", "mrn://asset/folder/box/302"} {
		_, ok := assets[gone]
		assert.False(t, ok, "%s is a web link or in the trash", gone)
	}
	assert.Len(t, r.Assets, 9)

	assert.ElementsMatch(t, []string{
		"mrn://asset/folder/box/100 -CONTAINS-> mrn://asset/folder/box/200",
		"mrn://asset/folder/box/100 -CONTAINS-> mrn://asset/document/box/300",
		"mrn://asset/folder/box/100 -CONTAINS-> mrn://asset/document/box/301",
		"mrn://asset/folder/box/200 -CONTAINS-> mrn://asset/document/box/400",
		"mrn://asset/metadatatemplate/box/contractinfo -DEPENDS_ON-> mrn://asset/document/box/400",
	}, edges(r))

	require.Len(t, r.Documentation, 1, "the csv is not an allowed type and the pdf's text is not ready yet")
	assert.Equal(t, "mrn://asset/document/box/300", r.Documentation[0].MRN)
	assert.Equal(t, "Expense policy\n\nClaims over 500 need approval.", r.Documentation[0].Content)
	assert.False(t, f.saw("GET /2.0/files/301?fields=representations"), "the text of a type not allowed is never asked for")
	assert.Equal(t, "[extracted_text]", f.headers["GET /2.0/files/300?fields=representations"].Get("X-Rep-Hints"))
	assert.Equal(t, 1, f.tokens, "the token is reused")
	assert.Contains(t, f.agents, "marmot-plugin-box")
}

// What Box sends about people and sharing beyond a display name never leaves the plugin: owners' logins, shared link URLs, people who collaborate, comment counts, global properties.
func TestDiscoverLeavesOutPrivateData(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	r, err := f.source().Discover(context.Background(), enterpriseConfig(nil))
	require.NoError(t, err)
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapLink, trapPerson, trapPersonID, "ben@example.com", "comment_count", "Invited Group", "reviewer"} {
		assert.NotContains(t, string(raw), trap)
	}
	assert.False(t, f.saw("GET /2.0/files/300/comments"))
	assert.False(t, f.saw("GET /2.0/files/400/versions"))
	assert.False(t, f.saw("GET /2.0/files/300/content"), "file content is never downloaded")
}

func TestDiscoverDepthAndLimits(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	r, err := f.source().Discover(context.Background(), enterpriseConfig(map[string]any{"max_depth": 1, "include_templates": false, "include_classifications": false}))
	require.NoError(t, err)
	assets := byMRN(t, r)
	_, ok := assets["mrn://asset/folder/box/200"]
	assert.True(t, ok, "a folder directly inside is catalogued")
	_, ok = assets["mrn://asset/document/box/400"]
	assert.False(t, ok, "what lies deeper than max_depth is not")
	assert.False(t, f.saw(itemsPath("200")))
	for _, e := range r.Lineage {
		assert.NotEqual(t, "DEPENDS_ON", e.Type, "no template is catalogued, so no edge points at one")
	}
	// The templates are still read to name applied metadata.
	assert.Equal(t, []string{"Contract Info"}, assets["mrn://asset/folder/box/200"].Metadata["metadata_templates"])

	f2 := newFake(t)
	f2.enterprise()
	r, err = f2.source().Discover(context.Background(), enterpriseConfig(map[string]any{"max_items": 2}))
	require.NoError(t, err)
	n := 0
	for _, a := range r.Assets {
		if a.Type == folderType || a.Type == documentType {
			n++
		}
	}
	assert.Equal(t, 3, n, "the named folder and two items")
	reason := "The run stopped at 2 folders and documents, the pipeline's max_items. Raise it to read the rest."
	assert.Equal(t, []pluginsdk.NotRead{{Type: folderType, Reason: reason}, {Type: documentType, Reason: reason}}, r.NotRead)
}

func TestDiscoverWithoutMetadataGroupsOrFiles(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	r, err := f.source().Discover(context.Background(), enterpriseConfig(map[string]any{"include_metadata": false, "include_groups": false, "include_files": false, "include_templates": false}))
	require.NoError(t, err)
	assert.False(t, f.saw("GET /2.0/metadata_templates/enterprise?"))
	assert.False(t, f.saw("GET /2.0/folders/100/metadata"))
	assert.False(t, f.saw("GET /2.0/folders/100/collaborations"))
	for _, a := range r.Assets {
		assert.NotEqual(t, documentType, a.Type)
	}
	assert.Empty(t, r.Documentation)
}

func TestDiscoverDeveloperToken(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testDevToken, "folders": []any{"100"}})
	require.NoError(t, err)
	assert.Equal(t, 0, f.tokens, "a token is used as it is")
	assert.Equal(t, "Bearer "+testDevToken, f.headers["GET /2.0/folders/100/metadata"].Get("Authorization"))
}

func TestDiscoverConnectionNotExchanged(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_1", "folders": []any{"100"}})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.requests, "the connection is never sent to Box")
}

func TestDiscoverNoClassifications(t *testing.T) {
	f := newFake(t)
	f.on("GET /2.0/metadata_templates/enterprise?limit=1000", 200, `{"entries":[]}`)
	r, err := f.source().Discover(context.Background(), ccgConfig(nil))
	require.NoError(t, err, "an enterprise without classification answers 404 and has no labels")
	assert.Empty(t, r.Assets)
}

// A request Box refuses fails the run, so a partial read never withdraws what the catalog holds.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for name, route := range map[string]string{
		"listing":        itemsPath("200"),
		"metadata":       "GET /2.0/files/400/metadata",
		"collaborations": "GET /2.0/folders/100/collaborations?fields=accessible_by,status",
		"text":           "GET /content/300/extracted_text/",
		"templates":      "GET /2.0/metadata_templates/enterprise?limit=1000&marker=m2",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.enterprise()
			f.on(route, 403, `{"type":"error","status":403,"code":"access_denied_insufficient_permissions","message":"Access denied"}`)
			_, err := f.source().Discover(context.Background(), enterpriseConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestSignInFailureLeavesOutTheSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), ccgConfig(map[string]any{"client_secret": "wrong-secret", "folders": []any{"100"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_client")
	assert.NotContains(t, err.Error(), "wrong-secret")
}

func TestRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	calls := 0
	f.handle = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path == "/2.0/folders/200/metadata" && calls == 0 {
			calls++
			w.Header().Set("Retry-After", "0")
			writeJSON(w, 429, `{"type":"error","status":429,"code":"rate_limit_exceeded"}`)
			return true
		}
		return false
	}
	_, err := f.source().Discover(context.Background(), enterpriseConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
}

func TestContentURLMustBeBox(t *testing.T) {
	c := &client{apiBase: "https://api.box.com"}
	for _, ok := range []string{"https://dl.boxcloud.com/api/2.0/internal_files/1/x", "https://public.boxcloud.com/x"} {
		_, err := c.target(ok)
		assert.NoError(t, err, ok)
	}
	for _, bad := range []string{"https://evil.example.com/x", "http://dl.boxcloud.com/x", "https://dl.boxcloud.com.evil.com/x", "https://user@dl.boxcloud.com/x", "https://dl.boxcloud.com:8443/x"} {
		_, err := c.target(bad)
		assert.Error(t, err, bad)
	}
}

func TestTextIsCapped(t *testing.T) {
	f := newFake(t)
	f.enterprise()
	f.on("GET /content/300/extracted_text/", 200, "raw:"+strings.Repeat("é", maxTextBytes))
	r, err := f.source().Discover(context.Background(), enterpriseConfig(nil))
	require.NoError(t, err)
	require.Len(t, r.Documentation, 1)
	assert.LessOrEqual(t, len(r.Documentation[0].Content), maxTextBytes)
	assert.True(t, strings.HasSuffix(r.Documentation[0].Content, "é"), "cut on a character boundary")
}
