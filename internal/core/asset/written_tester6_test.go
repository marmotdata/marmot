package asset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type notified []string

func (n *notified) OnAssetUpdated(_ context.Context, a *Asset, kind string, fields []string) {
	*n = append(*n, kind)
	*n = append(*n, fields...)
}
func (*notified) OnAssetDeleted(context.Context, *Asset) {}

func TestTester6_ADescriptionSavedAloneIsHeardByAll(t *testing.T) {
	ctx := t.Context()
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	searched, told := &searchHeard{}, &notified{}
	svc.SetSearchObserver(searched)
	svc.SetNotificationObserver(told)
	changes := &heard{}
	svc.AddChangeObserver(changes)
	name, mrn := "orders", "mrn://asset/table/postgresql/orders"
	a, err := svc.Create(ctx, CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
	require.NoError(t, err)
	searched.since()
	for _, words := range []string{"first", "second", ""} {
		*told, *changes = nil, nil
		got, err := svc.Update(ctx, a.ID, UpdateInput{UserDescription: &words})
		require.NoError(t, err)
		assert.Equal(t, []string{"changed asset " + a.ID}, searched.since(), "%q", words)
		assert.Equal(t, notified{"asset_change", FieldUserDescription}, *told, "%q", words)
		assert.Equal(t, heard{"updated orders: " + FieldUserDescription}, *changes, "%q", words)
		var held string
		require.NoError(t, db.QueryRow(ctx, `SELECT COALESCE(user_description, '') FROM assets WHERE id = $1`, a.ID).Scan(&held))
		assert.Equal(t, words, held)
		assert.Equal(t, words == "", got.UserDescription == nil)
	}
}

func TestTester6_WhatIsSavedWithADescriptionIsKept(t *testing.T) {
	ctx := t.Context()
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	s, yes := "with it", true
	for field, c := range map[string]struct {
		in   UpdateInput
		held string
	}{
		"name":           {UpdateInput{Name: &s}, `name = 'with it'`},
		"description":    {UpdateInput{Description: &s}, `description = 'with it'`},
		"metadata":       {UpdateInput{Metadata: map[string]any{"k": "v"}}, `metadata->>'k' = 'v'`},
		"no metadata":    {UpdateInput{Metadata: map[string]any{}}, `metadata = '{}'`},
		"schema":         {UpdateInput{Schema: map[string]string{"k": "v"}}, `schema->>'k' = 'v'`},
		"tags":           {UpdateInput{Tags: []string{"k"}}, `tags = '{k}'`},
		"no tags":        {UpdateInput{Tags: []string{}}, `COALESCE(tags, '{}') = '{}'`},
		"sources":        {UpdateInput{Sources: []AssetSource{{Name: "k"}}}, `sources::text LIKE '%"k"%'`},
		"environments":   {UpdateInput{Environments: map[string]Environment{"k": {Name: "k"}}}, `environments ? 'k'`},
		"links":          {UpdateInput{ExternalLinks: []ExternalLink{{Name: "k", URL: "https://example.com"}}}, `external_links::text LIKE '%example.com%'`},
		"query":          {UpdateInput{Query: &s}, `query = 'with it'`},
		"query language": {UpdateInput{QueryLanguage: &s}, `query_language = 'with it'`},
		"stub":           {UpdateInput{IsStub: &yes}, `is_stub`},
	} {
		t.Run(field, func(t *testing.T) {
			name, mrn := field, "mrn://asset/table/postgresql/"+field
			a, err := svc.Create(ctx, CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test", Tags: []string{"before"}, Metadata: map[string]any{"before": 1}})
			require.NoError(t, err)
			words := "words"
			c.in.UserDescription = &words
			_, err = svc.Update(ctx, a.ID, c.in)
			require.NoError(t, err)
			var held bool
			require.NoError(t, db.QueryRow(ctx, `SELECT user_description = 'words' AND `+c.held+` FROM assets WHERE id = $1`, a.ID).Scan(&held))
			assert.True(t, held)
		})
	}
}
