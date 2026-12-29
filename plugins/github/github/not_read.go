package github

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// notListed says that a run could not list the assets of a type, everywhere or under one asset, so that Marmot keeps the ones earlier runs found instead of taking them for removed. Marmot says so once a run for each reason, and only when it had any.
func notListed(under, assetType, what string) pluginsdk.NotRead {
	return pluginsdk.NotRead{Under: under, Type: assetType, Reason: "The " + what + " could not be listed. The login may lack the right to list them."}
}

// letGo names the private repositories left out when something was not read. Marmot then keeps what it does not find, since it may be in that part, unless the run names it: an attach-only asset that no other source describes is withdrawn with what was in it. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []string) {
	if len(result.NotRead) == 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, mrn := range left {
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
	}
}
