package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/land"
)

// Land tells which places the assets of the catalog lie in.
type Land interface {
	Overview(ctx context.Context, viewer auth.Principal) (*land.Overview, error)
}

// placesLine lists the largest places, each with what makes it one, as a word that names begin with is no title.
func (tc *ToolContext) placesLine(ctx context.Context) string {
	if tc.land == nil {
		return ""
	}
	o, err := tc.land.Overview(ctx, tc.principal)
	if err != nil {
		log.Warn().Err(err).Msg("MCP discover_data could not read the places of the catalog")
		return ""
	}
	if len(o.Places) == 0 {
		return ""
	}
	made := map[string]string{"product": "data product", "container": "container", "word": "names that begin with it"}
	parts := make([]string, 0, len(o.Places)+1)
	for _, p := range o.Places {
		parts = append(parts, fmt.Sprintf("%s (%s) %d", named(p.Name), made[p.Rule], p.Things))
	}
	if o.More.Places > 0 {
		parts = append(parts, fmt.Sprintf("and %d others with %d", o.More.Places, o.More.Things))
	}
	line := "\nBy place: " + strings.Join(parts, ", ") + "."
	if o.Unsorted > 0 {
		line += fmt.Sprintf(" %d are in no place.", o.Unsorted)
	}
	return line
}
