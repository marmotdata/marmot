package common

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// HideCreators takes who created each asset off it when the reader is a visitor. It changes the assets, so give it ones that were read for this answer.
func HideCreators(ctx context.Context, assets ...*asset.Asset) {
	if p, _ := PrincipalFromContext(ctx); !IsVisitor(p) {
		return
	}
	for _, a := range assets {
		if a != nil {
			a.CreatedBy = ""
		}
	}
}
