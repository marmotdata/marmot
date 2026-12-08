package markdown

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func toolRequest(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: "task_run:3f1c"}
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func TestReadEntrySource(t *testing.T) {
	root := copyHandbook(t)
	// Built at run time so no credential-shaped fixture sits in the repository.
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	staging := "---\nkind: fact\nquestion: When is staging reset?\n---\n# Staging resets\n\nEvery Sunday at 02:00 with key " + key + ".\n"
	writeFile(t, root, "facts/staging.md", staging)
	writeFile(t, root, "library/thing.md", "---\nkind: guide\n---\n# Library page\n")
	writeFile(t, root, ".env", "TOKEN=x")
	writeFile(t, root, "diagram.png", "PNG")
	config := pluginsdk.RawConfig{"path": root, "exclude": []any{"library/**"}}
	s := &Source{}
	ctx := context.Background()

	res, err := s.ExecuteTool(ctx, config, toolRequest(toolReadEntrySource, map[string]any{"path": "facts/staging.md"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out sourceRead
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Contains(t, out.Content, "with key REDACTED.")
	assert.Equal(t, 1, out.Redactions)
	assert.Equal(t, revisionOf([]byte(staging)), out.Revision, "the revision of the raw file")
	assert.Equal(t, backendLocal, out.Backend)

	raw, err := os.ReadFile(filepath.Join(root, "runbooks", "restart-kafka.md")) //nolint:gosec // test fixture
	require.NoError(t, err)
	res, err = s.ExecuteTool(ctx, config, toolRequest(toolReadEntrySource, map[string]any{"path": "runbooks/restart-kafka.md"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, string(raw), out.Content)

	for path, code := range map[string]codes.Code{
		"library/thing.md":        codes.PermissionDenied, // excluded
		"diagram.png":             codes.PermissionDenied, // not included
		"runbooks/missing.md":     codes.NotFound,
		"../outside/somewhere.md": codes.InvalidArgument,
	} {
		_, err := s.ExecuteTool(ctx, config, toolRequest(toolReadEntrySource, map[string]any{"path": path}))
		assert.Equal(t, code, status.Code(err), "%s: %v", path, err)
	}
	_, err = s.ExecuteTool(ctx, config, toolRequest(toolReadEntrySource, map[string]any{"path": ".env"}))
	assert.Error(t, err, "a hidden or credentials file is never read")

	_, err = s.PlanTool(ctx, config, toolRequest(toolReadEntrySource, map[string]any{"path": "facts/staging.md"}))
	assert.Error(t, err, "a read has nothing to plan")
}
