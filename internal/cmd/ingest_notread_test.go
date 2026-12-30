package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// partSource could not read one node, and fails as a plugin does when nobody would keep that node.
type partSource struct{}

func (partSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (partSource) Discover(ctx context.Context, _ plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	const reason = "The node pve2 is off."
	if !pluginsdk.AcceptsNotRead(ctx) {
		return nil, errors.New(reason)
	}
	return &plugin.DiscoveryResult{NotRead: []plugin.NotRead{{Under: "mrn://asset/node/proxmox/pve2", Reason: reason}}}, nil
}

func TestIngest_AcceptsUnreadPartsOnlyFromAServerThatKeepsThem(t *testing.T) {
	for name, keeps := range map[string]bool{"a server that keeps them": true, "an older server": false} {
		t.Run(name, func(t *testing.T) {
			var batches []BatchCreateRequest
			var completed []CompleteRunRequest
			mux := http.NewServeMux()
			mux.HandleFunc(apiRunsStart, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(plugin.Run{RunID: "run-1", KeepsNotRead: keeps})
			})
			mux.HandleFunc(apiRunsRenew, func(http.ResponseWriter, *http.Request) {})
			mux.HandleFunc(apiRunsComplete, func(w http.ResponseWriter, r *http.Request) {
				var req CompleteRunRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				completed = append(completed, req)
				_ = json.NewEncoder(w).Encode(map[string]string{})
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				var req BatchCreateRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				batches = append(batches, req)
				_ = json.NewEncoder(w).Encode(BatchCreateResponse{Warnings: []string{"The node pve2 is off."}})
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			client, err := newAPIClient(server.URL, "token", true)
			require.NoError(t, err)

			err = ingestSource(context.Background(), client, &Summary{}, "lab", "proxmox", pluginsdk.Meta{ID: "proxmox"}, partSource{}, plugin.RawPluginConfig{})

			require.Len(t, completed, 1)
			if !keeps {
				require.Error(t, err)
				assert.Empty(t, batches, "a batch would remove what was not read")
				assert.Equal(t, plugin.StatusFailed, completed[0].Status)
				return
			}
			require.NoError(t, err)
			require.Len(t, batches, 1)
			assert.Equal(t, "mrn://asset/node/proxmox/pve2", batches[0].NotRead[0].Under)
			assert.Equal(t, plugin.StatusCompleted, completed[0].Status)
			assert.Equal(t, []string{"The node pve2 is off."}, completed[0].Summary.Warnings)
		})
	}
}

// marmot plugins dev --docker discovers inside the container, where the plugin is told that unread parts are kept, and only then starts the run on the server.
func TestDevInDockerNeverSendsUnreadPartsToAnOlderServer(t *testing.T) {
	batches := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case apiRunsStart:
			_ = json.NewEncoder(w).Encode(plugin.Run{RunID: "run-1"})
		case apiRunsAssetsBatch:
			batches++
			_ = json.NewEncoder(w).Encode(BatchCreateResponse{})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	client, err := newAPIClient(server.URL, "token", true)
	require.NoError(t, err)
	name, mrn := "pve1", "mrn://asset/node/proxmox/pve1"
	discovered := &plugin.DiscoveryResult{
		Assets:  []asset.Asset{{Name: &name, MRN: &mrn, Type: "node", Providers: []string{"Proxmox"}}},
		NotRead: []plugin.NotRead{{Under: "mrn://asset/node/proxmox/pve2", Reason: "The node pve2 is off."}},
	}
	err = ingestSource(context.Background(), client, &Summary{}, "lab", "proxmox", pluginsdk.Meta{ID: "proxmox"}, resultSource{discovered}, plugin.RawPluginConfig{})
	assert.Error(t, err)
	assert.Zero(t, batches, "an older server ignores not_read and withdraws pve2")
}
