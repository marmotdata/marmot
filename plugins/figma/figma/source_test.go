package figma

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

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	config := pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}, "zone": "prod", "tags": []any{"figma"}}
	for k, v := range extra {
		config[k] = v
	}
	result, err := f.source().Discover(context.Background(), config)
	require.NoError(t, err)
	return result
}

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assets := byMRN(result)

	team := assets["mrn://asset/team/figma@prod/1001"]
	require.NotNil(t, team.Name)
	assert.Equal(t, "Design", *team.Name)
	assert.Equal(t, map[string]any{"team_id": "1001"}, team.Metadata)
	assert.Equal(t, []string{"figma"}, team.Tags)

	assert.Equal(t, map[string]any{"project_id": "2001", "team": "Design"}, assets["mrn://asset/project/figma@prod/2001"].Metadata)

	lib := assets["mrn://asset/file/figma@prod/lib1"]
	assert.Equal(t, "Core library", *lib.Name)
	assert.Equal(t, map[string]any{
		"file_key": "LIB1", "project": "Design system", "team": "Design", "published_library": true,
		"editor_type": "figma", "url": "https://www.figma.com/design/LIB1",
	}, lib.Metadata)
	require.Len(t, lib.ExternalLinks, 1)
	assert.Equal(t, "https://www.figma.com/design/LIB1", lib.ExternalLinks[0].URL)
	assert.Equal(t, false, assets["mrn://asset/file/figma@prod/site2"].Metadata["published_library"])
	assert.Equal(t, "figjam", assets["mrn://asset/file/figma@prod/site2"].Metadata["editor_type"])

	set := assets["mrn://asset/component-set/figma@prod/setbutton"]
	assert.Equal(t, "Component Set", set.Type)
	assert.Equal(t, "Buttons trigger actions. Use primary once per screen.", *set.Description)
	assert.Equal(t, map[string]any{
		"component_key": "setbutton", "file_key": "LIB1", "file": "Core library", "node_id": "1:10",
		"page": "Components", "frame": "Actions", "created_at": "2026-01-01T10:00:00Z", "updated_at": "2026-06-01T10:00:00Z",
		"dev_resources": []string{"https://github.com/acme/web-ui/blob/main/src/Button.tsx", "https://storybook.acme.example/?path=/button"},
	}, set.Metadata)

	primary := assets["mrn://asset/component/figma@prod/cmpprimary"]
	assert.Nil(t, primary.Description)
	assert.Equal(t, "Button", primary.Metadata["component_set"])
	assert.NotContains(t, primary.Metadata, "dev_resources")

	brand := assets["mrn://asset/style/figma@prod/sty-brand"]
	assert.Equal(t, map[string]any{
		"style_key": "sty-brand", "style_type": "FILL", "file_key": "LIB1", "file": "Core library", "node_id": "2:1",
		"created_at": "2026-01-02T10:00:00Z", "updated_at": "2026-05-01T10:00:00Z",
	}, brand.Metadata)

	assert.NotContains(t, assets, "mrn://asset/variable-collection/figma@prod/vc-colours", "variables are off by default")
	assert.Len(t, result.Assets, 10)

	assert.ElementsMatch(t, []string{
		"mrn://asset/team/figma@prod/1001 -CONTAINS-> mrn://asset/project/figma@prod/2001",
		"mrn://asset/team/figma@prod/1001 -CONTAINS-> mrn://asset/project/figma@prod/2002",
		"mrn://asset/project/figma@prod/2001 -CONTAINS-> mrn://asset/file/figma@prod/lib1",
		"mrn://asset/project/figma@prod/2002 -CONTAINS-> mrn://asset/file/figma@prod/site2",
		"mrn://asset/file/figma@prod/lib1 -CONTAINS-> mrn://asset/component-set/figma@prod/setbutton",
		"mrn://asset/component-set/figma@prod/setbutton -CONTAINS-> mrn://asset/component/figma@prod/cmpprimary",
		"mrn://asset/file/figma@prod/lib1 -CONTAINS-> mrn://asset/component/figma@prod/cmpavatar",
		"mrn://asset/file/figma@prod/lib1 -CONTAINS-> mrn://asset/style/figma@prod/sty-brand",
		"mrn://asset/file/figma@prod/lib1 -CONTAINS-> mrn://asset/style/figma@prod/sty-body",
		"mrn://asset/component-set/figma@prod/setbutton -REFERENCES-> mrn://asset/repository/github/acme.web-ui",
		`mrn://asset/component/figma@prod/cmpavatar -REFERENCES-> mrn://asset/repository/gitlab/"gitlab.com".acme.design.avatar`,
	}, edges(result))

	require.Len(t, result.Documentation, 1)
	assert.Equal(t, "mrn://asset/component-set/figma@prod/setbutton", result.Documentation[0].MRN)
	assert.Equal(t, "Buttons trigger actions.\nUse primary once per screen.", result.Documentation[0].Content)

	for _, p := range f.paths() {
		assert.NotContains(t, p, "comments")
		assert.NotContains(t, p, "versions")
		assert.True(t, strings.HasPrefix(p, "GET "), p)
	}
	for _, r := range f.requests {
		assert.Equal(t, testToken, r.Token, "a personal access token goes in X-Figma-Token")
		assert.Empty(t, r.Auth)
	}
}

// TestDiscoverKeepsPeopleOut checks that the user objects Figma attaches to components, styles and files, and comments, reach nothing the plugin sends.
func TestDiscoverKeepsPeopleOut(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"include_variables": true})
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, trap := range []string{trapHandle, trapEmail, trapComment, "img_url", "thumb.example"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverVariables(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"include_variables": true})
	vc := byMRN(result)["mrn://asset/variable-collection/figma@prod/vc-colours"]
	require.NotNil(t, vc.Name)
	assert.Equal(t, "Colours", *vc.Name)
	assert.Equal(t, map[string]any{"collection_key": "vc-colours", "file_key": "LIB1", "file": "Core library"}, vc.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(vc.Schema["columns"]), &cols))
	require.Len(t, cols, 2)
	assert.Equal(t, "radius", cols[0]["column_name"])
	assert.Equal(t, "FLOAT", cols[0]["data_type"])
	assert.Equal(t, "surface", cols[1]["column_name"])
	assert.Contains(t, edges(result), "mrn://asset/file/figma@prod/lib1 -CONTAINS-> mrn://asset/variable-collection/figma@prod/vc-colours")
}

func TestDiscoverFiltersAndToggles(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"projects": []any{"2002"}, "include_components": false, "include_styles": false})
	assert.Len(t, result.Assets, 3)
	assert.Contains(t, byMRN(result), "mrn://asset/file/figma@prod/site2")
	for _, p := range f.paths() {
		assert.NotContains(t, p, "dev_resources")
	}
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/v1/teams/1001/projects", "/v1/projects/2001/files", "/v1/files/LIB1/meta", "/v1/files/LIB1/styles", "/v1/files/LIB1/dev_resources", "/v1/files/LIB1/variables/published"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = http.StatusForbidden
			_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}, "include_variables": true})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, err := json.Marshal(stripSync(discover(t, f, map[string]any{"include_variables": true})))
	require.NoError(t, err)
	b, err := json.Marshal(stripSync(discover(t, f, map[string]any{"include_variables": true})))
	require.NoError(t, err)
	assert.JSONEq(t, string(a), string(b))
}

func stripSync(r *pluginsdk.DiscoveryResult) *pluginsdk.DiscoveryResult {
	for i := range r.Assets {
		r.Assets[i].Sources = nil
	}
	return r
}

func TestConnectedPipelineSendsBearer(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "connection": "conn-1", "teams": []any{"1001"}})
	require.NoError(t, err)
	for _, r := range f.requests {
		assert.Equal(t, "Bearer "+testToken, r.Auth)
		assert.Empty(t, r.Token)
	}
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-1", "teams": []any{"1001"}})
	assert.ErrorIs(t, err, errConnectionNotExchanged)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	ok := pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}, "repository_hosts": map[string]any{"git.acme.example": "GitLab"}, "tools": map[string]any{"files": []any{"LIB1"}}}
	_, err := s.Validate(ok)
	require.NoError(t, err)
	for name, config := range map[string]pluginsdk.RawConfig{
		"no teams":      {"token": testToken},
		"bad team":      {"token": testToken, "teams": []any{"design"}},
		"bad project":   {"token": testToken, "teams": []any{"1001"}, "projects": []any{"x/y"}},
		"bad host kind": {"token": testToken, "teams": []any{"1001"}, "repository_hosts": map[string]any{"git.acme.example": "bitbucket"}},
		"bad tool file": {"token": testToken, "teams": []any{"1001"}, "tools": map[string]any{"files": []any{"../x"}}},
	} {
		_, err := s.Validate(config)
		assert.Error(t, err, name)
	}
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}})
	require.NoError(t, err)
	assert.True(t, config.IncludeComponents)
	assert.True(t, config.IncludeStyles)
	assert.True(t, config.IncludeDevResources)
	assert.False(t, config.IncludeVariables)
	config, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}, "include_dev_resources": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeDevResources)
}
