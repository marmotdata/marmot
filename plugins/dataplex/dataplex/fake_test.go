package dataplex

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"cloud.google.com/go/datacatalog/lineage/apiv1/lineagepb"
	"cloud.google.com/go/dataplex/apiv1/dataplexpb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

// fakeAPI serves a small Dataplex catalog from memory. failOn makes any call whose name or parent contains it fail.
type fakeAPI struct {
	groups     map[string][]*dataplexpb.EntryGroup
	entries    map[string][]*dataplexpb.Entry
	full       map[string]*dataplexpb.Entry
	glossaries map[string][]*dataplexpb.Glossary
	categories map[string][]*dataplexpb.GlossaryCategory
	terms      map[string][]*dataplexpb.GlossaryTerm
	entryLinks map[string][]*dataplexpb.EntryLink
	links      map[string][]*lineagepb.Link
	processes  map[string]*lineagepb.Process
	processOf  map[string]string

	failOn string
	calls  []string
}

func (f *fakeAPI) check(call, name string) error {
	f.calls = append(f.calls, call+" "+name)
	if f.failOn != "" && strings.Contains(call+" "+name, f.failOn) {
		return status.Error(codes.PermissionDenied, "permission denied on "+name)
	}
	return nil
}

func (f *fakeAPI) listEntryGroups(_ context.Context, parent string) ([]*dataplexpb.EntryGroup, error) {
	return f.groups[parent], f.check("listEntryGroups", parent)
}

func (f *fakeAPI) listEntries(_ context.Context, group string) ([]*dataplexpb.Entry, error) {
	if err := f.check("listEntries", group); err != nil {
		return nil, err
	}
	list, ok := f.entries[group]
	if !ok {
		return nil, status.Error(codes.NotFound, group+" not found")
	}
	out := make([]*dataplexpb.Entry, 0, len(list))
	for _, e := range list {
		// The list answer carries no aspects.
		out = append(out, &dataplexpb.Entry{Name: e.GetName(), EntryType: e.GetEntryType(), FullyQualifiedName: e.GetFullyQualifiedName()})
	}
	return out, nil
}

func (f *fakeAPI) getEntry(_ context.Context, name string) (*dataplexpb.Entry, error) {
	if err := f.check("getEntry", name); err != nil {
		return nil, err
	}
	// The API answers to a project ID or number alike.
	for n, e := range f.full {
		if nameKey(n) == nameKey(name) {
			return e, nil
		}
	}
	return nil, status.Error(codes.NotFound, name+" not found")
}

func (f *fakeAPI) listGlossaries(_ context.Context, parent string) ([]*dataplexpb.Glossary, error) {
	return f.glossaries[parent], f.check("listGlossaries", parent)
}

func (f *fakeAPI) listCategories(_ context.Context, g string) ([]*dataplexpb.GlossaryCategory, error) {
	return f.categories[g], f.check("listCategories", g)
}

func (f *fakeAPI) listTerms(_ context.Context, g string) ([]*dataplexpb.GlossaryTerm, error) {
	return f.terms[g], f.check("listTerms", g)
}

func (f *fakeAPI) lookupEntryLinks(_ context.Context, _, entry string, _ []string) ([]*dataplexpb.EntryLink, error) {
	return f.entryLinks[entry], f.check("lookupEntryLinks", entry)
}

func (f *fakeAPI) searchLinks(_ context.Context, parent, fqn string) ([]*lineagepb.Link, error) {
	return f.links[fqn], f.check("searchLinks", parent+" "+fqn)
}

func (f *fakeAPI) linkProcesses(_ context.Context, parent string, links []string) ([]*lineagepb.ProcessLinks, error) {
	if err := f.check("linkProcesses", parent); err != nil {
		return nil, err
	}
	byProcess := map[string]*lineagepb.ProcessLinks{}
	var out []*lineagepb.ProcessLinks
	for _, l := range links {
		p := f.processOf[l]
		if p == "" {
			continue
		}
		if byProcess[p] == nil {
			byProcess[p] = &lineagepb.ProcessLinks{Process: p}
			out = append(out, byProcess[p])
		}
		byProcess[p].Links = append(byProcess[p].Links, &lineagepb.ProcessLinkInfo{Link: l})
	}
	return out, nil
}

func (f *fakeAPI) getProcess(_ context.Context, name string) (*lineagepb.Process, error) {
	if err := f.check("getProcess", name); err != nil {
		return nil, err
	}
	return f.processes[name], nil
}

func (f *fakeAPI) close() {}

func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	require.NoError(t, err)
	return s
}

const (
	loc      = "projects/e2e-project/locations/us"
	bqGroup  = loc + "/entryGroups/@bigquery"
	gcsGroup = loc + "/entryGroups/@cloud_storage"
	crmGroup = loc + "/entryGroups/crm"
	// The API names the project by number in some answers.
	numLoc     = "projects/123456789/locations/us"
	glossaryID = loc + "/glossaries/commerce"
)

func sysAspect(t *testing.T, id string, data map[string]any) *dataplexpb.Aspect {
	return &dataplexpb.Aspect{AspectType: "projects/dataplex-types/locations/global/aspectTypes/" + id, Data: mustStruct(t, data)}
}

// catalog is the fake catalog the unit tests read: the same shape as the end-to-end fixture.
func catalog(t *testing.T) *fakeAPI {
	f := &fakeAPI{
		groups:     map[string][]*dataplexpb.EntryGroup{},
		entries:    map[string][]*dataplexpb.Entry{},
		full:       map[string]*dataplexpb.Entry{},
		glossaries: map[string][]*dataplexpb.Glossary{},
		categories: map[string][]*dataplexpb.GlossaryCategory{},
		terms:      map[string][]*dataplexpb.GlossaryTerm{},
		entryLinks: map[string][]*dataplexpb.EntryLink{},
		links:      map[string][]*lineagepb.Link{},
		processes:  map[string]*lineagepb.Process{},
		processOf:  map[string]string{},
	}
	f.groups[loc] = []*dataplexpb.EntryGroup{
		{Name: bqGroup}, {Name: gcsGroup}, {Name: loc + "/entryGroups/@dataplex"},
		{Name: crmGroup, DisplayName: "CRM", Description: "Entries for the CRM system", Labels: map[string]string{"team": "sales", "api_token": "nope"}},
	}
	add := func(group string, e *dataplexpb.Entry) {
		f.entries[group] = append(f.entries[group], e)
		f.full[e.GetName()] = e
	}
	dataset := bqGroup + "/entries/bigquery.googleapis.com/projects/e2e-project/datasets/sales"
	orders := dataset + "/tables/orders"
	revenue := dataset + "/tables/daily_revenue"
	add(bqGroup, &dataplexpb.Entry{Name: dataset, EntryType: bq + "dataset", FullyQualifiedName: "bigquery:e2e-project.sales", EntrySource: &dataplexpb.EntrySource{DisplayName: "sales"}})
	add(bqGroup, &dataplexpb.Entry{
		Name: orders, EntryType: bq + "table", FullyQualifiedName: "bigquery:e2e-project.sales.orders", ParentEntry: dataset,
		EntrySource: &dataplexpb.EntrySource{DisplayName: "orders", System: "BigQuery", Platform: "GCP", Resource: "//bigquery.googleapis.com/projects/e2e-project/datasets/sales/tables/orders", Description: "Source description", Labels: map[string]string{"env": "prod", "db_password": "hunter2"}},
		Aspects: map[string]*dataplexpb.Aspect{
			"dataplex-types.global.schema": sysAspect(t, "schema", map[string]any{"fields": []any{
				map[string]any{"name": "order_id", "dataType": "INT64", "metadataType": "NUMBER", "mode": "REQUIRED", "description": "Order key"},
				map[string]any{"name": "amount", "dataType": "NUMERIC", "metadataType": "NUMBER", "mode": "NULLABLE"},
				map[string]any{"name": "shipping", "dataType": "RECORD", "metadataType": "STRUCT", "mode": "NULLABLE", "fields": []any{
					map[string]any{"name": "city", "dataType": "STRING", "metadataType": "STRING", "mode": "NULLABLE"},
				}},
			}}),
			"dataplex-types.global.descriptions": sysAspect(t, "descriptions", map[string]any{"description": "From descriptions", "fields": []any{map[string]any{"name": "amount", "description": "Order total in GBP"}}}),
			"dataplex-types.global.overview":     sysAspect(t, "overview", map[string]any{"content": "<p>One row per order.</p><p>Loaded &amp; checked nightly.</p>", "contentType": "HTML"}),
			"dataplex-types.global.contacts": sysAspect(t, "contacts", map[string]any{"identities": []any{
				map[string]any{"role": "owner", "name": "Jane Doe", "id": "jane.doe@example.com"},
				map[string]any{"role": "steward", "name": "Data Ops <data-ops@example.com>", "id": "data-ops@example.com"},
				map[string]any{"role": "producer", "name": "pipeline@e2e-project.iam.gserviceaccount.com"},
			}}),
			"dataplex-types.global.usage":                    sysAspect(t, "usage", map[string]any{"metrics": []any{map[string]any{"name": "queries", "value": 42.0}}}),
			"123456789.us.data-classification":               {AspectType: numLoc + "/aspectTypes/data-classification", Data: mustStruct(t, map[string]any{"level": "internal", "api_token": "tok-123", "notes": "jdbc:postgresql://u:pw@db/x", "reviewed": true})},
			"123456789.us.data-classification@Schema.amount": {AspectType: numLoc + "/aspectTypes/data-classification", Path: "Schema.amount", Data: mustStruct(t, map[string]any{"level": "confidential"})},
		},
	})
	add(bqGroup, &dataplexpb.Entry{
		Name: revenue, EntryType: bq + "table", FullyQualifiedName: "bigquery:e2e-project.sales.daily_revenue", ParentEntry: dataset,
		EntrySource: &dataplexpb.EntrySource{DisplayName: "daily_revenue"},
		Aspects: map[string]*dataplexpb.Aspect{
			"dataplex-types.global.schema": sysAspect(t, "schema", map[string]any{"fields": []any{
				map[string]any{"name": "day", "dataType": "DATE", "metadataType": "DATETIME", "mode": "REQUIRED"},
				map[string]any{"name": "total", "dataType": "NUMERIC", "metadataType": "NUMBER", "mode": "NULLABLE"},
			}}),
		},
	})
	add(gcsGroup, &dataplexpb.Entry{Name: gcsGroup + "/entries/storage.googleapis.com/projects/e2e-project/buckets/e2e-raw", EntryType: "projects/dataplex-types/locations/global/entryTypes/storage-bucket", FullyQualifiedName: "gcs:e2e-raw", EntrySource: &dataplexpb.EntrySource{DisplayName: "e2e-raw"}})
	add(crmGroup, &dataplexpb.Entry{
		Name: crmGroup + "/entries/accounts", EntryType: "projects/e2e-project/locations/global/entryTypes/crm-object", FullyQualifiedName: "custom:crm.accounts",
		EntrySource: &dataplexpb.EntrySource{DisplayName: "CRM accounts", Description: "Customer accounts kept in the CRM", System: "crm"},
		Aspects:     map[string]*dataplexpb.Aspect{"dataplex-types.global.generic": sysAspect(t, "generic", map[string]any{"type": "table", "system": "crm"})},
	})

	f.glossaries[loc] = []*dataplexpb.Glossary{{Name: glossaryID, DisplayName: "Commerce", Description: "Commerce terms"}}
	f.categories[glossaryID] = []*dataplexpb.GlossaryCategory{{Name: glossaryID + "/categories/sales", DisplayName: "Sales", Description: "Sales terms", Parent: glossaryID}}
	orderTerm := numLoc + "/glossaries/commerce/terms/order"
	revenueTerm := numLoc + "/glossaries/commerce/terms/revenue"
	f.terms[glossaryID] = []*dataplexpb.GlossaryTerm{
		{Name: orderTerm, DisplayName: "Order", Description: "A confirmed purchase", Parent: glossaryID + "/categories/sales"},
		{Name: revenueTerm, DisplayName: "Revenue", Description: "Money earned from orders", Parent: glossaryID},
	}
	ref := func(name string, typ dataplexpb.EntryLink_EntryReference_Type, path string) *dataplexpb.EntryLink_EntryReference {
		return &dataplexpb.EntryLink_EntryReference{Name: name, Type: typ, Path: path}
	}
	orderEntry := numLoc + "/entryGroups/@dataplex/entries/" + orderTerm
	revenueEntry := numLoc + "/entryGroups/@dataplex/entries/" + revenueTerm
	numOrders := strings.Replace(orders, loc, numLoc, 1)
	f.entryLinks[orderEntry] = []*dataplexpb.EntryLink{
		{EntryLinkType: linkDefinition, EntryReferences: []*dataplexpb.EntryLink_EntryReference{ref(numOrders, dataplexpb.EntryLink_EntryReference_SOURCE, "Schema.order_id"), ref(orderEntry, dataplexpb.EntryLink_EntryReference_TARGET, "")}},
	}
	f.entryLinks[revenueEntry] = []*dataplexpb.EntryLink{
		{EntryLinkType: linkDefinition, EntryReferences: []*dataplexpb.EntryLink_EntryReference{ref(numOrders, dataplexpb.EntryLink_EntryReference_SOURCE, ""), ref(revenueEntry, dataplexpb.EntryLink_EntryReference_TARGET, "")}},
		{EntryLinkType: linkDefinition, EntryReferences: []*dataplexpb.EntryLink_EntryReference{ref(revenue, dataplexpb.EntryLink_EntryReference_SOURCE, ""), ref(revenueEntry, dataplexpb.EntryLink_EntryReference_TARGET, "")}},
		{EntryLinkType: linkRelated, EntryReferences: []*dataplexpb.EntryLink_EntryReference{ref(orderEntry, dataplexpb.EntryLink_EntryReference_SOURCE, ""), ref(revenueEntry, dataplexpb.EntryLink_EntryReference_TARGET, "")}},
	}

	process := numLoc + "/processes/daily-revenue"
	f.links["bigquery:e2e-project.sales.daily_revenue"] = []*lineagepb.Link{
		{Name: numLoc + "/links/l1", Source: &lineagepb.EntityReference{FullyQualifiedName: "bigquery:e2e-project.sales.orders"}, Target: &lineagepb.EntityReference{FullyQualifiedName: "bigquery:e2e-project.sales.daily_revenue"}},
		{Name: numLoc + "/links/l2", Source: &lineagepb.EntityReference{FullyQualifiedName: "bigquery:e2e-project.sales.orders", Field: []string{"amount"}}, Target: &lineagepb.EntityReference{FullyQualifiedName: "bigquery:e2e-project.sales.daily_revenue", Field: []string{"total"}}},
	}
	f.processOf[numLoc+"/links/l1"] = process
	f.processOf[numLoc+"/links/l2"] = process
	f.processes[process] = &lineagepb.Process{Name: process, DisplayName: "daily revenue rollup", Origin: &lineagepb.Origin{SourceType: lineagepb.Origin_BIGQUERY, Name: "projects/e2e-project/locations/us"}, Attributes: map[string]*structpb.Value{"sql": structpb.NewStringValue("select 1")}}
	return f
}

func (f *fakeAPI) String() string { return fmt.Sprint(f.calls) }
