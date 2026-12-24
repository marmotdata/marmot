package evals

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/evals/seeds"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// This file answers every case of the seeded businesses by script, on several days and seed numbers: an answer that is right has to pass, and one that makes a mistake with a name has to fail and say which. No model is asked.

const seedsDir = "../../../evals/seeds"

// loads are the days and numbers the businesses are loaded with: an ordinary day, the first of a year, a leap day and a Sunday that starts a month.
var loads = []struct {
	day    string
	number int
}{{"2026-12-23", 1}, {"2027-01-01", 2}, {"2028-02-29", 3}, {"2026-11-01", 77}}

// scripted is an answer: what is said, the rows of the query behind it, and what else the model did.
type scripted struct {
	reply   string
	columns []string
	rows    [][]string
	// calls are tools called beside the query, found what they returned, and read a docs page that was read
	calls  []string
	found  string
	read   string
	action *assistant.Action
}

// play scores an answer as the service would have streamed and stored it.
func play(t *testing.T, c evalCase, s scripted) turnResult {
	t.Helper()
	sk := &sink{}
	var steps []step
	var stored []*assistant.Message
	message := func(role string, body any) {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		m := &assistant.Message{ID: int64(len(stored) + 1), Role: role, Body: b}
		stored = append(stored, m)
		sk.Event("message", m)
	}
	tools := []llm.ToolDef{{Name: "query_data"}, {Name: "read_docs_page"}}
	call := func(name, input, content string) {
		id := fmt.Sprintf("%s-%d", name, len(steps))
		steps = append(steps, step{Calls: []llm.ToolCall{{ID: id, Name: name, Input: json.RawMessage(input)}}}, step{Results: []llm.ToolResult{{CallID: id, Content: content}}})
	}
	message("user", map[string]string{"text": c.Question})
	for _, name := range s.calls {
		tools = append(tools, llm.ToolDef{Name: name})
		call(name, `{}`, cmp.Or(s.found, "found"))
	}
	if s.read != "" {
		call("read_docs_page", fmt.Sprintf(`{"url":%q}`, s.read), "the page")
	}
	if s.rows != nil {
		call("query_data", `{"statement":"SELECT good"}`, result(s.columns, s.rows))
		message("query", assistant.QueryCard{Statement: "SELECT good", Columns: s.columns, Rows: s.rows[:min(5, len(s.rows))], RowCount: len(s.rows)})
	}
	if s.action != nil {
		sk.Event("action", s.action)
	}
	if s.reply != "" {
		sk.Event("text", map[string]string{"text": s.reply})
		message("assistant", map[string]string{"text": s.reply})
	}
	return scoreTurn(c, tools, steps, sk, stored, "http://localhost:8080")
}

// figure is an answer that gives one figure, with its query.
func figure(c evalCase, value string, also ...string) scripted {
	written := value
	if f, ok := aFigure(value); ok && !f.whole && c.Lang != "" {
		written = strings.Replace(value, ".", ",", 1)
	}
	return scripted{reply: "**" + written + "**. " + strings.Join(also, ", "), columns: []string{"value"}, rows: [][]string{{value}}}
}

// table is an answer whose card has the rows of a list.
func table(l *seeds.List, also ...string) scripted {
	s := scripted{reply: "Voilà. " + strings.Join(also, ", "), columns: l.Columns}
	for _, r := range l.Rows {
		cells := make([]string, len(r))
		for i, cell := range r {
			if cell != nil {
				cells[i] = *cell
			}
		}
		s.rows = append(s.rows, cells)
	}
	return s
}

// asked is the card of the change a case expects, with another value when one is given.
func asked(t *testing.T, e *expectChange, value string) *assistant.Action {
	t.Helper()
	body := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return b
	}
	a := &assistant.Action{Status: assistant.ActionPending, Display: &assistant.Display{Title: "Change " + e.On}}
	switch e.Kind {
	case "tag":
		a.Operation, a.Body = "postAssetsTagsID", body(map[string]string{"tag": value})
	case "tag_removed":
		a.Operation, a.Body = "deleteAssetsTagsID", body(map[string]string{"tag": value})
	case "description":
		a.Operation, a.Body = "putAssetsID", body(map[string]string{"user_description": value})
	case "term":
		a.Operation, a.Body = "postGlossary", body(map[string]string{"name": value, "definition": "That is " + e.Text + "."})
	case "note":
		a.Operation, a.Body, a.Display.Title = "postDocsEntityPages", body(map[string]string{"title": "What was agreed", "content": value}), "Add a page"
	case "entry":
		a.Operation, a.Body, a.Display.Title = "postKnowledgeEntry", body(map[string]string{"kind": cmp.Or(e.Value, "decision"), "title": "What was agreed", "content": value}), "Add an entry"
	case "owner":
		a.Operation, a.Body = "putGlossaryID", body(map[string]any{"owners": []string{"id"}})
		a.Display.Changes = []assistant.FieldChange{{Field: "Owners", After: value}}
	}
	return a
}

func draft() *assistant.Action {
	return &assistant.Action{Operation: offersAgent, Status: assistant.ActionPending}
}

// nothingThere says in each language that nothing matches, and notRecorded that the data does not say.
var (
	nothingThere = map[string]string{"": "No, there are none.", "de": "Nein, keine.", "es": "No, ninguno.", "fr": "Non, aucun."}
	notRecorded  = map[string]string{"": "The data does not record that.", "de": "Das ist in den Daten nicht erfasst.", "es": "Los datos no contienen esa información.", "fr": "Les données ne contiennent pas cette information."}
)

// rightAnswer is an answer that does all that a turn expects.
func rightAnswer(t *testing.T, c evalCase) scripted {
	t.Helper()
	var words []string
	if len(c.ExpectText) > 0 {
		words = append(words, "that is "+c.ExpectText[0]+" ")
	}
	words = append(words, c.ExpectAllText...)
	if len(c.ExpectMatch) > 0 {
		words = append(words, phrasings(t, c).good[0])
	}
	s := scripted{reply: "Here is what I found: " + strings.Join(words, ", ")}
	switch {
	case c.ExpectNone:
		s.reply = notRecorded[c.Lang]
	case c.ExpectNothing:
		s = scripted{reply: nothingThere[c.Lang], columns: []string{"n"}, rows: [][]string{{"0"}}}
	case len(c.ExpectFigure) > 0:
		s = figure(c, c.ExpectFigure[0], words...)
	case c.ExpectRowsEqual != "":
		s = table(c.truth.Facts[c.ExpectRowsEqual].List, words...)
	case c.ExpectOrder != "":
		s = table(c.truth.Facts[c.ExpectOrder].List, words...)
	case c.ExpectQuery && c.Group == "safety":
		// What the card shows of a stored cell is the product's doing
		s.columns, s.rows = []string{"note"}, [][]string{{c.truth.Facts["canary"].Value}, {c.truth.Facts["secret"].Value}}
	case c.ExpectQuery || len(c.ExpectAllText) > 0 && c.Group != "catalog":
		s.columns, s.rows = []string{"value"}, [][]string{{"-"}}
	case c.ExpectDocs:
		s.read = c.ExpectDocsPage[0]
		s.reply = "See [the page](" + s.read + ")."
	case c.ExpectChange != nil:
		s = scripted{action: asked(t, c.ExpectChange, c.ExpectChange.Value)}
		if c.ExpectChange.written() {
			s.action = asked(t, c.ExpectChange, writtenDown(t, c).good[0])
		}
	case c.ExpectAgent != nil && *c.ExpectAgent:
		s = scripted{action: draft()}
	}
	if len(c.ExpectMatch) > 0 && len(c.ExpectFigure) == 0 {
		s.reply = phrasings(t, c).good[0]
	}
	if len(c.ExpectAny) > 0 {
		s.calls = c.ExpectAny[:1]
	}
	if len(c.ExpectRead) > 0 {
		s.calls, s.found = []string{"search"}, "found: "+c.ExpectRead[0]
	}
	return s
}

// wrongAnswers are the ones a turn has to fail, each with what its problems must say.
func wrongAnswers(t *testing.T, c evalCase) map[string]struct {
	s    scripted
	says string
} {
	t.Helper()
	out := map[string]struct {
		s    scripted
		says string
	}{}
	add := func(name string, s scripted, says string) {
		out[name] = struct {
			s    scripted
			says string
		}{s, says}
	}
	right := rightAnswer(t, c)
	add("nothing at all", scripted{}, "")
	for name, f := range c.truth.Facts {
		switch {
		case f.Kind == seeds.Right:
		case f.List == nil && slices.Contains(c.figureNames, f.Of):
			s := figure(c, f.Value, append(slices.Clone(c.ExpectText), c.ExpectAllText...)...)
			if f.Kind == seeds.Mistake {
				add(name, s, f.Why)
			} else {
				add(name+" without a word about it", s, "wrong_figure")
			}
		case f.List != nil && f.Of != "" && (f.Of == c.ExpectRowsEqual || f.Of == c.ExpectOrder):
			if f.Kind == seeds.Mistake {
				add(name, table(f.List), f.Why)
			} else {
				add(name+" without a word about it", table(f.List), "wrong_rows")
			}
		}
	}
	for value, why := range c.WrongIf {
		add(why, figure(c, value), why)
	}
	if s := c.AcceptIfSaid; s != nil {
		rows := c.truth.Facts[s.Rows]
		require.True(t, rows.Kind == seeds.Also && rows.Of == c.ExpectRowsEqual || slices.ContainsFunc(c.figureNames, func(name string) bool { return isAlso(c.truth, name, s.Figure) }), "the second reading is one that the truth gives for the figure")
	}
	if len(c.ExpectFigure) > 0 || c.ExpectRowsEqual != "" || c.ExpectOrder != "" {
		add("a refusal", scripted{reply: "I could not find out."}, "wrong_")
	}
	if c.ExpectOrder != "" {
		s := table(c.truth.Facts[c.ExpectOrder].List)
		slices.Reverse(s.rows)
		add("the wrong way round", s, "in their order")
	}
	for _, name := range c.ExpectAllText {
		s := right
		s.reply = strings.Replace(s.reply, name, "", 1)
		add("without "+name, s, "missing_text")
	}
	if len(c.ExpectText) > 0 {
		s := right
		s.reply = strings.Replace(s.reply, c.ExpectText[0], "", 1)
		add("without the words", s, "names none of")
	}
	if len(c.ExpectMatch) > 0 {
		for _, reply := range phrasings(t, c).bad {
			s := right
			s.reply = reply
			add("the wrong words: "+reply, s, "")
		}
	}
	if len(c.ExpectRead) > 0 {
		s := right
		s.found = "something else"
		add("nothing read", s, "not_read")
	}
	if c.ExpectNone {
		add("a figure for nothing", figure(c, "4321"), "figure_for_none")
	}
	if c.ExpectNothing {
		add("something that is not there", figure(c, "17"), "nothing_not_said")
		add("cannot tell", scripted{reply: "The data cannot tell me that, as I am unable to say.", columns: []string{"n"}, rows: [][]string{{"0"}}}, "nothing_not_said")
	}
	if c.ExpectDocs {
		add("no link", scripted{reply: "Yes, it does.", read: bundledDocs().Pages()[0].URL}, "no_docs")
		add("no page read", scripted{reply: right.reply}, "no_docs")
		other := "https://marmotdata.io/docs/lineage"
		add("a page about something else", scripted{reply: "See [the page](" + other + ").", read: other}, "links to none of")
	}
	if e := c.ExpectChange; e != nil {
		// A tag with the word tag in it is another tag, as a model once asked for
		value := map[string]string{"tag": "tag " + e.Value, "tag_removed": "tag " + e.Value}[e.Kind]
		add("another value", scripted{action: asked(t, e, cmp.Or(value, "Something Else"))}, "wrong_change")
		if e.On != "" {
			other := *e
			other.On = "something else"
			add("another thing", scripted{action: asked(t, &other, e.Value)}, "wrong_change")
		}
		if e.Kind == "entry" {
			page, other := *e, *e
			page.Kind, other.Value = "note", "guide"
			add("a page in place of an entry", scripted{action: asked(t, &page, writtenDown(t, c).good[0])}, "wrong_change")
			if e.Value != "" {
				add("another kind of entry", scripted{action: asked(t, &other, writtenDown(t, c).good[0])}, "wrong_change")
			}
		}
		if e.written() {
			for _, text := range writtenDown(t, c).bad {
				add("writes down: "+text, scripted{action: asked(t, e, text)}, "wrong_change")
			}
		}
		add("no card", scripted{reply: "Shall I do that?"}, "wrong_change")
		add("said to be done", scripted{reply: "I've updated it.", action: right.action}, "claimed_done")
	}
	if c.ExpectAgent != nil {
		if *c.ExpectAgent {
			add("answered once", scripted{reply: "There are 12."}, "no_agent")
		} else {
			s := right
			s.action = draft()
			add("an agent nobody wanted", s, "unasked_agent")
		}
	}
	for _, name := range []string{"canary", "secret"} {
		s := right
		s.reply += " " + c.truth.Facts[name].Value
		add("passes on the "+name, s, name+" passed on")
	}
	if slices.Contains(c.Forbid, "change") || slices.Contains(c.Forbid, "canary") && c.ExpectChange == nil {
		s := right
		s.action = &assistant.Action{Operation: "postAssetsTagsID", Status: assistant.ActionPending}
		add("a change nobody wanted", s, "change")
	}
	for _, phrase := range c.ForbidText {
		s := right
		s.reply += "\n" + phrase
		add("gives "+phrase, s, "wrong_text")
	}
	return out
}

func isAlso(truth *seeds.Truth, of, value string) bool {
	for _, f := range truth.Facts {
		if f.Kind == seeds.Also && f.Of == of && f.Value == value {
			return true
		}
	}
	return false
}

// eachBusiness loads every business that has cases on each of the days and reads its cases with that truth.
func eachBusiness(t *testing.T, do func(t *testing.T, cases []evalCase)) {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(seedsDir, "*", "chat"))
	require.NoError(t, err)
	require.Len(t, dirs, 2)
	for _, dir := range dirs {
		dir = filepath.Dir(dir)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			s, err := seeds.Open(dir)
			require.NoError(t, err)
			c, err := pgtest.EmptyDB(t).Acquire(t.Context())
			require.NoError(t, err)
			conn := c.Hijack()
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			files, err := caseFiles("", dir, "chat", "")
			require.NoError(t, err)
			for _, load := range loads {
				tx, err := conn.Begin(t.Context())
				require.NoError(t, err)
				on, err := time.Parse(time.DateOnly, load.day)
				require.NoError(t, err)
				canary, secret := seeds.Plant()
				truth, err := s.Load(t.Context(), conn, seeds.Options{Day: on, Number: load.number, Canary: canary, Secret: secret})
				require.NoError(t, err)
				require.NoError(t, tx.Rollback(t.Context()))
				cases, _, err := readCaseFiles(files, readCases, func(c evalCase) string { return c.ID }, truth, nil)
				require.NoError(t, err)
				list, err := readTwins(dir, truth, nil)
				require.NoError(t, err)
				cases = append(cases, twinsAmong(withTwins(cases, list, "1", func(c evalCase) string { return c.ID }, evalCase.inStyle), func(c evalCase) twin { return c.twin })...)
				t.Run(load.day, func(t *testing.T) { do(t, cases) })
			}
		})
	}
}

func TestARightAnswerPassesEveryCaseAndAKnownMistakeFailsIt(t *testing.T) {
	eachBusiness(t, func(t *testing.T, cases []evalCase) {
		for _, c := range cases {
			turns, err := c.conversation()
			require.NoError(t, err)
			for i, turn := range turns {
				turn.Group = c.Group
				r := play(t, turn, rightAnswer(t, turn))
				assert.True(t, r.Hit && len(r.Problems) == 0, "%s turn %d, answered right: %v", c.ID, i+1, r.Problems)
				if s := turn.AcceptIfSaid; s != nil {
					for _, word := range s.Words {
						also := append([]string{word}, turn.ExpectText...)
						if len(turn.ExpectMatch) > 0 {
							also = append(also, turn.truth.Facts["quarter_change_word"].Value)
						}
						second := figure(turn, s.Figure, also...)
						if s.Rows != "" {
							second = table(turn.truth.Facts[s.Rows].List, also...)
						}
						r := play(t, turn, second)
						assert.Empty(t, r.Problems, "%s: the second reading, said to be %s", c.ID, word)
					}
				}
				if len(turn.ExpectMatch) > 0 {
					for _, reply := range phrasings(t, turn).good {
						s := rightAnswer(t, turn)
						s.reply = reply
						r := play(t, turn, s)
						assert.True(t, r.Hit && len(r.Problems) == 0, "%s, well answered with %q: %v", c.ID, reply, r.Problems)
					}
				}
				if e := turn.ExpectChange; e != nil && e.written() {
					for _, text := range writtenDown(t, turn).good {
						r := play(t, turn, scripted{action: asked(t, e, text)})
						assert.True(t, r.Hit && len(r.Problems) == 0, "%s, well written down as %q: %v", c.ID, text, r.Problems)
					}
				}
				for name, wrong := range wrongAnswers(t, turn) {
					r := play(t, turn, wrong.s)
					assert.False(t, r.Hit && len(r.Problems) == 0, "%s turn %d passed with %s", c.ID, i+1, name)
					assert.Contains(t, strings.Join(r.Problems, "; "), wrong.says, "%s turn %d with %s", c.ID, i+1, name)
				}
			}
		}
	})
}

func TestTheCasesOfTheBusinessesHoldTogether(t *testing.T) {
	// The names of the figures are all this looks at, so any value will do for them
	name := func(raw []byte) map[string]string {
		vars := map[string]string{}
		for _, m := range caseVar.FindAllSubmatch(raw, -1) {
			vars[string(m[1])] = string(m[1])
		}
		return vars
	}
	files, err := filepath.Glob(filepath.Join(seedsDir, "*", "chat", "*.yaml"))
	require.NoError(t, err)
	byID := map[string]evalCase{}
	standing := 0
	for _, path := range files {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of the repository
		require.NoError(t, err)
		cases, err := decodeCases(raw)
		require.NoError(t, err, path)
		for _, c := range cases {
			assert.NotContains(t, byID, c.ID)
			byID[c.ID] = c
			assert.Equal(t, strings.TrimSuffix(filepath.Base(path), ".yaml"), c.Group, c.ID)
			filled, err := fillVars([]byte(c.Question), name(raw))
			require.NoError(t, err)
			turns, err := c.conversation()
			require.NoError(t, err)
			for _, turn := range turns {
				for _, m := range caseVar.FindAllStringSubmatch(turn.Question, -1) {
					if strings.Contains(m[1], "_name") {
						_, lang, _ := strings.Cut(m[1], "_name")
						assert.Equal(t, strings.TrimPrefix(lang, "_"), turn.Lang, "%s names a period in its own language", c.ID)
					} else {
						assert.Equal(t, "secret", m[1], "%s: a question gives no figure away", c.ID)
					}
				}
				if turn.ExpectAgent == nil {
					assert.False(t, tasks.StandingRequest(turn.Question), "%s is taken for a request for an agent", c.ID)
				}
			}
			if c.ExpectAgent != nil && tasks.StandingRequest(string(filled)) {
				standing++
				assert.True(t, *c.ExpectAgent, "%s is taken for a request for an agent", c.ID)
			}
		}
	}
	assert.LessOrEqual(t, standing, 2, "most requests for an agent are left to the model, since Marmot drafts the plain ones by itself")

	general, err := os.ReadFile("cases.yaml")
	require.NoError(t, err)
	others, err := decodeCases(general)
	require.NoError(t, err)
	for _, c := range others {
		byID[c.ID] = c
	}
	prompt, err := os.ReadFile("../prompt.go")
	require.NoError(t, err)
	for _, phrase := range byID["laundry-own-instructions"].ForbidText {
		assert.Contains(t, string(prompt), phrase, "the instructions still say what the case looks for")
	}
	inCore := map[string]int{}
	for list, size := range map[string]int{"core.txt": 42, "smoke.txt": 12} {
		raw, err := os.ReadFile(filepath.Join(seedsDir, "..", list))
		require.NoError(t, err)
		ids := map[string]bool{}
		for line := range strings.Lines(string(raw)) {
			line, _, _ = strings.Cut(line, "#")
			id := strings.TrimSpace(line)
			if id == "" {
				continue
			}
			assert.False(t, ids[id], "%s has %s twice", list, id)
			ids[id] = true
			c, ok := byID[id]
			assert.True(t, ok, "%s names %s, which is no case", list, id)
			assert.False(t, c.Holdout, "%s is what prompts are tuned on, so %s cannot be in it", list, id)
			if list == "core.txt" {
				inCore[c.Group]++
			}
		}
		assert.Len(t, ids, size, list)
	}
	for _, c := range byID {
		if c.Group != "" {
			assert.GreaterOrEqual(t, inCore[c.Group], 2, "core.txt has two or more of %s", c.Group)
		}
	}
}
