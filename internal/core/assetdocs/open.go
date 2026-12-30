package assetdocs

import (
	"regexp"
	"strings"
)

// OpenStatistic is the statistic, with the value 1, by which a plugin says of an asset that it knows who may see the texts it sends of it, and that everybody who may open the space or repository they are in may. Marmot takes it out of the statistics. A text without it is stored and neither searched nor read by a model, as a page only some people may see would be told of to people who never went looking for it. That goes for every plugin, so one whose source has no limits sends it for every text.
const OpenStatistic = "marmot.text.open"

// ClosedReasonKey is where a plugin says in the metadata of an asset why it can't tell who may see its texts, such as a right that its login lacks.
const ClosedReasonKey = "text_closed_reason"

// OpenSQL holds for a row of document_words, under this name in the query, when every document of the asset is open. The row of an asset that no run has written to since the column came has none, and is open when people wrote all of it through the API.
func OpenSQL(words string) string {
	return "COALESCE(" + words + ".open, " + words + `.plugins <@ '{""}'::text[])`
}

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

// mayMark reports whether a run may say that the documents it stores under this source are open. A community plugin, which has its author in its name, may not, as nobody here checked how it tells.
func mayMark(source string) bool {
	plugin := Plugin(source)
	return plugin != "" && plugin != "?" && !strings.Contains(plugin, ":")
}

// Open reports whether a model may read the document. What somebody wrote through the API was put here for everybody to read.
func (d *Documentation) Open() bool {
	return Plugin(d.Source) == "" || d.MarkedOpen && mayMark(d.Source)
}

// Name is what a document's source is called: the provider a run stored it for, or the name somebody gave it through the API.
func Name(source string) string {
	if Plugin(source) == "" {
		return source
	}
	return source[strings.LastIndex(source, "|")+1:]
}
