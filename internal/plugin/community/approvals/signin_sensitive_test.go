package approvals

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A sign-in setting the plugin's spec leaves out still holds a grant, so it is stored encrypted and served masked like one the spec names.
func TestSignInSettingsAreSensitiveEvenWhenTheSpecLeavesThemOut(t *testing.T) {
	perms := pluginsdk.Permissions{SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInOAuth2, TokenField: "access_token"}, {Type: pluginsdk.HostSignInGitHub}}}
	spec := []pluginsdk.ConfigField{{Name: "host"}, {Name: "token", Type: pluginsdk.FieldTypeString}}
	meta := pluginsdk.Meta{ConfigSpec: spec}
	markSignInsSensitive(&meta, perms)

	masked := plugin.MaskSensitiveFieldsFromSpec(plugin.RawPluginConfig{"host": "catalog.example.com", "access_token": "moa1.GRANT", "connection": "mga1.GRANT", "token": "pasted"}, meta.ConfigSpec)
	assert.Equal(t, "catalog.example.com", masked["host"])
	for _, key := range []string{"access_token", "connection", "token"} {
		assert.NotContains(t, masked[key], "GRANT", key)
		assert.NotEqual(t, "pasted", masked[key], key)
	}
	for _, f := range meta.ConfigSpec {
		if f.Name == "access_token" || f.Name == "connection" {
			assert.True(t, f.Hidden, f.Name)
		}
	}
	assert.False(t, spec[1].Sensitive, "the plugin's own spec is left as it was")
}

func TestASignInSettingInsideAnObjectIsSensitive(t *testing.T) {
	perms := pluginsdk.Permissions{SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInOAuth2, TokenField: "auth.token"}}}
	meta := pluginsdk.Meta{ConfigSpec: []pluginsdk.ConfigField{{Name: "auth", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "user"}}}}}
	markSignInsSensitive(&meta, perms)
	require.Len(t, meta.ConfigSpec, 1)
	assert.True(t, meta.ConfigSpec[0].Sensitive, "the object holding a setting the spec does not name is sensitive as a whole")
}
