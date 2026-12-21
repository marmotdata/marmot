package dataplex

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	lineage "cloud.google.com/go/datacatalog/lineage/apiv1"
	"cloud.google.com/go/datacatalog/lineage/apiv1/lineagepb"
	dataplex "cloud.google.com/go/dataplex/apiv1"
	"cloud.google.com/go/dataplex/apiv1/dataplexpb"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// api is what the plugin reads from Dataplex Universal Catalog and the Data Lineage API. The Google clients implement it in production and a fake in tests.
type api interface {
	listEntryGroups(ctx context.Context, parent string) ([]*dataplexpb.EntryGroup, error)
	listEntries(ctx context.Context, entryGroup string) ([]*dataplexpb.Entry, error)
	// getEntry returns an entry with all its aspects.
	getEntry(ctx context.Context, name string) (*dataplexpb.Entry, error)
	listGlossaries(ctx context.Context, parent string) ([]*dataplexpb.Glossary, error)
	listCategories(ctx context.Context, glossary string) ([]*dataplexpb.GlossaryCategory, error)
	listTerms(ctx context.Context, glossary string) ([]*dataplexpb.GlossaryTerm, error)
	// lookupEntryLinks returns the entry links of the given types that name entry as their target.
	lookupEntryLinks(ctx context.Context, location, entry string, linkTypes []string) ([]*dataplexpb.EntryLink, error)
	// searchLinks returns the lineage links that end at the entity with the given fully qualified name.
	searchLinks(ctx context.Context, parent, targetFQN string) ([]*lineagepb.Link, error)
	linkProcesses(ctx context.Context, parent string, links []string) ([]*lineagepb.ProcessLinks, error)
	getProcess(ctx context.Context, name string) (*lineagepb.Process, error)
	close()
}

// googleAPI talks to Google over the REST transport of the official clients.
type googleAPI struct {
	catalog  *dataplex.CatalogClient
	glossary *dataplex.BusinessGlossaryClient
	lineage  *lineage.Client
}

const cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

// newGoogleAPI builds the clients. Every request goes through the SDK's HTTP transport, so a brokered plugin reaches Google through the host; the token comes from the configured key, federation or Application Default Credentials. endpoint replaces both Google hosts, for a local fake, and disableAuth sends no token.
func newGoogleAPI(ctx context.Context, cfg *Config) (*googleAPI, error) {
	var transport http.RoundTripper = pluginsdk.HTTPTransport(ctx)
	if !cfg.DisableAuth {
		ts, err := cfg.GCPConfig.TokenSource(ctx, cloudPlatformScope)
		if err != nil {
			return nil, fmt.Errorf("configuring Google credentials: %w", err)
		}
		transport = &oauth2.Transport{Source: ts, Base: transport}
	}
	opts := []option.ClientOption{option.WithHTTPClient(&http.Client{Transport: transport})}
	if cfg.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(cfg.Endpoint))
	}

	g := &googleAPI{}
	var err error
	if g.catalog, err = dataplex.NewCatalogRESTClient(ctx, opts...); err != nil {
		return nil, fmt.Errorf("creating Dataplex catalog client: %w", err)
	}
	if g.glossary, err = dataplex.NewBusinessGlossaryRESTClient(ctx, opts...); err != nil {
		g.close()
		return nil, fmt.Errorf("creating Dataplex business glossary client: %w", err)
	}
	if g.lineage, err = lineage.NewRESTClient(ctx, opts...); err != nil {
		g.close()
		return nil, fmt.Errorf("creating Data Lineage client: %w", err)
	}
	return g, nil
}

func (g *googleAPI) close() {
	for _, c := range []interface{ Close() error }{g.catalog, g.glossary, g.lineage} {
		if c != nil {
			_ = c.Close()
		}
	}
}

// drain reads an iterator to its end.
func drain[T any](next func() (T, error)) ([]T, error) {
	var out []T
	for {
		v, err := next()
		if errors.Is(err, iterator.Done) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

func (g *googleAPI) listEntryGroups(ctx context.Context, parent string) ([]*dataplexpb.EntryGroup, error) {
	return drain(g.catalog.ListEntryGroups(ctx, &dataplexpb.ListEntryGroupsRequest{Parent: parent, PageSize: 1000}).Next)
}

func (g *googleAPI) listEntries(ctx context.Context, entryGroup string) ([]*dataplexpb.Entry, error) {
	return drain(g.catalog.ListEntries(ctx, &dataplexpb.ListEntriesRequest{Parent: entryGroup, PageSize: 100}).Next)
}

func (g *googleAPI) getEntry(ctx context.Context, name string) (*dataplexpb.Entry, error) {
	return g.catalog.GetEntry(ctx, &dataplexpb.GetEntryRequest{Name: name, View: dataplexpb.EntryView_ALL})
}

func (g *googleAPI) listGlossaries(ctx context.Context, parent string) ([]*dataplexpb.Glossary, error) {
	return drain(g.glossary.ListGlossaries(ctx, &dataplexpb.ListGlossariesRequest{Parent: parent, PageSize: 1000}).Next)
}

func (g *googleAPI) listCategories(ctx context.Context, glossary string) ([]*dataplexpb.GlossaryCategory, error) {
	return drain(g.glossary.ListGlossaryCategories(ctx, &dataplexpb.ListGlossaryCategoriesRequest{Parent: glossary, PageSize: 1000}).Next)
}

func (g *googleAPI) listTerms(ctx context.Context, glossary string) ([]*dataplexpb.GlossaryTerm, error) {
	return drain(g.glossary.ListGlossaryTerms(ctx, &dataplexpb.ListGlossaryTermsRequest{Parent: glossary, PageSize: 1000}).Next)
}

func (g *googleAPI) lookupEntryLinks(ctx context.Context, location, entry string, linkTypes []string) ([]*dataplexpb.EntryLink, error) {
	return drain(g.catalog.LookupEntryLinks(ctx, &dataplexpb.LookupEntryLinksRequest{
		Name: location, Entry: entry, EntryMode: dataplexpb.LookupEntryLinksRequest_TARGET, EntryLinkTypes: linkTypes, PageSize: 10,
	}).Next)
}

func (g *googleAPI) searchLinks(ctx context.Context, parent, targetFQN string) ([]*lineagepb.Link, error) {
	return drain(g.lineage.SearchLinks(ctx, &lineagepb.SearchLinksRequest{
		Parent:   parent,
		Criteria: &lineagepb.SearchLinksRequest_Target{Target: &lineagepb.EntityReference{FullyQualifiedName: targetFQN}},
		PageSize: 100,
	}).Next)
}

func (g *googleAPI) linkProcesses(ctx context.Context, parent string, links []string) ([]*lineagepb.ProcessLinks, error) {
	return drain(g.lineage.BatchSearchLinkProcesses(ctx, &lineagepb.BatchSearchLinkProcessesRequest{Parent: parent, Links: links, PageSize: 100}).Next)
}

func (g *googleAPI) getProcess(ctx context.Context, name string) (*lineagepb.Process, error) {
	return g.lineage.GetProcess(ctx, &lineagepb.GetProcessRequest{Name: name})
}
