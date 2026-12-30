package dagster

import pluginsdk "github.com/marmotdata/plugin-sdk"

// notListed says that a run could not list the assets of a type, everywhere or under one asset, so that Marmot keeps the ones earlier runs found instead of taking them for removed. Marmot says so once a run for each reason, and only when it had any.
func notListed(under, assetType, what string) pluginsdk.NotRead {
	return pluginsdk.NotRead{Under: under, Type: assetType, Reason: "The " + what + " could not be listed. The login may lack the right to list them."}
}

// unloadedParts names all kinds of asset a code location gives, as nothing tells which of them came from one that isn't loaded.
func unloadedParts(reason string) []pluginsdk.NotRead {
	return []pluginsdk.NotRead{{Type: "Pipeline", Reason: reason}, {Type: "Task", Reason: reason}, {Type: "Dataset", Reason: reason}}
}
