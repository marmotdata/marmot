package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/user"
)

// Only a person's own web sign-in drives the assistant. Each refusal here is answered before the token is checked, so no auth service is needed.
func TestOnlyAPersonsOwnSignInDrivesTheAssistant(t *testing.T) {
	h := &Handler{}
	reached := false
	next := h.ownSignIn(func(http.ResponseWriter, *http.Request) { reached = true })
	person := context.WithValue(context.Background(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u1", Username: "alice"}))
	apiKey := context.WithValue(person, common.ContextKey("credential"), auth.Credential{Type: auth.CredentialUserAPIKey})
	for name, ctx := range map[string]context.Context{
		"nobody":             context.Background(),
		"no credential":      person,
		"an API key":         apiKey,
		"the assistant":      origin.WithAssistant(person),
		"an API key, nested": origin.WithAssistant(apiKey),
	} {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/messages", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		next(w, r)
		var body ErrorResponse
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if reached || w.Code != http.StatusForbidden || body.Code != "own_sign_in_required" {
			t.Errorf("%s: %d %+v, reached %v", name, w.Code, body, reached)
		}
	}
}

// sessions reads every token as these claims.
type sessions struct {
	auth.Service
	claims *auth.Claims
}

func (s sessions) ValidateToken(context.Context, string) (*auth.Claims, error) { return s.claims, nil }

// The assistant measures a recent sign-in from when the person signed in, whenever their session was made.
func TestASessionFromAnOlderSignInIsNotRecentForTheAssistant(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	ctx := context.WithValue(context.Background(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u1", Username: "alice"}))
	ctx = context.WithValue(ctx, common.ContextKey("credential"), auth.Credential{Type: auth.CredentialSession})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/messages", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer token")
	for ago, want := range map[time.Duration]bool{10 * time.Minute: true, 72 * time.Hour: false} {
		signedIn := now.Add(-ago)
		h := &Handler{now: func() time.Time { return now }, authService: sessions{claims: &auth.Claims{
			AuthTime:         jwt.NewNumericDate(signedIn),
			RegisteredClaims: jwt.RegisteredClaims{Subject: "u1", IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute))},
		}}}
		c, ok := h.caller(r)
		if !ok || c.SignedInRecently != want || !c.AuthenticatedAt.Equal(signedIn) {
			t.Errorf("signed in %s ago: ok %v, recent %v, at %v", ago, ok, c.SignedInRecently, c.AuthenticatedAt)
		}
	}
}

func TestAStreamFramesEventsAndReportsErrors(t *testing.T) {
	h := &Handler{}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/messages", nil)

	// Refused before anything was streamed: an ordinary JSON answer.
	w := httptest.NewRecorder()
	s := newStream(w)
	s.fail(w, r, h, core.ErrBusy)
	s.close()
	var body ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusConflict || body.Code != "busy" {
		t.Fatalf("before the stream: %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	s = newStream(w)
	s.Event("text", map[string]string{"text": "Hello"})
	s.fail(w, r, h, core.ErrLimitExceeded)
	s.close()
	s.Event("text", map[string]string{"text": "after close"})
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" || w.Header().Get("X-Accel-Buffering") != "no" {
		t.Errorf("headers = %v", w.Header())
	}
	want := "event: text\ndata: {\"text\":\"Hello\"}\n\nevent: error\ndata: {\"error\":\"the assistant's limit for this instance has been reached\",\"code\":\"limit_reached\"}\n\n"
	if w.Body.String() != want {
		t.Errorf("stream = %q", w.Body.String())
	}
	if !w.Flushed {
		t.Error("events were not flushed")
	}
}

func TestErrorsKeepTheirCause(t *testing.T) {
	for err, code := range map[error]string{
		core.ErrNotFound: "not_found", core.ErrReauthRequired: "reauth_required", core.ErrActionClosed: "action_closed", core.ErrUndoChanged: "undo_changed",
		core.ErrRateLimited: "rate_limited", core.ErrInvalid: "invalid", core.ErrNoModel: "no_model", core.ErrNoDefault: "no_default",
		core.ErrSecretRefused: "secret_refused", core.ErrContextTooSmall: "context_too_small", core.ErrUnavailable: "unavailable",
	} {
		if _, got, _ := classify(err); got != code {
			t.Errorf("%v: %s", err, got)
		}
	}
	if status, code, msg := classify(context.DeadlineExceeded); status != 500 || code != "failed" || strings.Contains(msg, "deadline") {
		t.Errorf("an unexpected error leaks its cause: %d %s %s", status, code, msg)
	}
}

func TestLocale(t *testing.T) {
	for in, want := range map[string]string{"en-GB,en;q=0.9": "en-GB", "fr": "fr", "": "", strings.Repeat("x", 40): ""} {
		if got := locale(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// The panel hears of an answer that breaks in words, also when part of it is out by then, and nothing of what the panic says is logged.
func TestAnAnswerThatBreaksSaysSoInThePanel(t *testing.T) {
	f := newFixture(t, 200_000, func(llm.Turn) *llm.Reply { panic("the row of Ada") })
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })
	w := f.call(f.alice, http.MethodPost, "/api/v1/assistant/messages", `{"text":"hello"}`)
	assert.Contains(t, w.Body.String(), "event: error\ndata: {\"error\":\"Marmot could not answer\",\"code\":\"failed\"}")
	assert.NotContains(t, w.Body.String()+logged.String(), "Ada")
	assert.Equal(t, 1, strings.Count(logged.String(), `"stack"`))
	var busy int
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT count(*) FROM assistant_conversations WHERE busy_until > NOW()`).Scan(&busy))
	assert.Zero(t, busy, "and the next question can be asked at once")
}
