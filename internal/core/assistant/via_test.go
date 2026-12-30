package assistant

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/user"
)

// What is recorded of a turn says where the person asked from, and says nothing when that was not said.
func TestTheRecordSaysWhereATurnCameFrom(t *testing.T) {
	for _, surface := range []string{"slack", SurfaceWeb, ""} {
		t.Run("from "+surface, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]any{"user_description": "Orders."}, "reason": "Describe it."})),
				answer("Left as it was."),
			)
			c := h.alice
			c.Via = Via{Surface: surface}
			e := &events{}
			if err := h.svc.Send(t.Context(), c, "", "Describe the orders table", nil, e); err != nil {
				t.Fatal(err)
			}
			if err := h.svc.Decide(t.Context(), c, pendingAction(t, e).ID, false, e); err != nil {
				t.Fatal(err)
			}
			rows, err := h.svc.store.db.Query(t.Context(), `SELECT kind, COALESCE(detail->>'surface', '') FROM assistant_events WHERE user_id = $1`, c.UserID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var kinds []string
			for rows.Next() {
				var kind, got string
				if err := rows.Scan(&kind, &got); err != nil {
					t.Fatal(err)
				}
				if got != surface {
					t.Errorf("%s was recorded as from %q, not %q", kind, got, surface)
				}
				kinds = append(kinds, kind)
			}
			if !slices.Contains(kinds, "action_asked") || !slices.Contains(kinds, "action_rejected") {
				t.Errorf("recorded = %v", kinds)
			}
		})
	}
}

// inDM is c as a chat platform makes them for a direct message.
func inDM(c Caller) Caller {
	c.Via = Via{Surface: "slack", Direct: true}
	c.Credential = auth.Credential{Type: auth.CredentialChat, AuthMethod: auth.AuthMethodChat}
	c.Principal = auth.NewUserPrincipal(&user.User{ID: c.UserID, Username: c.Username, Active: true})
	return c
}

var fromChat = Decision{Approve: true, ShownInFull: true}

func toldToOpenMarmot(t *testing.T, what string, err error) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Code != "decide_in_marmot" {
		t.Errorf("%s = %v", what, err)
	}
}

func describing(text string) *llm.Reply {
	return calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"user_description": text}}))
}

// asked is a harness where approving from chat is on and alice asked for a change in a direct message.
func asked(t *testing.T, replies ...any) (*harness, *Action) {
	t.Helper()
	h := newHarness(t, PlanLimits{}, replies...)
	h.svc.SetChatApprovals(func(context.Context) (bool, error) { return true, nil })
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"Orders.","tags":["pii"]}`}
	e := &events{}
	if err := h.svc.Send(t.Context(), inDM(h.alice), "", "Change orders", nil, e); err != nil {
		t.Fatal(err)
	}
	return h, pendingAction(t, e)
}

func TestAChangeIsApprovedInADirectMessage(t *testing.T) {
	h, a := asked(t, describing("Every order."), answer("Done."))
	if err := h.svc.DecideOn(t.Context(), inDM(h.alice), a.ID, fromChat, &events{}); err != nil {
		t.Fatal(err)
	}
	w := h.api.writes()
	if len(w) != 1 || w[0].body != `{"user_description":"Every order."}` {
		t.Fatalf("writes = %+v", w)
	}
	var surface string
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT detail->>'surface' FROM assistant_events WHERE action_id::text = $1 AND kind = 'action_approved'`, a.ID).Scan(&surface); err != nil || surface != "slack" {
		t.Errorf("recorded as from %q, %v", surface, err)
	}
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"Every order."}`}
	_, err := h.svc.Undo(t.Context(), inDM(h.alice), a.ID)
	toldToOpenMarmot(t, "undoing it from chat", err)
	if got, err := h.svc.Undo(t.Context(), h.alice, a.ID); err != nil || got.UndoneAt == nil {
		t.Errorf("undoing it in Marmot = %+v, %v", got, err)
	}
}

// Each condition for approving from chat is taken away in turn.
func TestWhatSendsAnApprovalFromChatToMarmot(t *testing.T) {
	h, a := asked(t, describing("Every order."), answer("Done."))
	team := uuid.NewString()
	refused := func(what string, d Decision, change func(*Caller)) {
		t.Helper()
		c := inDM(h.alice)
		change(&c)
		toldToOpenMarmot(t, what, h.svc.DecideOn(t.Context(), c, a.ID, d, &events{}))
	}
	same := func(*Caller) {}
	refused("in a channel", fromChat, func(c *Caller) {
		c.Via.Direct, c.Via.AudienceTeamID, c.Principal = false, team, auth.Narrow(c.Principal, c.Principal)
	})
	refused("saying nothing of being direct", fromChat, func(c *Caller) { c.Via.Direct = false })
	refused("direct and in a channel", fromChat, func(c *Caller) { c.Via.AudienceTeamID = team })
	refused("direct and held to an audience", fromChat, func(c *Caller) { c.Principal = auth.Narrow(c.Principal, c.Principal) })
	refused("with nobody behind it", fromChat, func(c *Caller) { c.Principal = nil })
	refused("with someone else behind it", fromChat, func(c *Caller) { c.Principal = inDM(h.bob).Principal })
	refused("with no platform", fromChat, func(c *Caller) { c.Via.Surface = "" })
	refused("from the web with a chat token", fromChat, func(c *Caller) { c.Via.Surface = SurfaceWeb })
	refused("with another credential", fromChat, func(c *Caller) { c.Credential.Type = auth.CredentialSession })
	refused("not shown in full", Decision{Approve: true}, same)
	for what, on := range map[string]func(context.Context) (bool, error){
		"with the setting off":        func(context.Context) (bool, error) { return false, nil },
		"with the setting unreadable": func(context.Context) (bool, error) { return true, errors.New("database down") },
		"with no setting":             nil,
	} {
		h.svc.SetChatApprovals(on)
		refused(what, fromChat, same)
	}
	h.svc.SetChatApprovals(func(context.Context) (bool, error) { return true, nil })

	if err := h.svc.DecideOn(t.Context(), inDM(h.bob), a.ID, fromChat, &events{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("someone else's change = %v", err)
	}

	if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO teams (id, name) VALUES ($1, 'Readers')`, team); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO chat_threads (connection_id, channel_id, user_id, conversation_id, audience_team_id) VALUES ('c', 'ch', $1, $2, $3)`, h.alice.UserID, a.ConversationID, team); err != nil {
		t.Fatal(err)
	}
	refused("asked for in a channel", fromChat, same)
	refused("turned down with all they may read, though asked for in a channel", Decision{}, same)
	if w := h.api.writes(); len(w) != 0 {
		t.Fatalf("it was made: %+v", w)
	}
	// It is still open, to approve in Marmot
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
}

func TestARemovalIsNotApprovedFromChat(t *testing.T) {
	h, a := asked(t, calls(call("c1", toolCallAPI, map[string]any{"operation": "deleteAssetsTagsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"tag": "pii"}})), answer("Left."))
	c := inDM(h.alice)
	c.SignedInRecently = true // whatever a caller claims, nobody in chat signed in
	toldToOpenMarmot(t, "a removal", h.svc.DecideOn(t.Context(), c, a.ID, fromChat, &events{}))
	if err := h.svc.DecideOn(t.Context(), c, a.ID, Decision{}, &events{}); err != nil {
		t.Errorf("turning it down = %v", err)
	}
	if w := h.api.writes(); len(w) != 0 {
		t.Errorf("writes = %+v", w)
	}
}

func TestTwoPressesInADirectMessageMakeAChangeOnce(t *testing.T) {
	h, a := asked(t, describing("Every order."), answer("Done."))
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = h.svc.DecideOn(t.Context(), inDM(h.alice), a.ID, fromChat, &events{}) })
	}
	wg.Wait()
	made := 0
	for _, err := range errs {
		if err == nil {
			made++
		} else if !errors.Is(err, ErrActionClosed) && !errors.Is(err, ErrBusy) {
			t.Errorf("a press = %v", err)
		}
	}
	if err := h.svc.DecideOn(t.Context(), inDM(h.alice), a.ID, fromChat, &events{}); !errors.Is(err, ErrActionClosed) {
		t.Errorf("a later press = %v", err)
	}
	if w := h.api.writes(); made != 1 || len(w) != 1 {
		t.Errorf("%d went through and made %d writes", made, len(w))
	}
}

// A conversation says where it began, wherever it is carried on from.
func TestAConversationSaysWhereItBegan(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("Hello."), answer("Hello again."), answer("Hi."), answer("Hey."))
	began := map[string]string{}
	for _, surface := range []string{"slack", SurfaceWeb, ""} {
		c := h.alice
		c.Via.Surface = surface
		e := &events{}
		if err := h.svc.Send(t.Context(), c, "", "Hello", nil, e); err != nil {
			t.Fatal(err)
		}
		began[conversationID(t, e)] = surface
		if got := e.last("conversation").(*Conversation).Surface; got != surface {
			t.Errorf("one from %q was sent as from %q", surface, got)
		}
		if surface == "slack" {
			if err := h.svc.Send(t.Context(), h.alice, conversationID(t, e), "Still there?", nil, &events{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	list, _, err := h.svc.store.listConversations(t.Context(), h.alice.UserID, 10, 0)
	if err != nil || len(list) != len(began) {
		t.Fatalf("listed %d, %v", len(list), err)
	}
	for _, c := range list {
		one, err := h.svc.store.conversation(t.Context(), h.alice.UserID, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want := began[c.ID]; c.Surface != want || one.Surface != want {
			t.Errorf("listed as from %q and read as from %q, want %q", c.Surface, one.Surface, want)
		}
	}
}

// inChannel is c as a chat platform makes them for a channel whose team may do nothing.
func inChannel(c Caller, team string) Caller {
	own := inDM(c)
	own.Via = Via{Surface: "slack", AudienceTeamID: team}
	own.Principal = auth.Narrow(own.Principal, nil)
	return own
}

// A change asked for in a channel is approved by its person in a direct message, and made as them.
func TestAChannelsChangeIsApprovedInADirectMessage(t *testing.T) {
	var heard string
	h := newHarness(t, PlanLimits{}, describing("Every order."), func(turn llm.Turn) *llm.Reply {
		heard = turn.Results[0].Content
		return answer("Done.")
	})
	h.svc.SetChatApprovals(func(context.Context) (bool, error) { return true, nil })
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"Orders."}`}
	team := uuid.NewString()
	e := &events{}
	if err := h.svc.Send(t.Context(), inChannel(h.alice, team), "", "Change orders", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	by := func(c Caller) Decision { return Decision{Approve: true, ShownInFull: true, By: &c} }
	narrowedToo := inDM(h.alice)
	narrowedToo.Principal = auth.Narrow(narrowedToo.Principal, nil)
	toldToOpenMarmot(t, "by someone else", h.svc.DecideOn(t.Context(), inChannel(h.alice, team), a.ID, by(inDM(h.bob)), &events{}))
	toldToOpenMarmot(t, "by a caller held to a channel", h.svc.DecideOn(t.Context(), inChannel(h.alice, team), a.ID, by(narrowedToo), &events{}))
	toldToOpenMarmot(t, "with the turn held to nothing", h.svc.DecideOn(t.Context(), inDM(h.alice), a.ID, by(inDM(h.alice)), &events{}))
	partly := by(inDM(h.alice))
	partly.ShownInFull = false
	toldToOpenMarmot(t, "not shown in full", h.svc.DecideOn(t.Context(), inChannel(h.alice, team), a.ID, partly, &events{}))
	if w := h.api.writes(); len(w) != 0 {
		t.Fatalf("it was made: %+v", w)
	}
	if err := h.svc.DecideOn(t.Context(), inChannel(h.alice, team), a.ID, by(inDM(h.alice)), &events{}); err != nil {
		t.Fatal(err)
	}
	if w := h.api.writes(); len(w) != 1 {
		t.Errorf("writes = %+v", w)
	}
	if want := madeApart(&Action{Status: ActionDone}); heard != want {
		t.Errorf("the model heard %q, not %q", heard, want)
	}
}

// Whether a change may be asked for in a channel is up to the person who approves it, not to everyone who reads there.
func TestAChangeInAChannelTakesThePersonsOwnAccess(t *testing.T) {
	for own, asked := range map[string]bool{"own": true, "": false} {
		h := newHarness(t, PlanLimits{}, describing("Every order."), answer("You may not."))
		h.svc.SetAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer own" {
				w.WriteHeader(http.StatusForbidden)
			}
		}))
		c := inChannel(h.alice, uuid.NewString())
		c.OwnToken = own
		e := &events{}
		if err := h.svc.Send(t.Context(), c, "", "Change orders", nil, e); err != nil {
			t.Fatal(err)
		}
		if got := e.last("action") != nil; got != asked {
			t.Errorf("with the token %q it was asked for: %t", own, got)
		}
	}
}
