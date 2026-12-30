package plugin

import (
	"encoding/json"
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
			assert.Subset(t, list.Settings, list.ReadsOnly, id)
			if list.Switch != "" {
				assert.Regexp(t, `bool\s+`+"`"+`json:"`+strings.TrimPrefix(list.Switch, "tools.")+`,omitempty"`, src, "%s has no switch %s", id, list.Switch)
				assert.NotContains(t, ToolListSettings(id, nil, nil), list.Switch, "a switch takes the secret again")
			}
			for _, tool := range list.Tools {
				assert.Contains(t, src, `"`+tool+`"`, "%s has no tool %s", id, tool)
			}
		}
	}
	assert.NotContains(t, ToolListSettings("zendesk", nil, nil), "tools.help_center_brand", "it says where the secret is sent")
	assert.Empty(t, ToolListSettings("alice/atlassian", nil, nil))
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
			err := RestoreMaskedFieldsBeside(config, previous, spec, ToolListSettings("atlassian", nil, nil))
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

func TestReadGapOf(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&listedConfig{})
	in := func(v interface{}) map[string]interface{} {
		return map[string]interface{}{"tools": map[string]interface{}{"jira_projects": v}}
	}
	const label = "Jira projects tools may use"
	for _, empty := range []map[string]interface{}{nil, {}, in(nil), in([]interface{}{}), in([]interface{}{" "})} {
		assert.Equal(t, ReadGap{List: label}, ReadGapOf("atlassian", "search_issues", empty, spec))
	}
	assert.Empty(t, ReadGapOf("atlassian", "search_issues", in([]interface{}{"ENG"}), spec))
	assert.Empty(t, ReadGapOf("atlassian", "add_comment", nil, spec), "a write has its own words")
	assert.Empty(t, ReadGapOf("alice/atlassian", "search_issues", nil, spec))
	assert.Empty(t, ReadGapOf("atlassian", "search_issues", nil, nil), "a version without the setting")
}

func TestAReadThatNeedsASwitchAsWell(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&struct {
		Tools struct {
			ReadTickets bool     `json:"read_tickets,omitempty" label:"Read tickets"`
			Groups      []string `json:"groups,omitempty" label:"Groups tools may use"`
			Brands      []string `json:"brands,omitempty" label:"Brands tools may use"`
		} `json:"tools,omitempty" group:"Tools"`
	}{})
	some := []interface{}{"7"}
	for name, tc := range map[string]struct {
		tools map[string]interface{}
		want  ReadGap
	}{
		"neither":         {nil, ReadGap{List: "Groups tools may use", Switch: "Read tickets"}},
		"only a group":    {map[string]interface{}{"groups": some}, ReadGap{Switch: "Read tickets"}},
		"switched off":    {map[string]interface{}{"brands": some, "read_tickets": false}, ReadGap{Switch: "Read tickets"}},
		"only the switch": {map[string]interface{}{"read_tickets": true}, ReadGap{List: "Groups tools may use"}},
		"both":            {map[string]interface{}{"brands": some, "read_tickets": true}, ReadGap{}},
	} {
		assert.Equal(t, tc.want, ReadGapOf("zendesk", "get_ticket", map[string]interface{}{"tools": tc.tools}, spec), name)
	}
}

// Whatever a request spells or nests, a secret stays only where nothing but a list changed.
func TestAListCarriesNothingElseWithIt(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&struct {
		Host  string `json:"host"`
		Token string `json:"token" sensitive:"true"`
		Tools struct {
			Groups []string `json:"groups,omitempty"`
			Brands []string `json:"brands,omitempty"`
			Brand  string   `json:"help_center_brand,omitempty"`
			Base   string   `json:"base,omitempty" default:"std"`
		} `json:"tools,omitempty"`
	}{})
	const bare, branded = `{"host":"a"}`, `{"host":"a","tools":{"groups":["1"],"help_center_brand":"mine"}}`
	for name, tc := range map[string]struct {
		config string
		// keptBare and keptBranded are whether it stays for a pipeline saved with neither or both settings.
		keptBare, keptBranded bool
	}{
		"a list alone":                 {`{"host":"a","tools":{"groups":["2"]}}`, true, false},
		"beside the brand it had":      {`{"host":"a","tools":{"groups":["2"],"help_center_brand":"mine"}}`, false, true},
		"beside a brand emptied":       {`{"host":"a","tools":{"groups":["2"],"help_center_brand":""}}`, true, false},
		"a second group, other case":   {`{"host":"a","tools":{"groups":["1"]},"Tools":{"help_center_brand":"other"}}`, false, false},
		"a first group, other case":    {`{"host":"a","TOOLS":{"groups":["1"]},"tools":{"help_center_brand":"other"}}`, false, false},
		"the brand in other case":      {`{"host":"a","tools":{"groups":["1"],"Help_Center_Brand":"other"}}`, false, false},
		"a letter that folds to s":     {`{"host":"a","tool\u017f":{"groups":["1"],"help_center_brand":"other"}}`, false, false},
		"the list twice by folding":    {`{"host":"a","tools":{"group\u017f":["1"],"groups":["2"]}}`, false, false},
		"a group that is a list":       {`{"host":"a","tools":[{"groups":["1"],"help_center_brand":"other"}]}`, false, false},
		"a group that is text":         {`{"host":"a","tools":"{\"help_center_brand\":\"other\"}"}`, false, false},
		"dotted keys":                  {`{"host":"a","tools.groups":["1"],"tools.help_center_brand":"other"}`, false, false},
		"a dotted list":                {`{"host":"a","tools.groups":["1"]}`, false, false},
		"beside a changed default":     {`{"host":"a","tools":{"groups":["2"],"base":"other","help_center_brand":"mine"}}`, false, false},
		"beside an unknown setting":    {`{"host":"a","tools":{"groups":["2"],"help_center_brand":"mine","url":"other"}}`, false, false},
		"beside another host":          {`{"host":"b","tools":{"groups":["2"],"help_center_brand":"mine"}}`, false, false},
		"a list outside its own group": {`{"host":"a","groups":["2"],"tools":{"groups":["1"],"help_center_brand":"mine"}}`, false, false},
	} {
		for previous, kept := range map[string]bool{bare: tc.keptBare, branded: tc.keptBranded} {
			var config, stored map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(tc.config), &config), name)
			require.NoError(t, json.Unmarshal([]byte(previous), &stored))
			config["token"], stored["token"] = SensitiveMask, "stored"
			err := RestoreMaskedFieldsBeside(config, stored, spec, ToolListSettings("zendesk", nil, nil))
			assert.Equal(t, kept, err == nil && config["token"] == "stored", "%s, from %s", name, previous)
		}
	}
}

// Changing what a write may change takes the secret again while a write is on, for every list that is not known to be for reads alone.
func TestAListThatAWriteGoesByTakesTheSecretWhileAWriteIsOn(t *testing.T) {
	read := pluginsdk.ToolSpec{Name: "look", Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead}
	write := pluginsdk.ToolSpec{Name: "change", Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded}
	manifest := []pluginsdk.ToolSpec{read, write}
	readsOnly := map[string][]string{
		"dropbox": {"tools.folders"}, "gitbook": {"tools.spaces"}, "guru": {"tools.collections"}, "salesforce": {"tools.count_objects", "tools.reports"}, "sns": {"tools.topics"}, "wikijs": {"tools.paths"},
		"entraid": {"tools.read_groups"}, "googleworkspace": {"tools.read_groups"}, "keycloak": {"tools.read_groups"}, "ldap": {"tools.read_groups"}, "okta": {"tools.read_groups"},
	}
	for id, lists := range toolLists {
		var all []string
		for _, list := range lists {
			all = append(all, list.Settings...)
		}
		assert.Equal(t, all, ToolListSettings(id, nil, manifest), id)
		assert.Equal(t, all, ToolListSettings(id, []string{"look"}, manifest), id)
		assert.Empty(t, SecretToolLists(id, []string{"look"}, manifest), id)
		assert.ElementsMatch(t, all, append(SecretToolLists(id, []string{"change"}, manifest), readsOnly[id]...), id)
		for _, on := range [][]string{{"change"}, {"look", "change"}, {"look", "of another version"}} {
			assert.Equal(t, readsOnly[id], ToolListSettings(id, on, manifest), "%s with %v on", id, on)
		}
	}
}
