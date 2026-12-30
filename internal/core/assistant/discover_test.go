package assistant

import (
	"net/url"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/consolepages"
)

func TestDiscoverLinksTakeDiscoversOwnParameters(t *testing.T) {
	api := &fakeAPI{get: map[string]string{
		"/api/v1/search": `{"results":[],"total":843,"limit":1,"offset":0}`,
		"/api/v1/teams":  `{"teams":[{"id":"7b0c3a52-6a0e-4a43-9a52-2b6f4a1c8d11","name":"Data"}],"total":1}`,
	}}
	tr := &transport{api: api, token: "alice-token"}
	for name, c := range map[string]struct {
		in      discoverInput
		want    url.Values
		total   int
		noteHas string
	}{
		"filters": {
			in:    discoverInput{Kind: "asset", Types: []string{"Table"}, Providers: []string{"PostgreSQL"}, Tags: []string{"pii", "a,b"}, Owner: "me"},
			want:  url.Values{"kind": {"asset"}, "types": {"Table"}, "providers": {"PostgreSQL"}, "tags": {"pii"}, "owner": {"me-id"}},
			total: 843,
		},
		"query language": {
			in:    discoverInput{Query: `@provider: "kafka" AND @name contains "customer"`},
			want:  url.Values{"q": {`@provider: "kafka" AND @name contains "customer"`}},
			total: 843,
		},
		"words are not counted": {
			in:   discoverInput{Query: "customers"},
			want: url.Values{"q": {"customers"}},
		},
		"a query it cannot read falls back to the filters": {
			in:      discoverInput{Kind: "asset", Query: `@owner: "me"`},
			want:    url.Values{"kind": {"asset"}},
			total:   843,
			noteHas: "could not be read",
		},
		"a team by name": {
			in:    discoverInput{Owner: "data"},
			want:  url.Values{"owner": {"7b0c3a52-6a0e-4a43-9a52-2b6f4a1c8d11"}},
			total: 843,
		},
		"glossary terms": {
			in:    discoverInput{Kind: "glossary_term"},
			want:  url.Values{"kind": {"glossary"}},
			total: 843,
		},
	} {
		path, total, said, problem := discoverLink(t.Context(), tr, "me-id", c.in)
		note := said.under("")
		if problem != "" {
			t.Errorf("%s: %v", name, problem)
			continue
		}
		rest, ok := strings.CutPrefix(path, "/discover?")
		if !ok {
			t.Errorf("%s: %s", name, path)
			continue
		}
		got, _ := url.ParseQuery(rest)
		if got.Encode() != c.want.Encode() || total != c.total || !strings.Contains(note, c.noteHas) {
			t.Errorf("%s: %s, %d, %q", name, path, total, note)
		}
		if _, ok := cleanPath(path); !ok {
			t.Errorf("%s: %s is not a page", name, path)
		}
	}
	if _, _, _, problem := discoverLink(t.Context(), tr, "me-id", discoverInput{}); problem == "" {
		t.Error("no filters made a link")
	}
	if _, _, _, problem := discoverLink(t.Context(), tr, "me-id", discoverInput{Kind: "pipeline"}); problem == "" {
		t.Error("an unknown kind made a link")
	}
	// The count reads search as the person, with Discover's own kinds and filters
	for _, r := range api.reads() {
		if r.path == "/api/v1/search" {
			if r.auth != "Bearer alice-token" {
				t.Errorf("search read as %q", r.auth)
			}
		}
	}
}

func TestButtonsToAPluginsPagesCarryItsLogo(t *testing.T) {
	tr := &transport{api: &fakeAPI{get: map[string]string{
		"/api/v1/ingestion/schedules/s1": `{"id":"s1","name":"Prod","plugin_id":"Snowflake"}`,
	}}, token: "t"}
	for path, want := range map[string]string{
		"/pipelines/new?plugin=kafka":  "kafka",
		"/pipelines/new":               "",
		consolepages.Pipelines + "/s1": "snowflake",
		"/settings/members":            "",
	} {
		if got := pluginOfPath(t.Context(), tr, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestSearchesWithMoreOfferDiscover(t *testing.T) {
	var r turnRows
	r.searched([]byte(`{"query":"customers","kinds":["asset"]}`), "Results 1 to 10 for \"customers\", kind asset; there are more.\n- customers (asset, Table)\n  id: x")
	if r.more == nil || r.more.Query != "customers" || r.more.Kind != "asset" {
		t.Fatalf("more = %+v", r.more)
	}
	var all turnRows
	all.searched([]byte(`{"query":"customers"}`), "Results 1 to 2 for \"customers\"; that's all of them.")
	all.searched([]byte(`{"types":["Table"]}`), "2 results match type Table; showing 1 to 2.")
	if all.more != nil {
		t.Errorf("more = %+v", all.more)
	}
	var some turnRows
	some.searched([]byte(`{"types":["Table"]}`), "843 results match type Table; showing 1 to 10.")
	if some.more == nil || some.more.Types[0] != "Table" {
		t.Errorf("more = %+v", some.more)
	}
}
