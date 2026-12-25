//go:build evalstack && !production

package mcp

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

func TestTheEvalsAreAnsweredAsTheAssistantIs(t *testing.T) {
	if !origin.IsAssistant(asker(t.Context())) {
		t.Fatal("the evals' Marmot answers them as an outside client")
	}
}
