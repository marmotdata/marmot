//go:build !evalstack || production

package mcp

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

func TestNoCallerIsTakenForTheAssistant(t *testing.T) {
	if origin.IsAssistant(asker(t.Context())) {
		t.Fatal("a caller from the network is taken for the assistant")
	}
	if !origin.IsAssistant(asker(origin.WithAssistant(t.Context()))) {
		t.Fatal("the assistant is not taken for itself")
	}
}
