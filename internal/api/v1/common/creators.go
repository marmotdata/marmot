package common

import (
	"context"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// ForReader gives assets as the reader of an answer may have them. A visitor does not see who created them, and neither a visitor nor Ask Marmot, which passes on what it reads, sees the keys that somebody turned off. Others get the metadata as its sources sent it, since a list written back without a key would become that person's own. It changes the assets, so give it ones that were read for this answer.
func ForReader(ctx context.Context, measured *tablefacts.Reader, assets ...*asset.Asset) []*asset.Asset {
	p, _ := PrincipalFromContext(ctx)
	visitor := IsVisitor(p)
	if visitor {
		for _, a := range assets {
			if a != nil {
				a.CreatedBy = ""
			}
		}
	}
	if !visitor && !origin.IsAssistant(ctx) {
		return assets
	}
	told, err := measured.Told(ctx, assets...)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read what was turned off of tables")
	}
	return told
}
