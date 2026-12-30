package clickup

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func base() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "zone": "acme", "tags": []string{"clickup"}}
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": testToken, "workspaces": []string{"9001"}, "spaces": []string{"90010"}, "tools": map[string]any{"lists": []string{"4001"}}})
	require.NoError(t, err)
	for name, raw := range map[string]pluginsdk.RawConfig{
		"workspace name": {"token": testToken, "workspaces": []string{"acme"}},
		"space name":     {"token": testToken, "spaces": []string{"data"}},
		"tools list":     {"token": testToken, "tools": map[string]any{"lists": []string{"incidents"}}},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}
	cfg, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeCustomFields, "custom fields default on")
	assert.False(t, cfg.IncludeMembers, "members default off")
	assert.False(t, cfg.EnablePreview, "preview defaults off")
	assert.False(t, cfg.IncludeArchived)
	cfg, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "include_custom_fields": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeCustomFields)
}

func TestCredential(t *testing.T) {
	_, err := (&Config{Connection: "conn"}).credential()
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Config{}).credential()
	assert.Error(t, err)
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, base())
	assets := byMRN(res)

	ws := "mrn://asset/workspace/clickup@acme/9001"
	dp := "mrn://asset/space/clickup@acme/90010"
	fin := "mrn://asset/space/clickup@acme/90011"
	pipelines := "mrn://asset/folder/clickup@acme/300"
	dashboards := "mrn://asset/folder/clickup@acme/301"
	ingestion := "mrn://asset/folder/clickup@acme/302"
	incidents := "mrn://asset/list/clickup@acme/4001"
	execs := "mrn://asset/list/clickup@acme/4002"
	datasets := "mrn://asset/list/clickup@acme/4003"
	nightly := "mrn://asset/list/clickup@acme/4004"
	budgets := "mrn://asset/list/clickup@acme/4005"
	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{ws, dp, fin, pipelines, dashboards, ingestion, incidents, execs, datasets, nightly, budgets}, mrns)

	assert.Equal(t, map[string]any{"workspace_id": "9001", "url": "https://app.clickup.com/9001"}, assets[ws].Metadata)
	assert.Equal(t, "Acme Analytics", *assets[ws].Name)
	assert.Equal(t, []string{"clickup"}, assets[ws].Tags)

	assert.Equal(t, map[string]any{
		"space_id": "90010", "workspace": "Acme Analytics", "workspace_id": "9001", "private": false, "archived": false,
		"multiple_assignees": true, "statuses": []string{"to do", "in progress", "complete"}, "features": []string{"custom_fields", "due_dates"},
	}, assets[dp].Metadata)
	assert.Equal(t, false, assets[fin].Metadata["private"])

	assert.Equal(t, map[string]any{
		"folder_id": "301", "space": "Data Platform", "space_id": "90010", "hidden": true, "archived": false,
		"override_statuses": true, "statuses": []string{"draft", "published"},
	}, assets[dashboards].Metadata)
	assert.Equal(t, "300", assets[ingestion].Metadata["parent_folder_id"])
	assert.Equal(t, []string{"to do", "in progress", "complete"}, assets[pipelines].Metadata["statuses"])

	inc := assets[incidents]
	assert.Equal(t, map[string]any{
		"list_id": "4001", "space": "Data Platform", "space_id": "90010", "folder": "Pipelines", "folder_id": "300",
		"archived": false, "override_statuses": false, "statuses": []string{"to do", "in progress", "complete"},
		"priority": "high", "due_date": "2026-01-01T00:00:00Z", "linked_lists": []string{"4003"},
		"url": "https://app.clickup.com/9001/v/li/4001",
	}, inc.Metadata)
	require.NotNil(t, inc.Description)
	assert.Equal(t, "Every pipeline incident. One task per incident.", *inc.Description)
	assert.Equal(t, []string{"draft", "published"}, assets[execs].Metadata["statuses"], "a list inherits its folder's statuses")
	assert.Equal(t, []string{"queued", "done"}, assets[nightly].Metadata["statuses"], "a list's own statuses win")
	assert.Equal(t, "Every dataset we publish.", *assets[datasets].Description)
	assert.NotContains(t, assets[datasets].Metadata, "folder_id", "a folderless list's placeholder folder is not kept")
	assert.Equal(t, []string{"9999"}, assets[datasets].Metadata["linked_lists"])

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(inc.Schema["columns"]), &cols))
	require.Len(t, cols, 5)
	assert.Equal(t, map[string]any{"column_name": "Severity", "data_type": "drop_down", "is_nullable": true, "field_id": "f-sev", "options": []any{"Low", "High"}}, cols[0])
	assert.Equal(t, map[string]any{"column_name": "Reporter email", "data_type": "email", "is_nullable": true, "field_id": "f-email", "hidden_from_guests": true}, cols[1])
	assert.Equal(t, map[string]any{"column_name": "Datasets", "data_type": "list_relationship", "is_nullable": true, "field_id": "f-rel", "linked_list": "4003"}, cols[4])

	var dcols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(assets[datasets].Schema["columns"]), &dcols))
	opts := dcols[0]["options"].([]any)
	assert.Len(t, opts, maxOptions)
	assert.Equal(t, "Tier 0", opts[0], "options follow their orderindex")
	assert.Equal(t, true, dcols[0]["options_truncated"])

	assert.ElementsMatch(t, []string{
		ws + " -CONTAINS-> " + dp,
		ws + " -CONTAINS-> " + fin,
		dp + " -CONTAINS-> " + pipelines,
		dp + " -CONTAINS-> " + dashboards,
		pipelines + " -CONTAINS-> " + ingestion,
		pipelines + " -CONTAINS-> " + incidents,
		dashboards + " -CONTAINS-> " + execs,
		ingestion + " -CONTAINS-> " + nightly,
		dp + " -CONTAINS-> " + datasets,
		fin + " -CONTAINS-> " + budgets,
		incidents + " -REFERENCES-> " + datasets,
	}, edges(res))

	require.Len(t, res.Documentation, 1)
	assert.Equal(t, incidents, res.Documentation[0].MRN)
	assert.Equal(t, "Every pipeline incident.\nOne task per incident.", res.Documentation[0].Content)

	for _, p := range f.paths() {
		assert.NotContains(t, p, "/task", "discovery must never read tasks")
		assert.NotContains(t, p, "/comment")
	}
}

func TestDiscoverKeepsNoPeopleDataByDefault(t *testing.T) {
	f := newFake(t)
	raw, err := json.Marshal(discover(t, f, base()))
	require.NoError(t, err)
	for _, trap := range []string{"Ada Lovelace", "Grace Hopper", "private.example", "profilePictures", "attachments.example", "E2E-TRAP", "task_count", "inbound_address"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverMembersOptIn(t *testing.T) {
	f := newFake(t)
	cfg := base()
	cfg["include_members"] = true
	res := discover(t, f, cfg)
	assets := byMRN(res)
	assert.Equal(t, []string{"Ada Lovelace", "Grace Hopper"}, assets["mrn://asset/workspace/clickup@acme/9001"].Metadata["members"])
	assert.Equal(t, []string{"Ada Lovelace"}, assets["mrn://asset/space/clickup@acme/90010"].Metadata["members"])
	raw, _ := json.Marshal(res)
	assert.NotContains(t, string(raw), "private.example", "email addresses never reach an asset")
}

func TestDiscoverFilters(t *testing.T) {
	f := newFake(t)
	cfg := base()
	cfg["spaces"] = []string{"90011"}
	cfg["include_custom_fields"] = false
	res := discover(t, f, cfg)
	var names []string
	for _, a := range res.Assets {
		names = append(names, *a.Name)
	}
	assert.ElementsMatch(t, []string{"Acme Analytics", "Finance", "Budgets"}, names)
	for _, p := range f.paths() {
		assert.False(t, strings.HasSuffix(p, "/field"), "custom fields are not read when turned off: %s", p)
	}

	cfg = base()
	cfg["workspaces"] = []string{"9002"}
	_, err := newFake(t).source().Discover(context.Background(), cfg)
	assert.ErrorContains(t, err, "workspace 9002")
}

func TestDiscoverArchived(t *testing.T) {
	f := newFake(t)
	cfg := base()
	cfg["include_archived"] = true
	assets := byMRN(discover(t, f, cfg))
	old, ok := assets["mrn://asset/space/clickup@acme/90019"]
	require.True(t, ok)
	assert.Equal(t, true, old.Metadata["archived"])

	assets = byMRN(discover(t, newFake(t), base()))
	assert.NotContains(t, assets, "mrn://asset/space/clickup@acme/90019")
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	f := newFake(t)
	f.fail["/list/4003/field"] = 403
	_, err := f.source().Discover(context.Background(), base())
	assert.ErrorContains(t, err, "custom fields of ClickUp list 4003")

	f = newFake(t)
	f.fail["/folder/302/list"] = 500
	_, err = f.source().Discover(context.Background(), base())
	assert.ErrorContains(t, err, "folder 302")
}

func TestDiscoverIsStable(t *testing.T) {
	strip := func(res *pluginsdk.DiscoveryResult) string {
		for i := range res.Assets {
			res.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(res)
		return string(raw)
	}
	a := strip(discover(t, newFake(t), base()))
	b := strip(discover(t, newFake(t), base()))
	assert.Equal(t, a, b)
}

func TestNestedFolderWithUncataloguedParentSitsInItsSpace(t *testing.T) {
	f := newFake(t)
	f.folders["90010"] = slices.DeleteFunc(f.folders["90010"], func(m map[string]any) bool { return m["id"] == "300" })
	res := discover(t, f, base())
	assert.Contains(t, edges(res), "mrn://asset/space/clickup@acme/90010 -CONTAINS-> mrn://asset/folder/clickup@acme/302")
}
