//go:build !evalstack || production

package mcp

import "context"

// asker is the context a caller's tools run in. Only the Marmot that the evals start for themselves, built with the tag evalstack, takes a caller for the assistant.
func asker(ctx context.Context) context.Context { return ctx }
