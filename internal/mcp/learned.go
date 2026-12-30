package mcp

import (
	"context"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/learned"
)

// Learned tells what Marmot worked out by itself.
type Learned interface {
	Of(ctx context.Context, viewer auth.Principal, person bool) (*learned.Learned, error)
}

// learnedLine says what Marmot worked out by itself in the caller's own numbers, or nothing where that can't be read.
func (tc *ToolContext) learnedLine(ctx context.Context) string {
	if tc.learned == nil {
		return ""
	}
	// Never with guesses, as a model reads this
	known, err := tc.learned.Of(ctx, tc.principal, false)
	if err != nil {
		log.Warn().Err(err).Msg("MCP could not read what was learned")
		return ""
	}
	return strings.Join(append([]string{known.Said()}, known.Named(named)...), "\n- ")
}
