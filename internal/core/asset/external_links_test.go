package asset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestIsWebURL(t *testing.T) {
	for _, u := range []string{
		"https://example.com",
		"http://example.com/a?b=c#d",
		"HTTPS://Example.com/path",
		"https://user@example.com:8443/x",
	} {
		assert.True(t, IsWebURL(u), u)
	}
	for _, u := range []string{
		"",
		"javascript:alert(1)",
		"JavaScript:alert(1)",
		" javascript:alert(1)",
		"java\tscript:alert(1)",
		"data:text/html,<p>hi</p>",
		"vbscript:msgbox(1)",
		"mailto:someone@example.com",
		"ftp://example.com/file",
		"file:///etc/hosts",
		"/relative/path",
		"//example.com/no-scheme",
		"https:no-host",
		"https://",
		"example.com",
	} {
		assert.False(t, IsWebURL(u), u)
	}
}

var mixedLinks = []ExternalLink{
	{Name: "Docs", URL: "https://docs.example.com"},
	{Name: "Script", URL: "javascript:alert(document.domain)"},
	{Name: "Data", URL: "data:text/html,<p>hi</p>"},
}

func newLinksTestService(t *testing.T) (Service, *PostgresRepository) {
	t.Helper()
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	return NewService(repo), repo
}

func createInput(mrn string, links []ExternalLink, role string) CreateInput {
	name := "orders"
	return CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"postgresql"}, CreatedBy: "test", ExternalLinks: links, Writer: "writer-" + role, Role: role}
}

func TestCreateRefusesNonWebExternalLinksFromPeople(t *testing.T) {
	svc, _ := newLinksTestService(t)
	_, err := svc.Create(context.Background(), createInput("mrn://table/pg/orders", mixedLinks, RoleManual))
	require.ErrorIs(t, err, ErrInvalidInput)
	assert.Contains(t, err.Error(), "http or https")
}

func TestCreateDropsNonWebExternalLinksFromSources(t *testing.T) {
	svc, _ := newLinksTestService(t)
	created, err := svc.Create(context.Background(), createInput("mrn://table/pg/orders", mixedLinks, RoleNative))
	require.NoError(t, err)

	got, err := svc.Get(context.Background(), created.ID)
	require.NoError(t, err)
	assert.Equal(t, []ExternalLink{{Name: "Docs", URL: "https://docs.example.com"}}, got.ExternalLinks)
}

func TestContributeDropsNonWebExternalLinks(t *testing.T) {
	svc, _ := newLinksTestService(t)
	ctx := context.Background()
	created, err := svc.Create(ctx, createInput("mrn://table/pg/orders", nil, RoleNative))
	require.NoError(t, err)

	for _, role := range []string{RoleNative, RoleManual} {
		updated, err := svc.Contribute(ctx, created.ID, "writer-"+role, role, ContributionFields{ExternalLinks: mixedLinks}, true)
		require.NoError(t, err)
		assert.Equal(t, []ExternalLink{{Name: "Docs", URL: "https://docs.example.com"}}, updated.ExternalLinks)
	}

	contribs, err := svc.Contributions(ctx, created.ID)
	require.NoError(t, err)
	for _, c := range contribs {
		for _, l := range c.Fields.ExternalLinks {
			assert.True(t, IsWebURL(l.URL), "contribution from %s kept %q", c.Writer, l.URL)
		}
	}
}

// A tag added on the asset page sends the page's stored contribution back, so a link saved before links were checked must not stop it.
func TestAddTagWorksWhenAStoredContributionHoldsANonWebLink(t *testing.T) {
	svc, repo := newLinksTestService(t)
	ctx := context.Background()
	created, err := svc.Create(ctx, createInput("mrn://table/pg/orders", nil, RoleNative))
	require.NoError(t, err)
	require.NoError(t, repo.UpsertContribution(ctx, Contribution{AssetID: created.ID, Writer: uiWriter, Role: RoleManual, Fields: ContributionFields{ExternalLinks: mixedLinks}}))

	updated, err := svc.AddTag(ctx, created.ID, "finance")
	require.NoError(t, err)
	assert.Contains(t, updated.Tags, "finance")
	assert.Equal(t, []ExternalLink{{Name: "Docs", URL: "https://docs.example.com"}}, updated.ExternalLinks)
}

func TestStoredNonWebExternalLinksAreLeftOutWhenRead(t *testing.T) {
	svc, repo := newLinksTestService(t)
	ctx := context.Background()
	_, err := repo.db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, external_links)
		VALUES ('a1', 'orders', 'mrn://table/pg/orders', 'table', '{postgresql}', 'test',
		'[{"name":"Docs","url":"https://docs.example.com"},{"name":"Script","url":"javascript:alert(1)"}]')`)
	require.NoError(t, err)

	got, err := svc.Get(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, []ExternalLink{{Name: "Docs", URL: "https://docs.example.com"}}, got.ExternalLinks)
}
