package cmd

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	marmot "github.com/marmotdata/marmot/sdk/go"
)

// fill sets every field it can reach to a value other than its zero, so a field that a copy drops shows up as a difference.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k)
		fill(e)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem())
		v.Set(p)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	}
}

// The install command sends back the permissions the review showed, through the SDK's own model of them; the server refuses an approval whose permissions differ from the plugin's, so the model must carry every field the SDK declares.
func TestReviewedPermissionsSurviveTheSDKModel(t *testing.T) {
	var perms pluginsdk.Permissions
	fill(reflect.ValueOf(&perms).Elem())
	data, err := json.Marshal(perms)
	require.NoError(t, err)

	var review marmot.CommunityPluginReview
	require.NoError(t, json.Unmarshal([]byte(`{"permissions":`+string(data)+`}`), &review))
	sent, err := json.Marshal(&marmot.ApproveCommunityPluginRequest{Permissions: review.Permissions})
	require.NoError(t, err)

	var back struct {
		Permissions pluginsdk.Permissions `json:"permissions"`
	}
	require.NoError(t, json.Unmarshal(sent, &back))
	assert.Equal(t, perms, back.Permissions)
	assert.True(t, perms.Equal(back.Permissions))
}

func TestPrintCommunityReviewShowsWarningsOnlyWhenThereAreAny(t *testing.T) {
	review := &marmot.CommunityPluginReview{
		ID: "kelp-data/warehouse", DisplayName: "Warehouse", Version: "0.1.0", Tier: "community", SignatureVerified: true,
		Workflow: ".github/workflows/release.yml", Digest: "sha256:abc",
		Lines: []string{"Connects to the host you set in its host setting (port 5432 unless the setting names one)"},
	}
	review.Repository = &marmot.CommunityPluginRepository{URL: "https://github.com/kelp-data/marmot-plugin-warehouse"}
	var out bytes.Buffer
	printCommunityReview(&out, review, shortNotice)
	text := out.String()
	assert.Contains(t, text, "Warehouse (kelp-data/warehouse) 0.1.0")
	assert.Contains(t, text, "Published by https://github.com/kelp-data/marmot-plugin-warehouse")
	assert.Contains(t, text, "Listed in the plugin registry")
	assert.Contains(t, text, "Signature verified")
	assert.Contains(t, text, "  Connects to the host you set in its host setting")
	assert.NotContains(t, text, "Warning")

	review.Tier, review.Warnings = "unlisted", []string{"It is not in the plugin registry, so nobody has looked at it"}
	out.Reset()
	printCommunityReview(&out, review, shortNotice)
	assert.Contains(t, out.String(), "Not listed in the plugin registry")
	assert.Equal(t, 1, strings.Count(out.String(), "Warning: "))
}

func TestPrintCommunityReviewSaysWhoPublishesThePlugin(t *testing.T) {
	review := &marmot.CommunityPluginReview{ID: "kelp-data/warehouse", Version: "0.1.0", Tier: "community", Digest: "sha256:abc"}
	const notice = "Community plugins are published by their authors, not the Marmot project. The Marmot project does not review, maintain or support them and is not responsible for what they do. Marmot checks each release's signature and runs it in a sandbox, but read its permissions and source before you install it."

	var out bytes.Buffer
	printCommunityReview(&out, review, shortNotice)
	assert.Contains(t, out.String(), "Published by kelp-data, not the Marmot project.\n")
	assert.NotContains(t, out.String(), notice)

	out.Reset()
	printCommunityReview(&out, review, fullNotice)
	assert.Contains(t, out.String(), notice+"\n")
	assert.NotContains(t, out.String(), "Published by kelp-data, not the Marmot project.")
}

func TestCommunityID(t *testing.T) {
	namespace, name, err := communityID("kelp-data/warehouse")
	require.NoError(t, err)
	assert.Equal(t, "kelp-data", namespace)
	assert.Equal(t, "warehouse", name)
	for _, bad := range []string{"postgresql", "a/b/c", "/warehouse", "kelp-data/"} {
		_, _, err := communityID(bad)
		assert.Error(t, err, bad)
	}
}

// A terminal acts on control characters, so text a plugin or a server wrote could clear the lines above it or rewrite a permission; none reaches the terminal.
func TestPrintCommunityReviewPrintsNoControlCharacters(t *testing.T) {
	review := &marmot.CommunityPluginReview{
		ID: "kelp-data/warehouse", Version: "0.1.0\x1b[1A", Tier: "community", Digest: "sha256:abc",
		DisplayName: "Warehouse\x1b[2K\rTrusted", Description: "Catalogs tables\x1b]8;;https://example.org\x07\nSecond line\x9b2J",
		Lines:    []string{"Connects to db.example.com on port 443\x1b[2K\r"},
		Warnings: []string{"It is new\x1b[8m hidden"},
	}
	var out bytes.Buffer
	printCommunityReview(&out, review, fullNotice)
	for _, r := range out.String() {
		assert.False(t, (r < 0x20 && r != '\n') || (r >= 0x7f && r <= 0x9f), "control character %U printed", r)
	}
	assert.Contains(t, out.String(), "Second line")
}

// Every cell of the search table is registry text, so a terminal escape, a line break or a hidden character in it never reaches the terminal, and a long description is cut.
func TestSearchRowCleansRegistryText(t *testing.T) {
	var e marmot.CommunityRegistryEntry
	require.NoError(t, json.Unmarshal([]byte(`{
		"namespace": "kelp-data",
		"name": "lakehouse\u001b]0;owned\u0007",
		"tier": "community\u202e",
		"description": "Reads tables\nApprove now: \u001b[2J`+strings.Repeat("a", 300)+`",
		"versions": [{"version": "1.0.0"}, {"version": "1.1.0\u200b\r\nfake row"}]
	}`), &e))
	row := searchRow(&e)
	require.Len(t, row, 4)
	for _, cell := range row {
		assert.NotContains(t, cell, "\x1b")
		assert.NotContains(t, cell, "\x07")
		assert.NotContains(t, cell, "\n")
		assert.NotContains(t, cell, "\r")
		assert.NotContains(t, cell, "\u202e")
		assert.NotContains(t, cell, "\u200b")
	}
	assert.Equal(t, "kelp-data/lakehouse]0;owned", row[0])
	assert.Equal(t, "community", row[1])
	assert.Equal(t, "1.1.0 fake row", row[2])
	assert.True(t, strings.HasPrefix(row[3], "Reads tables Approve now: [2J"), row[3])
	assert.LessOrEqual(t, len(row[3]), maxSearchDescriptionBytes)

	assert.Equal(t, []string{"kelp-data/warehouse", "-", "-", "-"}, searchRow(&marmot.CommunityRegistryEntry{Namespace: "kelp-data", Name: "warehouse"}))
}
