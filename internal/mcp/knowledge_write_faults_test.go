package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type noAssets struct{ asset.Service }

func (noAssets) GetByMRN(context.Context, string) (*asset.Asset, error) {
	return nil, asset.ErrAssetNotFound
}

// A preview the user is asked to approve is one that can be saved.
func TestAKnowledgePreviewSaysWhatTheSaveWouldRefuse(t *testing.T) {
	args := CreateKnowledgeInput{Kind: "runbook", Title: "Restart\nthe loader", Summary: "Get it going.", Writeup: "1. Restart it."}
	in := notes.CreateInput{Kind: args.Kind, Title: args.Title, Summary: args.Summary, Content: args.Writeup}
	_, refused := in.Prepare()
	require.Error(t, refused)
	tc := &ToolContext{principal: stubPrincipal{permissions: map[string]bool{"assets:manage": true}}, assetService: noAssets{}, knowledgeService: stubKnowledge{}, docsService: stubDocs{}, notes: stubNotes{}, previewKey: []byte("key")}
	res, _, err := tc.createKnowledge(context.Background(), nil, args)
	require.NoError(t, err)
	assert.NotContains(t, res.Content[0].(*mcpsdk.TextContent).Text, "ask whether to save it", "saving it fails with: %v", refused)
}
