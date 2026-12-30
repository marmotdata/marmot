package glossary

import (
	"context"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/glossary"
)

// hideCreators takes who created each term off it when the reader is a visitor. The owners stay, since they are who to ask.
func hideCreators(ctx context.Context, terms ...*glossary.GlossaryTerm) {
	if p, _ := common.PrincipalFromContext(ctx); !common.IsVisitor(p) {
		return
	}
	for _, t := range terms {
		if t != nil {
			t.CreatedBy, t.CreatedByName = nil, nil
		}
	}
}
