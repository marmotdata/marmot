package starrocks

import pluginsdk "github.com/marmotdata/plugin-sdk"

// linksNotRead says that what the links of these assets are read from could not be read, so that Marmot keeps the links earlier runs found instead of taking them for removed.
func linksNotRead(assets []pluginsdk.Asset, assetType, what string) []pluginsdk.NotRead {
	var parts []pluginsdk.NotRead
	for _, a := range assets {
		if a.MRN != nil && a.Type == assetType {
			parts = append(parts, pluginsdk.NotRead{Under: *a.MRN, Reason: "The " + what + " could not be read, so the links they give stay as they were."})
		}
	}
	return parts
}
