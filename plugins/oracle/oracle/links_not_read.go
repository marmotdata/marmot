package oracle

import (
	"context"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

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

// viewsWithoutSQL names the views whose SQL could not be read, so that Marmot keeps the links earlier runs read from it. By the type of link Marmot tells of it only while it keeps some, so a login that never could read it gets no warning on every run.
func viewsWithoutSQL(ctx context.Context, views []string) []pluginsdk.NotRead {
	// A Marmot that can't keep links would fail the run for them
	if len(views) == 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return nil
	}
	reason := fmt.Sprintf("The SQL of %d views could not be read, so the links it gives stay as they were. A login with SELECT_CATALOG_ROLE can read it.", len(views))
	if len(views) == 1 {
		reason = "The SQL of 1 view could not be read, so the links it gives stay as they were. A login with SELECT_CATALOG_ROLE can read it."
	}
	parts := make([]pluginsdk.NotRead, len(views))
	for i, view := range views {
		parts[i] = pluginsdk.NotRead{Under: view, Type: "VIEW_OF", Reason: reason}
	}
	return parts
}
