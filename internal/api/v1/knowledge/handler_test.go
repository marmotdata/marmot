package knowledge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/user"
)

// fakeService answers status changes; every other method is left to the embedded nil interface, so a test that reaches one fails loudly.
type fakeService struct {
	knowledge.Service
	err    error
	calls  []knowledge.TransitionInput
	by     []knowledge.Actor
	saved  []knowledge.SaveInput
	saidBy string
}

func (f *fakeService) Transition(_ context.Context, assetID string, in knowledge.TransitionInput, by knowledge.Actor) (*knowledge.Entry, error) {
	f.calls = append(f.calls, in)
	f.by = append(f.by, by)
	if f.err != nil {
		return nil, f.err
	}
	return &knowledge.Entry{AssetID: assetID, Kind: "decision", Status: in.To}, nil
}

func (f *fakeService) MarkReviewed(_ context.Context, assetID string, _ *string, by knowledge.Actor) (*knowledge.Entry, error) {
	f.by = append(f.by, by)
	return &knowledge.Entry{AssetID: assetID}, f.err
}

func serve(h *Handler, method, path, body string, p auth.Principal) *httptest.ResponseRecorder {
	return serveAs(h, method, path, body, p, func(r *http.Request) *http.Request { return r })
}

// serveAs serves a request as serve does, once how has said how the caller signed in.
func serveAs(h *Handler, method, path, body string, p auth.Principal, how func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, rt := range h.Routes() {
		fn := rt.Handler
		// Skip WithAuth, the first middleware; the permission gate after it runs as served.
		for i := len(rt.Middleware) - 1; i >= 1; i-- {
			fn = rt.Middleware[i](fn)
		}
		mux.HandleFunc(rt.Method+" "+rt.Path, fn)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := r.Context()
	if p != nil {
		ctx = context.WithValue(ctx, common.PrincipalContextKey, p)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, how(r.WithContext(ctx)))
	return w
}

func TestEveryRouteIsAuthenticatedAndGated(t *testing.T) {
	for _, route := range NewHandler(nil, nil, nil, nil, nil).Routes() {
		assert.GreaterOrEqual(t, len(route.Middleware), 2, "%s %s", route.Method, route.Path)
	}
}

func TestChangingStatusNeedsManageAndANamedCaller(t *testing.T) {
	const path = "/api/v1/knowledge/entries/d1/status"
	const body = `{"to":"accepted","from":"proposed"}`
	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"view is not enough": {[]string{"assets:view"}, http.StatusForbidden},
		"no permissions":     {nil, http.StatusForbidden},
		"manage":             {[]string{"assets:manage"}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, tc.perms)
			svc := &fakeService{}
			w := serve(&Handler{service: svc}, http.MethodPost, path, body, bob)
			assert.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.want != http.StatusOK {
				assert.Empty(t, svc.calls, "nothing changes when refused")
				return
			}
			require.Len(t, svc.calls, 1)
			assert.Equal(t, knowledge.TransitionInput{To: "accepted", From: "proposed"}, svc.calls[0])
			assert.Equal(t, knowledge.Actor{ID: "sa1", Name: "release-bot", Subject: bob.AuditSubject(), MayEdit: true}, svc.by[0], "the change is recorded against the caller")
		})
	}
}

// A change nobody can be named for is refused before the service is reached.
func TestChangingStatusNeedsACaller(t *testing.T) {
	svc := &fakeService{}
	w := serve(&Handler{service: svc}, http.MethodPost, "/api/v1/knowledge/entries/d1/status", `{"to":"accepted"}`, nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, svc.calls)
}

func TestChangingStatusSaysWhatWentWrong(t *testing.T) {
	bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, []string{"assets:manage"})
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"changed since":  {knowledge.ErrStale, http.StatusConflict},
		"missing field":  {knowledge.ErrInvalid, http.StatusBadRequest},
		"no such entry":  {knowledge.ErrNotFound, http.StatusNotFound},
		"database error": {assert.AnError, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			w := serve(&Handler{service: &fakeService{err: tc.err}}, http.MethodPost, "/api/v1/knowledge/entries/d1/status", `{"to":"accepted"}`, bob)
			assert.Equal(t, tc.want, w.Code)
			assert.NotContains(t, w.Body.String(), assert.AnError.Error(), "internal errors stay in the log")
		})
	}
}

type fakeNotes struct {
	err  error
	made []notes.CreateInput
}

func (f *fakeNotes) Create(_ context.Context, _ auth.Principal, in notes.CreateInput) (*knowledge.Entry, error) {
	f.made = append(f.made, in)
	if f.err != nil {
		return nil, f.err
	}
	return &knowledge.Entry{AssetID: "e1", Kind: in.Kind, Status: "proposed"}, nil
}

const newEntry = `{"kind":"decision","title":"Read refunds from refunds_v2","content":"Sam and Bob decided it.","links":[{"target_id":"a1"}]}`

func TestCreatingAnEntryNeedsManage(t *testing.T) {
	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"view is not enough": {[]string{"assets:view"}, http.StatusForbidden},
		"no permissions":     {nil, http.StatusForbidden},
		"manage":             {[]string{"assets:manage"}, http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			n := &fakeNotes{}
			w := serve(&Handler{notes: n}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, tc.perms))
			assert.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.want != http.StatusCreated {
				assert.Empty(t, n.made)
				return
			}
			assert.Equal(t, []notes.CreateInput{{Kind: "decision", Title: "Read refunds from refunds_v2", Content: "Sam and Bob decided it.", Links: []knowledge.LinkInput{{TargetID: "a1"}}, Via: "api"}}, n.made)
			assert.Contains(t, w.Body.String(), `"asset_id":"e1"`)
		})
	}
	n := &fakeNotes{}
	assert.Equal(t, http.StatusUnauthorized, serve(&Handler{notes: n}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, nil).Code)
	assert.Empty(t, n.made)
}

func TestCreatingAnEntrySaysWhatWentWrong(t *testing.T) {
	bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, []string{"assets:manage"})
	for name, tc := range map[string]struct {
		err  error
		want int
		says string
	}{
		"invalid":        {knowledge.ErrInvalid, http.StatusBadRequest, ""},
		"the title used": {&asset.ExistsError{Asset: &asset.Asset{ID: "e0"}}, http.StatusConflict, `"existing_id":"e0"`},
		"over the limit": {&limits.ErrLimitExceeded{Resource: limits.ResourceAssets, Current: 20, Limit: 20}, http.StatusForbidden, "limit_exceeded"},
		"database error": {assert.AnError, http.StatusInternalServerError, "Failed to create the knowledge entry"},
	} {
		t.Run(name, func(t *testing.T) {
			w := serve(&Handler{notes: &fakeNotes{err: tc.err}}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, bob)
			assert.Equal(t, tc.want, w.Code)
			assert.Contains(t, w.Body.String(), tc.says)
			assert.NotContains(t, w.Body.String(), assert.AnError.Error(), "internal errors stay in the log")
		})
	}
}

// readers records what a read asked for.
type readers struct {
	knowledge.Service
	list  []knowledge.ListFilter
	about []knowledge.AboutFilter
	all   int
}

func (r *readers) List(_ context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	r.list = append(r.list, f)
	return nil, 0, nil
}

func (r *readers) About(_ context.Context, _ string, f knowledge.AboutFilter) (*knowledge.AboutPage, error) {
	r.about = append(r.about, f)
	return &knowledge.AboutPage{}, nil
}

func (r *readers) Get(context.Context, string) (*knowledge.Entry, error) {
	return nil, knowledge.ErrNotFound
}

func (r *readers) GetSuggested(context.Context, string, knowledge.Actor) (*knowledge.Entry, error) {
	r.all++
	return &knowledge.Entry{}, nil
}

// tokens answers for the sessions of a test: app is one an OAuth client holds, and any other a person's own.
type tokens struct{ auth.Service }

func (tokens) ValidateToken(_ context.Context, token string) (*auth.Claims, error) {
	if token == "app" {
		return &auth.Claims{ClientID: "some-app"}, nil
	}
	return &auth.Claims{}, nil
}

func asPerson(t *testing.T) (auth.Principal, func(*http.Request) *http.Request) {
	t.Helper()
	alice := auth.NewUserPrincipal(&user.User{ID: "u1", Name: "Alice", Roles: []user.Role{{Name: "user", Permissions: []user.Permission{
		{ResourceType: "assets", Action: "view"}, {ResourceType: "assets", Action: "manage"},
	}}}})
	return alice, func(r *http.Request) *http.Request {
		r.Header.Set("Authorization", "Bearer own")
		return r.WithContext(context.WithValue(r.Context(), common.ContextKey("credential"), auth.Credential{Type: auth.CredentialSession}))
	}
}

// callers are the ways a request arrives with a person's rights, and whether the person is the one who makes it.
func callers(t *testing.T) map[string]struct {
	as     auth.Principal
	how    func(*http.Request) *http.Request
	person bool
} {
	alice, session := asPerson(t)
	with := func(kind string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			return session(r).WithContext(context.WithValue(r.Context(), common.ContextKey("credential"), auth.Credential{Type: kind}))
		}
	}
	return map[string]struct {
		as     auth.Principal
		how    func(*http.Request) *http.Request
		person bool
	}{
		"the person": {alice, session, true},
		"the assistant": {alice, func(r *http.Request) *http.Request {
			r = session(r)
			return r.WithContext(origin.WithAssistant(r.Context()))
		}, false},
		"an app": {alice, func(r *http.Request) *http.Request {
			r = session(r)
			r.Header.Set("Authorization", "Bearer app")
			return r
		}, false},
		"an API key":        {alice, with(auth.CredentialUserAPIKey), false},
		"a chat app":        {alice, with(auth.CredentialChat), false},
		"an SSO token":      {alice, with(auth.CredentialOIDC), false},
		"no credential":     {alice, func(r *http.Request) *http.Request { return r }, false},
		"a service account": {auth.NewServiceAccountPrincipal("sa1", "bot", nil, []string{"assets:view", "assets:manage"}), session, false},
	}
}

func TestOnlyAPersonIsShownWhatNobodyConfirmed(t *testing.T) {
	paths := []string{"/api/v1/knowledge/entries?suggested=true", "/api/v1/knowledge/entries/f1?suggested=true", "/api/v1/knowledge/about/t1?suggested=true"}
	for name, c := range callers(t) {
		for _, path := range paths {
			svc := &readers{}
			w := serveAs(&Handler{service: svc, authService: tokens{}}, http.MethodGet, path, "", c.as, c.how)
			if c.person {
				assert.Equal(t, http.StatusOK, w.Code, "%s %s", name, path)
				continue
			}
			assert.Equal(t, http.StatusForbidden, w.Code, "%s %s", name, path)
			assert.Empty(t, svc.list)
			assert.Empty(t, svc.about)
			assert.Zero(t, svc.all)
		}
	}
}

func TestSuggestionsAndReadableAreAskedFor(t *testing.T) {
	alice, session := asPerson(t)
	svc := &readers{}
	h := &Handler{service: svc, authService: tokens{}}
	for _, q := range []string{"", "?suggested=true", "?readable=true"} {
		require.Equal(t, http.StatusOK, serveAs(h, http.MethodGet, "/api/v1/knowledge/entries"+q, "", alice, session).Code)
		require.Equal(t, http.StatusOK, serveAs(h, http.MethodGet, "/api/v1/knowledge/about/t1"+q, "", alice, session).Code)
	}
	for i, want := range []struct{ suggested, readable bool }{{}, {suggested: true}, {readable: true}} {
		assert.Equal(t, want.suggested, svc.list[i].Suggested)
		assert.Equal(t, want.readable, svc.list[i].Readable)
		assert.Equal(t, want.suggested, svc.about[i].Suggested)
		assert.Equal(t, want.readable, svc.about[i].Readable)
	}
	assert.Equal(t, http.StatusNotFound, serveAs(h, http.MethodGet, "/api/v1/knowledge/entries/f1", "", alice, session).Code)
}

func (f *fakeService) GetSuggested(context.Context, string, knowledge.Actor) (*knowledge.Entry, error) {
	return &knowledge.Entry{Origin: &knowledge.Origin{SaidBy: f.saidBy, Statement: "in pence", Evidence: "no, in pence", ConversationID: "c1", TurnID: "2"}}, nil
}

func (f *fakeService) Save(_ context.Context, _ string, in knowledge.SaveInput, _ string) (*knowledge.Entry, error) {
	f.saved = append(f.saved, in)
	return &knowledge.Entry{}, nil
}

func TestOnlyWhoSaidItIsShownTheirWords(t *testing.T) {
	alice, session := asPerson(t)
	for saidBy, shown := range map[string]bool{"u1": true, "u2": false} {
		w := serveAs(&Handler{service: &fakeService{saidBy: saidBy}, authService: tokens{}}, http.MethodGet, "/api/v1/knowledge/entries/f1?suggested=true", "", alice, session)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "in pence")
		assert.Equal(t, shown, strings.Contains(w.Body.String(), "no, in pence"), saidBy)
		assert.Equal(t, shown, strings.Contains(w.Body.String(), "c1"), saidBy)
	}
}

func TestASaveSaysWhetherAPersonMakesIt(t *testing.T) {
	for name, c := range callers(t) {
		svc := &fakeService{}
		w := serveAs(&Handler{service: svc, authService: tokens{}}, http.MethodPut, "/api/v1/knowledge/entries/f1", `{"status":"active","Person":true}`, c.as, c.how)
		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Equal(t, c.person, svc.saved[0].Person, name)
	}
}

func TestARequestSaysWhetherAPersonDecides(t *testing.T) {
	for name, c := range callers(t) {
		svc := &fakeService{}
		w := serveAs(&Handler{service: svc, authService: tokens{}}, http.MethodPost, "/api/v1/knowledge/entries/f1/status", `{"to":"active"}`, c.as, c.how)
		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Equal(t, c.person, svc.by[0].Person, name)
		w = serveAs(&Handler{service: svc, authService: tokens{}}, http.MethodPost, "/api/v1/knowledge/entries/f1/reviewed", "", c.as, c.how)
		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Equal(t, c.person, svc.by[1].Person, name)
	}
	alice, session := asPerson(t)
	h := &Handler{service: &fakeService{err: knowledge.ErrNeedsPerson}, authService: tokens{}}
	assert.Equal(t, http.StatusForbidden, serveAs(h, http.MethodPost, "/api/v1/knowledge/entries/f1/status", `{"to":"active"}`, alice, session).Code)
}

func (f *fakeService) AddCheck(_ context.Context, _ string, in knowledge.NewCheck, by knowledge.Actor) (*knowledge.Check, error) {
	f.by = append(f.by, by)
	if f.err != nil {
		return nil, f.err
	}
	return &knowledge.Check{ID: "c1", Statement: in.Statement}, nil
}

func (f *fakeService) RemoveCheck(context.Context, string, string, knowledge.Actor) error { return f.err }

func TestChecksAreAddedAndRemovedByThoseWhoMayEdit(t *testing.T) {
	const path = "/api/v1/knowledge/entries/f1/checks"
	const body = `{"statement":"x","condition":"matches_some","selector_type":"tag","selector_value":"pii"}`
	view, manage := auth.NewServiceAccountPrincipal("sa1", "bot", nil, []string{"assets:view"}), auth.NewServiceAccountPrincipal("sa1", "bot", nil, []string{"assets:manage"})
	svc := &fakeService{}
	h := &Handler{service: svc}
	assert.Equal(t, http.StatusForbidden, serve(h, http.MethodPost, path, body, view).Code)
	assert.Equal(t, http.StatusForbidden, serve(h, http.MethodDelete, path+"/c1", "", view).Code)
	assert.Empty(t, svc.by)
	w := serve(h, http.MethodPost, path, body, manage)
	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Contains(t, w.Body.String(), `"id":"c1"`)
	assert.Equal(t, "bot", svc.by[0].Name)
	assert.Equal(t, http.StatusNoContent, serve(h, http.MethodDelete, path+"/c1", "", manage).Code)
	assert.Equal(t, http.StatusBadRequest, serve(h, http.MethodPost, path, "{", manage).Code)
	for err, want := range map[error]int{knowledge.ErrNoCheck: 404, knowledge.ErrNotFound: 404, knowledge.ErrNeedsPerson: 403, knowledge.ErrInvalid: 400, assert.AnError: 500} {
		svc.err = err
		w := serve(h, http.MethodDelete, path+"/c1", "", manage)
		assert.Equal(t, want, w.Code, err)
		assert.NotContains(t, w.Body.String(), assert.AnError.Error())
	}
}
