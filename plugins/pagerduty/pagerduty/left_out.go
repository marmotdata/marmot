package pagerduty

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// letGo names what a run leaves out when it sends nothing else. Marmot keeps everything when a run sends nothing, as a login that lost its rights finds nothing either. An attach-only asset by its MRN alone tells it that the account was read, so what earlier runs sent goes.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, assetType string, left []string) {
	if len(result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, mrn := range left {
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
	}
}
