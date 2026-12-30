package runs

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A cluster gets a name without its token again, since the name goes into what is found and nowhere else. The cluster EKS reaches is another setting.
func TestNamingAClusterKeepsItsToken(t *testing.T) {
	spec := []pluginsdk.ConfigField{{Name: "host"}, {Name: "cluster_name"}, {Name: "eks_cluster_name"}, {Name: "token", Sensitive: true}}
	for _, id := range []string{"kubernetes", "eks", "gke", "namesonlytest"} {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: id, ConfigSpec: spec}, nil))
		t.Cleanup(func() { plugin.GetRegistry().RemoveCore(id) })
	}
	stored := func(name string) map[string]any {
		c := map[string]any{"host": "https://one", "eks_cluster_name": "prod", "token": "t0ken"}
		if name != "" {
			c["cluster_name"] = name
		}
		return c
	}
	change := func(was string, set map[string]any) map[string]any {
		c := stored(was)
		c["token"] = plugin.SensitiveMask
		for k, v := range set {
			c[k] = v
		}
		return c
	}
	for _, id := range []string{"kubernetes", "eks", "gke"} {
		for _, c := range []struct{ was, now string }{{"", "home"}, {"home", "lab"}, {"home", ""}} {
			previous, config := stored(c.was), change(c.was, map[string]any{"cluster_name": c.now})
			require.NoError(t, RestoreMaskedScheduleConfig(id, config, previous, ToolSwitches{}), "%s %v", id, c)
			assert.Equal(t, "t0ken", config["token"])
			assert.Equal(t, c.now, config["cluster_name"])
			assert.Equal(t, stored(c.was), previous, "what is stored is left as it is")
		}
		for _, moved := range []map[string]any{{"host": "https://two"}, {"cluster_name": "x", "host": "https://two"}, {"eks_cluster_name": "other"}, {"ClusterName": "x"}} {
			var again *plugin.SecretReentryError
			require.ErrorAs(t, RestoreMaskedScheduleConfig(id, change("home", moved), stored("home"), ToolSwitches{}), &again, "%s %v", id, moved)
		}
	}
	require.Error(t, RestoreMaskedScheduleConfig("namesonlytest", change("", map[string]any{"cluster_name": "x"}), stored(""), ToolSwitches{}), "another plugin may reach a cluster by that name")
}
