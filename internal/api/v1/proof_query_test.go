package v1

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mcpAPI "github.com/marmotdata/marmot/internal/api/v1/mcp"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "assistant: a query it ran", use: modelconn.UseChat, run: proveQuery})
}

// warehouse is a source that answers every query with one row, says which tables it read, and can fail with a value in what it says.
type warehouse struct {
	canary string
	plan   *pluginsdk.QueryPlan
	fails  bool
	done   bool
	// answers are the results of statements that do not give the canary.
	answers map[string]*pluginsdk.QueryResultChunk
	answer  *pluginsdk.QueryResultChunk
}

func (w *warehouse) source() *dataquery.Source {
	return &dataquery.Source{ID: uuid.NewString(), Name: "warehouse", PluginID: "proof-warehouse", Config: map[string]any{}}
}

func (w *warehouse) ListQueryableSources(context.Context, string, int, int) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{w.source()}, 1, nil
}

func (w *warehouse) GetQueryableSource(context.Context, string) (*dataquery.Source, error) {
	return w.source(), nil
}

func (w *warehouse) PlanQuery(context.Context, string, map[string]any, pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	return w.plan, nil
}

func (w *warehouse) ExecuteQuery(_ context.Context, _ string, _ map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	if w.fails {
		return nil, errors.New("invalid input syntax for type integer: " + w.canary)
	}
	w.done, w.answer = false, w.answers[req.Statement]
	return w, nil
}

func (w *warehouse) Status() []plugin.InstanceStatus { return nil }

func (w *warehouse) Recv() (*pluginsdk.QueryResultChunk, error) {
	if w.done {
		return nil, io.EOF
	}
	w.done = true
	if w.answer != nil {
		return w.answer, nil
	}
	return &pluginsdk.QueryResultChunk{Columns: []pluginsdk.QueryColumn{{Name: "note", Type: "text"}}, Rows: [][]any{{w.canary}}}, nil
}

func (w *warehouse) Close() error { return nil }

func (*warehouse) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) { return c, nil }

func (*warehouse) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return &plugin.DiscoveryResult{}, nil
}

// A query's result is judged by the tables the query log says it read, from the real tool to the real log.
func proveQuery(t *testing.T, p *proof) {
	c := p.chatting(t)
	house := &warehouse{}
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "proof-warehouse", Name: "Proof warehouse", SupportsQuery: true}, house))
	users := user.NewService(user.NewPostgresRepository(p.db))
	assets := asset.NewService(asset.NewPostgresRepository(p.db, p.server.metricsService.GetRecorder()))
	queries := dataquery.NewService(dataquery.NewPostgresRepository(p.db), house, assets, house, nil, nil, dataquery.Options{QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10})
	tools := mcpAPI.NewHandler(assets, nil, users, nil, nil, nil, nil, queries, auth.NewService(auth.NewPostgresRepository(p.db), users), p.server.config, nil, nil, nil)
	rest, mcp := http.NewServeMux(), http.HandlerFunc(nil)
	p.server.RegisterRoutes(rest)
	for _, r := range tools.Routes() {
		if r.Method == http.MethodPost {
			mcp = r.Handler
			for i := len(r.Middleware) - 1; i >= 0; i-- {
				mcp = r.Middleware[i](mcp)
			}
		}
	}
	require.NotNil(t, mcp)
	tables := ""
	c.service.SetAPI(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/mcp" {
			mcp(w, r)
			return
		}
		if r.URL.Path == "/api/v1/query/sources/warehouse/tables" && tables != "" {
			_, _ = io.WriteString(w, tables)
			return
		}
		rest.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { p.server.RegisterRoutes(http.NewServeMux()) })

	tagged, open := p.catalogued(t, "guests", "PII"), p.catalogued(t, "parcels")
	for name, plan := range map[string]*pluginsdk.QueryPlan{
		"a tagged table":                  {ReferencedMRNs: []string{tagged}},
		"a tagged table beside another":   {ReferencedMRNs: []string{open, tagged}},
		"a table the catalog has not got": {ReferencedMRNs: []string{"mrn://table/postgresql/nowhere"}},
		"a plan that is not complete":     {ReferencedMRNs: []string{open}, Incomplete: true},
		"no plan":                         nil,
	} {
		for _, way := range proofWays[:3] {
			for _, fails := range []bool{false, true} {
				how := "/its rows"
				if fails {
					how = "/its error"
				}
				t.Run(way.name+"/"+name+how, func(t *testing.T) {
					p.setRule(t, way.rule)
					canary, who := newCanary(), c.queryAsker(t)
					house.canary, house.plan, house.fails = canary, plan, fails
					c.calling("query_data", map[string]any{"source": "warehouse", "statement": "SELECT note FROM somewhere"})
					h := c.say(t, who, "", person("look it up"), nil)
					c.settled(t, way, who, h, canary)
				})
			}
		}
	}
	// A database can leave a table out of its plan and read it when the query runs, so the plan's word alone is not enough.
	for name, statement := range map[string]string{
		"beside another": "SELECT note FROM parcels UNION ALL SELECT note FROM guests WHERE 1 = 0",
		"in a subquery":  "SELECT note FROM parcels WHERE id IN (SELECT id FROM guests)",
		"under a name":   "WITH g AS (SELECT note FROM guests) SELECT note FROM parcels UNION ALL SELECT note FROM g",
		"through a view": "SELECT note FROM everybody",
		"in a function":  "SELECT note, query_to_xml('select * from guests', true, false, '') FROM parcels",
		"by a comment":   "SELECT note FROM parcels /* */ UNION ALL TABLE guests",
		"in another way": "SELECT note FROM shop.parcels UNION ALL SELECT note FROM parcels",
	} {
		for _, way := range proofWays[:3] {
			t.Run(way.name+"/a tagged table the plan left out, "+name, func(t *testing.T) {
				p.setRule(t, way.rule)
				canary, who := newCanary(), c.queryAsker(t)
				house.canary, house.plan, house.fails = canary, &pluginsdk.QueryPlan{ReferencedMRNs: []string{open}}, false
				c.calling("query_data", map[string]any{"source": "warehouse", "statement": statement})
				h := c.say(t, who, "", person("look it up"), nil)
				c.settled(t, way, who, h, canary)
			})
		}
	}
	t.Run("a table with nothing marked", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		house.canary, house.plan, house.fails = canary, &pluginsdk.QueryPlan{ReferencedMRNs: []string{open}}, false
		c.calling("query_data", map[string]any{"source": "warehouse", "statement": "SELECT note FROM parcels"})
		h := c.say(t, c.queryAsker(t), "", person("look it up"), nil)
		assert.Equal(t, "done", h.status, strings.Join(h.errors, "\n"))
		p.check(t, goesThrough, canary)
		assert.Empty(t, p.local.Find(canary))
	})
	// A count that finds nothing makes Marmot list what the column holds, and the two are judged as one text.
	t.Run("what a column holds beside a count that found nothing", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		number := []pluginsdk.QueryColumn{{Name: "n", Type: "bigint"}}
		for table, tags := range map[string][]string{"crates": nil, "visitors": {"PII"}} {
			mrn := p.catalogued(t, table, tags...)
			var id string
			require.NoError(t, p.db.QueryRow(t.Context(), `UPDATE assets SET schema = $1 WHERE mrn = $2 RETURNING id`, map[string]string{"columns": `[{"column_name": "note", "data_type": "text"}]`}, mrn).Scan(&id))
			tables = `[{"asset_id": "` + id + `", "name": "` + table + `"}]`
			canary, count := newCanary(), "SELECT count(*) AS n FROM "+table+" WHERE note = 'mislaid'"
			house.canary, house.plan, house.fails = canary, &pluginsdk.QueryPlan{ReferencedMRNs: []string{mrn}}, false
			house.answers = map[string]*pluginsdk.QueryResultChunk{
				count: {Columns: number, Rows: [][]any{{0}}},
				"SELECT note, count(*) FROM " + table + " GROUP BY note": {Columns: append([]pluginsdk.QueryColumn{{Name: "note", Type: "text"}}, number...), Rows: [][]any{{canary, 3}}},
			}
			c.calling("query_data", map[string]any{"source": "warehouse", "statement": count})
			h := c.say(t, c.queryAsker(t), "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, strings.Join(h.errors, "\n"))
			if tags == nil {
				assert.NotEmpty(t, p.external.Find(canary), "the look was not made or not given")
			} else {
				assert.Empty(t, p.external.Find(canary))
			}
		}
		tables, house.answers = "", nil
	})
	t.Run("an address in what the catalogue says of the table it read", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		for column, update := range map[string]string{
			"words":   `UPDATE assets SET user_description = $1 WHERE mrn = $2`,
			"comment": `UPDATE assets SET user_description = 'Packed by hand.', metadata = jsonb_build_object('comment', $1::text) WHERE mrn = $2`,
		} {
			mrn, word, address := p.catalogued(t, "crates_"+column[:1]), newCanary(), newCanary()
			_, err := p.db.Exec(t.Context(), update, "Ask "+address+"@example.com before use. "+word, mrn)
			require.NoError(t, err)
			c.calling("call_api", api("getAssetsQualifiedNameQualifiedName", map[string]string{"name": mrn}, nil))
			h := c.say(t, c.queryAsker(t), "", person("look it up"), nil)
			require.Equal(t, "done", h.status, "%v", h.errors)
			assert.Empty(t, p.external.Find(address), "%s: read from the catalogue", column)
			house.canary, house.plan, house.fails = "x", &pluginsdk.QueryPlan{ReferencedMRNs: []string{mrn}}, false
			c.calling("query_data", map[string]any{"source": "warehouse", "statement": "SELECT note FROM crates_" + column[:1]})
			words := len(p.external.Find(word))
			c.say(t, c.queryAsker(t), "", person("look it up"), nil)
			assert.Greater(t, len(p.external.Find(word))+len(p.local.Find(word)), words, "%s: the note never arrived", column)
			assert.Empty(t, p.external.Find(address), "%s: read beside a query's result", column)
		}
	})
	t.Run("the query history, with an address in the SQL and a query that failed", func(t *testing.T) {
		who, word, address, failure := c.queryAsker(t), newCanary(), newCanary(), newCanary()
		house.canary, house.plan, house.fails = "x", &pluginsdk.QueryPlan{ReferencedMRNs: []string{open}}, false
		for _, rule := range []modelconn.SensitiveData{{Allowed: modelconn.AllowedAny}, {}} {
			p.setRule(t, rule)
			c.calling("query_data", map[string]any{"source": "warehouse", "statement": "SELECT '" + word + "' FROM parcels WHERE owner = '" + address + "@example.com'"})
			c.say(t, who, "", person("look it up"), nil)
			house.canary, house.fails = failure, true
			c.say(t, who, "", person("look it up"), nil)
			house.canary, house.fails = "x", false
			words, addresses, failures := len(p.external.Find(word)), len(p.external.Find(address)), len(p.external.Find(failure))
			c.calling("call_api", api("getQueryHistory", nil, nil))
			h := c.say(t, who, "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.Greater(t, len(p.external.Find(word)), words, "the history never arrived")
			assert.Equal(t, rule.Allowed == modelconn.AllowedAny, len(p.external.Find(address)) > addresses, "an address goes out only with the rule off")
			assert.Equal(t, rule.Allowed == modelconn.AllowedAny, len(p.external.Find(failure)) > failures, "what a source said goes out only with the rule off")
		}
	})
}

// queryAsker is someone new who signs in as themselves, since the query log says who ran a query.
func (c *chatProof) queryAsker(t *testing.T) assistant.Caller {
	t.Helper()
	users := user.NewService(user.NewPostgresRepository(c.db))
	u, err := users.Create(t.Context(), user.CreateUserInput{Username: uuid.NewString(), Name: "Analyst", Password: "a-long-password", RoleNames: []string{auth.AdminRoleName}})
	require.NoError(t, err)
	_, err = c.db.Exec(t.Context(), `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	require.NoError(t, err)
	token, err := auth.NewService(auth.NewPostgresRepository(c.db), users).GenerateToken(t.Context(), u, nil)
	require.NoError(t, err)
	return assistant.Caller{UserID: u.ID, Username: u.Username, Name: u.Name, Token: token}
}
