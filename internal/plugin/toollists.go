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
	// ReadsOnly are those of Settings that none of the plugin's writes goes by. Any other widens a write too.
	ReadsOnly []string
	Tools     []string
	// Switch is the path of a yes or no setting the tools need as well. It is not a list, so changing it still takes the secret again.
	Switch string
}

// ReadGap is what a pipeline's settings lack for a read to see anything, by the labels of the settings. Either is empty when it is not in the way.
type ReadGap struct {
	// List has no entry, Switch is off.
	List, Switch string
}

// toolLists are the lists of the core plugins whose reads need one, by plugin. A list belongs here only when the plugin compares what it holds with what a tool asks for and never builds the address a secret is sent to from it, since someone may change it without entering the secret again (D-14), one that is not in ReadsOnly only while no write is switched on. The table goes by plugin and not by version, so a later version of a plugin has to keep the meaning of its lists here. Zendesk's help_center_brand names an address and so is not one.
var toolLists = map[string][]ToolList{
	"atlassian": {
		{Settings: []string{"tools.jira_projects"}, Tools: []string{"get_issue", "search_issues"}},
		{Settings: []string{"tools.confluence_spaces"}, Tools: []string{"search_pages"}},
	},
	"bookstack":       {{Settings: []string{"tools.books"}, Tools: []string{"search_pages", "read_page"}}},
	"box":             {{Settings: []string{"tools.folders"}, Tools: []string{"search_files"}}},
	"discourse":       {{Settings: []string{"tools.categories"}, Tools: []string{"search_topics"}}},
	"dropbox":         {{Settings: []string{"tools.folders"}, ReadsOnly: []string{"tools.folders"}, Tools: []string{"search_files", "read_file"}}},
	"entraid":         {{Settings: []string{"tools.read_groups", "tools.write_groups"}, ReadsOnly: []string{"tools.read_groups"}, Tools: []string{"list_group_members"}}},
	"figma":           {{Settings: []string{"tools.files"}, Tools: []string{"get_component"}}},
	"gitbook":         {{Settings: []string{"tools.spaces"}, ReadsOnly: []string{"tools.spaces"}, Tools: []string{"search_pages", "read_page"}}},
	"googleworkspace": {{Settings: []string{"tools.read_groups", "tools.write_groups"}, ReadsOnly: []string{"tools.read_groups"}, Tools: []string{"list_group_members"}}},
	"guru":            {{Settings: []string{"tools.collections"}, ReadsOnly: []string{"tools.collections"}, Tools: []string{"search_cards", "read_card"}}},
	"intercom":        {{Settings: []string{"tools.teams"}, Tools: []string{"get_conversation"}, Switch: "tools.read_conversations"}},
	"keycloak":        {{Settings: []string{"tools.read_groups", "tools.write_groups"}, ReadsOnly: []string{"tools.read_groups"}, Tools: []string{"list_group_members"}}},
	"lambda":          {{Settings: []string{"tools.functions"}, Tools: []string{"get_function_errors"}}},
	"ldap":            {{Settings: []string{"tools.read_groups", "tools.write_groups"}, ReadsOnly: []string{"tools.read_groups"}, Tools: []string{"list_group_members"}}},
	"okta":            {{Settings: []string{"tools.read_groups", "tools.write_groups"}, ReadsOnly: []string{"tools.read_groups"}, Tools: []string{"list_group_members"}}},
	"pulsar":          {{Settings: []string{"tools.scope"}, Tools: []string{"get_topic_stats", "get_subscription_backlog"}}},
	"salesforce": {
		{Settings: []string{"tools.count_objects"}, ReadsOnly: []string{"tools.count_objects"}, Tools: []string{"count_records"}},
		{Settings: []string{"tools.reports"}, ReadsOnly: []string{"tools.reports"}, Tools: []string{"get_report_results"}},
	},
	"sns":     {{Settings: []string{"tools.topics"}, ReadsOnly: []string{"tools.topics"}, Tools: []string{"get_topic_subscriptions"}}},
	"sqs":     {{Settings: []string{"tools.queues"}, Tools: []string{"get_queue_depth"}}},
	"wikijs":  {{Settings: []string{"tools.paths"}, ReadsOnly: []string{"tools.paths"}, Tools: []string{"search_pages", "read_page"}}},
	"zendesk": {{Settings: []string{"tools.groups", "tools.brands"}, Tools: []string{"get_ticket"}, Switch: "tools.read_tickets"}},
}

// SecretToolLists are the paths of the rest of a plugin's tool lists: those a write among the tools in on goes by, which take the secret again.
func SecretToolLists(pluginID string, on []string, manifest []pluginsdk.ToolSpec) []string {
	free := ToolListSettings(pluginID, on, manifest)
	out := []string{}
	for _, list := range toolLists[pluginID] {
		for _, path := range list.Settings {
			if !slices.Contains(free, path) {
				out = append(out, path)
			}
		}
	}
	return out
}

// ToolListSettings are the paths of a plugin's tool lists that may be changed without its secret while the tools in on are switched on, none for a community plugin. With a write among them those are the lists only reads go by.
func ToolListSettings(pluginID string, on []string, manifest []pluginsdk.ToolSpec) []string {
	writes := slices.ContainsFunc(on, func(name string) bool {
		i := slices.IndexFunc(manifest, func(t pluginsdk.ToolSpec) bool { return t.Name == name })
		// One this version does not list may be a write of another version
		return i < 0 || !manifest[i].ReadOnly()
	})
	var out []string
	for _, list := range toolLists[pluginID] {
		if writes {
			out = append(out, list.ReadsOnly...)
		} else {
			out = append(out, list.Settings...)
		}
	}
	return out
}

// ReadGapOf is what keeps one of a plugin's tools from reading anything with this config, empty when nothing does.
func ReadGapOf(pluginID, tool string, config map[string]interface{}, spec []pluginsdk.ConfigField) ReadGap {
	// A version of the plugin without the setting has no such list or switch
	label := func(path string) string {
		if l := fieldLabel(spec, path); !strings.Contains(l, ".") {
			return l
		}
		return ""
	}
	for _, list := range toolLists[pluginID] {
		if !slices.Contains(list.Tools, tool) {
			continue
		}
		var gap ReadGap
		if !slices.ContainsFunc(list.Settings, func(path string) bool { return hasEntry(config, path) }) {
			gap.List = label(list.Settings[0])
		}
		if list.Switch != "" && !isOn(config, list.Switch) {
			gap.Switch = label(list.Switch)
		}
		if gap != (ReadGap{}) {
			return gap
		}
	}
	return ReadGap{}
}

// isOn reports whether a yes or no setting is on. Anything but a plain no is the plugin's to judge.
func isOn(config map[string]interface{}, path string) bool {
	on := false
	visitPath(config, path, false, func(parent map[string]interface{}, key string, _ bool) {
		switch v := parent[key].(type) {
		case nil:
		case bool:
			on = on || v
		case string:
			on = on || (v != "" && !strings.EqualFold(v, "false"))
		default:
			on = true
		}
	})
	return on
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
