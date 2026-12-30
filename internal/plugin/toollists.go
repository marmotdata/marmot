package plugin

import (
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// ToolList is a list setting of a core plugin's tools that lets its reads see nothing while it is empty.
type ToolList struct {
	// Settings are dotted paths of the plugin's own settings. An entry in any of them is enough.
	Settings []string
	Tools    []string
}

// toolLists are the lists of the core plugins whose reads need one, by plugin. A list belongs here only when the plugin compares what it holds with what a tool asks for and never builds the address a secret is sent to from it, since someone may change it without entering the secret again (D-14). Zendesk's help_center_brand names an address and so is not one.
var toolLists = map[string][]ToolList{
	"atlassian": {
		{[]string{"tools.jira_projects"}, []string{"get_issue", "search_issues"}},
		{[]string{"tools.confluence_spaces"}, []string{"search_pages"}},
	},
	"bookstack":       {{[]string{"tools.books"}, []string{"search_pages", "read_page"}}},
	"box":             {{[]string{"tools.folders"}, []string{"search_files"}}},
	"discourse":       {{[]string{"tools.categories"}, []string{"search_topics"}}},
	"dropbox":         {{[]string{"tools.folders"}, []string{"search_files", "read_file"}}},
	"entraid":         {{[]string{"tools.read_groups", "tools.write_groups"}, []string{"list_group_members"}}},
	"figma":           {{[]string{"tools.files"}, []string{"get_component"}}},
	"gitbook":         {{[]string{"tools.spaces"}, []string{"search_pages", "read_page"}}},
	"googleworkspace": {{[]string{"tools.read_groups", "tools.write_groups"}, []string{"list_group_members"}}},
	"guru":            {{[]string{"tools.collections"}, []string{"search_cards", "read_card"}}},
	"intercom":        {{[]string{"tools.teams"}, []string{"get_conversation"}}},
	"keycloak":        {{[]string{"tools.read_groups", "tools.write_groups"}, []string{"list_group_members"}}},
	"lambda":          {{[]string{"tools.functions"}, []string{"get_function_errors"}}},
	"ldap":            {{[]string{"tools.read_groups", "tools.write_groups"}, []string{"list_group_members"}}},
	"okta":            {{[]string{"tools.read_groups", "tools.write_groups"}, []string{"list_group_members"}}},
	"salesforce": {
		{[]string{"tools.count_objects"}, []string{"count_records"}},
		{[]string{"tools.reports"}, []string{"get_report_results"}},
	},
	"sns":     {{[]string{"tools.topics"}, []string{"get_topic_subscriptions"}}},
	"sqs":     {{[]string{"tools.queues"}, []string{"get_queue_depth"}}},
	"wikijs":  {{[]string{"tools.paths"}, []string{"search_pages", "read_page"}}},
	"zendesk": {{[]string{"tools.groups", "tools.brands"}, []string{"get_ticket"}}},
}

// ToolListSettings are the paths of a plugin's tool lists, none for a community plugin.
func ToolListSettings(pluginID string) []string {
	var out []string
	for _, list := range toolLists[pluginID] {
		out = append(out, list.Settings...)
	}
	return out
}

// EmptyToolList is the label of the setting that keeps one of a plugin's tools from reading anything, empty when none does.
func EmptyToolList(pluginID, tool string, config map[string]interface{}, spec []pluginsdk.ConfigField) string {
	for _, list := range toolLists[pluginID] {
		if !slices.Contains(list.Tools, tool) || slices.ContainsFunc(list.Settings, func(path string) bool { return hasEntry(config, path) }) {
			continue
		}
		// A version of the plugin without the setting has no such list
		if label := fieldLabel(spec, list.Settings[0]); !strings.Contains(label, ".") {
			return label
		}
	}
	return ""
}

func hasEntry(config map[string]interface{}, path string) bool {
	found := false
	visitPath(config, path, false, func(parent map[string]interface{}, key string, _ bool) {
		switch v := parent[key].(type) {
		case []interface{}:
			found = found || slices.ContainsFunc(v, func(e interface{}) bool { s, isString := e.(string); return !isString || strings.TrimSpace(s) != "" })
		case []string:
			found = found || slices.ContainsFunc(v, func(s string) bool { return strings.TrimSpace(s) != "" })
		case nil:
		default:
			// Not a list, so whatever it is, the plugin is the one to say
			found = found || v != ""
		}
	})
	return found
}
