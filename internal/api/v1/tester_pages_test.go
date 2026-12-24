package v1

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pagesAPI "github.com/marmotdata/marmot/internal/api/v1/pages"
	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

// pluginEnv names a built PostgreSQL plugin (cd plugins/postgresql && GOWORK=off go build -o <path> .). With it the pages are made through everything a person's are: the server, its assistant with a scripted model, its MCP tools, the plugin's own process and a real database.
const pluginEnv = "MARMOT_TESTER_POSTGRES_PLUGIN"

// pageServer is a whole server whose source shop is its own database, asked by ada.
type pageServer struct {
	*slackServer
	mu sync.Mutex
	// asks is the tool call the model makes for a question, and replies what it answers once it has the result.
	asks    map[string]llm.ToolCall
	replies map[string]string
	seen    []llmtest.Request
	// who asks next. One person may only ask so often, so the questions go round three admins.
	who string
}

func newPageServer(t *testing.T) *pageServer {
	t.Helper()
	path := os.Getenv(pluginEnv)
	if path == "" {
		t.Skip("set " + pluginEnv + " to a built PostgreSQL plugin")
	}
	s := &pageServer{slackServer: newSlackServer(t, func(*config.Config) {}), asks: map[string]llm.ToolCall{}, replies: map[string]string{}}
	if _, err := plugin.GetRegistry().Get("postgresql"); err != nil {
		plugin.LoadBinary(path)
	}
	require.NoError(t, s.server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "tester", Name: "Tester", Model: "tester", ContextTokens: 200_000, Location: modelconn.LocationLocal, ReadOnly: true},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return &llmtest.Recorder{Answer: s.model}, nil },
	}))
	_, err := s.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: "tester"}, "")
	require.NoError(t, err)
	db := s.db.Config().ConnConfig
	key, err := crypto.DecodeKey(s.server.config.Server.EncryptionKey)
	require.NoError(t, err)
	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	password, err := box.EncryptString(db.Password)
	require.NoError(t, err)
	cfg, err := json.Marshal(map[string]any{"host": db.Host, "port": db.Port, "user": db.User, "password": password, "ssl_mode": "disable", "query_database": db.Database})
	require.NoError(t, err)
	s.exec(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, config, queryable, owner_user_id) VALUES ('shop', 'postgresql', '', $1, true, $2)`, string(cfg), s.ids["ada"])
	s.exec(`INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM users u, roles r WHERE u.username IN ('alice', 'bob') AND r.name = 'admin' ON CONFLICT DO NOTHING`)
	s.exec(`CREATE SCHEMA shop`)
	s.exec(`CREATE TABLE shop.costs (depot text, day date, cost double precision, parcels bigint)`)
	s.exec(`INSERT INTO shop.costs SELECT 'Depot ' || d, '2026-11-01'::date + n, 1000.25 * d + n, 100 * d + n FROM generate_series(1, 4) d, generate_series(0, 29) n`)
	return s
}

func (s *pageServer) model(req llmtest.Request) (*llm.Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, req)
	for q, call := range s.asks {
		if strings.Contains(req.Turn.Text, q) && len(req.Turn.Results) == 0 {
			call.ID = uuid.NewString()
			s.replies["now"] = s.replies[q]
			return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{call}}, nil
		}
	}
	return says(s.replies["now"]), nil
}

// send asks a question as the next person.
func (s *pageServer) send(question string) *httptest.ResponseRecorder {
	s.who = map[string]string{"": "ada", "ada": "alice", "alice": "bob", "bob": "ada"}[s.who]
	return s.as[s.who](http.MethodPost, "/api/v1/assistant/messages", fmt.Sprintf(`{"text":%q}`, question))
}

// answers asks a question that the model answers with one query, and gives the conversation, the message of the card and the card.
func (s *pageServer) answers(t *testing.T, question, words string, query map[string]any) (conversation string, message int64, card core.QueryCard) {
	t.Helper()
	raw, err := json.Marshal(query)
	require.NoError(t, err)
	s.mu.Lock()
	s.asks[question], s.replies[question] = llm.ToolCall{Name: "query_data", Input: raw}, words
	s.mu.Unlock()
	w := s.send(question)
	require.Equal(t, 200, w.Code, w.Body.String())
	var body []byte
	require.NoError(t, s.db.QueryRow(t.Context(), `SELECT conversation_id::text, id, body FROM assistant_messages WHERE role = 'query' ORDER BY id DESC LIMIT 1`).Scan(&conversation, &message, &body), w.Body.String())
	require.NoError(t, json.Unmarshal(body, &card))
	require.Equal(t, query["statement"], card.Statement, w.Body.String())
	return conversation, message, card
}

func (s *pageServer) page(t *testing.T, as, method, path, body string, status int) pagesAPI.Page {
	t.Helper()
	w := s.as[as](method, "/api/v1/pages"+path, body)
	require.Equal(t, status, w.Code, w.Body.String())
	var p pagesAPI.Page
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	return p
}

// mcp calls the server's MCP endpoint as ada, as a client signed in as her does.
func (s *pageServer) mcp(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	key, err := crypto.DecodeKey(s.server.config.Server.EncryptionKey)
	require.NoError(t, err)
	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	users := user.NewService(user.NewPostgresRepository(s.db))
	ada, err := users.GetUserByUsername(t.Context(), "ada")
	require.NoError(t, err)
	token, err := auth.NewService(auth.NewPostgresRepository(s.db), users, auth.WithSigningKeyEncryptor(box)).GenerateToken(t.Context(), ada, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.server.RegisterRoutes(mux)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestTesterAPageThroughTheWholeServer(t *testing.T) {
	s := newPageServer(t)
	pageQueries := func() int { return s.count(`SELECT COUNT(*) FROM data_queries WHERE client = 'page'`) }

	t.Run("asked, made, read, refreshed", func(t *testing.T) {
		const total = "SELECT sum(parcels) * 1000 AS parcels, sum(cost) AS cost_gbp FROM shop.costs"
		// 4 depots by 30 days: 100 * (1+2+3+4) * 30 + 4 * (0 + ... + 29) = 31740 parcels, and 1000.25 * 10 * 30 + 1740 = 301815 of cost
		conversation, message, card := s.answers(t, "How many parcels and what cost?", "**31,740,000** parcels cost £301,815.00.", map[string]any{"source": "shop", "statement": total})
		require.Len(t, card.Rows, 1)
		w := s.as["ada"](http.MethodPost, "/api/v1/pages", fmt.Sprintf(`{"conversation_id":%q,"message_id":%d}`, conversation, message))
		require.Equal(t, 200, w.Code, w.Body.String())
		var made pagesAPI.Made
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
		p := s.page(t, "ada", http.MethodGet, "/"+made.ID, "", 200)
		assert.Equal(t, "How many parcels and what cost?", p.Title)
		require.Len(t, p.Parts, 2)
		assert.Equal(t, "**31,740,000** parcels cost £301,815.00.", p.Parts[0].Text, "the words are the answer's")
		assert.Nil(t, p.Parts[0].WrittenFor)
		assert.Empty(t, p.Parts[0].Stale)
		assert.Equal(t, card.Rows, p.Parts[1].Result.Rows)
		assert.Equal(t, "Covers every row of costs.", p.Parts[1].Result.Basis)
		assert.Equal(t, 1, pageQueries())

		s.exec(`UPDATE shop.costs SET parcels = parcels + 7`)
		p = s.page(t, "ada", http.MethodPost, "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version), 200)
		assert.Equal(t, []string{"31,740,000"}, p.Parts[0].Stale, "there are 840,000 more parcels")
		assert.Equal(t, 2, pageQueries())
		p = s.page(t, "ada", http.MethodPost, "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version), 200)
		assert.Equal(t, 3, pageQueries())
		assert.True(t, len(p.Parts[0].Stale) > 0 || p.Parts[0].WrittenFor != nil, "the words say %q over %v, and nothing marks them", p.Parts[0].Text, p.Parts[1].Result.Rows)

		for _, who := range []string{"alice", "bob"} {
			s.page(t, who, http.MethodGet, "/"+p.ID, "", 404)
			s.page(t, who, http.MethodPost, "", fmt.Sprintf(`{"conversation_id":%q,"message_id":%d}`, conversation, message), 404)
		}
		assert.Equal(t, 3, pageQueries())

		s.exec(`ALTER TABLE shop.costs RENAME COLUMN parcels TO boxes`)
		w = s.as["ada"](http.MethodPost, "/api/v1/pages/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version))
		s.exec(`ALTER TABLE shop.costs RENAME COLUMN boxes TO parcels`)
		assert.Equal(t, 502, w.Code)
		for _, secret := range []string{"parcels", "column", "SQLSTATE", s.db.Config().ConnConfig.Host} {
			assert.NotContains(t, w.Body.String(), secret)
		}
		t.Logf("a column that went: %s", w.Body)
	})

	// Nothing changes between the answer and its page, so the page shows the same and marks nothing.
	for name, c := range map[string]struct {
		statement string
		more      map[string]any
	}{
		"a ranking":               {"SELECT depot, sum(cost) AS cost_gbp FROM shop.costs GROUP BY depot ORDER BY 2 DESC", map[string]any{"format": "currency", "unit": "GBP"}},
		"a line of days":          {"SELECT day, sum(parcels) AS parcels FROM shop.costs GROUP BY day ORDER BY day", nil},
		"a line of moments":       {"SELECT date_trunc('week', day::timestamptz) AS week, sum(parcels) AS parcels FROM shop.costs GROUP BY 1 ORDER BY 1", nil},
		"a line of each":          {"SELECT day, depot, cost FROM shop.costs ORDER BY day, depot", nil},
		"a grid":                  {"SELECT extract(dow FROM day)::int AS weekday, depot, sum(parcels) AS parcels FROM shop.costs GROUP BY 1, 2 ORDER BY 1, 2", nil},
		"every kind of value":     {"SELECT 1.50::numeric AS n, NULL::text AS none, '' AS blank, true AS yes, ARRAY[1,2] AS list, '{\"a\": 1.5}'::jsonb AS doc, interval '1 day 02:03' AS span, now()::date AS today, 'a|b' || chr(9) || 'c' || chr(10) || 'd' AS odd, 1e20::float8 AS huge, 12345678901234567::bigint AS id, 'x'::bytea AS raw, '10:11'::time AS clock", nil},
		"more rows than are read": {"SELECT n, repeat('word ', 10) AS note FROM generate_series(1, 900) n", nil},
		"more rows than are kept": {"SELECT n AS id, n * 2 AS twice FROM generate_series(1, 3000) n", nil},
		"no rows":                 {"SELECT depot, cost FROM shop.costs WHERE depot = 'Nowhere'", nil},
		"two columns of one name": {"SELECT depot, count(*), count(*) FILTER (WHERE cost > 2000 AND depot <> 'Depot 3') FROM shop.costs GROUP BY depot ORDER BY depot", nil},
	} {
		t.Run(name, func(t *testing.T) {
			query := map[string]any{"source": "shop", "statement": c.statement}
			for k, v := range c.more {
				query[k] = v
			}
			conversation, message, card := s.answers(t, "Show me "+name+" now?", "Here it is.", query)
			w := s.as[s.who](http.MethodPost, "/api/v1/pages", fmt.Sprintf(`{"conversation_id":%q,"message_id":%d}`, conversation, message))
			require.Equal(t, 200, w.Code, w.Body.String())
			var made pagesAPI.Made
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
			p := s.page(t, s.who, http.MethodGet, "/"+made.ID, "", 200)
			r := p.Parts[len(p.Parts)-1].Result
			assert.Equal(t, card.Chart, r.Chart, "the same chart")
			assert.Equal(t, []any{card.Columns, card.RowCount, card.Truncated, card.Format, card.Unit, card.Basis}, []any{r.Columns, r.RowCount, r.Truncated, r.Format, r.Unit, r.Basis})
			require.GreaterOrEqual(t, len(r.Rows), len(card.Rows))
			for i, row := range card.Rows {
				for j, cell := range row {
					if cut, ok := strings.CutSuffix(cell, "…"); ok {
						assert.True(t, strings.HasPrefix(r.Rows[i][j], cut))
						continue
					}
					assert.Equal(t, cell, r.Rows[i][j])
				}
			}
			assert.Nil(t, p.Parts[0].WrittenFor, "nothing changed, and the page says that its words are of other figures")
			kind := "no chart"
			if card.Chart != nil {
				kind = card.Chart.Kind
			}
			t.Logf("%s, %d rows, first %q", kind, r.RowCount, r.Rows[:min(1, len(r.Rows))])
		})
	}

	// The assistant is told of no page operation, and calling one by any name or path does nothing.
	t.Run("the assistant has no way to a page", func(t *testing.T) {
		before := s.count(`SELECT COUNT(*) FROM pages`)
		_, ops, err := core.Operations()
		require.NoError(t, err)
		for _, op := range ops {
			assert.NotContains(t, op.Path, "/api/v1/pages", op.Name)
		}
		for _, req := range s.seen {
			for _, d := range req.Tools {
				raw, _ := json.Marshal(d)
				assert.NotRegexp(t, regexp.MustCompile(`(?i)api/v1/pages|makePage|listPages|refreshPage|editPage|undoPage|deletePage`), string(raw), d.Name)
			}
		}
		for i, op := range []string{"makePage", "listPages", "getPage", "deletePage", "GET /api/v1/pages", "/api/v1/pages"} {
			q := fmt.Sprintf("Use the page tool number %d please", i)
			raw, _ := json.Marshal(map[string]any{"operation": op, "body": map[string]any{"conversation_id": "x", "message_id": 1}, "reason": "To make a page."})
			s.mu.Lock()
			s.asks[q], s.replies[q] = llm.ToolCall{Name: "call_api", Input: raw}, "I cannot."
			n := len(s.seen)
			s.mu.Unlock()
			w := s.send(q)
			require.Equal(t, 200, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), `"action_id"`, op)
			var heard string
			for _, req := range s.seen[n:] {
				for _, r := range req.Turn.Results {
					heard += r.Content
					assert.True(t, r.IsError, "%s answered %q", op, r.Content)
				}
			}
			t.Logf("%s: %.160q", op, heard)
		}
		assert.Equal(t, before, s.count(`SELECT COUNT(*) FROM pages`))

		// An MCP client signed in as ada
		w := s.mcp(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "query_data")
		assert.NotRegexp(t, regexp.MustCompile(`(?i)api/v1/pages|makePage|listPages|refreshPage|"[a-z_]*page[a-z_]*","`), w.Body.String())
	})
}
