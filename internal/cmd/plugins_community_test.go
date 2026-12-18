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
	printCommunityReview(&out, review)
	text := out.String()
	assert.Contains(t, text, "Warehouse (kelp-data/warehouse) 0.1.0")
	assert.Contains(t, text, "Published by https://github.com/kelp-data/marmot-plugin-warehouse")
	assert.Contains(t, text, "Listed in the plugin registry")
	assert.Contains(t, text, "Signature verified")
	assert.Contains(t, text, "  Connects to the host you set in its host setting")
	assert.NotContains(t, text, "Warning")

	review.Tier, review.Warnings = "unlisted", []string{"It is not in the plugin registry, so nobody has looked at it"}
	out.Reset()
	printCommunityReview(&out, review)
	assert.Contains(t, out.String(), "Not listed in the plugin registry")
	assert.Equal(t, 1, strings.Count(out.String(), "Warning: "))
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
