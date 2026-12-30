package bookstack

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

var (
	yes, no = true, false
	// onlyRole4 is how BookStack keeps a book for one role: nothing is inherited, nobody else may view it.
	onlyRole4 = permissions{roles: map[int]bool{4: true}, fallback: &no}
	everyone  = permissions{fallback: &yes}
)

func sent(r *pluginsdk.DiscoveryResult) map[string]bool {
	out := map[string]bool{}
	for m := range byMRN(r) {
		out[strings.TrimPrefix(m, "mrn://asset/")] = true
	}
	return out
}

// texts tells of each text whether it is marked as open. One that isn't says why.
func texts(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range r.Documentation {
		out[d.MRN] = false
	}
	for _, s := range r.Statistics {
		require.Equal(t, "marmot.text.open", s.MetricName)
		require.Contains(t, out, s.AssetMRN)
		out[s.AssetMRN] = true
	}
	assets := byMRN(r)
	for m, opened := range out {
		_, reason := assets[m].Metadata["text_closed_reason"]
		assert.Equal(t, opened, !reason, m)
	}
	return out
}

func TestWhoMaySee(t *testing.T) {
	const deploy, loose, chapter = "page/10", "page/11", "chapter/2"
	for name, c := range map[string]struct {
		set    map[string]permissions
		roles  map[int][]string
		people map[int]int
		refuse map[string]int
		// closed are the items left out, by kind and ID, and untold the pages that come with their text closed.
		closed, untold []string
	}{
		"nothing set":                                  {},
		"a page for one role":                          {set: map[string]permissions{loose: onlyRole4}, closed: []string{loose}},
		"a page for nobody":                            {set: map[string]permissions{loose: {fallback: &no}}, closed: []string{loose}},
		"a page one role may not see":                  {set: map[string]permissions{loose: {roles: map[int]bool{4: false}}}, closed: []string{loose}},
		"a page every role may see, one by one":        {set: map[string]permissions{loose: {roles: map[int]bool{2: true, 4: true}, fallback: &no}}},
		"a page with a role that may edit":             {set: map[string]permissions{loose: {roles: map[int]bool{4: true}}}},
		"a page visitors may not see":                  {set: map[string]permissions{loose: {roles: map[int]bool{3: false}}}},
		"a chapter for one role":                       {set: map[string]permissions{chapter: onlyRole4}, closed: []string{chapter, deploy}},
		"a page open to all in a chapter for one role": {set: map[string]permissions{chapter: onlyRole4, deploy: everyone}, closed: []string{chapter}},
		"a book for one role":                          {set: map[string]permissions{"book/1": onlyRole4}, closed: []string{"book/1", chapter, deploy, loose, "page/12"}},
		"a page open to all in a book for one role":    {set: map[string]permissions{"book/1": onlyRole4, loose: everyone}, closed: []string{"book/1", chapter, deploy, "page/12"}},
		"a shelf for one role":                         {set: map[string]permissions{"bookshelf/5": onlyRole4}, closed: []string{"shelf/5"}},
		"no role sees anything by default": {roles: map[int][]string{2: {"page-view-own"}, 4: nil}, set: map[string]permissions{"book/3": everyone},
			closed: []string{"shelf/5", "shelf/6", "book/1", chapter, deploy, loose, "page/12"}},
		"a role that sees nothing by default is let in": {roles: map[int][]string{2: viewAll, 4: nil}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}}}, untold: []string{deploy, "page/12", "page/20"}},

		"the login's own role alone sees the wiki by default": {roles: map[int][]string{2: viewAll, 4: nil}, people: map[int]int{2: 1, 4: 20}, set: map[string]permissions{"book/3": everyone, loose: {roles: map[int]bool{4: true}}, deploy: {roles: map[int]bool{2: true}, fallback: &no}},
			closed: []string{"shelf/5", "shelf/6", "book/1", chapter, deploy, "page/12"}},
		"a small role sees nothing by default":         {roles: map[int][]string{2: viewAll, 4: nil}, people: map[int]int{2: 20, 4: 5}, untold: []string{deploy, loose, "page/12", "page/20"}},
		"everyone is in a role that only gives rights": {roles: map[int][]string{2: viewAll, 4: nil}, people: map[int]int{2: 20, 4: 20}, untold: []string{deploy, loose, "page/12", "page/20"}},

		"no answer for a page":  {refuse: map[string]int{"/api/content-permissions/page/11": http.StatusForbidden}, set: map[string]permissions{loose: onlyRole4}, untold: []string{loose}},
		"a page that just went": {refuse: map[string]int{"/api/content-permissions/page/11": http.StatusNotFound}, set: map[string]permissions{loose: onlyRole4}, untold: []string{loose}},
		"no answer for a book": {refuse: map[string]int{"/api/content-permissions/book/1": http.StatusForbidden}, set: map[string]permissions{"book/1": onlyRole4, loose: everyone},
			untold: []string{deploy, "page/12"}},
		"roles unread, nothing set":                           {refuse: map[string]int{"/api/roles": http.StatusForbidden}, untold: []string{deploy, loose, "page/12", "page/20"}},
		"roles unread, a role let in where others may be out": {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}}}, untold: []string{deploy, loose, "page/12", "page/20"}},
		"roles unread, for one role":                          {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: onlyRole4}, closed: []string{loose}, untold: []string{deploy, "page/12", "page/20"}},
		"roles unread, a role shut out":                       {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: false}, fallback: &yes}}, closed: []string{loose}, untold: []string{deploy, "page/12", "page/20"}},
		"roles unread, open to all":                           {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}, fallback: &yes}}, untold: []string{deploy, "page/12", "page/20"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			all := sent(discover(t, f, map[string]any{"include_limited": true}))
			require.Len(t, all, 9)
			assert.Zero(t, f.callsTo("GET /api/content-permissions/")+f.callsTo("GET /api/search?"), "nobody asks when everything comes in")
			for k, v := range c.set {
				f.set[k] = v
			}
			if c.roles != nil {
				f.roles = c.roles
			}
			if c.people != nil {
				f.people = c.people
			}
			f.refuse = c.refuse
			r := discover(t, f, nil)
			for _, k := range c.closed {
				kind, id, _ := strings.Cut(k, "/")
				m := strings.TrimPrefix(f.mrn(kind, id), "mrn://asset/")
				require.True(t, all[m], m)
				delete(all, m)
			}
			assert.Equal(t, all, sent(r))
			untold := []string{}
			for m := range texts(t, r) {
				assert.Equal(t, texts(t, r)[m], byMRN(r)[m].Description != nil, "%s: the description is the start of the text", m)
			}
			for m, opened := range texts(t, r) {
				if !opened {
					untold = append(untold, m)
				}
			}
			want := []string{}
			for _, k := range c.untold {
				kind, id, _ := strings.Cut(k, "/")
				want = append(want, f.mrn(kind, id))
			}
			assert.ElementsMatch(t, want, untold)
			for _, l := range r.Lineage {
				assert.True(t, all[strings.TrimPrefix(l.Source, "mrn://asset/")] && all[strings.TrimPrefix(l.Target, "mrn://asset/")], l)
			}
			for _, d := range r.Documentation {
				assert.True(t, all[strings.TrimPrefix(d.MRN, "mrn://asset/")], d.MRN)
			}
		})
	}
}

func TestAPageDoesNotNameTheLimitedBookItIsIn(t *testing.T) {
	f := newFake(t)
	f.set["book/1"], f.set["page/10"] = onlyRole4, everyone
	page := byMRN(discover(t, f, nil))[f.mrn("page", "10")]
	assert.NotContains(t, page.Metadata, "book")
	assert.NotContains(t, page.Metadata, "chapter")
}

func TestLimitedContentIsNeverRead(t *testing.T) {
	f := newFake(t)
	f.set["chapter/2"] = onlyRole4
	discover(t, f, nil)
	assert.Zero(t, f.callsTo("GET /api/pages/10"))
	assert.Zero(t, f.callsTo("GET /api/chapters/2"))
	assert.Zero(t, f.callsTo("GET /api/content-permissions/book/1"), "a book without permissions of its own is not asked for")
}

func TestOnlyWhatHasPermissionsOfItsOwnIsAskedFor(t *testing.T) {
	f := newFake(t)
	f.set["page/12"] = permissions{roles: map[int]bool{4: true}}
	discover(t, f, nil)
	assert.Equal(t, 1, f.callsTo("GET /api/search?"))
	assert.Equal(t, 1, f.callsTo("GET /api/content-permissions/"))

	// BookStack gives at most 100 items of a search at once.
	for i := range 150 {
		f.set["page/"+strconv.Itoa(1000+i)] = onlyRole4
	}
	f.set["page/12"] = onlyRole4
	r := discover(t, f, nil)
	assert.NotContains(t, byMRN(r), f.mrn("page", "12"))
	assert.Equal(t, 3, f.callsTo("GET /api/search?"))
}

func TestWithoutTheRightToTellARunGoesOnWithTextsClosed(t *testing.T) {
	bare := func(f *fake) {
		f.refuse["/api/content-permissions/"], f.refuse["/api/roles"] = http.StatusForbidden, http.StatusForbidden
	}
	// A plain token still learns which pages have no permissions of their own.
	f := newFake(t)
	f.set["page/11"] = onlyRole4
	bare(f)
	r := discover(t, f, nil)
	assert.Len(t, r.Assets, 9)
	assert.False(t, texts(t, r)[f.mrn("page", "11")])
	assert.False(t, texts(t, r)[f.mrn("page", "10")], "which roles see it by default is not told")

	// Nothing is told when the search is refused, or lists fewer than it counts.
	for _, blind := range []func(*fake){
		func(f *fake) { f.refuse["/api/search"] = http.StatusForbidden },
		func(f *fake) { f.unlisted = 1 },
	} {
		f = newFake(t)
		f.set["page/11"] = onlyRole4
		blind(f)
		r = discover(t, f, nil)
		assert.Len(t, r.Assets, 9)
		for m, opened := range texts(t, r) {
			assert.False(t, opened, m)
		}
	}
	// An account that sees only what everyone may says so with include_limited.
	for m, opened := range texts(t, discover(t, f, map[string]any{"include_limited": true})) {
		assert.True(t, opened, m)
	}
}

func TestAnOutageIsNotTakenForALimit(t *testing.T) {
	for _, path := range []string{"/api/search", "/api/content-permissions/page/11", "/api/roles/2"} {
		f := newFake(t)
		f.set["page/11"] = onlyRole4
		f.refuse[path] = http.StatusInternalServerError
		_, err := (&Source{noSleep: true}).Discover(t.Context(), f.config(nil))
		require.Error(t, err, path)
	}
}

func TestToolsAnswerForALimitedPageAsForNone(t *testing.T) {
	f := newFake(t)
	f.set["chapter/2"], f.set["page/12"] = onlyRole4, onlyRole4
	s := &Source{noSleep: true}
	run := func(config pluginsdk.RawConfig, tool string, params map[string]any) (*pluginsdk.ToolResult, error) {
		if tool == toolReadPage || tool == toolSearchPages {
			return s.ExecuteTool(t.Context(), config, toolReq(tool, params))
		}
		_, err := s.PlanTool(t.Context(), config, toolReq(tool, params))
		return nil, err
	}
	found := func(config pluginsdk.RawConfig) []int64 {
		res, err := run(config, toolSearchPages, map[string]any{"query": "orders"})
		require.NoError(t, err)
		var out struct{ Pages []pageHit }
		require.NoError(t, json.Unmarshal(res.Output, &out))
		var ids []int64
		for _, h := range out.Pages {
			ids = append(ids, h.PageID)
			if h.PageID == 10 && config["include_limited"] == nil {
				assert.Empty(t, h.Chapter)
			}
		}
		return ids
	}
	knowingly := f.toolConfig()
	knowingly["include_limited"] = true

	assert.Equal(t, []int64{11, 14}, found(f.toolConfig()))
	assert.Equal(t, []int64{10, 11, 12, 14}, found(knowingly))
	for _, id := range []string{"10", "12"} {
		for tool, params := range map[string]map[string]any{toolReadPage: {}, toolUpdatePage: {"content": "x"}} {
			params["page_id"] = json.Number(id)
			_, hidden := run(f.toolConfig(), tool, params)
			assert.Equal(t, codes.NotFound, code(hidden), tool)
			params["page_id"] = 999
			_, absent := run(f.toolConfig(), tool, params)
			assert.Equal(t, strings.ReplaceAll(absent.Error(), "999", id), hidden.Error(), tool)
			params["page_id"] = json.Number(id)
			_, err := run(knowingly, tool, params)
			require.NoError(t, err)
		}
	}
	_, hidden := run(f.toolConfig(), toolCreatePage, map[string]any{"book": "handbook", "chapter": "runbooks", "name": "x", "content": "x"})
	_, absent := run(f.toolConfig(), toolCreatePage, map[string]any{"book": "handbook", "chapter": "no-such-one", "name": "x", "content": "x"})
	assert.Equal(t, codes.NotFound, code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), "no-such-one", "runbooks"), hidden.Error())

	// An open page in the limited chapter is found, without the chapter's name.
	f.set["page/10"] = everyone
	assert.Equal(t, []int64{10, 11, 14}, found(f.toolConfig()))
	_, err := run(f.toolConfig(), toolReadPage, map[string]any{"page_id": 10})
	require.NoError(t, err)

	f.set["book/1"] = onlyRole4
	_, err = run(f.toolConfig(), toolCreatePage, map[string]any{"book": "handbook", "name": "x", "content": "x"})
	assert.Equal(t, codes.NotFound, code(err))

	f.refuse["/api/content-permissions/"] = http.StatusForbidden
	for _, tool := range []string{toolReadPage, toolSearchPages} {
		_, err = run(f.toolConfig(), tool, map[string]any{"page_id": 11, "query": "x"})
		require.NoError(t, err, "a token that can't tell goes on reading as it did")
	}
}

func TestATriggerPassesOverLimitedPages(t *testing.T) {
	f := newFake(t)
	f.set["page/12"] = onlyRole4
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, done := make(chan string, 10), make(chan error, 1)
	s := &Source{noSleep: true, watchInterval: 10 * time.Millisecond}
	go func() {
		done <- s.Watch(ctx, f.config(nil), triggerPageUpdated, map[string]any{"books": []string{"handbook"}}, func(e pluginsdk.TriggerEvent) error {
			events <- e.Target.Name
			return nil
		})
	}()
	require.Eventually(t, func() bool { return f.callsTo("GET /api/pages?") >= 2 }, 3*time.Second, 5*time.Millisecond)
	save := func(ids ...int64) {
		f.mu.Lock()
		defer f.mu.Unlock()
		now := time.Now().UTC()
		for i, id := range ids {
			f.page(id).updatedAt = now.Add(time.Duration(i) * time.Millisecond).Format("2006-01-02T15:04:05.000000Z")
		}
	}
	next := func() string {
		select {
		case id := <-events:
			return id
		case <-ctx.Done():
			return "nothing"
		}
	}
	save(12, 11)
	assert.Equal(t, "11", next())
	f.mu.Lock()
	f.set["page/11"], f.set["page/12"] = onlyRole4, permissions{}
	f.mu.Unlock()
	save(11, 12)
	assert.Equal(t, "12", next(), "who may see a page is asked for anew")
	f.mu.Lock()
	f.set["page/12"], f.refuse["/api/content-permissions/"] = onlyRole4, http.StatusForbidden
	f.mu.Unlock()
	save(12)
	assert.Equal(t, "12", next(), "a token that can't tell goes on reporting")
	cancel()
	require.NoError(t, <-done)
}
