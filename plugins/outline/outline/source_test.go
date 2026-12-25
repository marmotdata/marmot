package outline

import (
	"context"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetByMRN(t *testing.T, r *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := workspaceFake(t)
	r, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	coll := "mrn://asset/collection/outline/" + testCollection
	runbooks := "mrn://asset/document/outline/" + docRunbooks
	orders := "mrn://asset/document/outline/" + docOrders
	other := "mrn://asset/document/outline/" + docOther
	// Two collections, three published documents and one group; the draft is left out.
	require.Len(t, r.Assets, 6)

	c := assetByMRN(t, r, coll)
	assert.Equal(t, "Engineering", *c.Name)
	assert.Equal(t, "How we build things", *c.Description)
	assert.Equal(t, "read", c.Metadata["permission"])
	assert.Equal(t, "code", c.Metadata["icon"])
	assert.Equal(t, "https://wiki.example.com/collection/engineering-mqbfccA6uV", c.Metadata["url"])

	o := assetByMRN(t, r, orders)
	assert.Equal(t, "Orders pipeline", *o.Name)
	assert.Equal(t, "Document", o.Type)
	assert.Equal(t, "Ada Lovelace", o.Metadata["created_by"])
	assert.Equal(t, []string{"Ada Lovelace"}, o.Metadata["owners"])
	assert.Equal(t, "Grace Hopper", o.Metadata["last_edited_by"])
	assert.Equal(t, "Engineering", o.Metadata["collection"])
	assert.Equal(t, docRunbooks, o.Metadata["parent_document_id"])
	assert.Equal(t, false, o.Metadata["template"])
	assert.Equal(t, "https://wiki.example.com/doc/orders-pipeline-Z41UmY20ku", o.Metadata["url"])
	for k, v := range o.Metadata {
		assert.NotContains(t, strings.ToLower(k), "popularity", "drifting numbers stay out of metadata")
		if s, ok := v.(string); ok {
			assert.NotContains(t, s, "@example.com", "emails are left out")
		}
	}

	g := assetByMRN(t, r, "mrn://asset/team/outline/"+testGroup)
	assert.Equal(t, "Data team", *g.Name)
	assert.NotContains(t, g.Metadata, "member_count")

	assert.ElementsMatch(t, []string{
		coll + " -CONTAINS-> " + runbooks,
		runbooks + " -CONTAINS-> " + orders,
		"mrn://asset/collection/outline/" + otherColl + " -CONTAINS-> " + other,
		// Only the relative link counts: the other host's link and the outside link are not this Outline's documents.
		orders + " -REFERENCES-> " + runbooks,
		other + " -REFERENCES-> " + orders,
	}, edges(r))

	require.Len(t, r.Documentation, 3)
	assert.Equal(t, runbooks, r.Documentation[0].MRN)
	assert.Equal(t, "Top runbooks", r.Documentation[0].Content)
	assert.Equal(t, "Outline", r.Documentation[0].Source)

	// The listing filters by collection and pages by 100.
	lists := f.callsTo("documents.list")
	require.Len(t, lists, 2)
	assert.EqualValues(t, 100, lists[0].Body["limit"])
	assert.Equal(t, "marmot-plugin-outline", lists[0].Agent)
}

func TestDiscoverOptionsOff(t *testing.T) {
	f := workspaceFake(t)
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{
		"include_content": false, "include_owners": false, "include_links": false, "include_groups": false,
		"collections": []any{testCollection}, "zone": "wiki",
	}))
	require.NoError(t, err)
	require.Len(t, r.Assets, 3)
	assert.Empty(t, r.Documentation)
	assert.Empty(t, f.callsTo("groups.list"))
	for _, a := range r.Assets {
		assert.Contains(t, *a.MRN, "outline@wiki/")
		assert.NotContains(t, a.Metadata, "owners")
	}
	assert.Len(t, r.Lineage, 2, "CONTAINS only")
	assert.Len(t, f.callsTo("auth.info"), 1)
}

func TestAPrivateCollectionIsReadOnlyWhenNamed(t *testing.T) {
	for name, permission := range map[string]any{"private": nil, "a permission not known here": "admin", "none sent": ""} {
		t.Run(name, func(t *testing.T) {
			f := workspaceFake(t)
			private := collectionData(otherColl, "zzbfccA6uV", "Archive")
			private["permission"] = permission
			f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), private})

			r, err := f.source().Discover(context.Background(), f.config(nil))
			require.NoError(t, err)
			for _, a := range r.Assets {
				assert.NotContains(t, []string{"Archive", "Old notes"}, *a.Name)
			}
			assert.Len(t, r.Assets, 4)
			for _, c := range f.callsTo("documents.list") {
				assert.NotEqual(t, otherColl, c.Body["collectionId"], "its documents are not even read")
			}

			r, err = f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{otherColl}}))
			require.NoError(t, err)
			assetByMRN(t, r, "mrn://asset/collection/outline/"+otherColl)
			assetByMRN(t, r, "mrn://asset/document/outline/"+docOther)
		})
	}
}

func TestDiscoverUnknownCollectionFails(t *testing.T) {
	f := workspaceFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"collections": []any{"00000000-0000-4000-8000-000000000000"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one the API key can read")
}

func TestDiscoverFailsOnRefusedListing(t *testing.T) {
	f := workspaceFake(t)
	f.handle("documents.list", func(map[string]any) (int, any) {
		return 403, `{"ok":false,"error":"authorization_error","status":403,"message":"Authorization error"}`
	})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err, "a partial read fails the run")
	assert.Contains(t, err.Error(), "403")
}

func TestDiscoverRetriesRateLimit(t *testing.T) {
	f := workspaceFake(t)
	n := 0
	f.handle("collections.list", func(map[string]any) (int, any) {
		n++
		if n == 1 {
			return 429, `{"ok":false,"error":"rate_limit_exceeded","status":429}`
		}
		return 200, map[string]any{"ok": true, "data": []any{}}
	})
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_groups": false}))
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestDiscoverPagesUntilShortPage(t *testing.T) {
	f := workspaceFake(t)
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering")})
	f.handle("documents.list", func(body map[string]any) (int, any) {
		offset := int(body["offset"].(float64))
		count := 100
		if offset > 0 {
			count = 1
		}
		var data []any
		for i := range count {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", offset+i)
			data = append(data, doc(id, "", "Doc", "", testCollection, "", true))
		}
		return 200, map[string]any{"ok": true, "data": data}
	})
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_groups": false}))
	require.NoError(t, err)
	assert.Len(t, r.Assets, 102)
	assert.Len(t, f.callsTo("documents.list"), 2)
}

func TestMaxDocuments(t *testing.T) {
	f := workspaceFake(t)
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{"max_documents": 1, "include_groups": false}))
	require.NoError(t, err)
	assert.Len(t, r.Assets, 3, "two collections and one document")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name    string
		raw     pluginsdk.RawConfig
		wantErr string
		wantURL string
	}{
		{name: "cloud by default", raw: pluginsdk.RawConfig{"api_key": testKey}, wantURL: cloudURL},
		{name: "self-hosted with api suffix", raw: pluginsdk.RawConfig{"api_key": testKey, "url": "https://wiki.example.com/api/"}, wantURL: "https://wiki.example.com"},
		{name: "not a URL", raw: pluginsdk.RawConfig{"api_key": testKey, "url": "ftp://wiki"}, wantErr: "not an http or https address"},
		{name: "query refused", raw: pluginsdk.RawConfig{"api_key": testKey, "url": "https://wiki.example.com/?x=1"}, wantErr: "not an http or https address"},
		{name: "connected to cloud", raw: pluginsdk.RawConfig{"connection": "c1"}, wantURL: cloudURL},
		{name: "connected elsewhere", raw: pluginsdk.RawConfig{"connection": "c1", "url": "https://wiki.example.com"}, wantErr: "uses Outline's cloud"},
		{name: "bad collection", raw: pluginsdk.RawConfig{"api_key": testKey, "collections": []any{"eng"}}, wantErr: "not a collection ID"},
		{name: "bad tools collection", raw: pluginsdk.RawConfig{"api_key": testKey, "tools": map[string]any{"collections": []any{"eng"}}}, wantErr: "not a collection ID"},
		{name: "max too large", raw: pluginsdk.RawConfig{"api_key": testKey, "max_documents": 500000}, wantErr: "max"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Validate(tc.raw)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tc.wantErr))
				return
			}
			require.NoError(t, err)
			c, err := parseConfig(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.wantURL, c.URL)
			assert.True(t, c.IncludeContent && c.IncludeOwners && c.IncludeLinks && c.IncludeGroups)
			assert.Equal(t, defaultMaxDocuments, c.MaxDocuments)
		})
	}
}

func TestCredential(t *testing.T) {
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "c1"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API key")
}

func TestLinkedURLIDs(t *testing.T) {
	text := "[a](/doc/runbooks-G2v2O8dXUF) [b](/doc/G2v2O8dXUF) [c](https://wiki.example.com/doc/x-Z41UmY20ku#h) [d](https://evil.example.com/doc/x-Q1w2E3r4T5) [e](/collection/x-AAAAAAAAAA) [f](/doc/too-short)"
	assert.Equal(t, []string{"G2v2O8dXUF", "Z41UmY20ku"}, linkedURLIDs(text, "", "wiki.example.com"))
	assert.Equal(t, []string{"G2v2O8dXUF"}, linkedURLIDs(text, "127.0.0.1:3000"))
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "outline", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.Len(t, m.AssetSchemas, 3)
}

func TestAtMaxDocumentsOnlyACollectionCutShortIsUnread(t *testing.T) {
	const third = "11111111-2222-4333-8444-555555555555"
	for name, permission := range map[string]any{"every collection open": "read", "one private": nil} {
		t.Run(name, func(t *testing.T) {
			f := workspaceFake(t)
			last := collectionData(third, "zzbfccA6uW", "Board")
			last["permission"] = permission
			f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), collectionData(otherColl, "zzbfccA6uV", "Archive"), last})
			r, err := f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"max_documents": 1, "include_groups": false}))
			require.NoError(t, err)
			if permission == nil {
				assert.Empty(t, r.NotRead, "Marmot would keep a document moved to the private collection")
				return
			}
			// The third holds no documents of its own, so the run read all of it.
			require.Len(t, r.NotRead, 1)
			assert.Equal(t, "mrn://asset/collection/outline/"+otherColl, r.NotRead[0].Under)
			assert.Equal(t, documentType, r.NotRead[0].Type)
		})
	}
}
