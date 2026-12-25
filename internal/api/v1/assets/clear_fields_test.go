package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Clearing an asset's description, schema or links takes away what the caller wrote and never what another person did, nor what a pipeline did apart from its links, and a request that can take nothing away is refused rather than answered as done.
func TestUpdateClearsWhatTheCallerWrote(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	h := &Handler{assetService: svc}
	ctx := context.Background()
	const pipeline = "run:nightly/postgresql"
	accounts := map[string]string{}
	for _, name := range []string{"ana", "ben"} {
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO service_accounts (name) VALUES ($1) RETURNING id::text`, name).Scan(&id))
		accounts[name] = id
	}

	send := func(t *testing.T, caller, id string, body map[string]any) (int, string) {
		t.Helper()
		data, err := json.Marshal(body)
		require.NoError(t, err)
		principal := auth.NewServiceAccountPrincipal(accounts[caller], caller, nil, nil)
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assets/"+id, bytes.NewReader(data)).
			WithContext(context.WithValue(ctx, common.PrincipalContextKey, principal))
		r.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		if id == "by-mrn" {
			h.upsertByMRN(rec, r)
		} else {
			h.updateAsset(rec, r)
		}
		return rec.Code, rec.Body.String()
	}
	fields := func(text string) asset.ContributionFields {
		return asset.ContributionFields{Description: &text, Schema: map[string]string{"columns": text}, ExternalLinks: []asset.ExternalLink{{Name: text, URL: "https://docs.example.com"}}}
	}
	create := func(t *testing.T, name string) *asset.Asset {
		t.Helper()
		mrn := "mrn://asset/table/postgresql/" + name
		a, err := svc.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
		require.NoError(t, err)
		return a
	}
	contribute := func(t *testing.T, id, writer, role, text string) {
		t.Helper()
		_, err := svc.Contribute(ctx, id, writer, role, fields(text), true)
		require.NoError(t, err)
	}
	requireSays := func(t *testing.T, id, text string) {
		t.Helper()
		a, err := svc.Get(ctx, id)
		require.NoError(t, err)
		if text == "" {
			assert.Nil(t, a.Description)
			assert.Empty(t, a.Schema)
			assert.Empty(t, a.ExternalLinks)
			return
		}
		want := fields(text)
		assert.Equal(t, want.Description, a.Description)
		assert.Equal(t, want.Schema, a.Schema)
		assert.Equal(t, want.ExternalLinks, a.ExternalLinks)
	}
	// Decided on 2026-12-25: a person may take off the links a pipeline sends, and they stay off.
	requireSaysWithoutLinks := func(t *testing.T, id, text string) {
		t.Helper()
		a, err := svc.Get(ctx, id)
		require.NoError(t, err)
		want := fields(text)
		assert.Equal(t, want.Description, a.Description)
		assert.Equal(t, want.Schema, a.Schema)
		assert.Empty(t, a.ExternalLinks)
	}
	written := func(text string) map[string]any {
		f := fields(text)
		return map[string]any{"description": f.Description, "schema": f.Schema, "external_links": f.ExternalLinks}
	}
	empty := map[string]any{"description": "", "schema": map[string]any{}, "external_links": []any{}}

	t.Run("nobody else wrote them", func(t *testing.T) {
		a := create(t, "orders")
		code, body := send(t, "ana", a.ID, written("Ana"))
		require.Equal(t, http.StatusOK, code, body)
		requireSays(t, a.ID, "Ana")

		code, body = send(t, "ana", a.ID, empty)
		require.Equal(t, http.StatusOK, code, body)
		requireSays(t, a.ID, "")

		code, body = send(t, "ana", a.ID, empty)
		require.Equal(t, http.StatusOK, code, "clearing what is empty already is done: "+body)

		_, err := svc.AddTag(ctx, a.ID, "finance")
		require.NoError(t, err)
		requireSays(t, a.ID, "")

		contribute(t, a.ID, pipeline, asset.RoleNative, "Pipeline")
		requireSays(t, a.ID, "Pipeline")
	})

	t.Run("a pipeline wrote them too", func(t *testing.T) {
		a := create(t, "refunds")
		contribute(t, a.ID, pipeline, asset.RoleNative, "Pipeline")
		code, body := send(t, "ana", a.ID, written("Ana"))
		require.Equal(t, http.StatusOK, code, body)
		requireSays(t, a.ID, "Ana")

		code, body = send(t, "ana", a.ID, empty)
		require.Equal(t, http.StatusOK, code, body)
		requireSaysWithoutLinks(t, a.ID, "Pipeline")

		code, body = send(t, "ana", a.ID, map[string]any{"description": "", "tags": []string{"finance"}})
		assert.Equal(t, http.StatusConflict, code, body)
		requireSaysWithoutLinks(t, a.ID, "Pipeline")
		got, err := svc.Get(ctx, a.ID)
		require.NoError(t, err)
		assert.Empty(t, got.Tags, "a refused request changes nothing")
	})

	t.Run("another person wrote them", func(t *testing.T) {
		a := create(t, "payments")
		code, body := send(t, "ana", a.ID, written("Ana"))
		require.Equal(t, http.StatusOK, code, body)
		code, body = send(t, "ben", a.ID, empty)
		assert.Equal(t, http.StatusConflict, code, body)
		assert.Contains(t, body, "description, schema and external links")
		requireSays(t, a.ID, "Ana")
	})

	t.Run("one field only", func(t *testing.T) {
		a := create(t, "invoices")
		code, body := send(t, "ana", a.ID, written("Ana"))
		require.Equal(t, http.StatusOK, code, body)
		code, body = send(t, "ana", a.ID, map[string]any{"schema": map[string]any{}, "description": nil})
		require.Equal(t, http.StatusOK, code, body)
		got, err := svc.Get(ctx, a.ID)
		require.NoError(t, err)
		assert.Equal(t, "Ana", *got.Description)
		assert.Empty(t, got.Schema)
		assert.Len(t, got.ExternalLinks, 1)
	})

	t.Run("nobody owns them any more", func(t *testing.T) {
		userID := "7d0d5c1e-2f43-4c55-9a53-0f3f5d0c6a11"
		_, err := db.Exec(ctx, `INSERT INTO users (id, username, name) VALUES ($1, 'cleo', 'Cleo')`, userID)
		require.NoError(t, err)
		accountID := "7d0d5c1e-2f43-4c55-9a53-0f3f5d0c6a12"
		_, err = db.Exec(ctx, `INSERT INTO service_accounts (id, name) VALUES ($1, 'loader')`, accountID)
		require.NoError(t, err)

		legacy := create(t, "legacy")
		contribute(t, legacy.ID, "legacy", asset.RoleManual, "Legacy")
		person := create(t, "person")
		contribute(t, person.ID, "api:user:"+userID, asset.RoleManual, "Cleo")
		account := create(t, "account")
		contribute(t, account.ID, "api:service_account:"+accountID, asset.RoleManual, "Loader")

		for _, a := range []*asset.Asset{person, account} {
			code, body := send(t, "ana", a.ID, empty)
			require.Equal(t, http.StatusConflict, code, "the writer still exists: "+body)
		}
		_, err = db.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `UPDATE service_accounts SET deleted_at = NOW() WHERE id = $1`, accountID)
		require.NoError(t, err)

		covered := create(t, "covered")
		contribute(t, covered.ID, pipeline, asset.RoleNative, "Pipeline")
		contribute(t, covered.ID, "legacy", asset.RoleManual, "Legacy")
		requireSays(t, covered.ID, "Legacy")
		code, body := send(t, "ana", covered.ID, empty)
		require.Equal(t, http.StatusOK, code, "a pipeline's value underneath does not keep it: "+body)
		requireSaysWithoutLinks(t, covered.ID, "Pipeline")
		code, body = send(t, "ana", covered.ID, map[string]any{"description": ""})
		require.Equal(t, http.StatusConflict, code, "only the pipeline's is left: "+body)

		renamed := "Renamed by Ben"
		code, body = send(t, "ben", legacy.ID, map[string]any{"name": renamed})
		require.Equal(t, http.StatusOK, code, body)
		code, body = send(t, "ana", "by-mrn", map[string]any{"mrn": *legacy.MRN, "name": renamed, "description": ""})
		require.Equal(t, http.StatusOK, code, body)
		requireSays(t, legacy.ID, "Legacy")

		for _, a := range []*asset.Asset{legacy, person, account} {
			code, body = send(t, "ana", a.ID, empty)
			require.Equal(t, http.StatusOK, code, body)
			requireSays(t, a.ID, "")
		}
		got, err := svc.Get(ctx, legacy.ID)
		require.NoError(t, err)
		assert.Equal(t, renamed, *got.Name, "clearing one field brings no other old value back")

		contribute(t, legacy.ID, pipeline, asset.RoleNative, "Pipeline")
		requireSays(t, legacy.ID, "Pipeline")
	})

	t.Run("links a pipeline sends", func(t *testing.T) {
		a := create(t, "links")
		link := func(name string) asset.ExternalLink {
			return asset.ExternalLink{Name: name, URL: "https://docs.example.com/" + name}
		}
		guide, runbook, added := link("guide"), link("runbook"), link("added")
		run := func(description string, links ...asset.ExternalLink) {
			t.Helper()
			_, err := svc.Contribute(ctx, a.ID, pipeline, asset.RoleNative, asset.ContributionFields{Description: &description, ExternalLinks: links}, true)
			require.NoError(t, err)
		}
		save := func(caller string, links ...asset.ExternalLink) {
			t.Helper()
			code, body := send(t, caller, a.ID, map[string]any{"external_links": append([]asset.ExternalLink{}, links...)})
			require.Equal(t, http.StatusOK, code, body)
		}
		shows := func(why string, links ...asset.ExternalLink) {
			t.Helper()
			got, err := svc.Get(ctx, a.ID)
			require.NoError(t, err)
			assert.ElementsMatch(t, links, got.ExternalLinks, why)
		}
		run("one", guide, runbook)
		save("ana", runbook)
		shows("one of two is off", runbook)
		save("ana")
		shows("both are off")
		run("two", guide, runbook)
		shows("the pipeline says something else and sends the same links")
		run("three", guide, runbook, added)
		shows("a link the pipeline did not send before", added)

		save("ben", added, guide, runbook)
		shows("somebody else puts them back", added, guide, runbook)
		run("four", guide)
		shows("nobody has a list of their own, so the pipeline's counts", guide)

		save("ana")
		run("five")
		run("six", guide)
		shows("the pipeline had stopped sending it, so it is new", guide)

		run("seven", guide, runbook)
		save("ana", guide, runbook, added)
		save("ben", runbook, added)
		save("ben", added)
		shows("only the one ana wrote is left", added)
		code, _ := send(t, "ben", a.ID, map[string]any{"external_links": []any{}})
		assert.Equal(t, http.StatusConflict, code, "ana wrote it")
		save("ana")
		_, err := svc.Contribute(ctx, a.ID, "api:user:"+accounts["ana"], asset.RoleManual, asset.ContributionFields{ExternalLinks: []asset.ExternalLink{guide}}, true)
		require.NoError(t, err)
		shows("an earlier release stored a link that ana only kept as hers", guide)
		save("ben")
		shows("nobody wrote it")
	})

	t.Run("by MRN", func(t *testing.T) {
		a := create(t, "customers")
		upsert := func(fields map[string]any) (int, string) {
			body := map[string]any{"mrn": *a.MRN}
			for k, v := range fields {
				body[k] = v
			}
			return send(t, "ana", "by-mrn", body)
		}
		code, body := upsert(written("Ana"))
		require.Equal(t, http.StatusOK, code, body)
		code, body = upsert(empty)
		require.Equal(t, http.StatusOK, code, body)
		requireSays(t, a.ID, "")

		contribute(t, a.ID, pipeline, asset.RoleNative, "Pipeline")
		code, body = upsert(empty)
		require.Equal(t, http.StatusOK, code, "automation that states empty fields every time keeps working: "+body)
		requireSays(t, a.ID, "Pipeline")
	})
}
