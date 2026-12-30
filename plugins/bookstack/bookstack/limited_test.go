package bookstack

import (
	"context"
	"encoding/json"
	"net/http"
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

func TestWhoMaySee(t *testing.T) {
	const deploy, loose, chapter = "page/10", "page/11", "chapter/2"
	for name, c := range map[string]struct {
		set    map[string]permissions
		roles  map[int][]string
		refuse map[string]int
		// closed are the items left out, by kind and ID.
		closed []string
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
		"a role that sees nothing by default is let in": {roles: map[int][]string{2: viewAll, 4: nil}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}}}},

		"no answer for a page":                                {refuse: map[string]int{"/api/content-permissions/page/11": http.StatusForbidden}, closed: []string{loose}},
		"a page that just went":                               {refuse: map[string]int{"/api/content-permissions/page/11": http.StatusNotFound}, closed: []string{loose}},
		"roles unread, nothing set":                           {refuse: map[string]int{"/api/roles": http.StatusForbidden}},
		"roles unread, a role let in where others may be out": {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}}}, closed: []string{loose}},
		"roles unread, a role shut out":                       {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: false}, fallback: &yes}}, closed: []string{loose}},
		"roles unread, open to all":                           {refuse: map[string]int{"/api/roles": http.StatusForbidden}, set: map[string]permissions{loose: {roles: map[int]bool{4: true}, fallback: &yes}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			all := sent(discover(t, f, map[string]any{"include_limited": true}))
			require.Len(t, all, 9)
			assert.Zero(t, f.callsTo("GET /api/content-permissions/"), "nobody asks when everything comes in")
			for k, v := range c.set {
				f.set[k] = v
			}
			if c.roles != nil {
				f.roles = c.roles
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
	assert.Equal(t, 1, f.callsTo("GET /api/content-permissions/book/1"), "each item is asked for once")
}

func TestARunThatIsNotToldWhoMaySeeFails(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		f := newFake(t)
		f.refuse["/api/content-permissions/"] = code
		_, err := (&Source{noSleep: true}).Discover(t.Context(), f.config(nil))
		require.Error(t, err)
		if code != http.StatusInternalServerError {
			require.ErrorIs(t, err, errBlind)
		}
		assert.Len(t, discover(t, f, map[string]any{"include_limited": true}).Assets, 9)
	}
	f := newFake(t)
	f.refuse["/api/content-permissions/page/11"] = http.StatusInternalServerError
	_, err := (&Source{noSleep: true}).Discover(t.Context(), f.config(nil))
	require.Error(t, err, "an outage is not taken for a limit")
	f = newFake(t)
	f.refuse["/api/roles/2"] = http.StatusInternalServerError
	_, err = (&Source{noSleep: true}).Discover(t.Context(), f.config(nil))
	require.Error(t, err)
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
		assert.Equal(t, codes.PermissionDenied, code(err))
		assert.ErrorContains(t, err, "include_limited")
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
	cancel()
	require.NoError(t, <-done)

	f.refuse["/api/content-permissions/"] = http.StatusForbidden
	err := s.Watch(t.Context(), f.config(nil), triggerPageUpdated, map[string]any{"books": []string{"handbook"}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, codes.PermissionDenied, code(err))
}
