package azureblob

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFailedRequestDoesNotNameTheSignature(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(srv.Close)
	for name, call := range map[string]func(context.Context, *Source) error{
		"list":  func(ctx context.Context, s *Source) error { _, err := s.discoverContainers(ctx); return err },
		"count": func(ctx context.Context, s *Source) error { _, err := s.countBlobs(ctx, "c"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &Source{config: &Config{ConnectionString: "BlobEndpoint=" + srv.URL + "/acct;SharedAccessSignature=sv=2024-01-01&sig=SECRETSIG"}}
			var err error
			s.client, err = s.createClient(t.Context())
			require.NoError(t, err)
			err = call(t.Context(), s)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "SECRETSIG")
		})
	}
}
