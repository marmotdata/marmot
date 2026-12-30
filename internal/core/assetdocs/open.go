package assetdocs

import (
	"regexp"
	"slices"
	"strings"
)

// openPlugins are the plugins whose documents a model may read and a search looks through. A plugin belongs here once it is known to store no page that its source shows only to some of those who may open the space or repository it is in: any other, a community plugin included, counts as one that may bring limited pages, which a model would tell of to people who never went looking for them. Private repositories are in, as whoever set up the pipeline chose to bring them here for everybody who may view assets. Its documents are found from the moment its name is added, as the words of all are kept. The empty name stands for what somebody wrote through the API, which was put here for everybody to read.
var openPlugins = []string{"", "asana", "atlassian", "discourse", "dropbox", "freshdesk", "gitea", "github", "linear", "markdown", "monday", "outline", "trello", "zendesk"}

// OpenSQL holds for a row of document_words when every document of the asset is from an open plugin.
var OpenSQL = "plugins <@ '{\"" + strings.Join(openPlugins, `","`) + "\"}'::text[]"

var pluginInSource = regexp.MustCompile(`^run:[^|]*/([^/|]+)\|[^|]*$`)

// Plugin is the plugin in the source of a document, as document_plugin tells it in the database: empty for a document that somebody wrote through the API, and ? for one of a run whose plugin cannot be told.
func Plugin(source string) string {
	if !strings.HasPrefix(source, "run:") {
		return ""
	}
	if m := pluginInSource.FindStringSubmatch(source); m != nil {
		return strings.ToLower(m[1])
	}
	return "?"
}

// Open reports whether a model may read a document from this source.
func Open(source string) bool { return slices.Contains(openPlugins, Plugin(source)) }

// Name is what a document's source is called: the provider a run stored it for, or the name somebody gave it through the API.
func Name(source string) string {
	if Plugin(source) == "" {
		return source
	}
	return source[strings.LastIndex(source, "|")+1:]
}
