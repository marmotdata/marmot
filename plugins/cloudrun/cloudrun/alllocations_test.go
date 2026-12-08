package cloudrun

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	run "google.golang.org/api/run/v2"
)

// specAPI answers as the Cloud Run Admin API documents: the services parent "cannot be the \"-\" wildcard" (v2 projects.locations.services.list), and the project's regions come from v1 projects.locations.list.
type specAPI struct {
	mu    sync.Mutex
	paths []string
}

func (f *specAPI) start(t *testing.T) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()

		switch r.URL.Path {
		case "/v2/projects/acme/locations/-/services":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Location '-' is not a valid location for listing services.","status":"INVALID_ARGUMENT"}}`))
		case "/v1/projects/acme/locations":
			writeJSON(w, map[string]any{"locations": []map[string]any{
				{"name": "projects/acme/locations/europe-west1", "locationId": "europe-west1"},
				{"name": "projects/acme/locations/us-central1", "locationId": "us-central1"},
			}})
		case "/v2/projects/acme/locations/europe-west1/services":
			writeJSON(w, &run.GoogleCloudRunV2ListServicesResponse{Services: []*run.GoogleCloudRunV2Service{checkoutService()}})
		case "/v2/projects/acme/locations/us-central1/services":
			writeJSON(w, &run.GoogleCloudRunV2ListServicesResponse{Services: []*run.GoogleCloudRunV2Service{{Name: serviceName("us-central1", "billing-api")}}})
		case "/v2/projects/acme/locations/europe-west1/jobs", "/v2/projects/acme/locations/us-central1/jobs":
			writeJSON(w, &run.GoogleCloudRunV2ListJobsResponse{})
		default:
			http.Error(w, `{"error":{"code":404,"message":"not found"}}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// With no regions configured every region is documented as scanned, so when Cloud Run refuses the wildcard parent the plugin must list the project's regions and read each one.
func TestDiscover_ListsEveryRegionWhenTheWildcardIsRefused(t *testing.T) {
	fake := &specAPI{}
	config := pluginsdk.RawConfig{"project_id": testProject, "endpoint": fake.start(t), "disable_auth": true}

	result, err := (&Source{}).Discover(t.Context(), config)
	require.NoError(t, err)

	var names []string
	for _, asset := range result.Assets {
		names = append(names, *asset.Name)
	}
	assert.ElementsMatch(t, []string{"europe-west1/checkout-api", "us-central1/billing-api"}, names)
	for _, path := range fake.paths {
		assert.False(t, strings.Contains(path, "/locations/-/jobs"), "jobs were listed under the wildcard after Cloud Run refused it for services: %s", path)
	}
}
