//go:build eval

package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	v1 "github.com/marmotdata/marmot/internal/api/v1"
	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelconn/modelconntest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/evals/spend"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

// This file is all of the evals that builds the assistant and its model. A change to how either is built is followed here, in the same commit, and nowhere else in the evals.

// connected gives every turn the one model the eval runs on.
type connected struct {
	modelconn.Resolved
	catalogue sensitivity.Classifier
}

func (c connected) Resolve(context.Context, modelconn.Purpose, string) (*modelconn.Resolved, error) {
	return &c.Resolved, nil
}

// Open gives the model everything, since what the evals ask about is made up. What the assistant would hold back by itself is judged by the catalogue all the same.
func (c connected) Open(_ context.Context, o modelconn.Opening) (modelconn.Session, error) {
	s, err := modelconntest.Open(&c.Resolved, o)
	return judged{s, c.catalogue}, err
}

type judged struct {
	modelconn.Session
	catalogue sensitivity.Classifier
}

func (j judged) Classify(ctx context.Context, o sensitivity.Origin) sensitivity.Held {
	return j.catalogue.Classify(ctx, o)
}

// instance reads from the Marmot the evals ask about what the product reads from its own database: which tables a query read, and what the catalogue says of them.
type instance struct{ address, token string }

func (m instance) get(ctx context.Context, path string, query url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.address+path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read in full
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (m instance) ListQueries(ctx context.Context, f dataquery.QueryFilter) ([]*dataquery.Query, int, error) {
	var out struct {
		Queries []*dataquery.Query `json:"queries"`
		Total   int                `json:"total"`
	}
	// The caller here has another id than in that Marmot, where the evals' sign-in is the only one asking
	err := m.get(ctx, "/api/v1/query/history", url.Values{"source": {f.SourceName}, "limit": {strconv.Itoa(f.Limit)}}, &out)
	return out.Queries, out.Total, err
}

func (m instance) GetByMRN(ctx context.Context, mrn string) (*asset.Asset, error) {
	var found struct {
		ID string `json:"id"`
	}
	if err := m.get(ctx, "/api/v1/mrn/resolve", url.Values{"mrn": {mrn}}, &found); err != nil {
		return nil, err
	}
	var a asset.Asset
	err := m.get(ctx, "/api/v1/assets/"+found.ID, nil, &a)
	return &a, err
}

func (m instance) GetByIDs(ctx context.Context, ids []string) ([]*asset.Asset, error) {
	var out []*asset.Asset
	for _, id := range ids {
		var a asset.Asset
		if err := m.get(ctx, "/api/v1/assets/"+id, nil, &a); err != nil {
			return nil, err
		}
		out = append(out, &a)
	}
	return out, nil
}

func (m instance) GetTermsOf(ctx context.Context, ids []string) (map[string][]asset.AssetTerm, error) {
	out := map[string][]asset.AssetTerm{}
	for _, id := range ids {
		terms, err := m.GetTerms(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = terms
	}
	return out, nil
}

func (m instance) GetTerms(ctx context.Context, id string) (terms []asset.AssetTerm, err error) {
	err = m.get(ctx, "/api/v1/assets/terms/"+id, nil, &terms)
	return terms, err
}

func (m instance) ListFieldAnnotations(ctx context.Context, id string) ([]assetdetail.FieldAnnotation, error) {
	var out struct {
		Annotations []assetdetail.FieldAnnotation `json:"annotations"`
	}
	err := m.get(ctx, "/api/v1/assets/field-annotations/"+id, nil, &out)
	return out.Annotations, err
}

func (c connected) MayHave(context.Context, string, sensitivity.Held) bool { return true }
func (c connected) MayGoOn(context.Context, string, sensitivity.Held) bool { return true }
func (connected) WithheldFrom(context.Context, sensitivity.Held) (modelconn.Withheld, error) {
	return modelconn.Withheld{}, nil
}

// newAssistant is the assistant on one model, answering about the Marmot at address through handler.
func newAssistant(db *pgxpool.Pool, model llm.ChatModel, api modelAPI, address, token string, handler http.Handler) *assistant.Service {
	catalogue := instance{address, token}
	conn := modelconn.Resolved{Model: model, Connection: modelconn.Connection{ID: "eval", Name: api.Model, ContextTokens: api.Context}}
	svc := assistant.New(db, connected{conn, sensitivity.NewClassifier(sensitivity.NewLookup(catalogue, catalogue, nil))}, assistant.Config{BaseURL: address})
	svc.SetAPI(handler)
	svc.SetAccess(accessOf(db, catalogue))
	svc.SetQueryLog(catalogue)
	return svc.WithTools(assistant.JoinTools(assistant.ToolSet{Name: "agents", Tools: agentDrafts{tasksAPI.NewHandler(&tasks.Service{}, nil, nil, nil, nil, nil).AssistantTools()}}))
}

// signedInTo is a sign-in to a Marmot, and the database that holds its twin.
type signedInTo struct {
	instance
	db *pgxpool.Pool
}

// checked keeps accessOf's answer, since each builds a server.
var checked = struct {
	sync.Mutex
	by map[signedInTo]http.Handler
}{by: map[signedInTo]http.Handler{}}

// accessOf answers whether the evals' sign-in may make a request, by the checks of a server built from this checkout and someone in db with the same roles, since the Marmot asked about has no way to say so from outside. Without it the assistant offers changes that the person may not make and doesn't know why it has no query tool, as the product never does.
func accessOf(db *pgxpool.Pool, m instance) http.Handler {
	checked.Lock()
	defer checked.Unlock()
	key := signedInTo{m, db}
	if checked.by[key] == nil {
		h, err := twinAccess(context.Background(), db, m)
		if err != nil {
			panic(fmt.Sprintf("finding what the evals' sign-in may do: %v", err))
		}
		checked.by[key] = h
	}
	return checked.by[key]
}

func twinAccess(ctx context.Context, db *pgxpool.Pool, m instance) (http.Handler, error) {
	var me struct {
		Roles []struct {
			Name        string `json:"name"`
			Permissions []struct {
				ResourceType string `json:"resource_type"`
				Action       string `json:"action"`
			} `json:"permissions"`
		} `json:"roles"`
	}
	if err := m.get(ctx, "/api/v1/users/me", nil, &me); err != nil {
		return nil, err
	}
	// Someone with no role at all is given one that allows nothing, since a new person must have one
	in := user.CreateUserInput{Username: "evals-" + uuid.NewString(), Name: "Evals", Password: uuid.NewString(), RoleNames: []string{"evals-nothing"}}
	if _, err := db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('evals-nothing', '') ON CONFLICT DO NOTHING`); err != nil {
		return nil, err
	}
	for _, r := range me.Roles {
		in.RoleNames = append(in.RoleNames, r.Name)
		// The role allows here what it does there, also one that was made or changed there
		if _, err := db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ($1, '') ON CONFLICT DO NOTHING`, r.Name); err != nil {
			return nil, err
		}
		if _, err := db.Exec(ctx, `DELETE FROM role_permissions WHERE role_id = (SELECT id FROM roles WHERE name = $1)`, r.Name); err != nil {
			return nil, err
		}
		for _, p := range r.Permissions {
			if _, err := db.Exec(ctx, `INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = $1 AND p.resource_type = $2 AND p.action = $3 ON CONFLICT DO NOTHING`, r.Name, p.ResourceType, p.Action); err != nil {
				return nil, err
			}
		}
	}
	users := user.NewService(user.NewPostgresRepository(db))
	twin, err := users.Create(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("someone with the roles %q: %w", in.RoleNames, err)
	}
	if _, err := db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, twin.ID); err != nil {
		return nil, err
	}
	cfg := &config.Config{}
	// Where queries are off there is no such route, which is no matter of rights
	err = m.get(ctx, "/api/v1/query/sources", nil, &struct{}{})
	cfg.Query.Enabled = err == nil || !strings.HasSuffix(err.Error(), " 404")
	// A server registers its metrics once in a process, and this one's are nobody's
	registerer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = prometheus.NewRegistry()
	server := v1.New(cfg, db, lookups.NewRecorder())
	prometheus.DefaultRegisterer = registerer
	checks := server.AccessChecks()
	// Only its checks are used, so nothing it runs beside them goes on
	server.Stop()
	signIn := auth.NewService(auth.NewPostgresRepository(db), users)
	access := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A launch may outlast one token
		token, err := signIn.GenerateToken(r.Context(), twin, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)
		checks.ServeHTTP(w, r)
	})
	// An answer that is neither yes nor no would offer every change and say nothing of it
	probe := httptest.NewRecorder()
	access.ServeHTTP(probe, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))
	if probe.Code != http.StatusNoContent {
		return nil, fmt.Errorf("asking the checks answered %d: %s", probe.Code, probe.Body)
	}
	return access, nil
}

func TestTheAssistantKnowsWhatThePersonMayDo(t *testing.T) {
	const tag, sources, settings = "POST /api/v1/assets/tags/a1", "GET /api/v1/query/sources", "PUT /api/v1/users/preferences"
	const may, mayNot = http.StatusNoContent, http.StatusForbidden
	allows := func(resource, action string) string {
		return fmt.Sprintf(`{"resource_type":%q,"action":%q}`, resource, action)
	}
	for name, c := range map[string]struct {
		roles string
		off   bool
		want  map[string]int
	}{
		"user":        {`[{"name":"user","permissions":[` + allows("assets", "view") + `]}]`, false, map[string]int{tag: mayNot, sources: mayNot, settings: may}},
		"custom role": {`[{"name":"taggers","permissions":[` + allows("assets", "manage") + `]}]`, false, map[string]int{tag: may, sources: mayNot}},
		"no role":     {`[]`, false, map[string]int{tag: mayNot, sources: mayNot}},
		"queries off": {`[{"name":"taggers","permissions":[` + allows("assets", "manage") + `]}]`, true, map[string]int{tag: may, sources: http.StatusNotFound}},
	} {
		t.Run(name, func(t *testing.T) {
			marmot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/users/me":
					_, _ = io.WriteString(w, `{"roles":`+c.roles+`}`)
				case c.off:
					http.NotFound(w, r)
				default:
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer marmot.Close()
			access := accessOf(pgtest.TempDB(t), instance{marmot.URL, "token"})
			for asked, want := range c.want {
				method, path, _ := strings.Cut(asked, " ")
				w := httptest.NewRecorder()
				access.ServeHTTP(w, httptest.NewRequest(method, path, nil))
				require.Equal(t, want, w.Code, asked)
			}
		})
	}
}

// agentDrafts offers the tool that drafts an agent as the product does, by the same name and description and to the same messages, and answers it with a card that waits and holds no draft: whether an agent is offered is the assistant's doing, and how good a draft is has a suite of its own.
type agentDrafts struct{ assistant.ExtraTools }

// mayDraft is the caller as someone who may manage agents, which is all the product asks before it offers the tool.
func mayDraft(c assistant.Caller) assistant.Caller {
	c.Principal = auth.NewUserPrincipal(&user.User{Roles: []user.Role{{Name: "admin"}}})
	return c
}

func (a agentDrafts) Defs(ctx context.Context, c assistant.Caller) []llm.ToolDef {
	return a.ExtraTools.Defs(ctx, mayDraft(c))
}

func (a agentDrafts) Meant(ctx context.Context, c assistant.Caller, text string) (llm.ToolCall, bool) {
	return a.ExtraTools.(assistant.Meaner).Meant(ctx, mayDraft(c), text)
}

func (a agentDrafts) Call(_ context.Context, _ assistant.Caller, _ string, call llm.ToolCall) (modelconn.Result, *assistant.Action) {
	return modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID}}, &assistant.Action{
		Ref: "agent_draft:" + uuid.NewString(), Body: call.Input, Summary: "Save an agent", Display: &assistant.Display{Title: "Save the agent", Verb: "Save agent"}, ExpiresAt: time.Now().Add(time.Hour), Say: "Here is a draft of an agent that does this. An agent is saved only when you save it, and runs only after that.",
	}
}

func (agentDrafts) State(context.Context, assistant.Caller, []string) map[string]*assistant.ActionState {
	return nil
}

// modelAPI is the model the environment names, and the API it is asked through.
type modelAPI struct {
	Model    string
	Protocol string
	BaseURL  string
	Context  int
}

// host is the host the model is asked at, for the record of what a run was measured on.
func (a modelAPI) host() string {
	if a.BaseURL == "" {
		return "api.anthropic.com"
	}
	u, err := url.Parse(a.BaseURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// chosenAPI reads which model to ask and where.
func chosenAPI(name string, contextTokens int) (modelAPI, error) {
	a := modelAPI{Model: name, Context: contextTokens}
	a.Protocol, a.BaseURL = spend.Address(os.Getenv)
	if a.Protocol != "openai" && a.Protocol != "anthropic" {
		return a, fmt.Errorf("MARMOT_EVAL_PROTOCOL is %q: it is anthropic or openai", a.Protocol)
	}
	return a, nil
}

// newModel is the model behind an API.
func newModel(a modelAPI, apiKey string) (llm.ChatModel, error) {
	if a.Protocol == "anthropic" {
		return llm.NewAnthropicModel(llm.AnthropicConfig{BaseURL: a.BaseURL, APIKey: apiKey, Model: a.Model})
	}
	return llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: a.BaseURL, APIKey: apiKey, Model: a.Model})
}

func TestTheAssistantIsGivenTheToolThatDraftsAnAgent(t *testing.T) {
	tools := agentDrafts{tasksAPI.NewHandler(&tasks.Service{}, nil, nil, nil, nil, nil).AssistantTools()}
	defs := tools.Defs(t.Context(), assistant.Caller{})
	require.Len(t, defs, 1)
	require.Equal(t, offersAgent, defs[0].Name)
	_, meant := tools.Meant(t.Context(), assistant.Caller{}, "Every Monday at 9, tell me which repairs are late")
	require.True(t, meant)
	_, meant = tools.Meant(t.Context(), assistant.Caller{}, "Which repairs are late?")
	require.False(t, meant)
}
