package elasticsearch

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// breaksOnPartitions finds nothing, and breaks at the second question for partitioned tables, the one made beside the search.
type breaksOnPartitions struct{ asked atomic.Int32 }

func (b *breaksOnPartitions) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	if strings.Contains(string(body), `{"term":{"partitioned":true}}`) && b.asked.Add(1) == 2 {
		panic("orders_2026")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"hits":{"total":{"value":0},"hits":[]}}`))}, nil
}

func TestLookingForPartitionsThatPanicsEndsOnlyTheSearch(t *testing.T) {
	es, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{"http://search.invalid"}, Transport: &breaksOnPartitions{}}})
	require.NoError(t, err)
	_, _, _, err = (&Client{es: es, index: "marmot"}).Search(t.Context(), search.Filter{Query: "ordres"})
	assert.ErrorIs(t, err, fault.Err)
}
