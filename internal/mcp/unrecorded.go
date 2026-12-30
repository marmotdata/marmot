package mcp

import (
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/unrecorded"
)

var unrecordedNames = map[string]string{
	unrecorded.WatchedBy:  "dashboards and alerts that watch it, unless another source names it",
	unrecorded.ReachedAt:  "hostnames and routes that lead to it",
	unrecorded.CalledBy:   "apps that call it",
	unrecorded.UsedBy:     "jobs, apps and dashboards that use it, unless another source names them",
	unrecorded.DeployedTo: "what is built or deployed from it",
}

// unrecordedWords says what the source of a thing doesn't tell Marmot, since a model that finds nothing about it says that there is none.
func unrecordedWords(what []string) string {
	if len(what) == 0 {
		return ""
	}
	names := make([]string, len(what))
	for i, w := range what {
		names[i] = unrecordedNames[w]
	}
	return "Marmot doesn't record these, so say unknown and not none: " + strings.Join(names, "; ") + "."
}

// unrecordedOf is the same line for a card and for lineage.
func unrecordedOf(a *asset.Asset) string {
	return unrecordedWords(unrecorded.Of(a.Providers, a.Type))
}
