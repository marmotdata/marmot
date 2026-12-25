package hive

import pluginsdk "github.com/marmotdata/plugin-sdk"

// notDescribed says that a run could not describe some tables or views of a database, so that Marmot keeps the ones earlier runs found instead of taking them for removed. Marmot says so once a run, and only when it had any.
func notDescribed(databaseMRN, assetType string) pluginsdk.NotRead {
	return pluginsdk.NotRead{Under: databaseMRN, Type: assetType, Reason: "Some tables could not be described: the login may lack the SELECT right on them, or the server a library they need. The log names them."}
}
