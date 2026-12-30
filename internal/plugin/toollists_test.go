package plugin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The plugins are modules of their own, so their source is read rather than imported.
func TestEveryToolListIsInItsPlugin(t *testing.T) {
	for id, lists := range toolLists {
		assert.False(t, IsCommunityID(id), id)
		files, err := filepath.Glob(filepath.Join("..", "..", "plugins", id, id, "*.go"))
		require.NoError(t, err)
		var source strings.Builder
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(f) //nolint:gosec // G304: this repository's own files
			require.NoError(t, err)
			source.Write(raw)
		}
		src := source.String()
		assert.Contains(t, src, `"`+id+`"`, "the plugin's id")
		for _, list := range lists {
			for _, path := range list.Settings {
				group, name, ok := strings.Cut(path, ".")
				require.True(t, ok && group == "tools", path)
				assert.Regexp(t, `\[\]string\s+`+"`"+`json:"`+regexp.QuoteMeta(name)+`,omitempty"`, src, "%s has no list %s", id, path)
			}
			for _, tool := range list.Tools {
				assert.Contains(t, src, `"`+tool+`"`, "%s has no tool %s", id, tool)
			}
		}
	}
	assert.NotContains(t, ToolListSettings("zendesk"), "tools.help_center_brand", "it says where the secret is sent")
	assert.Empty(t, ToolListSettings("alice/atlassian"))
}

type listedConfig struct {
	Host  string `json:"host"`
	Token string `json:"token" sensitive:"true"`
	Tools struct {
		JiraProjects []string `json:"jira_projects,omitempty" label:"Jira projects tools may use"`
		Brand        string   `json:"help_center_brand,omitempty"`
		Most         int      `json:"most,omitempty" default:"10"`
		Writes       bool     `json:"writes,omitempty"`
	} `json:"tools,omitempty" group:"Tools"`
}

func TestASecretIsKeptWhenOnlyAToolListChanged(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&listedConfig{})
	eng, ops := []interface{}{"ENG"}, []interface{}{"ENG", "OPS"}
	type tools = map[string]interface{}
	for name, tc := range map[string]struct {
		from, to tools
		host     string
		kept     bool
	}{
		"the first entry":                {nil, tools{"jira_projects": eng}, "a", true},
		"another entry":                  {tools{"jira_projects": eng}, tools{"jira_projects": ops}, "a", true},
		"the last one taken away":        {tools{"jira_projects": eng}, tools{"jira_projects": []interface{}{}}, "a", true},
		"beside a default sent back":     {tools{"jira_projects": eng}, tools{"jira_projects": ops, "most": float64(10)}, "a", true},
		"beside another tool setting":    {tools{"jira_projects": eng}, tools{"jira_projects": ops, "most": float64(11)}, "a", false},
		"beside a switch":                {nil, tools{"jira_projects": eng, "writes": true}, "a", false},
		"beside where a secret goes":     {nil, tools{"jira_projects": eng, "help_center_brand": "b"}, "a", false},
		"beside another host":            {nil, tools{"jira_projects": eng}, "b", false},
		"given under two spellings":      {nil, tools{"jira_projects": eng, "Jira_Projects": ops}, "a", false},
		"where a secret goes on its own": {nil, tools{"help_center_brand": "b"}, "a", false},
	} {
		t.Run(name, func(t *testing.T) {
			build := func(host, token string, group tools) map[string]interface{} {
				c := map[string]interface{}{"host": host, "token": token}
				if group != nil {
					c["tools"] = group
				}
				return c
			}
			config, previous := build(tc.host, SensitiveMask, tc.to), build("a", "stored", tc.from)
			err := RestoreMaskedFieldsBeside(config, previous, spec, ToolListSettings("atlassian"))
			if tc.kept {
				require.NoError(t, err)
				assert.Equal(t, "stored", config["token"])
			} else {
				require.ErrorAs(t, err, new(*SecretReentryError))
				assert.Equal(t, SensitiveMask, config["token"])
			}
			config = build(tc.host, SensitiveMask, tc.to)
			require.ErrorAs(t, RestoreMaskedFieldsFromSpec(config, previous, spec), new(*SecretReentryError), "without the right to manage tools")
		})
	}
}

func TestEmptyToolList(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&listedConfig{})
	in := func(v interface{}) map[string]interface{} {
		return map[string]interface{}{"tools": map[string]interface{}{"jira_projects": v}}
	}
	const label = "Jira projects tools may use"
	for _, empty := range []map[string]interface{}{nil, {}, in(nil), in([]interface{}{}), in([]interface{}{" "})} {
		assert.Equal(t, label, EmptyToolList("atlassian", "search_issues", empty, spec))
	}
	assert.Empty(t, EmptyToolList("atlassian", "search_issues", in([]interface{}{"ENG"}), spec))
	assert.Empty(t, EmptyToolList("atlassian", "add_comment", nil, spec), "a write has its own words")
	assert.Empty(t, EmptyToolList("alice/atlassian", "search_issues", nil, spec))
	assert.Empty(t, EmptyToolList("atlassian", "search_issues", nil, nil), "a version without the setting")
}
