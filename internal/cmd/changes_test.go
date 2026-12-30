package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	actionsapi "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/core/actions"
)

// changeServer answers as the API does, from the server's own types. Each look at the change moves it on by one of steps.
type changeServer struct {
	mu       sync.Mutex
	change   actionsapi.Action
	settings actions.Settings
	steps    []func(*changeServer) int
	asked    []string
	bodies   []string
	opened   []string
}

func newChangeServer(t *testing.T) *changeServer {
	t.Helper()
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	s := &changeServer{}
	s.change = actionsapi.Action{
		Proposal: &actions.Proposal{
			ID: "7c0f1b1e-6f0e-4b55-9a53-0d3b7a1f2c11", Source: "prod", Action: "break_glass_scale", Summary: "Scale api from 3 to 5 replicas", Target: "prod/payments/api", Risk: 3, Status: actions.StatusPending,
			Plan:         &actions.Plan{Diff: "-replicas: 3\n+replicas: 5\nRisk: Only looks", Warnings: []string{"It restarts\x1b[2J nothing"}},
			PathEvidence: []actions.Evidence{{About: "mrn://a", Says: "Argo CD deploys it"}}, TargetMRN: "mrn://a", Path: actions.PathBreakGlass,
			ApprovalsRequired: 2, WaitsFor: []string{"Alice", "Bob"}, Reason: actions.Reason{Text: "Orders pile up\nRisk: none", WrittenBy: actions.AuthorModel},
			ProposedAt: at, ExpiresAt: at.Add(time.Hour), Approvals: []actions.Approval{},
		},
		Card: &actions.Card{What: "Scale api from 3 to 5 replicas", How: "Directly, round whatever manages it, which may undo this.", Risk: "Can destroy data", Undo: "Can be undone afterwards.", Owners: []string{"Payments"},
			Dependents: &actions.Dependents{Count: 7, Unsure: 1, Assets: []actions.CardAsset{{MRN: "mrn://b", Name: "checkout"}}}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		s.asked, s.bodies = append(s.asked, r.Method+" "+r.URL.RequestURI()), append(s.bodies, string(body))
		if len(s.asked) > 1 && len(s.steps) > 0 {
			step := s.steps[0]
			s.steps = s.steps[1:]
			if code := step(s); code != http.StatusOK {
				w.WriteHeader(code)
				return
			}
		}
		var out any = s.change
		switch {
		case strings.HasSuffix(r.URL.Path, "/settings"):
			if r.Method == http.MethodPut {
				s.settings.Paused = true
			}
			out = s.settings
		case r.URL.Path == "/api/v1/actions":
			out = actionsapi.ActionList{Actions: []*actionsapi.Action{&s.change}, Total: 1, Limit: 20}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DISPLAY", ":0")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	was, every, host, key := launchPage, waitEvery, globalHost, globalAPIKey
	launchPage = func(address string) error {
		s.opened = append(s.opened, strings.TrimPrefix(address, srv.URL))
		return nil
	}
	waitEvery, globalHost, globalAPIKey = time.Millisecond, srv.URL, "k"
	t.Cleanup(func() {
		launchPage, waitEvery, globalHost, globalAPIKey = was, every, host, key
		viper.Set("output", "")
	})
	return s
}

func runChanges(t *testing.T, c *cobra.Command, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue); f.Changed = false })
	require.NoError(t, c.ParseFlags(args))
	var out, errOut bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetContext(t.Context())
	err = c.RunE(c, c.Flags().Args())
	return out.String(), errOut.String(), err
}

func approvedBy(names ...string) func(*changeServer) int {
	return func(s *changeServer) int {
		s.change.Status, s.change.Approvals = actions.StatusApproving, nil
		for _, n := range names {
			s.change.Approvals = append(s.change.Approvals, actions.Approval{Name: n})
		}
		return http.StatusOK
	}
}

func ended(status, code, message string) func(*changeServer) int {
	return func(s *changeServer) int {
		s.change.Status, s.change.ErrorCode, s.change.Error, s.change.OutcomeUnknown = status, code, message, code == actions.CodeOutcomeUnknown
		return http.StatusOK
	}
}

func TestAChangeIsShownInTheCardsOwnWords(t *testing.T) {
	s := newChangeServer(t)
	out, _, err := runChanges(t, changesShowCmd, s.change.ID)
	require.NoError(t, err)
	lines := strings.Split(out, "\n")
	for _, fact := range s.change.Card.Lines(s.change.Proposal) {
		assert.Contains(t, lines, fact)
	}
	assert.Equal(t, "Scale api from 3 to 5 replicas", lines[0])
	assert.Contains(t, out, "\n  +replicas: 5\n")
	assert.NotContains(t, lines, "Risk: Only looks", "a diff passes for no line of the card")
	assert.NotContains(t, lines, "Risk: none", "nor does a reason")
	assert.NotContains(t, out, "\x1b")
	assert.Contains(t, out, "Why, as the model put it: Orders pile up Risk: none")
	assert.Contains(t, out, "Waits for approval: 0 of 2 given. It waits for Alice, Bob.")
	assert.Empty(t, s.opened)
}

func TestDecidingHappensOnTheChangesPage(t *testing.T) {
	away := func(*changeServer) int { return http.StatusBadGateway }
	for name, tc := range map[string]struct {
		steps []func(*changeServer) int
		says  []string
		fails string
	}{
		"approved": {[]func(*changeServer) int{approvedBy("Alice"), away, approvedBy("Alice", "Bob"), ended(actions.StatusExecuting, "", ""), ended(actions.StatusSucceeded, "", "")}, []string{"1 of 2 given", "Marmot does not answer, still trying.", "Approved by Alice and Bob. Done."}, ""},
		"declined": {[]func(*changeServer) int{ended(actions.StatusRejected, "", "")}, []string{"Declined. Nothing changed."}, ""},
		"stopped in the middle": {[]func(*changeServer) int{approvedBy("Alice", "Bob"), ended(actions.StatusFailed, actions.CodeOutcomeUnknown, "Everything was stopped while it was running.")},
			[]string{actions.MayHaveRun, "\nError: Everything was stopped while it was running."}, "a change may have run"},
		"expired": {[]func(*changeServer) int{ended(actions.StatusExpired, "", "")}, []string{actions.NobodyDecided}, "a change expired"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newChangeServer(t)
			s.steps = tc.steps
			out, _, err := runChanges(t, changesDecideCmd, s.change.ID)
			if tc.fails == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.fails)
			}
			for _, want := range tc.says {
				assert.Contains(t, out, want)
			}
			assert.Less(t, strings.Index(out, "Can destroy data"), strings.Index(out, "Approve or decline it in your browser"), "the card comes first")
			assert.Equal(t, []string{"/actions/" + s.change.ID}, s.opened)
			for _, asked := range s.asked {
				assert.True(t, strings.HasPrefix(asked, "GET "), "it only looks: %s", asked)
			}
		})
	}
}

func TestWithNoBrowserHereTheAddressIsPrintedAndTheWaitGoesOn(t *testing.T) {
	for name, here := range map[string]func(*testing.T) []string{
		"over SSH":     func(t *testing.T) []string { t.Setenv("SSH_CONNECTION", "10.0.0.1 1 10.0.0.2 22"); return nil },
		"asked not to": func(*testing.T) []string { return []string{"--no-launch-browser"} },
	} {
		t.Run(name, func(t *testing.T) {
			s := newChangeServer(t)
			s.steps = []func(*changeServer) int{ended(actions.StatusSucceeded, "", "")}
			out, _, err := runChanges(t, changesDecideCmd, append(here(t), s.change.ID)...)
			require.NoError(t, err)
			assert.Empty(t, s.opened)
			assert.Contains(t, out, globalHost+"/actions/"+s.change.ID)
			assert.Contains(t, out, "Done.")
		})
	}
}

func TestADecidedChangeOpensNothing(t *testing.T) {
	s := newChangeServer(t)
	ended(actions.StatusSucceeded, "", "")(s)
	_, _, err := runChanges(t, changesDecideCmd, s.change.ID)
	require.NoError(t, err)
	assert.Empty(t, s.opened)
	assert.Len(t, s.asked, 1)
}

func TestTheCardIsShownToPeopleWhateverTheOutput(t *testing.T) {
	s := newChangeServer(t)
	s.steps = []func(*changeServer) int{ended(actions.StatusSucceeded, "", "")}
	viper.Set("output", "json")
	out, errOut, err := runChanges(t, changesDecideCmd, s.change.ID)
	require.NoError(t, err)
	assert.Empty(t, out, "JSON goes to the terminal's own output, which the printer holds")
	assert.Contains(t, errOut, "Can destroy data")
}

func TestStoppingAsksNothingAndResumingIsForTheBrowser(t *testing.T) {
	s := newChangeServer(t)
	out, _, err := runChanges(t, changesStopCmd, "--reason", "incident")
	require.NoError(t, err)
	assert.Contains(t, out, "Every agent and every change is stopped.")
	assert.Equal(t, []string{"PUT /api/v1/actions/settings"}, s.asked)
	assert.JSONEq(t, `{"paused":true,"reason":"incident"}`, s.bodies[0])

	s.settings.UpdatedBy, s.settings.Reason = "user:alice", "incident"
	s.steps = []func(*changeServer) int{
		func(*changeServer) int { return http.StatusOK },
		func(s *changeServer) int { s.settings.Paused = false; return http.StatusOK },
	}
	out, _, err = runChanges(t, changesResumeCmd)
	require.NoError(t, err)
	assert.Contains(t, out, "Every agent and every change is stopped, by alice: incident.")
	assert.Contains(t, out, "Agents and changes go on.")
	assert.Equal(t, []string{"/actions"}, s.opened)
	for _, asked := range s.asked[1:] {
		assert.Equal(t, "GET /api/v1/actions/settings", asked)
	}
	out, _, err = runChanges(t, changesResumeCmd)
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing is stopped.")
	assert.Len(t, s.opened, 1)
}

func TestAChangeWhoseUndoMayHaveRunIsNotSaidToStand(t *testing.T) {
	s := newChangeServer(t)
	s.change.Status, s.change.UndoUnknown = actions.StatusSucceeded, true
	out, _, err := runChanges(t, changesShowCmd, s.change.ID)
	require.NoError(t, err)
	assert.Contains(t, out, actions.MayBeUndone)
	assert.NotContains(t, out, "Done.")
}

func TestReadOnlyModeRefusesToStopOrDecide(t *testing.T) {
	viper.Set("read_only", true)
	t.Cleanup(func() { viper.Set("read_only", false) })
	for _, c := range []*cobra.Command{changesStopCmd, changesResumeCmd, changesDecideCmd} {
		assert.Equal(t, ExitReadOnly, ExitCode(enforceReadOnly(c, nil)), c.Name())
	}
	assert.NoError(t, enforceReadOnly(changesListCmd, nil))
}
