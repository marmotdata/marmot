package vertexai

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	assert.Empty(t, discoverWith(t, fullFake()).NotRead)

	fake := fullFake()
	refused := func(w http.ResponseWriter, r *http.Request) {
		for _, kind := range []string{"/endpoints", "/datasets", "/featureGroups", "/pipelineJobs"} {
			if strings.HasSuffix(r.URL.Path, kind) {
				http.Error(w, `{"error":{"code":403,"message":"permission denied"}}`, http.StatusForbidden)
				return
			}
		}
		fake.serve(w, r)
	}
	server := httptest.NewServer(http.HandlerFunc(refused))
	t.Cleanup(server.Close)

	result := discoverWith(t, fake, func(raw pluginsdk.RawConfig) { raw["endpoint"], raw["include_pipeline_jobs"] = server.URL, true })
	kinds := map[string]int{}
	for _, n := range result.NotRead {
		assert.Empty(t, n.Under)
		kinds[n.Type]++
	}
	assert.Equal(t, map[string]int{"Endpoint": 1, "Dataset": 2, "Job": 1}, kinds)
}
