package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// endZone answers the confirmation and returns what the server was asked, in order.
func endZone(t *testing.T, zone, answer string) []string {
	t.Helper()
	stdin, feed, err := os.Pipe()
	require.NoError(t, err)
	_, err = feed.WriteString(answer + "\n")
	require.NoError(t, err)
	require.NoError(t, feed.Close())
	before := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = before; _ = stdin.Close() }()

	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case apiRunsStart:
			var req StartRunRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			sent, _ := req.Config["zone"].(string)
			asked = append(asked, "start "+req.PipelineName+" "+req.SourceName+" zone="+sent)
			_ = json.NewEncoder(w).Encode(plugin.Run{RunID: "run-" + req.SourceName})
		case apiRunsRenew:
		case apiRunsAssetsBatch:
			var req BatchCreateRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Empty(t, req.Assets)
			assert.Empty(t, req.NotRead)
			asked = append(asked, "empty "+req.RunID)
			_ = json.NewEncoder(w).Encode(BatchCreateResponse{StaleEntitiesRemoved: []string{"mrn://asset/bucket/s3/x"}})
		case apiRunsComplete:
			var req CompleteRunRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, plugin.StatusCompleted, req.Status)
			asked = append(asked, "complete "+req.RunID)
			_ = json.NewEncoder(w).Encode(map[string]string{})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "token", true)
	require.NoError(t, err)

	config := plugin.Config{Name: "lab", Runs: []plugin.SourceRun{
		{"s3": plugin.RawPluginConfig{"zone": "work"}}, {"s3": plugin.RawPluginConfig{}}, {"kafka": plugin.RawPluginConfig{}},
	}}
	require.NoError(t, runDestroyZone(context.Background(), config, client, zone))
	return asked
}

func TestDestroyZone_EndsEachSourceOnceUnderThatZoneOnly(t *testing.T) {
	for _, zone := range []string{"home", ""} {
		assert.Equal(t, []string{
			"start lab kafka zone=" + zone, "empty run-kafka", "complete run-kafka",
			"start lab s3 zone=" + zone, "empty run-s3", "complete run-s3",
		}, endZone(t, zone, "y"))
	}
}

func TestDestroyZone_AsksFirst(t *testing.T) {
	assert.Empty(t, endZone(t, "home", "n"))
}
