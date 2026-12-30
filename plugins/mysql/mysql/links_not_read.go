package mysql

import (
	"context"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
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

// viewsWithoutSQL names the views whose SQL the login may not read, so that Marmot keeps the links earlier runs read from it. By the type of link Marmot tells of it only while it keeps some, so a login that never had SHOW VIEW gets no warning on every run.
func viewsWithoutSQL(ctx context.Context, assets []pluginsdk.Asset, definitions map[string]string) []pluginsdk.NotRead {
	var parts []pluginsdk.NotRead
	for _, a := range assets {
		name, _ := a.Metadata["table_name"].(string)
		if a.MRN != nil && a.Type == "View" && definitions[name] == "" {
			parts = append(parts, pluginsdk.NotRead{Under: *a.MRN, Type: "DEPENDS_ON"})
		}
	}
	if len(parts) == 0 {
		return nil
	}
	reason := fmt.Sprintf("The SQL of %d views can't be read with this login; grant SHOW VIEW to link them.", len(parts))
	if len(parts) == 1 {
		reason = "The SQL of 1 view can't be read with this login; grant SHOW VIEW to link it."
	}
	log.Info().Msg(reason)
	// A Marmot that can't keep links would fail the run for them
	if !pluginsdk.AcceptsNotRead(ctx) {
		return nil
	}
	for i := range parts {
		parts[i].Reason = reason
	}
	return parts
}
