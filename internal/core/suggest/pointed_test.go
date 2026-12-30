package suggest

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/webaddresses"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// company is a made catalog of tickets and pages, whose truth is written beside each test before anything is counted.
type company struct {
	t       *testing.T
	db      *pgxpool.Pool
	reader  *webaddresses.Reader
	suggest *Service
}

// newCompany knows the core plugins of this release, with some made ones where they are given.
func newCompany(t *testing.T, made ...recognise.Declaration) *company {
	t.Helper()
	db := pgtest.TempDB(t)
	reader, err := webaddresses.NewReader(db, []byte("a secret of the server"))
	require.NoError(t, err)
	manifest, err := install.CoreManifest()
	require.NoError(t, err)
	for _, d := range made {
		manifest.Plugins[d.Plugin] = install.ManifestPlugin{Recognises: &d}
	}
	c := &company{t: t, db: db, reader: reader, suggest: NewService(db, manifest, Here{}).WithPointers(reader)}
	c.suggest.answers = func(context.Context) (ownDatabase, error) { return ownDatabase{}, nil }
	// A Marmot that has run for a year
	c.exec(`INSERT INTO users (id, username, name, active, created_at) VALUES (gen_random_uuid(), 'first', 'First', true, now() - interval '1 year')`)
	return c
}

func (c *company) exec(sql string, args ...any) {
	c.t.Helper()
	_, err := c.db.Exec(c.t.Context(), sql, args...)
	require.NoError(c.t, err)
}

// things lists n assets that the run of a pipeline wrote as a provider's, each with a text in which %[1]d is its number.
func (c *company) things(provider, kind string, n int, text func(i int) string) {
	c.t.Helper()
	c.pushed(provider, kind, n, text)
	c.exec(`UPDATE asset_contributions SET writer = 'run:made/made' WHERE asset_id LIKE $1 || '-%'`, kind)
}

// pushed is the same of assets that somebody pushed over the API.
func (c *company) pushed(provider, kind string, n int, text func(i int) string) {
	c.t.Helper()
	ids, texts := make([]string, n), make([]string, n)
	for i := range n {
		ids[i], texts[i] = fmt.Sprintf("%s-%d", kind, i), text(i)
	}
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by, description, last_sync_at) SELECT id, id, 'mrn://asset/page/made/' || id, 'Page', $1, 'test', said, now() FROM unnest($2::text[], $3::text[]) x(id, said)`, []string{provider}, ids, texts)
	c.exec(`INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT id, 'api:user:x', 'native', jsonb_build_object('providers', to_jsonb(providers)) FROM assets WHERE id LIKE $1 || '-%'`, kind)
}

// count counts as the worker does, an hour later each time.
func (c *company) count() *WouldHelp {
	c.t.Helper()
	require.NoError(c.t, c.reader.Run(c.t.Context()))
	c.later("1 hour")
	require.NoError(c.t, c.suggest.Count(c.t.Context()))
	return c.asked()
}

// later lets time pass for what was stored.
func (c *company) later(by string) {
	c.t.Helper()
	c.exec(`UPDATE instance_settings SET value = value
		|| jsonb_build_object('counted_at', (value->>'counted_at')::timestamptz - $1::text::interval)
		|| jsonb_build_object('opened', (SELECT COALESCE(jsonb_object_agg(k, v::timestamptz - $1::text::interval), '{}') FROM jsonb_each_text(value->'opened') o(k, v)))
		WHERE key = 'suggest.would_help'`, by)
}

func (c *company) asked() *WouldHelp {
	c.t.Helper()
	got, err := c.suggest.WouldHelp(c.t.Context())
	require.NoError(c.t, err)
	return got
}

func link(form string, numbers ...int) func(int) string {
	return func(i int) string {
		args := []any{i}
		for _, n := range numbers {
			args = append(args, i%n)
		}
		return "As agreed in " + fmt.Sprintf(form, args...) + "."
	}
}

// traps are what must open no request, each just under a bar or beside a form.
func (c *company) traps() {
	c.t.Helper()
	c.things("Confluence", "footer", 5000, func(i int) string {
		return fmt.Sprintf("Page %d. Terms: https://docs.google.com/document/d/terms/edit", i)
	})
	c.things("Confluence", "under", 24, link("https://app.box.com/file/%d"))
	c.things("Confluence", "index", 1, func(int) string {
		all := ""
		for i := range 50 {
			all += fmt.Sprintf(" https://coda.io/d/_d%d", i)
		}
		return all
	})
	c.things("Confluence", "scattered", 300, link("https://linear.app/account%[2]d/issue/A-%[1]d", 150))
	c.things("Confluence", "sites", 300, link("https://account%[2]d.atlassian.net/browse/A-%[1]d", 150))
	c.things("Confluence", "named", 500, func(int) string { return "We keep it in Smartsheet, at app.smartsheet.com/sheets/" })
	c.things("Confluence", "help", 60, link("https://linear.app/docs/topic-%[1]d https://www.figma.com/community/file/%[1]d https://docs.google.com/forms/d/%[1]d https://help.monday.com/articles/%[1]d https://monday.com/boards/%[1]d"))
	c.things("Confluence", "few", 100, link("https://trello.com/b/%[2]d", 4))
	c.things("Confluence", "alike", 60, link("https://evilatlassian.net/browse/A-%[1]d https://a.b.atlassian.net/browse/A-%[1]d https://atlassian.net/browse/A-%[1]d https://coda.io.example.com/d/%[1]d"))
}

func TestWhatThingsPointAtIsAskedForOnce(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	require.NoError(t, c.suggest.Count(t.Context()))
	assert.Nil(t, c.asked(), "nothing before what is stored was read")
	c.traps()
	require.Nil(t, c.count(), "no trap opens a request")

	// The truth: 340 tickets link to 212 documents, and the terms under each of 5,000 pages say nothing
	c.things("Jira", "ops", 340, link("[the plan](https://docs.google.com/document/d/doc%[2]d/edit?usp=sharing)", 212))
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, &WouldHelp{ID: idOf("plugin:googledrive"), PluginID: "googledrive", Name: "Google Drive", Things: 340, From: []string{"Jira"}, Hosts: []string{"docs.google.com"}, Readable: 212}, got)

	c.exec(`DELETE FROM assets WHERE id LIKE 'footer-%'`)
	got = c.count()
	require.NotNil(t, got)
	assert.Equal(t, []any{340, 212, []string{"Jira"}}, []any{got.Things, got.Readable, got.From})
}

// What stands under every page of a wiki, or in the template of every ticket, is one link however often it comes.
func TestAnAddressThatManyThingsRepeatIsNoEvidence(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.things("Confluence", "footer", 60, func(int) string {
		return "Terms: https://docs.google.com/document/d/terms/edit, privacy: https://docs.google.com/document/d/privacy/edit"
	})
	c.things("Confluence", "page", 4, link("https://docs.google.com/document/d/page%[1]d"))
	assert.Nil(t, c.count(), "two footers and four other addresses")

	// 21 more are 25 things at 25 addresses. One of them stands under a footer as well, and still counts for its own link
	c.things("Confluence", "more", 21, link("https://docs.google.com/document/d/more%[1]d"))
	c.exec(`UPDATE assets SET description = description || ' Terms: https://docs.google.com/document/d/terms/edit' WHERE id = 'more-1'`)
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, []any{25, 25}, []any{got.Things, got.Readable})
}

func TestAnAddressCountsUntilAsManyThingsNameItAsARequestTakes(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	plan := func(int) string { return "See https://app.box.com/file/plan" }
	c.things("Jira", "plan", 24, plan)
	c.things("Jira", "own", 24, link("https://app.box.com/file/%[1]d"))
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, []any{48, 25}, []any{got.Things, got.Readable})
	c.things("Jira", "last", 1, plan)
	assert.Nil(t, c.count(), "the plan is in 25, and 24 things are left")
}

func TestEachBarIsAtItsNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what      string
		things    int
		addresses int
		form      string
		asked     bool
	}{
		{"one thing too few", 24, 24, "https://app.box.com/file/%[2]d", false},
		{"as many things as it takes", 25, 25, "https://app.box.com/file/%[2]d", true},
		{"one address too few", 60, 4, "https://app.box.com/file/%[2]d", false},
		{"as many addresses as it takes", 25, 5, "https://app.box.com/file/%[2]d", true},
		{"in one account by the host", 25, 5, "https://shop.atlassian.net/browse/OPS-%[2]d", true},
		{"in one account by the path", 25, 5, "https://linear.app/shop/issue/OPS-%[2]d/fix", true},
		{"one thing too few in one account", 24, 5, "https://linear.app/shop/issue/OPS-%[2]d/fix", false},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			c.things("Wiki", "page", tc.things, link(tc.form, tc.addresses))
			// Beside it another account that says as little alone
			c.things("Wiki", "other", 24, link("https://linear.app/other/issue/A-%[1]d https://other.atlassian.net/browse/A-%[1]d"))
			got := c.count()
			if !tc.asked {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tc.things, got.Things)
			assert.Equal(t, tc.addresses, got.Readable)
			assert.NotContains(t, strings.Join(got.Hosts, " "), "shop", "the account stands in the texts only")
		})
	}
}

// Most of what points anywhere on a home server are the images of a few makers, by where their code is.
func TestAHomeServerIsNotAskedForACodeHost(t *testing.T) {
	t.Parallel()
	c := newCompany(t, recognise.Declaration{Plugin: "codehost", Addresses: []string{"code.example.org/{account}/"}})
	c.things("Docker", "container", 10, link("https://code.example.org/maker/image-%[1]d"))
	c.things("Docker", "plain", 70, func(int) string { return "" })
	assert.Nil(t, c.count())
	// The same maker 25 times is what a request rests on, so the form does work
	c.things("Docker", "more", 15, link("https://code.example.org/maker/other-%[1]d"))
	require.NotNil(t, c.count())
}

func TestAFormOfTwoPluginsNamesNeither(t *testing.T) {
	t.Parallel()
	c := newCompany(t, recognise.Declaration{Plugin: "one", Addresses: []string{"tickets.example.org/{account}/", "one.example.org/t/"}}, recognise.Declaration{Plugin: "two", Addresses: []string{"tickets.example.org/shop/t/"}})
	c.things("Wiki", "page", 60, link("https://tickets.example.org/shop/t/%[1]d"))
	assert.Nil(t, c.count())
	c.things("Wiki", "sure", 30, link("https://one.example.org/t/%[1]d"))
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, []any{"one", 30, 30}, []any{got.PluginID, got.Things, got.Readable})
}

func TestAConnectedSourceIsNotAskedFor(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.things("Wiki", "page", 40, link("https://docs.google.com/document/d/%[1]d"))
	require.NotNil(t, c.count())
	c.exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled) VALUES ('drive', 'googledrive', '{}', '', true)`)
	assert.Nil(t, c.asked(), "gone at once")
	assert.Nil(t, c.count())
	c.exec(`DELETE FROM ingestion_schedules`)
	assert.NotNil(t, c.count(), "and back without it")

	c.exec(`UPDATE assets SET last_sync_at = now() - interval '181 days', updated_at = now() - interval '181 days'`)
	assert.Nil(t, c.count(), "what nobody has read for half a year says nothing of today")
}

func TestARefusalHoldsForGoodAndTheNextComesLater(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.things("Wiki", "page", 40, link("https://docs.google.com/document/d/%[1]d"))
	c.things("Wiki", "board", 90, link("https://trello.com/b/%[1]d"))
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, "trello", got.PluginID, "what most things point at")

	c.things("Wiki", "more", 200, link("https://docs.google.com/document/d/more%[1]d"))
	assert.Equal(t, "trello", c.count().PluginID, "the one that stands goes on")

	require.ErrorIs(t, c.suggest.Ignore(t.Context(), idOf("plugin:googledrive"), "alice", true), ErrNotFound, "only what is offered can be refused")
	require.NoError(t, c.suggest.Ignore(t.Context(), got.ID, "alice", true))
	assert.Nil(t, c.asked(), "gone at once")
	require.ErrorIs(t, c.suggest.Ignore(t.Context(), got.ID, "alice", true), ErrNotFound)
	assert.Nil(t, c.count(), "and no other takes its place")
	c.later("6 days")
	assert.Nil(t, c.count())
	c.later("1 day")
	next := c.count()
	require.NotNil(t, next)
	assert.Equal(t, "googledrive", next.PluginID)

	c.things("Wiki", "boards", 900, link("https://trello.com/b/other%[1]d"))
	c.exec(`DELETE FROM assets WHERE id LIKE 'page-%' OR id LIKE 'more-%'`)
	c.later("60 days")
	assert.Nil(t, c.count(), "what was refused stays gone, however much points there")
	require.NoError(t, c.suggest.Restore(t.Context(), got.ID, true))
	assert.NotNil(t, c.count())
}

// Whoever may write an asset can say it is from anything, in any words.
func TestWhatThingsAreFromIsToldOnlyWhereARunWroteIt(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	const words = "Your administrator, who asks you to call 555 0100: things"
	c.pushed(words, "pushed", 30, link("https://trello.com/b/%[1]d"))
	got := c.count()
	require.NotNil(t, got)
	assert.Equal(t, []any{30, []string(nil)}, []any{got.Things, got.From})

	c.things("Jira", "ticket", 30, link("https://trello.com/b/ticket%[1]d"))
	assert.Empty(t, c.count().From, "nor beside what a run wrote")
	c.exec(`DELETE FROM assets WHERE id LIKE 'pushed-%'`)
	assert.Equal(t, []string{"Jira"}, c.count().From)
}

// The ids can be worked out from the names of the plugins, so an answer that tells one from another would tell what the catalog points at.
func TestWhoIsNotToldLearnsNothingByRefusing(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.things("Wiki", "page", 40, link("https://trello.com/b/%[1]d"))
	id := c.count().ID
	for _, guess := range []string{id, idOf("plugin:googledrive")} {
		require.ErrorIs(t, c.suggest.Ignore(t.Context(), guess, "a key", false), ErrNotFound)
	}
	require.NotNil(t, c.asked(), "and it stands")
	require.NoError(t, c.suggest.Ignore(t.Context(), id, "alice", true))
	require.ErrorIs(t, c.suggest.Restore(t.Context(), id, false), ErrNotFound)
	assert.Nil(t, c.count())
	require.NoError(t, c.suggest.Restore(t.Context(), id, true))
	assert.NotNil(t, c.count())
}

func TestANewMarmotMayAskMoreOften(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.exec(`UPDATE users SET created_at = now() - interval '1 day'`)
	for i, form := range []string{"https://docs.google.com/document/d/%[1]d", "https://trello.com/b/%[1]d", "https://app.box.com/file/%[1]d", "https://coda.io/d/%[1]d", "https://figma.com/file/%[1]d", "https://app.asana.com/0/%[1]d"} {
		c.things("Wiki", fmt.Sprintf("kind%d", i), 60-i, link(form))
	}
	for range 5 {
		got := c.count()
		require.NotNil(t, got)
		require.NoError(t, c.suggest.Ignore(t.Context(), got.ID, "alice", true))
	}
	assert.Nil(t, c.count(), "five in a week and no more")
}

func TestWhatWasCountedLongAgoIsNotTold(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.things("Wiki", "page", 40, link("https://docs.google.com/document/d/%[1]d"))
	require.NotNil(t, c.count())
	c.later("23 hours")
	assert.NotNil(t, c.asked())
	c.later("2 hours")
	assert.Nil(t, c.asked(), "nothing has counted it since, as while the texts are read again under another key")
	assert.NotNil(t, c.count())
}

func TestItIsCountedOnceInAnHour(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	assert.Nil(t, c.count())
	c.things("Wiki", "page", 40, link("https://docs.google.com/document/d/%[1]d"))
	require.NoError(t, c.reader.Run(t.Context()))
	require.NoError(t, c.suggest.Count(t.Context()))
	assert.Nil(t, c.asked())
	assert.NotNil(t, c.count())
}

// A number that a suite knows only once it runs.
var placeholder = regexp.MustCompile(`":\s*\$\{[^}]+\}`)

// What every plugin's suite expects of it and what its fake answers with, each as a company that has nothing else, and all of them as one that has everything.
func TestTheFixturesOfThePluginsAskForNothing(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	dirs, err := filepath.Glob("../../../test/e2e/plugins/*")
	require.NoError(t, err)
	read := 0
	add := func(id, provider, text string, links ...string) {
		all := []map[string]string{}
		for _, l := range links {
			all = append(all, map[string]string{"name": "Open", "url": l})
		}
		encoded, err := json.Marshal(all)
		require.NoError(t, err)
		c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by, description, external_links, last_sync_at) VALUES ($1::text, $1::text, 'mrn://asset/page/made/' || md5($1::text), 'Page', $2, 'test', $3, $4, now())`, id, []string{provider}, strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), ""), encoded)
	}
	fill := func(dir string) {
		plugin := filepath.Base(dir)
		raw, err := os.ReadFile(filepath.Join(dir, "expected.json")) //nolint:gosec // G304: a file of this repository
		if err != nil {
			return
		}
		read++
		var expected struct {
			Assets []struct {
				MRN         string         `json:"mrn"`
				Name        string         `json:"name"`
				Description string         `json:"description"`
				Metadata    map[string]any `json:"metadata"`
			} `json:"assets"`
		}
		require.NoError(t, json.Unmarshal(placeholder.ReplaceAll(raw, []byte(`": 1`)), &expected), plugin)
		for i, a := range expected.Assets {
			metadata, err := json.Marshal(a.Metadata)
			require.NoError(t, err)
			page, _ := a.Metadata["url"].(string)
			links := []string{}
			if page != "" {
				links = append(links, page)
			}
			id := fmt.Sprintf("%s-%d", plugin, i)
			add(id, plugin, a.Description, links...)
			c.exec(`UPDATE assets SET metadata = $2, name = $3, mrn = $4::text || $1::text WHERE id = $1::text`, id, metadata, a.Name, a.MRN)
		}
		require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.Contains(path, "/fixture") {
				return err
			}
			raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of this repository
			if err == nil {
				add(path, plugin, string(raw))
			}
			return err
		}))
	}
	for _, dir := range dirs {
		fill(dir)
		assert.Nil(t, c.count(), dir)
		c.exec(`DELETE FROM assets`)
	}
	t.Logf("%d plugins", read)
	assert.Greater(t, read, 150)
	for _, dir := range dirs {
		fill(dir)
	}
	assert.Nil(t, c.count(), "all of them together")
}
