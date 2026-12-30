package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/answers/madetest"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

var (
	judged   = flag.Int("answers.faults", 0, "log so many of the wrong answers the judge finds of each catalogue in full, beside one fault of each kind")
	askEvery = flag.Int("answers.every", 23, "ask one in so many of the judge's questions of each catalogue, of which there are ten thousands")
)

// closedTo closes some assets, by MRN, to whoever asks.
type closedTo struct {
	sight.Sight
	db     sight.Querier
	part   bool
	hidden []string
}

func (c closedTo) SeesEverything(ctx context.Context, viewer auth.Principal) (bool, error) {
	if c.part || len(c.hidden) > 0 {
		return false, nil
	}
	return c.Sight.SeesEverything(ctx, viewer)
}

func (c closedTo) Sees(ctx context.Context, viewer auth.Principal, ids []string) (map[string]bool, error) {
	seen, err := c.Sight.Sees(ctx, viewer, ids)
	if err != nil || len(c.hidden) == 0 {
		return seen, err
	}
	rows, err := c.db.Query(ctx, `SELECT id FROM assets WHERE id = ANY($1) AND mrn = ANY($2)`, ids, c.hidden)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		seen[id] = false
	}
	return seen, rows.Err()
}

// keeping passes a question on and keeps the answer, so that the numbers and the words of one call are judged together.
type keeping struct {
	Answerer
	last *answers.Answer
	err  error
}

func (k *keeping) Ask(ctx context.Context, viewer auth.Principal, q answers.Question, about string, shown int) (*answers.Answer, error) {
	k.last, k.err = k.Answerer.Ask(ctx, viewer, q, about, shown)
	return k.last, k.err
}

// toolRoad asks the answer tool for the judge.
type toolRoad struct {
	t        *testing.T
	services *madetest.Services
	// open are the sessions by who asks and what is hidden from them
	open map[string]roadSession
	// sources are what assets call their source, by the plugin that read them as an answer shows it
	sources map[string]string
}

func newToolRoad(t *testing.T, services *madetest.Services) toolRoad {
	r := toolRoad{t, services, map[string]roadSession{}, map[string]string{}}
	rows, err := services.DB.Query(t.Context(), `SELECT DISTINCT s.plugin_id, a.providers[1] FROM ingestion_schedules s JOIN asset_schedules l ON l.schedule_id = s.id JOIN assets a ON a.id = l.asset_id`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var plugin, provider string
		require.NoError(t, rows.Scan(&plugin, &provider))
		r.sources[safetext.Truncate(safetext.Line(plugin), 100)] = provider
	}
	return r
}

type roadSession struct {
	*mcpsdk.ClientSession
	kept *keeping
}

func (r toolRoad) session(ctx context.Context, ask madetest.Ask) (roadSession, error) {
	key := fmt.Sprint(ask.Viewer, ask.Part, ask.Hidden)
	if s, ok := r.open[key]; ok {
		return s, nil
	}
	db := r.services.DB
	roles := user.NewPostgresRepository(db)
	principal, err := r.services.Principal(ctx, ask.Viewer)
	if err != nil {
		return roadSession{}, err
	}
	kept := &keeping{Answerer: answers.New(db, closedTo{sight.ByPermission(roles), db, ask.Part, ask.Hidden}, roles)}
	s := roadSession{connect(r.t, NewServer(nil, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil).WithAnswers(kept), principal), kept}
	r.open[key] = s
	return s, nil
}

func (r toolRoad) Answer(ctx context.Context, ask madetest.Ask) (madetest.Answer, error) {
	session, err := r.session(ctx, ask)
	if err != nil {
		return madetest.Answer{}, err
	}
	kept := session.kept
	res, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "answer", Arguments: map[string]any{"question": roadNames[ask.Question], "about": ask.Name, "limit": answers.MaxShown}})
	if err != nil {
		return madetest.Answer{}, err
	}
	out := madetest.Answer{Said: res.Content[0].(*mcpsdk.TextContent).Text, Lists: map[string]madetest.List{}, Addresses: map[string]string{}}
	var missing *answers.NotFound
	if errors.As(kept.err, &missing) {
		out.Outcome = madetest.Unknown
		for _, n := range missing.Near {
			out.Near = append(out.Near, n.Name)
		}
		return out, nil
	}
	if kept.err != nil {
		return out, kept.err
	}
	return out, r.read(ctx, &out, kept.last, res)
}

var roadNames = map[madetest.Question]answers.Question{madetest.Stops: answers.Stops, madetest.What: answers.What, madetest.Changed: answers.WhereChanged, madetest.Waits: answers.Waits}

var roadLists = map[string]string{
	answers.ListStops: madetest.ListStops, answers.ListParts: madetest.ListParts, answers.ListIn: madetest.ListPartOf, answers.ListNeeds: madetest.ListNeeds, answers.ListNeededBy: madetest.ListNeededBy, answers.ListAgents: madetest.ListAgents,
	answers.ListInstalledBy: madetest.ListInstalledBy, answers.ListDefinedIn: madetest.ListDefinedIn, answers.ListWrittenBy: madetest.ListWrittenBy,
	answers.ListWaitsFor: madetest.ListBefore, answers.ListWaitsFirst: madetest.ListAfter, answers.ListWaitsThen: madetest.ListAfter,
}

func (r toolRoad) read(ctx context.Context, out *madetest.Answer, a *answers.Answer, res *mcpsdk.CallToolResult) error {
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	var shown AnswerOutput
	if err := json.Unmarshal(raw, &shown); err != nil {
		return err
	}
	assert.Equal(r.t, a.Says.Counts, shown.Counts, "the numbers beside the words")

	mrns := map[string]string{}
	of := func(things []answers.Thing) []string {
		ids := make([]string, len(things))
		for i, t := range things {
			ids[i] = t.ID
		}
		rows, err2 := r.services.DB.Query(ctx, `SELECT id, mrn FROM assets WHERE id = ANY($1)`, ids)
		if err2 != nil {
			err = err2
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var id, mrn string
			if err2 := rows.Scan(&id, &mrn); err2 != nil {
				err = err2
			}
			mrns[id] = mrn
		}
		list := make([]string, len(ids))
		for i, id := range ids {
			list[i] = mrns[id]
		}
		return list
	}
	out.Outcome, out.About = madetest.Answered, of(a.About)
	if a.Says.Code == answers.SaysWhich {
		out.Outcome = madetest.Which
	}
	for _, l := range a.Lists {
		assert.Contains(r.t, out.Said, howMany(l.Total), "the number of a list is among the words")
		switch l.Code {
		case answers.ListWhich:
			out.Choices = of(l.Things)
		case answers.ListPartly:
			for i, mrn := range of(l.Things) {
				out.Partly = append(out.Partly, madetest.Partly{MRN: mrn, Lost: l.Things[i].Lost, Of: l.Things[i].Of.N})
			}
		case answers.ListPipelines:
			for _, p := range l.Things {
				out.Pipelines = append(out.Pipelines, p.Name)
			}
		default:
			name, ok := roadLists[l.Code]
			if !ok || !slices.Contains(madetest.Lists[r.asked(a)], name) {
				continue
			}
			was := out.Lists[name]
			out.Lists[name] = madetest.List{MRNs: append(was.MRNs, of(l.Things)...), Total: was.Total + l.Total.N, More: was.More || l.Total.More}
			for _, t := range l.Things {
				if t.Address != "" {
					out.Addresses[mrns[t.ID]] = t.Address
					// The judge takes a name for quoted only where it is all there is between the marks, and here it is a part of an address
					at := " at " + named(t.Address)
					assert.Contains(r.t, out.Said, at)
					out.Said = strings.ReplaceAll(out.Said, at, "")
				}
			}
		}
	}
	// An answer names the plugin that read something, and the judge what its assets call their source
	source := func(plugin string) string {
		if provider, ok := r.sources[plugin]; ok {
			return provider
		}
		return plugin
	}
	for _, g := range a.NotLooked {
		switch g.Code {
		case answers.NotFollowed:
			relation := g.Relation
			if relation == "" {
				relation = madetest.OtherRelation
			}
			out.NotFollowed = append(out.NotFollowed, relation)
		case answers.NotFurther:
			out.Capped = append(out.Capped, g.At)
		case answers.NotAllSeen:
			out.NotAll = true
		case answers.NotLately:
			out.Stale = append(out.Stale, source(g.Source))
		}
	}
	for _, k := range a.Known {
		if k.How != "read" {
			continue
		}
		at, err2 := time.Parse("2006-01-02", k.Day)
		if err2 != nil {
			return err2
		}
		// An answer gives the day, whose middle is no more than half a day from any time in it
		out.Known = append(out.Known, madetest.Source{Provider: source(k.Source), Read: at.Add(12 * time.Hour)})
	}
	return err
}

func (toolRoad) asked(a *answers.Answer) madetest.Question {
	for q, name := range roadNames {
		if name == a.Question {
			return q
		}
	}
	return ""
}

// isRepository reports whether a name is that of something a cluster installs from. The judge has it that what is installed stops with it, while it runs on, so an answer lists it apart: TestWhatIsInstalledRunsOn in internal/core/answers.
func isRepository(c *madetest.Catalogue, name string) bool {
	return slices.ContainsFunc(c.Things, func(t *madetest.Thing) bool {
		if !strings.HasSuffix(t.Type, "Repository") {
			return false
		}
		last := t.Name[strings.LastIndexAny(t.Name, "/.")+1:]
		return t.MRN == name || t.Old == name || strings.EqualFold(t.Name, name) || strings.EqualFold(last, name)
	})
}

// The answer tool passes the judge on every made catalogue: its lists and numbers are the truth, and so is what it says of what it doesn't know.
func TestTheAnswerToolIsRight(t *testing.T) {
	for _, c := range madetest.All(time.Now()) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			services := madetest.Open(pgtest.TempDB(t))
			require.NoError(t, services.Load(t.Context(), c))
			var asks []madetest.Ask
			for _, v := range madetest.Viewers {
				asks = append(asks, c.Asks(v)...)
			}
			n := -1
			asks = slices.DeleteFunc(asks, func(madetest.Ask) bool {
				n++
				return n%*askEvery != 0
			})
			asks = slices.DeleteFunc(asks, func(a madetest.Ask) bool { return a.Question == madetest.Stops && isRepository(c, a.Name) })
			report := c.Run(t.Context(), newToolRoad(t, services), asks)
			kinds := map[string]int{}
			for i, w := range report.Wrong {
				for _, f := range w.Faults {
					kind := fmt.Sprintf("%s %s", w.Ask.Question, f.Kind)
					if kinds[kind]++; kinds[kind] == 1 || i < *judged {
						t.Logf("%s: %s, as %q with %d hidden: %s", kind, w.Ask.Name, w.Ask.Viewer, len(w.Ask.Hidden), strings.TrimSpace(f.Detail))
					}
				}
			}
			t.Logf("%s: %d asked, %d wrong: %v", c.Name, len(asks), len(report.Wrong), kinds)
			assert.Empty(t, len(report.Wrong), "wrong answers")
		})
	}
}
