package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/pkg/config"
)

// An AI app is given Marmot's MCP address on this machine and nothing else, as in the quick start, where no root URL is set. The app is the MCP project's own client, and the test is the person who signs in and approves.
func TestMCPClientFindsTheSignInWithoutARootURL(t *testing.T) {
	const session = "marmot-session"
	alice := &user.User{ID: "alice", Username: "alice", Active: true}
	cfg := &config.Config{}
	users := &mockUserService{getFn: func(context.Context, string) (*user.User, error) { return alice, nil }}
	sessions := &mockAuthService{
		generateTokenFn: func(context.Context, *user.User, map[string]interface{}) (string, error) { return session, nil },
		validateTokenFn: func(_ context.Context, token string) (*coreauth.Claims, error) {
			if token != session {
				return nil, coreauth.ErrInvalidToken
			}
			return &coreauth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: alice.ID, IssuedAt: jwt.NewNumericDate(time.Now())}}, nil
		},
	}
	h := &Handler{authService: sessions, userService: users, oauthManager: coreauth.NewOAuthManager(), config: cfg,
		oauthProvider: marmotOAuth2.NewProvider([]byte("test-secret-key-for-full-flow--!"), marmotOAuth2.NewMemoryRepository())}

	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		mux.HandleFunc(route.Method+" "+route.Path, handler)
	}
	tools := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcp.NewServer(&mcp.Implementation{Name: "marmot"}, nil)
	}, nil)
	// Some clients only look where the first answer sends them, though this one also looks elsewhere.
	var told []string
	mux.HandleFunc("/api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		common.WithAuth(users, sessions, cfg)(tools.ServeHTTP)(w, r)
		if where := w.Header().Get("WWW-Authenticate"); where != "" {
			told = append(told, where)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")

	for _, address := range []string{"http://127.0.0.1:" + port, "http://localhost:" + port} {
		t.Run(address, func(t *testing.T) {
			approvals := 0
			told = nil
			oauth, err := mcpauth.NewAuthorizationCodeHandler(&mcpauth.AuthorizationCodeHandlerConfig{
				DynamicClientRegistrationConfig: &mcpauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
					RedirectURIs: []string{"http://127.0.0.1:9999/callback"}, ClientName: "An AI app", TokenEndpointAuthMethod: "none",
				}},
				AuthorizationCodeFetcher: func(ctx context.Context, args *mcpauth.AuthorizationArgs) (*mcpauth.AuthorizationResult, error) {
					approvals++
					assert.True(t, strings.HasPrefix(args.URL, address+"/oauth/authorize?"), args.URL)
					return approveInBrowser(ctx, args.URL, address, session)
				},
			})
			require.NoError(t, err)
			client := mcp.NewClient(&mcp.Implementation{Name: "an-ai-app"}, nil)
			connected, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: address + "/api/v1/mcp", OAuthHandler: oauth}, nil)
			require.NoError(t, err)
			defer connected.Close()
			require.NoError(t, connected.Ping(t.Context(), nil))
			assert.Equal(t, 1, approvals)
			assert.Equal(t, []string{`Bearer resource_metadata="` + address + `/.well-known/oauth-protected-resource"`}, told)
		})
	}
}

// approveInBrowser opens the address as a browser does, and approves as someone with a session.
func approveInBrowser(ctx context.Context, authorize, address, session string) (*mcpauth.AuthorizationResult, error) {
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var cookies []*http.Cookie
	do := func(method, to, body string, answer any) error {
		req, err := http.NewRequestWithContext(ctx, method, to, strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+session)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		res, err := browser.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		cookies = append(cookies, res.Cookies()...)
		if answer == nil {
			return nil
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered %d", to, res.StatusCode)
		}
		return json.NewDecoder(res.Body).Decode(answer)
	}
	var pending struct {
		RequestID string `json:"request_id"`
	}
	var done struct {
		Redirect string `json:"oauth_redirect"`
	}
	if err := do(http.MethodGet, authorize, "", nil); err != nil {
		return nil, err
	}
	if err := do(http.MethodGet, address+"/oauth/authorize/pending", "", &pending); err != nil {
		return nil, err
	}
	if err := do(http.MethodPost, address+"/oauth/authorize/complete", fmt.Sprintf(`{"request_id":%q}`, pending.RequestID), &done); err != nil {
		return nil, err
	}
	back, err := url.Parse(done.Redirect)
	if err != nil {
		return nil, err
	}
	q := back.Query()
	return &mcpauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
}
