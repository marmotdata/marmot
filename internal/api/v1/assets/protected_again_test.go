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
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// newProtectedEnv judges what people wrote as the server does.
func newProtectedEnv(t *testing.T) *pageEnv {
	e := newPageEnv(t)
	judged := asset.NewService(asset.NewPostgresRepository(e.db, noRecorder{}), asset.WithProtects(asset.Protects{Label: sensitivity.Protects, ColumnNote: sensitivity.NoteProtects}))
	e.h.assetService = judged
	_, err := e.db.Exec(t.Context(), `INSERT INTO glossary_terms (id, name, definition) VALUES
		('00000000-0000-0000-0000-00000000000a', 'Confidential payroll', 'x'), ('00000000-0000-0000-0000-00000000000b', 'Order', 'x')`)
	require.NoError(t, err)
	return e
}

// madeAgain has a service account make the table by hand and returns what it is told.
func (e *pageEnv) madeAgain(how http.HandlerFunc, method string) string {
	e.t.Helper()
	raw, _ := json.Marshal(byMRN(map[string]any{"tags": []string{"mine"}, "schema": map[string]any{"columns": `[{"name": "total", "type": "int"}]`}}))
	r := httptest.NewRequest(method, "/", bytes.NewReader(raw))
	r = r.WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("00000000-0000-0000-0000-000000000009", "terraform", nil, nil)))
	rec := httptest.NewRecorder()
	how(rec, r)
	require.Less(e.t, rec.Code, 300, rec.Body.String())
	return rec.Body.String()
}

// Whoever makes an item again under the MRN of one that is put away gets what protected it with it, and no word of why.
func TestWhatProtectedAnItemIsOnTheOneMadeAgainByHand(t *testing.T) {
	const about = `INSERT INTO asset_field_annotations (asset_id, field_path, pii, description) VALUES `
	for name, c := range map[string]struct {
		write        string
		tag, onTotal bool
	}{
		"a tag":                         {`INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:user:` + pageAna + `', 'manual', '{"tags": ["restricted-payroll"]}')`, true, false},
		"a term":                        {`INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-00000000000a', 'user')`, true, false},
		"a description":                 {`UPDATE assets SET user_description = 'Confidential, payroll only' WHERE id = $1`, true, false},
		"a column it has":               {about + `($1, 'total', true, NULL)`, false, true},
		"a note on a column it has":     {about + `($1, 'total', false, 'Personal data, payroll')`, false, true},
		"a term on a column it has":     {`INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id) VALUES ($1, '', 'total', '00000000-0000-0000-0000-00000000000a')`, false, true},
		"a column it doesn't have":      {about + `($1, 'payroll', true, NULL)`, true, false},
		"a tag that protects nothing":   {`INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:user:` + pageAna + `', 'manual', '{"tags": ["payroll"]}')`, false, false},
		"a term that protects nothing":  {`INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-00000000000b', 'user')`, false, false},
		"a note that protects nothing":  {about + `($1, 'total', false, 'In pence')`, false, false},
		"an owner that protects nobody": {`INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, '` + pageAna + `')`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, how := range []string{http.MethodPost, http.MethodPut} {
				e := newProtectedEnv(t)
				e.run("old", "new")
				id := e.table("old").ID
				if name == "a term on a column it has" {
					_, err := e.db.Exec(t.Context(), about+`($1, 'total', false, NULL)`, id)
					require.NoError(t, err)
				}
				_, err := e.db.Exec(t.Context(), c.write, id)
				require.NoError(t, err)
				e.run("new")

				handler := e.h.createAsset
				if how == http.MethodPut {
					handler = e.h.upsertByMRN
				}
				told := e.madeAgain(handler, how)
				assert.NotContains(t, told, "payroll")
				made := e.table("old")
				want := []string{"mine"}
				if c.tag {
					want = append(want, "sensitive")
				}
				assert.ElementsMatch(t, want, made.Tags)
				assert.Empty(t, made.UserDescription)
				marks, err := assetdetail.NewStore(e.db).ListFieldAnnotations(t.Context(), made.ID)
				require.NoError(t, err)
				terms, err := e.svc.GetTerms(t.Context(), made.ID)
				require.NoError(t, err)
				assert.Empty(t, terms)
				if c.onTotal {
					require.Len(t, marks, 1)
					assert.Equal(t, "total", marks[0].Path)
					assert.True(t, marks[0].PII)
					assert.Nil(t, marks[0].Description)
					assert.Empty(t, marks[0].Terms)
				} else {
					assert.Empty(t, marks)
				}
				held := sensitivity.Describe(made, terms, marks)
				assert.Equal(t, c.tag || c.onTotal, held.ColumnMarked("total"))

				// Sent once more it is still so, and so it is when its source is back with the words.
				if how == http.MethodPut {
					e.madeAgain(handler, how)
					assert.ElementsMatch(t, want, e.table("old").Tags)
				}
				var away int
				require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM removed_rows WHERE table_name NOT IN ('removed_assets', 'writer')`).Scan(&away))
				assert.Positive(t, away, "what people wrote waits for its source")
				e.run("old", "new")
				require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM removed_rows WHERE table_name NOT IN ('removed_assets', 'writer')`).Scan(&away))
				assert.Zero(t, away)
			}
		})
	}
}

func TestATagThatProtectsComesOffWhenAPersonTakesItOff(t *testing.T) {
	e := newProtectedEnv(t)
	e.run("old", "new")
	e.save(e.table("old").ID, map[string]any{"tags": []string{"raw", "pii"}})
	e.run("new")
	e.madeAgain(e.h.createAsset, http.MethodPost)
	require.Contains(t, e.table("old").Tags, "sensitive")
	id := e.table("old").ID
	e.save(id, map[string]any{"tags": []string{"mine"}})
	require.Contains(t, e.table("old").Tags, "sensitive", "leaving it out of a list takes off nothing somebody else put on")
	_, err := e.svc.RemoveTag(t.Context(), id, "sensitive")
	require.NoError(t, err)
	assert.Equal(t, []string{"mine"}, e.table("old").Tags)
}

// Lineage and events make a stub, which may be read like any asset. When the marks can't be put on it, it is not made.
func TestAStubIsProtectedOrNotMade(t *testing.T) {
	e := newProtectedEnv(t)
	e.run("old", "new")
	e.save(e.table("old").ID, map[string]any{"tags": []string{"raw", "pii"}})
	e.run("new")
	m, name := oldTable, "old"
	stub := asset.CreateInput{Name: &name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, IsStub: true, Writer: "openlineage", Role: asset.RoleReference, CreatedBy: "events"}
	_, err := e.db.Exec(t.Context(), `ALTER TABLE asset_contributions ADD CONSTRAINT none_of_ui CHECK (writer <> 'ui') NOT VALID`)
	require.NoError(t, err)
	_, err = e.h.assetService.Create(t.Context(), stub)
	require.Error(t, err)
	var there int
	require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM assets WHERE mrn = $1`, m).Scan(&there))
	require.Zero(t, there)
	_, err = e.db.Exec(t.Context(), `ALTER TABLE asset_contributions DROP CONSTRAINT none_of_ui`)
	require.NoError(t, err)
	made, err := e.h.assetService.Create(t.Context(), stub)
	require.NoError(t, err)
	assert.Contains(t, made.Tags, "sensitive")
}
