package googleworkspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(t, id string) string {
	return "mrn://asset/" + strings.ToLower(t) + "/googleworkspace/" + strings.ToLower(id)
}

func byMRN(t *testing.T, result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "asset %s sent twice", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscoverCataloguesGroupsUnitsAndDrives(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), testConfig(nil))
	require.NoError(t, err)
	assets := byMRN(t, result)
	require.Len(t, assets, 8)

	eng := assets[mrnOf("group", gEng)]
	assert.Equal(t, "eng@example.com", *eng.Name)
	assert.Equal(t, "Everyone who builds the product", *eng.Description)
	assert.Equal(t, map[string]any{
		"group_id": gEng, "email": "eng@example.com", "display_name": "Engineering", "admin_created": true,
		"aliases": []string{"engineering@example.com"}, "url": "https://admin.google.com/ac/groups/" + gEng,
	}, eng.Metadata)
	assert.Nil(t, assets[mrnOf("group", gAdmins)].Description)

	root := assets[mrnOf("orgunit", ouRoot)]
	assert.Equal(t, "/", *root.Name)
	data := assets[mrnOf("orgunit", ouData)]
	assert.Equal(t, "/Engineering/Data", *data.Name)
	assert.Equal(t, map[string]any{"org_unit_id": ouData, "path": "/Engineering/Data", "parent_path": "/Engineering"}, data.Metadata)

	drv := assets[mrnOf("shareddrive", drvEng)]
	assert.Equal(t, "Engineering", *drv.Name)
	assert.Equal(t, map[string]any{
		"drive_id": drvEng, "hidden": false, "created": "2024-03-01T10:00:00.000Z",
		"restrictions": []string{"domain_users_only", "download_restricted_for_readers"},
		"group_access": []string{"data@example.com (writer)", "eng@example.com (organizer)", "outside@partner.test (reader)"},
		"url":          "https://drive.google.com/drive/folders/" + drvEng,
	}, drv.Metadata)
	fin := assets[mrnOf("shareddrive", drvFin)]
	assert.NotContains(t, fin.Metadata, "group_access")

	assert.ElementsMatch(t, []string{
		mrnOf("group", gData) + " FEEDS " + mrnOf("group", gEng),
		mrnOf("orgunit", ouRoot) + " CONTAINS " + mrnOf("orgunit", ouEng),
		mrnOf("orgunit", ouEng) + " CONTAINS " + mrnOf("orgunit", ouData),
		mrnOf("group", gData) + " DEPENDS_ON " + mrnOf("shareddrive", drvEng),
		mrnOf("group", gEng) + " DEPENDS_ON " + mrnOf("shareddrive", drvEng),
	}, edges(result))

	// Without include_members nobody's name is looked up and folders are never listed.
	for _, r := range f.requests {
		assert.NotContains(t, r, "/users/")
		assert.NotContains(t, r, "GET /drive/v3/files?")
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_members": true, "include_drive_folders": true}))
	require.NoError(t, err)
	second, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_members": true, "include_drive_folders": true}))
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(first), strip(second))
}

// Members are display name and work email only: the user record's phones, addresses, manager, title, employee ID and custom schema never reach the catalog, nor do suspended or external members.
func TestMembersArePrivacyMinimal(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_members": true}))
	require.NoError(t, err)
	assets := byMRN(t, result)
	assert.Equal(t, []string{"Ada Lovelace <ada@example.com>"}, assets[mrnOf("group", gEng)].Metadata["members"])
	assert.Equal(t, []string{"Grace Hopper <grace@example.com>", "Linus Torvalds <linus@example.com>"}, assets[mrnOf("group", gData)].Metadata["members"])

	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, trap := range []string{"770000770077", "Secret Lane", "boss@example.com", "Staff Engineer", "EMP-4242", "L7-SECRET", "friend@gmail.com", "old@example.com", "cfo@example.com", "Ada Lovelace\",\"role", "ALL_MAIL"} {
		assert.NotContains(t, string(raw), trap)
	}
	// The drive's individual permission is dropped even though Ada is a member listed elsewhere.
	assert.NotContains(t, assets[mrnOf("shareddrive", drvEng)].Metadata["group_access"], "ada@example.com (organizer)")
}

func TestMembersAreCapped(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_members": true, "max_members": 1}))
	require.NoError(t, err)
	data := byMRN(t, result)[mrnOf("group", gData)]
	assert.Equal(t, []string{"Grace Hopper <grace@example.com>"}, data.Metadata["members"])
	assert.Equal(t, true, data.Metadata["members_truncated"])
}

func TestTopLevelFoldersOnlyFromDrivesTheAdminCanList(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_drive_folders": true}))
	require.NoError(t, err)
	folder := byMRN(t, result)[mrnOf("folder", "1RFCsFolder")]
	require.NotNil(t, folder.Name)
	assert.Equal(t, "Engineering/RFCs", *folder.Name)
	assert.Contains(t, edges(result), mrnOf("shareddrive", drvEng)+" CONTAINS "+mrnOf("folder", "1RFCsFolder"))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/admin/directory/v1/groups/" + gData + "/members", "/admin/directory/v1/customer/", "/drive/v3/files/" + drvFin + "/permissions", "/admin/directory/v1/users/"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = 403
			_, err := f.source().Discover(context.Background(), testConfig(map[string]any{"include_members": true}))
			require.Error(t, err)
		})
	}
}

func TestDiscoverFiltersAndSwitches(t *testing.T) {
	f := newFake(t)
	result, err := f.source().Discover(context.Background(), testConfig(map[string]any{
		"include_org_units": false, "include_shared_drives": false,
		"filter": map[string]any{"include": []string{"^eng@"}},
	}))
	require.NoError(t, err)
	assets := byMRN(t, result)
	require.Len(t, assets, 1)
	assert.Contains(t, assets, mrnOf("group", gEng))
	assert.Empty(t, result.Lineage)
}

func TestDiscoveryScopes(t *testing.T) {
	c, err := loadConfig(testConfig(nil))
	require.NoError(t, err)
	assert.Equal(t, []string{scopeGroupRead, scopeOrgUnitRead, scopeDriveRead}, discoveryScopes(c))
	c, err = loadConfig(testConfig(map[string]any{"include_members": true, "include_org_units": false, "include_shared_drives": false}))
	require.NoError(t, err)
	assert.Equal(t, []string{scopeGroupRead, scopeUserRead}, discoveryScopes(c))
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(testConfig(nil))
	require.NoError(t, err)
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"no admin":          {"credentials": map[string]any{"credentials_json": "{}"}},
		"bad admin":         testConfig(map[string]any{"admin_email": "not-an-email"}),
		"no credentials":    {"admin_email": "it-admin@example.com"},
		"bad customer":      testConfig(map[string]any{"customer": "../x"}),
		"too many members":  testConfig(map[string]any{"max_members": 5000}),
		"bad tools group":   testConfig(map[string]any{"tools": map[string]any{"write_groups": []string{"00g123"}}}),
		"provider, no sa":   {"admin_email": "it-admin@example.com", "credentials": map[string]any{"workload_identity_provider": testProvider}},
		"provider with key": {"admin_email": "it-admin@example.com", "credentials": map[string]any{"workload_identity_provider": testProvider, "service_account": "sa@p.iam.gserviceaccount.com", "credentials_json": "{}"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(cfg)
			assert.Error(t, err)
		})
	}
}

const testProvider = "projects/123456789/locations/global/workloadIdentityPools/marmot/providers/marmot"

func TestValidateWithProviderFederates(t *testing.T) {
	out, err := (&Source{}).Validate(pluginsdk.RawConfig{"admin_email": "it-admin@example.com", "credentials": map[string]any{"workload_identity_provider": testProvider, "service_account": "sa@p.iam.gserviceaccount.com"}})
	require.NoError(t, err)
	assert.Equal(t, "https://iam.googleapis.com/"+testProvider, pluginsdk.Audience(out))
}

func TestSignIn(t *testing.T) {
	meta := Meta()
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
	config := pluginsdk.RawConfig{"audience": "marmot", "credentials": map[string]any{"workload_identity_provider": testProvider}}
	got, _, err := pluginsdk.DeriveAudience(meta.SignIn, config)
	require.NoError(t, err)
	assert.Equal(t, "https://iam.googleapis.com/"+testProvider, got)
}
