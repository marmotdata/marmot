//go:build evalstack && !production

package mcp

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

// asker takes every caller for the assistant. The evals run the assistant in a process of their own and reach this Marmot over the network, where it would be answered as any client is and its model would read what it never does in the product. It holds for the tools alone, once the caller has signed in.
func asker(ctx context.Context) context.Context { return origin.WithAssistant(ctx) }
