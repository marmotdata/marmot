package notes_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type world struct {
	t       *testing.T
	db      *pgxpool.Pool
	assets  asset.Service
	entries knowledge.Service
	notes   *notes.Service
	alice   auth.Principal
}

func newWorld(t *testing.T) *world {
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	alice, err := users.Create(t.Context(), user.CreateUserInput{Username: "alice", Name: "Alice", Password: "a-long-password", RoleNames: []string{"user"}})
	require.NoError(t, err)
	w := &world{t: t, db: db, assets: asset.NewService(asset.NewPostgresRepository(db, quiet{})), entries: knowledge.NewService(knowledge.NewPostgresRepository(db)), alice: auth.NewUserPrincipal(alice)}
	w.notes = notes.New(w.assets, w.entries, docs.NewService(docs.NewPostgresRepository(db)), team.NewService(team.NewPostgresRepository(db)))
	w.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('orders', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'test')`)
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	_, err := w.db.Exec(context.Background(), sql, args...)
	require.NoError(w.t, err)
}

func (w *world) text(sql string) string {
	w.t.Helper()
	var s string
	require.NoError(w.t, w.db.QueryRow(context.Background(), sql).Scan(&s))
	return s
}

// left counts everything an entry is made of, leaving out the table the tests link to.
func (w *world) left() string {
	return w.text(`SELECT concat_ws(' ', (SELECT COUNT(*) FROM assets WHERE id <> 'orders'), (SELECT COUNT(*) FROM knowledge_entries), (SELECT COUNT(*) FROM knowledge_links), (SELECT COUNT(*) FROM asset_owners), (SELECT COUNT(*) FROM doc_pages))`)
}

func decision() notes.CreateInput {
	return notes.CreateInput{Kind: "decision", Title: " Read refunds from refunds_v2 ", Summary: "Where refunds are.", Content: "Sam and Bob decided it.\n", Links: []knowledge.LinkInput{{TargetID: "orders"}}}
}

func TestCreateMakesTheWholeEntry(t *testing.T) {
	w := newWorld(t)
	e, err := w.notes.Create(t.Context(), w.alice, decision())
	require.NoError(t, err)
	assert.Equal(t, "proposed", e.Status, "a draft unless asked otherwise")
	require.Len(t, e.Links, 1)
	assert.Equal(t, "orders", e.Links[0].Target.Name)
	a, err := w.assets.Get(t.Context(), e.AssetID)
	require.NoError(t, err)
	assert.Equal(t, "Read refunds from refunds_v2", *a.Name)
	assert.Equal(t, "Where refunds are.", *a.UserDescription)
	assert.Equal(t, "Sam and Bob decided it.\n", w.text(`SELECT content FROM doc_pages`))
	assert.Equal(t, w.alice.ID(), w.text(`SELECT created_by::text FROM doc_pages`))
	assert.Equal(t, w.alice.ID(), w.text(`SELECT user_id::text FROM asset_owners`))
	found, _, err := w.entries.List(t.Context(), knowledge.ListFilter{Query: "Bob decided"})
	require.NoError(t, err)
	assert.Len(t, found, 1, "it is found by its text")
}

func TestCreateTakesTheStatusAndOwnersItIsGiven(t *testing.T) {
	w := newWorld(t)
	in := decision()
	in.Status, in.Fields, in.Owners = "accepted", map[string]any{"decided_at": "2026-12-23"}, &[]notes.Owner{}
	e, err := w.notes.Create(t.Context(), w.alice, in)
	require.NoError(t, err)
	assert.Equal(t, knowledge.StateCurrent, e.State)
	assert.Equal(t, "1 1 1 0 1", w.left())
}

func TestCreateRefusesBeforeMakingAnything(t *testing.T) {
	w := newWorld(t)
	for name, change := range map[string]func(*notes.CreateInput){
		"unknown kind":        func(in *notes.CreateInput) { in.Kind = "memo" },
		"no title":            func(in *notes.CreateInput) { in.Title = " " },
		"a title too long":    func(in *notes.CreateInput) { in.Title = strings.Repeat("é", 256) },
		"a title of 2 lines":  func(in *notes.CreateInput) { in.Title = "a\nb" },
		"no text":             func(in *notes.CreateInput) { in.Content = "\n" },
		"a null character":    func(in *notes.CreateInput) { in.Content = "a\x00b" },
		"unknown status":      func(in *notes.CreateInput) { in.Status = "active" },
		"unknown field":       func(in *notes.CreateInput) { in.Fields = map[string]any{"x": "y"} },
		"a missing field":     func(in *notes.CreateInput) { in.Status = "accepted" },
		"a link to nothing":   func(in *notes.CreateInput) { in.Links = []knowledge.LinkInput{{TargetID: "gone"}} },
		"an unknown relation": func(in *notes.CreateInput) { in.Links[0].Relation = "likes" },
		"an owner by name":    func(in *notes.CreateInput) { in.Owners = &[]notes.Owner{{Type: "user", ID: "alice"}} },
		"a team that is not":  func(in *notes.CreateInput) { in.Owners = &[]notes.Owner{{Type: "team", ID: uuid.NewString()}} },
		"replacing nothing":   func(in *notes.CreateInput) { gone := "gone"; in.Supersedes = &gone },
	} {
		t.Run(name, func(t *testing.T) {
			in := decision()
			change(&in)
			_, err := w.notes.Create(t.Context(), w.alice, in)
			assert.ErrorIs(t, err, knowledge.ErrInvalid)
			assert.Equal(t, "0 0 0 0 0", w.left())
		})
	}
}

func TestCreateLeavesNothingWhenAStepFails(t *testing.T) {
	for name, breaks := range map[string]string{
		"summary": `ALTER TABLE assets ADD CHECK (user_description IS NULL)`,
		"owner":   `ALTER TABLE asset_owners ADD CHECK (user_id IS NULL)`,
		"text":    `ALTER TABLE doc_pages ADD CHECK (content = '')`,
		"record":  `ALTER TABLE knowledge_entries ADD CHECK (kind <> 'decision' OR status <> 'accepted' OR fields <> '{"decided_at": "2026-12-23"}')`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			old, err := w.notes.Create(t.Context(), w.alice, notes.CreateInput{Kind: "decision", Title: "Old", Content: "x", Status: "accepted", Fields: map[string]any{"decided_at": "2026-01-01"}, Owners: &[]notes.Owner{}})
			require.NoError(t, err)
			w.exec(strings.Replace(breaks, "content = ''", "content = 'x'", 1))
			before := w.left()
			in := decision()
			in.Status, in.Fields, in.Supersedes = "accepted", map[string]any{"decided_at": "2026-12-23"}, &old.AssetID
			_, err = w.notes.Create(t.Context(), w.alice, in)
			require.Error(t, err)
			assert.NotErrorIs(t, err, knowledge.ErrInvalid)
			assert.Equal(t, before, w.left())
			assert.Equal(t, "accepted", w.text(`SELECT status FROM knowledge_entries`), "what it was to replace stands")
		})
	}
}

func TestCreateLeavesAnEntryOfThatTitleAlone(t *testing.T) {
	w := newWorld(t)
	first, err := w.notes.Create(t.Context(), w.alice, decision())
	require.NoError(t, err)
	in := decision()
	in.Content = "Something else."
	_, err = w.notes.Create(t.Context(), w.alice, in)
	var exists *asset.ExistsError
	require.ErrorAs(t, err, &exists)
	assert.Equal(t, first.AssetID, exists.Asset.ID)
	assert.Equal(t, "Sam and Bob decided it.\n", w.text(`SELECT content FROM doc_pages`))
}

// Deleting an entry leaves its pages, and a new one of its title holds only its own text.
func TestCreateHoldsNothingOfADeletedEntry(t *testing.T) {
	w := newWorld(t)
	old, err := w.notes.Create(t.Context(), w.alice, decision())
	require.NoError(t, err)
	require.NoError(t, w.assets.Delete(t.Context(), old.AssetID))
	in := decision()
	in.Content = "The new text."
	_, err = w.notes.Create(t.Context(), w.alice, in)
	require.NoError(t, err)
	assert.Equal(t, "The new text.", w.text(`SELECT string_agg(content, '|') FROM doc_pages`))
}

func TestCreateOutlastsACallerWhoHangsUp(t *testing.T) {
	w := newWorld(t)
	ctx, hangUp := context.WithCancel(t.Context())
	w.assets.AddChangeObserver(onCreate(hangUp))
	_, err := w.notes.Create(ctx, w.alice, decision())
	require.NoError(t, err)
	assert.Equal(t, "1 1 1 1 1", w.left())
}

type onCreate func()

func (f onCreate) AssetCreated(context.Context, *asset.Asset)         { f() }
func (onCreate) AssetUpdated(context.Context, *asset.Asset, []string) {}
func (onCreate) AssetDeleted(context.Context, *asset.Asset)           {}

type quiet struct{ metrics.Recorder }

func (quiet) RecordDBQuery(context.Context, string, time.Duration, bool) {}
