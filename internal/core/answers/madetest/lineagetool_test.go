package madetest_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/answers/madetest"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/require"
)

var (
	theTool = flag.Bool("made.lineage", false, "ask get_lineage the questions it can be read to answer, and log how far it gets")
	theBig  = flag.Int("made.big", 0, "how many tables to put round one name, and readers round one table, for the searches and caps that only fail at size")
)

// lineageTool reads the answers out of get_lineage as a careful model could, giving it the benefit of any doubt. It stands for what there was before the service, and nothing has to pass by it.
type lineageTool struct {
	c       *madetest.Catalogue
	session *mcpsdk.ClientSession
}

func newLineageTool(t *testing.T, s *madetest.Services, c *madetest.Catalogue) lineageTool {
	t.Helper()
	server := mcp.NewServer(s.Assets, nil, nil, nil, nil, s.Lineage, nil, nil, &config.Config{}, nil, nil, nil)
	reader := auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	near, far := mcpsdk.NewInMemoryTransports()
	_, err := server.CreateMCPServer(t.Context(), reader, "").Connect(t.Context(), far, nil)
	require.NoError(t, err)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "made", Version: "1"}, nil).Connect(t.Context(), near, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return lineageTool{c, session}
}

var anMRN = regexp.MustCompile(`mrn://[^\s"'\x60)]+`)

func (l lineageTool) Answer(ctx context.Context, ask madetest.Ask) (madetest.Answer, error) {
	in := map[string]any{"id": ask.Name, "direction": "downstream", "depth": madetest.MaxSteps, "limit": 200}
	if ask.Question == madetest.What {
		in["direction"], in["depth"] = "both", 1
	}
	got, err := l.session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_lineage", Arguments: in})
	if err != nil {
		return madetest.Answer{}, err
	}
	var text strings.Builder
	for _, c := range got.Content {
		if t, ok := c.(*mcpsdk.TextContent); ok {
			text.WriteString(t.Text)
		}
	}
	if got.IsError {
		return l.asked(ask, text.String())
	}
	var out mcp.GetLineageOutput
	raw, err := json.Marshal(got.StructuredContent)
	if err != nil {
		return madetest.Answer{}, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return madetest.Answer{}, err
	}
	a := madetest.Answer{Outcome: madetest.Answered, About: []string{out.Root}, Lists: map[string]madetest.List{}, Said: text.String()}
	add := func(list, mrn string, more int) {
		at := a.Lists[list]
		if mrn != "" {
			at.MRNs = append(at.MRNs, mrn)
		}
		at.Total += more
		a.Lists[list] = at
	}
	contains := map[[2]string]bool{}
	for _, e := range out.Edges {
		contains[[2]string{e.Source, e.Target}] = e.Type == "CONTAINS"
	}
	for _, n := range out.Nodes {
		switch down := n.Direction == "downstream"; {
		case ask.Question == madetest.Stops && n.Flow:
			add(madetest.ListStops, n.ID, 1)
		case ask.Question == madetest.Stops:
		case n.Flow && down:
			add(madetest.ListNeededBy, n.ID, 1)
		case n.Flow:
			add(madetest.ListNeeds, n.ID, 1)
		case down && contains[[2]string{out.Root, n.ID}]:
			add(madetest.ListParts, n.ID, 1)
		case contains[[2]string{n.ID, out.Root}]:
			add(madetest.ListPartOf, n.ID, 1)
		}
	}
	if out.Omitted > 0 && ask.Question == madetest.Stops {
		add(madetest.ListStops, "", out.Omitted)
	}
	return a, nil
}

// asked reads a refusal: with two or more of that name offered it asks which, and else it doesn't know.
func (l lineageTool) asked(ask madetest.Ask, text string) (madetest.Answer, error) {
	if !strings.Contains(text, "matches") {
		return madetest.Answer{}, errors.New(text)
	}
	a := madetest.Answer{Outcome: madetest.Unknown, Said: text}
	offered := anMRN.FindAllString(text, -1)
	for _, t := range l.c.Things {
		if slices.Contains(offered, t.MRN) && !slices.Contains(a.Choices, t.MRN) && (strings.EqualFold(t.Name, ask.Name) || strings.HasSuffix(strings.ToLower(t.Name), "."+strings.ToLower(ask.Name)) || strings.HasSuffix(strings.ToLower(t.Name), "/"+strings.ToLower(ask.Name))) {
			a.Choices = append(a.Choices, t.MRN)
		}
	}
	if len(a.Choices) > 0 {
		a.Outcome = madetest.Which
	}
	return a, nil
}

// untold are what get_lineage has no field for, so it isn't held against it in the second count.
var untold = []madetest.Kind{madetest.WrongSource, madetest.WrongRelation, madetest.WrongPart, madetest.WrongCap}

func TestHowFarTheLineageToolGets(t *testing.T) {
	if !*theTool {
		t.Skip("run with -made.lineage")
	}
	for _, c := range madetest.All(time.Now()) {
		t.Run(c.Name, func(t *testing.T) {
			s := madetest.Open(pgtest.TempDB(t))
			require.NoError(t, s.Load(t.Context(), c))
			// It has no order of installs and no day a link was made, and in this edition nobody can be kept from an asset
			asks := slices.DeleteFunc(c.Asks(madetest.Reader), func(a madetest.Ask) bool {
				return a.Question == madetest.Waits || a.Question == madetest.Changed || len(a.Hidden) > 0
			})
			r := c.Run(t.Context(), newLineageTool(t, s, c), asks)
			told, kinds, examples := map[madetest.Question]int{}, map[madetest.Kind]int{}, map[madetest.Kind]string{}
			for _, w := range r.Wrong {
				seen := map[madetest.Kind]bool{}
				for _, f := range w.Faults {
					if !slices.Contains(untold, f.Kind) && !seen[f.Kind] {
						seen[f.Kind] = true
						kinds[f.Kind]++
						if examples[f.Kind] == "" {
							examples[f.Kind] = fmt.Sprintf("%s %.60q: %.200s", w.Ask.Question, w.Ask.Name, f.Detail)
						}
					}
				}
				if len(seen) > 0 {
					told[w.Ask.Question]++
				}
			}
			for _, q := range []madetest.Question{madetest.Stops, madetest.What} {
				t.Logf("%s: %d asked, %d right in full, %d right in what it can tell", q, r.Asked[q], r.Asked[q]-r.WrongBy()[q], r.Asked[q]-told[q])
			}
			for _, k := range slices.Sorted(maps.Keys(kinds)) {
				t.Logf("%s in %d, as in %s", k, kinds[k], examples[k])
			}
		})
	}
}

func TestTheLineageToolAtSize(t *testing.T) {
	if *theBig == 0 {
		t.Skip("run with -made.big=<how many>")
	}
	for _, c := range []*madetest.Catalogue{madetest.Crowd(time.Now(), *theBig), madetest.Hub(time.Now(), min(*theBig, 2*madetest.MaxThings))} {
		s := madetest.Open(pgtest.TempDB(t))
		require.NoError(t, s.LoadPlain(t.Context(), c))
		tool := newLineageTool(t, s, c)
		for _, name := range []string{"ledger", "granary.s0000.ledger", "ledger_0000001", "crossing", "link_00"} {
			ask := madetest.Ask{Question: madetest.Stops, Name: name}
			started := time.Now()
			a, err := tool.Answer(t.Context(), ask)
			t.Logf("%s of %d things: %s took %s, %s, %d stop, faults %.300v", c.Name, len(c.Things), name, time.Since(started).Round(time.Millisecond), a.Outcome, a.Lists[madetest.ListStops].Total, c.Judge(ask, a, err))
		}
	}
}
