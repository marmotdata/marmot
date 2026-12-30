package install

import (
	"reflect"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/recognise"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestConnectsBy(t *testing.T) {
	text := func(name, description string) pluginsdk.ConfigField {
		return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeString, Description: description}
	}
	for name, tc := range map[string]struct {
		spec []pluginsdk.ConfigField
		want Connects
	}{
		"a host and a port apart": {
			[]pluginsdk.ConfigField{text("host", "Server hostname"), text("port", ""), text("user", ""), text("query_database", "")},
			Connects{Settings: recognise.Settings{Host: "host", Port: "port"}, User: "user", Database: "query_database"},
		},
		"both in one": {
			[]pluginsdk.ConfigField{text("host_port", "Such as temporal:7233"), text("username", "")},
			Connects{Settings: recognise.Settings{Address: "host_port"}, User: "username"},
		},
		"a web address, in a list": {
			[]pluginsdk.ConfigField{{Name: "addresses", Type: pluginsdk.FieldTypeMultiselect, Description: "Such as https://es:9200"}},
			Connects{Settings: recognise.Settings{URL: "addresses"}, List: true},
		},
		"a host that takes a web address": {
			[]pluginsdk.ConfigField{text("host", "Such as http://metabase:3000")},
			Connects{Settings: recognise.Settings{URL: "host"}},
		},
		"an account": {[]pluginsdk.ConfigField{text("owner", "")}, Connects{Account: "owner"}},
		"a setting shown until another is filled in": {
			[]pluginsdk.ConfigField{{Name: "url", Description: "Such as https://git.internal", ShowWhen: &pluginsdk.ShowWhen{Field: "connection", Operator: pluginsdk.ShowWhenUnset}}, {Name: "connection"}},
			Connects{Settings: recognise.Settings{URL: "url"}},
		},
		"a role and a warehouse": {
			[]pluginsdk.ConfigField{text("user", ""), text("role", ""), text("warehouse", "")},
			Connects{User: "user", Shares: []string{"role", "warehouse"}},
		},
		"a warehouse that is a group of settings": {[]pluginsdk.ConfigField{{Name: "warehouse", Type: pluginsdk.FieldTypeObject}}, Connects{}},
		"a choice of encryption, in a section": {
			[]pluginsdk.ConfigField{{Name: "ssl_mode", Type: pluginsdk.FieldTypeSelect, Group: "Authentication", Default: "disable", Options: []pluginsdk.FieldOption{{Value: "disable"}, {Value: "require"}}}},
			Connects{Encrypts: &Encryption{Setting: "ssl_mode", Values: []string{"disable", "require"}, Opens: "disable"}},
		},
		"a switch for encryption": {
			[]pluginsdk.ConfigField{{Name: "tls", Type: pluginsdk.FieldTypeBool, Group: "Authentication", Default: true}},
			Connects{Encrypts: &Encryption{Setting: "tls", Opens: "true"}},
		},
		"a group of settings for encryption": {[]pluginsdk.ConfigField{{Name: "tls", Type: pluginsdk.FieldTypeObject}}, Connects{}},
		"a group of settings with encryption on": {
			[]pluginsdk.ConfigField{{Name: "tls", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "enabled", Default: true}}}},
			Connects{Encrypts: &Encryption{Setting: "tls.enabled", Opens: "true"}},
		},
		"an address of another kind":                  {[]pluginsdk.ConfigField{text("uri", "Such as bolt://neo4j:7687")}, Connects{}},
		"a host alone, which has no place for a port": {[]pluginsdk.ConfigField{text("host", "Server hostname")}, Connects{}},
		"two web addresses, either may be meant":      {[]pluginsdk.ConfigField{text("api_url", ""), text("auth_url", "")}, Connects{}},
		"what a link never fills in: a secret, what is hidden, folded away or shown only for another choice": {
			[]pluginsdk.ConfigField{{Name: "url", Sensitive: true}, {Name: "user", Hidden: true}, {Name: "database", Group: "Advanced"}, {Name: "account", ShowWhen: &pluginsdk.ShowWhen{Field: "flavor", Value: "purview"}}, {Name: "flavor", Default: "atlas"}},
			Connects{},
		},
	} {
		if got := ConnectsBy(tc.spec); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, not %+v", name, got, tc.want)
		}
	}
}

// Where a plugin has both, what its settings are taken for may not say otherwise than its declaration.
func TestConnectsAgreesWithTheDeclarations(t *testing.T) {
	m, err := CoreManifest()
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range m.Declarations() {
		pinned := m.Plugins[name].Connects
		if pinned == nil || pinned.Settings == (recognise.Settings{}) || len(d.Settings.Names()) == 0 {
			continue
		}
		if pinned.Settings != d.Settings {
			t.Errorf("%s: its settings are %+v, and its declaration says %+v", name, pinned.Settings, d.Settings)
		}
	}
}
