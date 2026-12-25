package mcp

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/stretchr/testify/assert"
)

func TestADraftDoesNotSayThatItReplaces(t *testing.T) {
	for _, state := range []knowledge.State{knowledge.StatePending, knowledge.StateHistorical, knowledge.StateCurrent} {
		var b strings.Builder
		writeWarnings(t.Context(), &b, "x", &knowledge.Entry{State: state, Supersedes: &knowledge.AssetRef{ID: "old", Name: "Use Kafka"}})
		assert.Equal(t, state != knowledge.StatePending, strings.Contains(b.String(), "Replaces Use Kafka"), state)
	}
}
