package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

// fixedSource is a plugin whose discovery returns the result it holds.
type fixedSource struct{ result plugin.DiscoveryResult }

func (fixedSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (s fixedSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	result := s.result
	return &result, nil
}

// ingestFixed runs a plugin that discovers result through the CLI against a fake server, and returns the batches the server received and the runs it was told were complete.
func ingestFixed(t *testing.T, id string, result plugin.DiscoveryResult) ([]BatchCreateRequest, []CompleteRunRequest) {
	t.Helper()
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: id}, fixedSource{result: result})

	var (
		mu        sync.Mutex
		batches   []BatchCreateRequest
		completed []CompleteRunRequest
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case apiRunsStart:
			_ = json.NewEncoder(w).Encode(plugin.Run{ID: "11111111-1111-1111-1111-111111111111", RunID: "run-1"})
		case apiRunsAssetsBatch:
			var req BatchCreateRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			batches = append(batches, req)
			_ = json.NewEncoder(w).Encode(BatchCreateResponse{Glossary: &GlossaryResult{TermsCreated: len(req.GlossaryTerms)}})
		case apiRunsComplete:
			var req CompleteRunRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			completed = append(completed, req)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "completed"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "token", true)
	require.NoError(t, err)

	require.NoError(t, executeRun(context.Background(), plugin.SourceRun{id: plugin.RawPluginConfig{}}, client, &Summary{}, plugin.Config{Name: "pipeline-" + id}))
	mu.Lock()
	defer mu.Unlock()
	return batches, completed
}

// A glossary-only plugin finds no assets, and its terms still reach the server, as they do from a scheduled run.
func TestIngest_SendsTermsWhenThereAreNoAssets(t *testing.T) {
	batches, completed := ingestFixed(t, "cli-glossary-only", plugin.DiscoveryResult{
		GlossaryTerms: []plugin.GlossaryTerm{{Name: "Revenue", Definition: "Income from sales.", RelatedTerms: []string{"Margin"}, AssetMRNs: []string{"mrn://asset/table/postgresql/shop.public.orders"}}},
	})

	require.Len(t, batches, 1)
	assert.Empty(t, batches[0].Assets)
	require.Len(t, batches[0].GlossaryTerms, 1)
	assert.Equal(t, "Revenue", batches[0].GlossaryTerms[0].Name)
	assert.Equal(t, []string{"Margin"}, batches[0].GlossaryTerms[0].RelatedTerms)
	assert.Equal(t, []string{"mrn://asset/table/postgresql/shop.public.orders"}, batches[0].GlossaryTerms[0].AssetMRNs)
	require.Len(t, completed, 1)
	assert.Equal(t, plugin.StatusCompleted, completed[0].Status)
	require.NotNil(t, completed[0].Summary)
	assert.Equal(t, 1, completed[0].Summary.GlossaryTermsCreated)
}

// Lineage and documentation without assets are sent too.
func TestIngest_SendsLineageAndDocsWhenThereAreNoAssets(t *testing.T) {
	batches, _ := ingestFixed(t, "cli-lineage-only", plugin.DiscoveryResult{
		Lineage:       []lineage.LineageEdge{{Source: "mrn://asset/table/postgresql/a", Target: "mrn://asset/table/postgresql/b", Type: "DEPENDS_ON"}},
		Documentation: []assetdocs.Documentation{{MRN: "mrn://asset/table/postgresql/a", Content: "# A", Source: "readme"}},
	})

	require.Len(t, batches, 1)
	assert.Len(t, batches[0].Lineage, 1)
	assert.Len(t, batches[0].Documentation, 1)
}

// A successful run that finds nothing at all still sends its empty batch, as a scheduled run processes its empty result, so the server withdraws what the pipeline described before.
func TestIngest_SendsAnEmptyBatchAfterASuccessfulEmptyRun(t *testing.T) {
	batches, completed := ingestFixed(t, "cli-empty", plugin.DiscoveryResult{})

	require.Len(t, batches, 1)
	assert.Empty(t, batches[0].Assets)
	assert.Empty(t, batches[0].GlossaryTerms)
	require.Len(t, completed, 1)
	assert.Equal(t, plugin.StatusCompleted, completed[0].Status)
}
