package looker

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// letGo names the personal folders left out when something was not read or nothing else is sent. Marmot then keeps what it does not find, since it may be in that part, unless the run names it: an attach-only asset that no other source describes is withdrawn with what was in it. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []string) {
	// Marmot also keeps everything when a run sends nothing, as a login that lost its rights finds nothing either.
	if len(result.NotRead) == 0 && len(result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, mrn := range left {
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: folderType, Providers: []string{provider}, AttachOnly: true})
	}
}
