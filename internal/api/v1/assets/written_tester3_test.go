package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

func TestTester3_TheSourcesTagComesOffAKeptAssetOnItsPage(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	e.save(id, map[string]any{"user_description": "Refunds are left out"})
	e.leave("old")
	e.save(id, map[string]any{"tags": []string{}})
	assert.Empty(t, e.table("old").Tags, "nothing sends the tag any more, the page shows it gone and a reload brings it back")
}

// upsert is Terraform or a script with Ana's API key, which sends the whole asset by its MRN.
func (e *pageEnv) upsert(metadata map[string]any) {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]any{"mrn": "mrn://asset/table/postgresql/wh.raw.old", "name": "old", "type": "Table", "providers": []string{"PostgreSQL"}, "metadata": metadata})
	r := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(raw))
	r = r.WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: pageAna, Username: "ana", Name: "Ana"})))
	rec := httptest.NewRecorder()
	e.h.upsertByMRN(rec, r)
	require.Less(e.t, rec.Code, 300, rec.Body.String())
}

func TestTester3_AKeptAssetSentWithAPersonsKeyIsDescribedAgain(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	e.save(e.table("old").ID, map[string]any{"user_description": "Refunds are left out"})
	e.leave("old")
	e.upsert(map[string]any{"env": "prod", "tier": "1"})
	e.upsert(map[string]any{"env": "prod"})
	assert.Equal(t, map[string]any{"env": "prod"}, e.table("old").Metadata, "a key taken out of the configuration stays, and so does what the old source sent")
}

func TestTester3_AnAssetManagedWithAPersonsKeyIsNotCalledUndescribed(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	e.upsert(map[string]any{"env": "prod"})
	assert.Empty(t, e.run("new"), "Terraform still sends it, and the run says no source describes it")
}
