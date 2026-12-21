package discourse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{noSleep: true}
	r, err := s.Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return r
}

func byMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	m := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		m[*a.MRN] = a
	}
	return m
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, l := range r.Lineage {
		out = append(out, l.Source+" "+l.Type+" "+l.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"topic_categories": []any{"engineering/runbooks"}, "topic_tags": []any{"deploy"}, "group_members": true})
	h := `"` + f.host() + `"`
	mrn := func(kind, part string) string { return "mrn://asset/" + kind + "/discourse/" + h + "." + part }
	assets := byMRN(r)

	want := []string{
		mrn("category", "1"), mrn("category", "2"), mrn("category", "3"),
		mrn("tag", "orders"), mrn("tag", "deploy"), mrn("tag-group", "5"), mrn("group", "oncall"), mrn("group", "secret-club"),
		// Wiki 10, pinned 12, banner 13 and 11 from Runbooks with the deploy tag. Never the definition topic 1, chat 14, the staff wiki 15, the unlisted 16, the private message 17 or the untagged 18.
		mrn("topic", "10"), mrn("topic", "11"), mrn("topic", "12"), mrn("topic", "13"),
	}
	var got []string
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, want, got)

	runbooks := assets[mrn("category", "2")]
	assert.Equal(t, map[string]any{"category_id": int64(2), "slug": "runbooks", "parent": "Engineering", "read_restricted": false, "url": f.url() + "/c/engineering/runbooks/2"}, runbooks.Metadata)
	assert.Equal(t, "How we build things.", *assets[mrn("category", "1")].Description)
	assert.Equal(t, true, assets[mrn("category", "3")].Metadata["read_restricted"])

	orders := assets[mrn("topic", "10")]
	assert.Equal(t, "Orders service", *orders.Name)
	assert.Equal(t, "Orders", *orders.Description)
	assert.Equal(t, map[string]any{
		"topic_id": int64(10), "title": "Orders service", "category": "Engineering", "category_id": int64(1), "tags": []string{"orders"},
		"wiki": true, "pinned": false, "banner": false, "closed": false, "archived": false, "created_at": "2026-01-02T03:04:05Z",
		"url": f.url() + "/t/orders-service/10",
	}, orders.Metadata)
	assert.Equal(t, true, assets[mrn("topic", "13")].Metadata["banner"])
	assert.Equal(t, true, assets[mrn("topic", "12")].Metadata["pinned"])

	oncall := assets[mrn("group", "oncall")]
	assert.Equal(t, map[string]any{"group_id": int64(40), "group": "oncall", "full_name": "On call", "visibility": "public", "members": []string{"Ada Lovelace", "Cy Young", "bob"}, "url": f.url() + "/g/oncall"}, oncall.Metadata)
	assert.Equal(t, "The on-call rota.", *oncall.Description)
	assert.Equal(t, "members", assets[mrn("group", "secret-club")].Metadata["visibility"])
	assert.NotContains(t, assets[mrn("group", "secret-club")].Metadata, "members")
	assert.Equal(t, map[string]any{"tag_group_id": int64(5), "one_per_topic": true}, assets[mrn("tag-group", "5")].Metadata)

	assert.ElementsMatch(t, []string{
		mrn("category", "1") + " CONTAINS " + mrn("category", "2"),
		mrn("tag-group", "5") + " CONTAINS " + mrn("tag", "orders"),
		mrn("category", "1") + " CONTAINS " + mrn("topic", "10"),
		mrn("tag", "orders") + " CONTAINS " + mrn("topic", "10"),
		mrn("topic", "10") + " REFERENCES " + mrn("topic", "11"),
		mrn("category", "2") + " CONTAINS " + mrn("topic", "11"),
		mrn("tag", "orders") + " CONTAINS " + mrn("topic", "11"),
		mrn("tag", "deploy") + " CONTAINS " + mrn("topic", "11"),
		mrn("category", "1") + " CONTAINS " + mrn("topic", "12"),
		mrn("category", "1") + " CONTAINS " + mrn("topic", "13"),
	}, edges(r))

	require.Len(t, r.Documentation, 4)
	assert.Equal(t, mrn("topic", "10"), r.Documentation[0].MRN)
	assert.Equal(t, "## Orders\n\nThe **orders** service. See [deploying](/t/deploying-orders/11), [the welcome](http://forum.test/t/12), [elsewhere](https://elsewhere.test/t/x/13) and @ada.\n\n- one\n- two\n\n```sql\nselect 1;\n```", r.Documentation[0].Content)

	assert.Contains(t, r.Statistics, pluginsdk.Statistic{AssetMRN: mrn("category", "1"), MetricName: "topic_count", Value: 4})

	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapPM, trapReply, "oncall@private.example", "eng@private.example", "payroll", "Europe/London", "Private chat"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, b := discover(t, f, nil), discover(t, f, nil)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(a), strip(b))
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"wiki_topics": false, "pinned_topics": false, "include_tags": false, "include_groups": false, "include_content": false, "restricted_topics": true, "topic_categories": []any{"staff"}})
	var types []string
	for _, a := range r.Assets {
		if !slices.Contains(types, a.Type) {
			types = append(types, a.Type)
		}
	}
	assert.ElementsMatch(t, []string{categoryType, topicType}, types)
	assert.Contains(t, byMRN(r), `mrn://asset/topic/discourse/"`+f.host()+`".15`)
	assert.Len(t, byMRN(r), 4)
	assert.Empty(t, r.Documentation)
	assert.Zero(t, f.callsTo("GET /tags.json"))
	assert.Zero(t, f.callsTo("GET /groups.json"))
	assert.Zero(t, f.callsTo("GET /groups/"), "members are read only when group_members is on")
}

func TestDiscoverFailsOnRefusal(t *testing.T) {
	f := newFake(t)
	f.noTagGroup = true
	_, err := (&Source{noSleep: true}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "staff")

	_, err = (&Source{noSleep: true}).Discover(context.Background(), f.config(map[string]any{"api_key": "wrong"}))
	require.Error(t, err)

	f.noTagGroup = false
	_, err = (&Source{noSleep: true}).Discover(context.Background(), f.config(map[string]any{"topic_categories": []any{"nope"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no category "nope"`)
}

func TestConfig(t *testing.T) {
	c, err := parseConfig(pluginsdk.RawConfig{"url": "https://Forum.Example.com/"})
	require.NoError(t, err)
	assert.Equal(t, "https://forum.example.com", c.URL)
	assert.True(t, c.WikiTopics && c.PinnedTopics && c.IncludeContent && c.IncludeLinks && c.IncludeTags && c.IncludeGroups)
	assert.False(t, c.GroupMembers || c.RestrictedTopics)
	assert.Equal(t, defaultMaxTopics, c.MaxTopics)
	assert.Equal(t, defaultMaxMembers, c.MaxGroupMembers)

	c, err = parseConfig(pluginsdk.RawConfig{"url": "https://f.example", "wiki_topics": false, "topic_categories": []any{"Eng/Runbooks"}})
	require.NoError(t, err)
	assert.False(t, c.WikiTopics)
	assert.Equal(t, []string{"eng/runbooks"}, c.TopicCategories)

	for _, bad := range []pluginsdk.RawConfig{
		{},
		{"url": "ftp://f.example"},
		{"url": "https://f.example?x=1"},
		{"url": "https://f.example", "api_username": "system"},
		{"url": "https://f.example", "topic_categories": []any{"a/b/c"}},
		{"url": "https://f.example", "topic_tags": []any{"a b"}},
		{"url": "https://f.example", "tools": map[string]any{"categories": []any{"#x"}}},
		{"url": "https://f.example", "max_topics": 0.5},
	} {
		_, err := parseConfig(bad)
		assert.Error(t, err, "%v", bad)
	}
}

func TestRetryAfter(t *testing.T) {
	f := newFake(t)
	f.rateLimit = 2
	var waits []time.Duration
	base, _ := url.Parse(f.url())
	c := newClient(base, fakeKey, fakeUser)
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	var site siteInfo
	require.NoError(t, c.get(context.Background(), "/site.json", nil, &site))
	assert.Equal(t, []time.Duration{7 * time.Second, 7 * time.Second}, waits)
	assert.Len(t, site.Categories, 3)

	f.rateLimit = maxRetries + 1
	err := c.get(context.Background(), "/site.json", nil, &site)
	assert.Equal(t, http.StatusTooManyRequests, statusOf(err))
}

func TestRetryWait(t *testing.T) {
	resp := &http.Response{Header: http.Header{}}
	assert.Equal(t, 2*time.Second, retryWait(resp, nil, 1))
	assert.Equal(t, 3*time.Second, retryWait(resp, []byte(`{"extras":{"wait_seconds":3}}`), 0))
	resp.Header.Set("Retry-After", "600")
	assert.Equal(t, maxRetryWait, retryWait(resp, nil, 0))
}

func TestTopicLink(t *testing.T) {
	base, _ := url.Parse("https://forum.example.com/community")
	f := &forum{base: base}
	for href, want := range map[string]int64{
		"/community/t/some-slug/42":                     42,
		"/community/t/42":                               42,
		"/community/t/42/7":                             42,
		"https://forum.example.com/community/t/x/42/3":  42,
		"//forum.example.com/community/t/x/42":          42,
		"https://other.example.com/community/t/x/42":    0,
		"/community/u/ada":                              0,
		"mailto:someone@forum.example.com":              0,
		"/t/x/42":                                       42,
		"https://forum.example.com/community/t/x/slug2": 0,
	} {
		assert.Equal(t, want, f.topicLink(href), href)
	}
}

func TestMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		`<p>Hello <b>bold</b> and <em>it</em> <code>x</code></p>`:                                                      "Hello **bold** and _it_ `x`",
		`<h2><a name="p-17-shipping-1" class="anchor" href="#p-17-shipping-1"></a>Shipping</h2>`:                       "## Shipping",
		`<h1>T</h1><ol><li>a</li><li>b<ul><li>c</li></ul></li></ol>`:                                                   "# T\n\n1. a\n2. b\n   - c",
		`<aside class="quote"><div class="title">ada:</div><blockquote><p>quoted</p></blockquote></aside><p>after</p>`: "> quoted\n\nafter",
		`<aside class="onebox" data-onebox-src="https://example.com/a"><p>preview</p></aside>`:                         "<https://example.com/a>",
		`<table><tr><th>a</th><th>b</th></tr><tr><td>1</td><td>2|3</td></tr></table>`:                                  "| a | b |\n| --- | --- |\n| 1 | 2\\|3 |",
		`<p>line<br>break <img src="/i.png" alt="pic"> <img class="emoji" alt=":wave:" src="/e.png"></p>`:              "line\nbreak ![pic](/i.png) :wave:",
		"<pre><code>a ``` b</code></pre>":                                                                              "````\na ``` b\n````",
	} {
		assert.Equal(t, want, parseCooked(in).markdown(), in)
	}
	assert.Equal(t, "First para.", parseCooked(`<aside class="quote"><blockquote><p>q</p></blockquote></aside><p>First <a href="/x">para</a>.</p><p>Second.</p>`).firstParagraph())
	assert.Equal(t, strings.Repeat("a", maxDescription), parseCooked("<p>"+strings.Repeat("a", 2000)+"</p>").firstParagraph())
}

func TestMemberCapAndPrivacy(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"group_members": true, "max_group_members": 2})
	oncall := byMRN(r)[`mrn://asset/group/discourse/"`+f.host()+`".oncall`]
	assert.Equal(t, []string{"Ada Lovelace", "bob"}, oncall.Metadata["members"])
}
