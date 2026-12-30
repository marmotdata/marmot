package webaddresses

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testHasher(t *testing.T) hasher {
	t.Helper()
	h, err := newHasher([]byte("a secret of the server"))
	require.NoError(t, err)
	return h
}

func found(text string) []string {
	out := []string{}
	addressesIn(text, func(a string) bool { out = append(out, a); return true })
	return out
}

func TestAddressesAreFoundInTextAsPeopleAndPluginsWriteIt(t *testing.T) {
	for text, want := range map[string][]string{
		"See https://docs.example.com/a/b.":                                      {"https://docs.example.com/a/b"},
		"(https://docs.example.com/a), HTTP://Docs.example.com/b!":               {"https://docs.example.com/a", "http://Docs.example.com/b"},
		"[plan](https://docs.example.com/a) and <https://docs.example.com/b>":    {"https://docs.example.com/a", "https://docs.example.com/b"},
		"https://en.example.org/wiki/Mercury_(planet)":                           {"https://en.example.org/wiki/Mercury_(planet)"},
		"(see https://en.example.org/wiki/Mercury_(planet))":                     {"https://en.example.org/wiki/Mercury_(planet)"},
		"<https://docs.example.com/a|the plan>":                                  {"https://docs.example.com/a"},
		`{"link": "https://docs.example.com/a\nnext", "b": "http://b.example"}`:  {"https://docs.example.com/a", "http://b.example"},
		`<a href='https://docs.example.com/a'>https://docs.example.com/a</a>`:    {"https://docs.example.com/a", "https://docs.example.com/a"},
		"postgres://db.example/a s3://bucket/a ://x mailto:jane@example.com":     {},
		"https://docs.example.com/" + strings.Repeat("a", maxAddress) + " after": {},
		"no address, only docs.example.com":                                      {},
	} {
		assert.Equal(t, want, found(text), text)
	}
	// An address the end of what is read cuts in two would be another one
	assert.Empty(t, found(strings.Repeat(" ", maxText-30)+"https://docs.example.com/abcde"))
}

func TestOnlyTheHostOfAnAddressIsKept(t *testing.T) {
	h := testHasher(t)
	plain, ok := h.pointer("https://docs.example.com/document/d/abc")
	require.True(t, ok)
	assert.Equal(t, "docs.example.com", plain.host)
	assert.Equal(t, h.part("document"), plain.first)
	assert.Equal(t, h.part("d"), plain.second)
	for _, same := range []string{
		"http://docs.example.com/document/d/abc/",
		"https://jane:secret@docs.example.com/document/d/abc?token=secret#jane",
		"https://WWW.Docs.Example.com./document//d/abc?utm_source=x",
	} {
		p, ok := h.pointer(same)
		assert.True(t, ok, same)
		assert.Equal(t, plain, p, same)
	}
	other, err := newHasher([]byte("a secret of another server"))
	require.NoError(t, err)
	elsewhere, _ := other.pointer("https://docs.example.com/document/d/abc")
	assert.NotEqual(t, plain.address, elsewhere.address)
	assert.NotEqual(t, plain.first, elsewhere.first)

	root, ok := h.pointer("https://docs.example.com/")
	require.True(t, ok)
	assert.Zero(t, root.first)
	assert.Zero(t, root.second)
	for _, none := range []string{
		"https://localhost/a", "http://app.localhost:3000", "http://127.0.0.1:8080/a", "http://[::1]/a", "http://10.0.0.5/a", "http://2130706433/a", "https:///a", "https://${HOST}/a", "https://{account}.example.com/a", "https://-/a",
		// A password or token with a slash in it, which would leave the user or a part of the token as the host
		"https://jane.doe:12/34@docs.example.com/a", "https://ghptoken/rest@docs.example.com/a",
	} {
		p, ok := h.pointer(none)
		assert.False(t, ok, "%s gives %+v", none, p)
	}
	_, ok = h.pointer("https://social.example.com/@jane/12")
	assert.True(t, ok)
	_, ok = h.pointer("https://tickets.corp.internal/browse/OPS-1")
	assert.True(t, ok)
}

func TestAHostileTextIsReadInOneGo(t *testing.T) {
	h := testHasher(t)
	r := &Reader{hasher: h}
	for name, text := range map[string]string{
		"only schemes":     strings.Repeat("https://", maxText/8),
		"only colons":      strings.Repeat("://", maxText/3),
		"brackets":         "https://a.example/" + strings.Repeat("(", 1000) + strings.Repeat(")", 1000) + " " + strings.Repeat("https://a.example/) ", 9000),
		"one long address": "https://a.example/" + strings.Repeat("a", maxText-20),
		"many addresses":   strings.Repeat("https://a.example/x ", 9000) + strings.Repeat("https://a.b ", 1000),
		"escapes":          strings.Repeat("https://%zz.%41/%zz ", 9000),
	} {
		start := time.Now()
		for range 10 {
			r.look(&texts{found: map[int64]pointer{}}, text)
		}
		assert.Less(t, time.Since(start), 3*time.Second, name)
	}
	got := &texts{found: map[int64]pointer{}}
	var many strings.Builder
	for i := range 500 {
		many.WriteString("https://a.example/" + strings.Repeat("b", i+1) + " ")
	}
	r.look(got, many.String())
	assert.Len(t, got.found, maxAddresses)
}

func TestAnAssetIsNoPointerToItself(t *testing.T) {
	r := &Reader{hasher: testHasher(t)}
	own := func(mrn, name, page string, links, byPeople []string, address string) bool {
		p, ok := r.pointer(address)
		require.True(t, ok)
		return r.own(mrn, name, page, links, byPeople)[p.address]
	}
	const issue, brand = "https://site.example.net/browse/OPS-12", "https://help.example.com"
	assert.True(t, own(`mrn://asset/issue/jira@z/"site.example.net".ops.ops-12`, "Fix it", issue, []string{issue}, nil, issue))
	assert.True(t, own("mrn://asset/issue/jira@z/x.ops-12", "Fix it", issue, nil, nil, issue), "the url in the metadata holds its key")
	assert.True(t, own("mrn://asset/issue/jira@z/x.ops-12", "Fix it", "", []string{issue}, nil, issue), "a link holds its key")
	assert.True(t, own("mrn://asset/brand/zendesk@z/x.3601", "Help", brand, []string{brand}, nil, brand), "the root of a site has no key")
	assert.True(t, own("mrn://asset/page/notion@z/0a1b2c3d-0000-1111-2222-333344445555", "Plan", "https://pages.example.com/Plan-0a1b2c3d000011112222333344445555", nil, nil, "https://pages.example.com/Plan-0a1b2c3d000011112222333344445555"))
	assert.False(t, own("mrn://asset/datasource/grafana@z/metrics", "Metrics", "http://prom.internal:9090", nil, nil, "http://prom.internal:9090"), "where a source reads from")
	assert.False(t, own("mrn://asset/exposure/dbt@z/weekly_sales", "Weekly sales", "", []string{"https://bi.example.com/dashboards/77"}, nil, "https://bi.example.com/dashboards/77"), "a link elsewhere")
	runbook := "https://wiki.example.com/runbooks/checkout"
	assert.False(t, own("mrn://asset/service/kubernetes@z/shop.checkout", "checkout", "", []string{runbook}, []string{runbook}, runbook), "a link a person added")
}
