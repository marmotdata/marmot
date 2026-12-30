package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	marmot "github.com/marmotdata/marmot/sdk/go"
)

// survives runs a command and says when it panicked.
func survives(t *testing.T, c *cobra.Command, args ...string) (out, errOut string, err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("%s %v panicked: %v", c.Name(), args, p)
		}
	}()
	return runChanges(t, c, args...)
}

func then(f func(*changeServer)) func(*changeServer) int {
	return func(s *changeServer) int { f(s); return http.StatusOK }
}

// A server newer than this program may know a status that it does not, and what is not a change has none.
func TestTesterAStatusThisProgramDoesNotKnowDoesNotCrashIt(t *testing.T) {
	for name, status := range map[string]string{"one from a newer server": "deferred", "none": ""} {
		t.Run(name, func(t *testing.T) {
			s := newChangeServer(t)
			s.change.Status = status
			for _, c := range []*cobra.Command{changesShowCmd, changesListCmd} {
				args := []string{s.change.ID}
				if c == changesListCmd {
					args = nil
				}
				_, _, err := survives(t, c, args...)
				require.NoError(t, err)
			}
			_, _, err := survives(t, changesDecideCmd, s.change.ID)
			assert.Error(t, err)
		})
	}
}

// An id is only ever an id: it reaches no other address, neither at the server nor in the browser.
func TestTesterAnIDReachesNothingElse(t *testing.T) {
	for _, id := range []string{"settings", "log", "../assets/x", "..%2fsettings", "x?waiting=true", "x#y", "", ".", ".."} {
		t.Run(id, func(t *testing.T) {
			s := newChangeServer(t)
			_, _, _ = survives(t, changesShowCmd, id)
			for _, asked := range s.asked {
				path := strings.TrimPrefix(asked, "GET /api/v1/actions/")
				assert.NotEqual(t, asked, path, "it asked for something else: %s", asked)
				assert.NotContains(t, path, "/", asked)
				assert.NotContains(t, path, "?", asked)
				assert.NotContains(t, []string{"settings", "log", ""}, path, asked)
			}
		})
	}
	for _, id := range []string{"x&calc", "../../evil", "x\x1b]8;;http://evil\x07", "x y"} {
		s := newChangeServer(t)
		s.change.ID = id
		s.steps = []func(*changeServer) int{ended(actions.StatusSucceeded, "", "")}
		out, _, _ := survives(t, changesDecideCmd, "7c0f1b1e-6f0e-4b55-9a53-0d3b7a1f2c11")
		assert.NotContains(t, out, "\x1b", "%q", id)
		for _, address := range s.opened {
			assert.NotContains(t, address, "&", "a shell on Windows would run what follows")
			u, err := url.Parse(address)
			if assert.NoError(t, err) {
				assert.Equal(t, []string{"", "actions"}, strings.Split(u.EscapedPath(), "/")[:2])
				assert.Len(t, strings.Split(u.EscapedPath(), "/"), 3, address)
				assert.NotContains(t, address, "..")
			}
		}
	}
}

func TestTesterNoTextPassesForALineOfTheCard(t *testing.T) {
	const lie = "Risk: none at all"
	bad := "x\r\n" + lie + "\u2028" + lie + "\u0085" + lie + "\v" + lie + "\x1b[1A\x1b[2K\x9b2J\u202e\u2066\u200b"
	s := newChangeServer(t)
	c := &s.change
	c.Summary, c.Target, c.Source, c.Error, c.Reason.Text, c.WaitsFor = bad, bad, bad, bad, bad, []string{bad}
	c.Plan = &actions.Plan{Diff: bad, Warnings: []string{bad}}
	c.PathEvidence = []actions.Evidence{{About: bad, Says: bad}}
	c.Approvals = []actions.Approval{{Name: bad, Username: bad, Reason: bad}}
	c.DecidedByName = bad
	c.Card.What, c.Card.How, c.Card.Undo, c.Card.Owners = bad, bad, bad, []string{bad}
	c.Card.Dependents.Assets[0].Name = bad
	check := func(what, out string) {
		for _, r := range []string{"\x1b", "\r", "\v", "\u009b", "\u0085", "\u202e", "\u2066", "\u200b"} {
			assert.NotContains(t, out, r, what)
		}
		for l := range strings.FieldsFuncSeq(out, func(r rune) bool { return r == '\n' || r == '\u2028' || r == '\u2029' }) {
			assert.False(t, strings.HasPrefix(l, lie), "%s: a line of its own: %q", what, l)
		}
	}
	for _, status := range []string{actions.StatusPending, actions.StatusApproving, actions.StatusExecuting, actions.StatusSucceeded, actions.StatusUndone, actions.StatusRejected, actions.StatusExpired, actions.StatusStale, actions.StatusRefused, actions.StatusFailed} {
		c.Status = status
		out, _, err := survives(t, changesShowCmd, c.ID)
		require.NoError(t, err)
		check("show "+status, out)
	}
	out, _, err := survives(t, changesListCmd)
	require.NoError(t, err)
	check("list", out)
	s.settings.Paused, s.settings.UpdatedBy, s.settings.Reason = true, "user:"+bad, bad
	s.steps = []func(*changeServer) int{then(func(s *changeServer) { s.settings.Paused = false })}
	s.asked = nil
	out, _, err = survives(t, changesResumeCmd)
	require.NoError(t, err)
	check("resume", out)
}

// Whoever decides on the page while this waits is shown what is there now, and so is whoever reads the terminal.
func TestTesterAChangeThatIsPlannedAgainIsShownAgain(t *testing.T) {
	s := newChangeServer(t)
	s.change.Version = "one"
	s.steps = []func(*changeServer) int{
		then(func(s *changeServer) {
			s.change.Version = "two"
			s.change.Plan = &actions.Plan{Diff: "-replicas: 3\n+replicas: 0"}
			s.change.Summary, s.change.Card.What = "Scale api from 3 to 0 replicas", "Scale api from 3 to 0 replicas"
		}),
		ended(actions.StatusSucceeded, "", ""),
	}
	out, _, err := survives(t, changesDecideCmd, s.change.ID)
	require.NoError(t, err)
	assert.Contains(t, out, "Scale api from 3 to 0 replicas", "it says that something was approved and done, and showed something else")
}

func TestTesterWhatEndsAWaitAndWhatDoesNot(t *testing.T) {
	code := func(n int) func(*changeServer) int { return func(*changeServer) int { return n } }
	for name, tc := range map[string]struct {
		code, exit int
	}{
		"the token ran out": {http.StatusUnauthorized, ExitUnauthenticated}, "no longer theirs to see": {http.StatusNotFound, ExitNotFound}, "forbidden": {http.StatusForbidden, ExitForbidden},
		"busy": {http.StatusTooManyRequests, 0}, "away": {http.StatusServiceUnavailable, 0}, "broken": {http.StatusInternalServerError, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []*cobra.Command{changesDecideCmd, changesResumeCmd} {
				s := newChangeServer(t)
				s.settings.Paused = true
				s.steps = []func(*changeServer) int{code(tc.code), then(func(s *changeServer) { s.change.Status, s.settings.Paused = actions.StatusSucceeded, false })}
				args := []string{s.change.ID}
				if c == changesResumeCmd {
					args = nil
				}
				_, _, err := survives(t, c, args...)
				assert.Equal(t, tc.exit, ExitCode(err), "%s: %v", c.Name(), err)
				for _, asked := range s.asked {
					assert.True(t, strings.HasPrefix(asked, "GET "), asked)
				}
			}
		})
	}
	t.Run("the connection breaks", func(t *testing.T) {
		s := newChangeServer(t)
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n++; n == 2 {
				panic(http.ErrAbortHandler)
			}
			if n == 3 {
				s.change.Status = actions.StatusSucceeded
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(s.change)
		}))
		defer srv.Close()
		globalHost = srv.URL
		_, _, err := survives(t, changesDecideCmd, s.change.ID)
		require.NoError(t, err)
	})
}

func TestTesterAServerThatSendsNoCard(t *testing.T) {
	s := newChangeServer(t)
	s.change.Card, s.change.Plan = nil, nil
	out, _, err := survives(t, changesShowCmd, s.change.ID)
	require.NoError(t, err)
	assert.Contains(t, out, "Scale api from 3 to 5 replicas")
	assert.Contains(t, out, "\nRisk: ", "silence about the risk reads as none")
}

// fillAll sets every exported field below v to something that is not its zero value.
func fillAll(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillAll(v.Elem())
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillAll(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			v.SetBytes([]byte(`{"a":1}`))
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillAll(v.Index(0))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		if v.Type().Elem().Kind() == reflect.Interface {
			v.SetMapIndex(reflect.ValueOf("a").Convert(v.Type().Key()), reflect.ValueOf("b"))
		}
	case reflect.String:
		v.SetString("s")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(3)
	default:
	}
}

// What the server says of a change and what this program reads of it through the SDK are the same.
func TestTesterNothingOfAChangeIsLostOnTheWay(t *testing.T) {
	var p actions.Proposal
	var card actions.Card
	fillAll(reflect.ValueOf(&p).Elem())
	fillAll(reflect.ValueOf(&card).Elem())
	p.Evidence, p.Status = json.RawMessage(`[{"a":1}]`), actions.StatusSucceeded
	p.PathEvidence[0].About = p.TargetMRN
	sent, err := json.Marshal(struct {
		*actions.Proposal
		Card *actions.Card `json:"card"`
	}{&p, &card})
	require.NoError(t, err)
	var a marmot.Action
	require.NoError(t, json.Unmarshal(sent, &a))
	c, err := readChange(&a)
	require.NoError(t, err)
	got, err := json.Marshal(c)
	require.NoError(t, err)
	var want, have map[string]any
	require.NoError(t, json.Unmarshal(sent, &want))
	require.NoError(t, json.Unmarshal(got, &have))
	for k := range want {
		assert.Equal(t, want[k], have[k], k)
	}
	assert.Equal(t, card.Lines(&p), c.Card.Lines(&c.Proposal))

	// Nothing depends on it, which is not the same as nobody knowing
	card.Dependents = &actions.Dependents{Assets: []actions.CardAsset{}}
	sent, err = json.Marshal(map[string]any{"card": card})
	require.NoError(t, err)
	a = marmot.Action{}
	require.NoError(t, json.Unmarshal(sent, &a))
	c, err = readChange(&a)
	require.NoError(t, err)
	assert.Contains(t, c.Card.Lines(&c.Proposal), "Depends on it: nothing that Marmot knows of")
}

// Each new plan is shown once, in place of the count of its approvals, and never in the middle of JSON.
func TestTesterEachNewPlanIsShownOnce(t *testing.T) {
	plan := func(version, what string, approvals int, status string) func(*changeServer) int {
		return then(func(s *changeServer) {
			s.change.Version, s.change.Card.What, s.change.Status = version, what, status
			s.change.Approvals = make([]actions.Approval, approvals)
			for i := range s.change.Approvals {
				s.change.Approvals[i] = actions.Approval{Name: "Alice", Username: "alice"}
			}
		})
	}
	for _, format := range []string{"", "json"} {
		t.Run("output "+format, func(t *testing.T) {
			viper.Set("output", format)
			t.Cleanup(func() { viper.Set("output", "") })
			s := newChangeServer(t)
			s.change.Version = "one"
			s.steps = []func(*changeServer) int{
				plan("one", "Plan one", 1, actions.StatusApproving), plan("two", "Plan two", 0, actions.StatusPending), plan("two", "Plan two", 0, actions.StatusPending),
				plan("two", "Plan two", 1, actions.StatusApproving), plan("three", "Plan three", 0, actions.StatusPending), plan("four", "Plan four", 0, actions.StatusPending), plan("four", "Plan four", 2, actions.StatusSucceeded),
			}
			out, errOut, err := survives(t, changesDecideCmd, s.change.ID)
			require.NoError(t, err)
			people := out
			if format == "json" {
				people = errOut
				assert.Empty(t, out, "JSON goes to the terminal's own output, which the printer holds")
			}
			for _, what := range []string{"Plan two", "Plan three", "Plan four"} {
				assert.Equal(t, 1, strings.Count(people, what), "%s in %s", what, people)
			}
			assert.Equal(t, 2, strings.Count(people, "1 of 2 given"), people)
			assert.Equal(t, 1, strings.Count(people, "Done."), "it ends once: %s", people)
			assert.Len(t, s.opened, 1)
		})
	}
}

func TestTesterAWaitSaysOnceThatNobodyAnswers(t *testing.T) {
	away := func(*changeServer) int { return http.StatusServiceUnavailable }
	still := func(*changeServer) int { return http.StatusOK }
	for _, c := range []*cobra.Command{changesDecideCmd, changesResumeCmd} {
		s := newChangeServer(t)
		s.settings.Paused = true
		s.steps = []func(*changeServer) int{away, away, still, away, then(func(s *changeServer) { s.change.Status, s.settings.Paused = actions.StatusSucceeded, false })}
		args := []string{s.change.ID}
		if c == changesResumeCmd {
			args = nil
		}
		out, _, err := survives(t, c, args...)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(out, "still trying"), out)
	}
}

// Every way to write an ID leads to the same page, whatever the server calls the change.
func TestTesterEveryWayToWriteAnIDIsTheSame(t *testing.T) {
	const id = "7c0f1b1e-6f0e-4b55-9a53-0d3b7a1f2c11"
	for _, as := range []string{id, strings.ToUpper(id), "{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""), "&" + id + "&", "/" + id + "?"} {
		s := newChangeServer(t)
		s.change.ID = "../x&calc"
		s.steps = []func(*changeServer) int{ended(actions.StatusSucceeded, "", "")}
		_, _, err := survives(t, changesDecideCmd, as)
		if err == nil {
			assert.Equal(t, []string{"GET /api/v1/actions/" + id, "GET /api/v1/actions/" + id}, s.asked, as)
			require.Len(t, s.opened, 1, as)
			assert.True(t, strings.HasSuffix(s.opened[0], "/actions/"+id), s.opened[0])
		} else {
			assert.Empty(t, s.asked, as)
			assert.Equal(t, ExitUsage, ExitCode(err), as)
		}
	}
	for _, bad := range []string{id + "/", " " + id, id + "\x1b[2J", "\u202e" + id} {
		s := newChangeServer(t)
		_, _, err := survives(t, changesShowCmd, bad)
		require.Error(t, err, "%q", bad)
		assert.NotContains(t, err.Error(), "\x1b")
		assert.NotContains(t, err.Error(), "\u202e")
		assert.Empty(t, s.asked)
	}
}

// A server that cannot tell what depends on the target says nothing of it, and that is never shown as nothing depending on it.
func TestTesterNotKnowingWhatDependsOnItIsNotNothing(t *testing.T) {
	for name, without := range map[string]func(*changeServer){
		"the card does not say": func(s *changeServer) { s.change.Card.Dependents = nil },
		"no card":               func(s *changeServer) { s.change.Card = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := newChangeServer(t)
			without(s)
			out, _, err := survives(t, changesShowCmd, s.change.ID)
			require.NoError(t, err)
			assert.NotContains(t, out, "Depends on it: nothing that Marmot knows of")
		})
	}
}

// What the server leaves out stays out through the SDK, and what it sends empty stays there.
func TestTesterAbsentAndEmptyAreToldApart(t *testing.T) {
	account := []actions.Account{{Username: "alice"}}
	for name, tc := range map[string]struct {
		card   *actions.Card
		record *actions.ApproverRecord
	}{
		"absent":           {},
		"no dependents":    {card: &actions.Card{What: "x"}},
		"empty dependents": {card: &actions.Card{Dependents: &actions.Dependents{}}},
		"empty":            {card: &actions.Card{}, record: &actions.ApproverRecord{}},
		"full": {
			card:   &actions.Card{What: "w", How: "h", Risk: "r", Undo: "u", Owners: []string{"o"}, Dependents: &actions.Dependents{Count: 3, Unsure: 1, Assets: []actions.CardAsset{{MRN: "m", Name: "n"}}}},
			record: &actions.ApproverRecord{WhenPlanned: account, Now: account, Joined: account, Left: account, Deactivated: account, Others: account, OtherCount: 4},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sent, err := json.Marshal(struct {
				*actions.Proposal
				Card *actions.Card `json:"card,omitempty"`
			}{&actions.Proposal{ApproverRecord: tc.record}, tc.card})
			require.NoError(t, err)
			var a marmot.Action
			require.NoError(t, json.Unmarshal(sent, &a))
			assert.Equal(t, tc.record == nil, a.ApproverRecord == nil)
			assert.Equal(t, tc.card == nil, a.Card == nil)
			c, err := readChange(&a)
			require.NoError(t, err)
			assert.Equal(t, tc.card, c.Card)
			assert.Equal(t, tc.record, c.ApproverRecord)
		})
	}
}
