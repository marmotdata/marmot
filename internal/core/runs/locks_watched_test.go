package runs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// These call the repository itself, so that no lock taken around it stands in for its own.

// The first run of a renamed pipeline puts a new record in the place of the old one. Without the asset's lock in both UpsertContribution and changeWriters, a person who takes something off meanwhile takes it off the old record alone, and it stays without an error.
func TestWhatIsTakenOffWhileARenamedPipelineWritesIsOff(t *testing.T) {
	t.Parallel()
	const owner, wiki = "schedule:00000000-0000-0000-0000-0000000000aa", "https://wiki.example"
	was, now := WriterKey("was", "postgresql", owner), WriterKey("now", "postgresql", owner)
	for name, c := range map[string]struct {
		takeOff func(repo asset.Repository, id string) error
		sent    string
	}{
		"a tag": {
			func(repo asset.Repository, id string) error { return repo.WithdrawTag(context.Background(), id, "raw") },
			`SELECT count(*) FROM asset_contributions WHERE asset_id = $1 AND fields->'tags' ? 'raw'`,
		},
		"a link": {
			func(repo asset.Repository, id string) error { return repo.TakeLinksOff(context.Background(), id, wiki) },
			`SELECT count(*) FROM asset_contributions WHERE asset_id = $1 AND (fields->'external_links')::text LIKE '%wiki%'`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("orders"))
			id, repo := e.find(*whTable("orders").MRN).ID, asset.NewPostgresRepository(e.db, recorderStub{})
			writes := func(writer string) error {
				return repo.UpsertContribution(context.Background(), asset.Contribution{AssetID: id, Writer: writer, Role: asset.RoleNative, Fields: asset.ContributionFields{Tags: []string{"raw", "sent"}, ExternalLinks: []asset.ExternalLink{{Name: "wiki", URL: wiki}}}})
			}
			require.NoError(t, writes(was))
			require.Equal(t, 1, e.count(c.sent, id))

			// The run stops at its new record for as long as this one is not settled.
			hold, err := e.db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			_, err = hold.Exec(t.Context(), `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, $2, 'native', '{}')`, id, now)
			require.NoError(t, err)
			wrote, saved := make(chan error, 1), make(chan error, 1)
			go func() { wrote <- writes(now) }()
			require.True(t, e.blocked(1, 5*time.Second), "the run waits")
			go func() { saved <- c.takeOff(repo, id) }()
			waits := e.blocked(2, 5*time.Second)
			require.NoError(t, hold.Rollback(t.Context()))
			require.NoError(t, <-wrote)
			require.NoError(t, <-saved)

			require.Equal(t, 1, e.count(`SELECT count(*) FROM asset_contributions WHERE asset_id = $1 AND writer IN ($2, $3)`, id, was, now), "the new record replaces the old one")
			assert.Zero(t, e.count(c.sent, id), "taken off without an error and still there; the person waited: %v", waits)
		})
	}
}

// Two sources store their SQL at the same moment. Without the asset's lock in StoreSQL neither sees what the other says, and the asset keeps a text that nobody has any more.
func TestSQLStoredByTwoSourcesAtOnceIsTheLatest(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("orders"))
	id, repo, ctx := e.find(*whTable("orders").MRN).ID, asset.NewPostgresRepository(e.db, recorderStub{}), context.Background()
	for _, w := range []string{"goes", "stays"} {
		require.NoError(t, repo.UpsertContribution(ctx, asset.Contribution{AssetID: id, Writer: WriterKey(w, "postgresql", ""), Role: asset.RoleNative, Fields: asset.ContributionFields{Query: ptr("select '" + w + "'")}}))
	}

	// Both stop where they first touch the asset: before they read what the other says, or without the lock after it.
	hold, err := e.db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = hold.Rollback(ctx) }()
	_, err = hold.Exec(t.Context(), `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, id)
	require.NoError(t, err)
	stored := make(chan error, 2)
	store := func(writer string, query *string) {
		_, err := repo.StoreSQL(ctx, id, WriterKey(writer, "postgresql", ""), query, nil)
		stored <- err
	}
	go store("stays", ptr("select 'new'"))
	require.True(t, e.blocked(1, 5*time.Second), "the first waits")
	go store("goes", nil)
	require.True(t, e.blocked(2, 5*time.Second), "the second waits")
	require.NoError(t, hold.Rollback(t.Context()))
	require.NoError(t, <-stored)
	require.NoError(t, <-stored)
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM assets WHERE id = $1 AND query = 'select ''new'''`, id), "the asset shows the only text on record")
}
