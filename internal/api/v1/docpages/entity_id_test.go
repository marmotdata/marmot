package docpages

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEntityIDOf_ReadsThePathOrTheQuery(t *testing.T) {
	mrn := "mrn://table/postgres/db.orders"
	cases := map[string]string{
		"/api/v1/docs/entity/asset/mrn%3A%2F%2Ftable%2Fpostgres%2Fdb.orders/pages":           mrn,
		"/api/v1/docs/entity/asset/pages?entity_id=mrn%3A%2F%2Ftable%2Fpostgres%2Fdb.orders": mrn,
		"/api/v1/docs/entity/asset/pages":                                                    "",
	}
	for target, want := range cases {
		var got string
		var err error
		mux := http.NewServeMux()
		read := func(_ http.ResponseWriter, r *http.Request) { got, err = entityIDOf(r) }
		mux.HandleFunc("/api/v1/docs/entity/{entityType}/{entityId}/pages", read)
		mux.HandleFunc("/api/v1/docs/entity/{entityType}/pages", read)
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
		assert.Equal(t, want, got, target)
		assert.Equal(t, want == "", err != nil, target)
	}
}
