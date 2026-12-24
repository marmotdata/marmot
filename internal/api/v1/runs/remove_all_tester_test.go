package runs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Bob names his own run and Ana's pipeline, or a run that isn't there.
func TestTester_RemoveAllUnderAnotherPipelinesNames(t *testing.T) {
	e := newBatchEnv(t)
	code, _ := e.postAs(t, "ana", "user:ana", "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)
	ctx := context.Background()
	send := func(caller, runID, pipeline, source string) int {
		body := fmt.Sprintf(`{"remove_all":true,"read_in_full":true,"run_id":%q,"pipeline_name":%q,"source_name":%q}`, runID, pipeline, source)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/assets/batch", strings.NewReader(body))
		req = req.WithContext(context.WithValue(ctx, common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: caller})))
		rec := httptest.NewRecorder()
		e.handler.batchCreateAssets(rec, req)
		t.Logf("%s %s/%s: %d %s", caller, pipeline, source, rec.Code, rec.Body.String())
		return rec.Code
	}
	for _, names := range [][2]string{{"mine", "postgresql"}, {"warehouse", "files"}, {"mine", "files"}, {"warehouse", "postgresql"}} {
		run, err := e.runs.StartRunAs(ctx, names[0], names[1], "bob", "user:bob", plugin.RawPluginConfig{})
		require.NoError(t, err)
		send("bob", run.RunID, "warehouse", "postgresql")
		assert.True(t, e.exists(t, ordersMRN), "%v", names)
		assert.Equal(t, http.StatusForbidden, send("ana", run.RunID, "warehouse", "postgresql"))
	}
	assert.Equal(t, http.StatusNotFound, send("bob", "no-such-run", "warehouse", "postgresql"))
	assert.True(t, e.exists(t, ordersMRN))
}
