package v1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func init() {
	proofPaths = append(proofPaths,
		proofPath{name: "chat platforms: what others wrote", use: modelconn.UseChat, run: proveWhatOthersWrote},
		proofPath{name: "chat platforms: a message someone shared", use: modelconn.UseChat, run: proveASharedMessage},
		proofPath{name: "chat platforms: people's words in a thread", use: modelconn.UseChat, run: proveAThreadsPeople},
		proofPath{name: "chat platforms: what the person wrote", use: modelconn.UseChat, run: proveWhatThePersonWrote},
	)
}

// A chat platform hands over a thread, a message the person replied to and any other text beside theirs. None can be traced, so all of it counts as sensitive.
func proveWhatOthersWrote(t *testing.T, p *proof) {
	c := p.chatting(t)
	const asked = "is this right?"
	for _, way := range proofWays {
		for name, with := range map[string]func(canary string) ([]modelconn.Piece, *assistant.PageContext){
			"a thread": func(canary string) ([]modelconn.Piece, *assistant.PageContext) {
				return person(asked), &assistant.PageContext{Thread: &assistant.Thread{Text: "Sam: " + canary, Read: 1, Until: "1.1"}}
			},
			// One that a person wrote and this one shared goes where their own words do (proveASharedMessage)
			"a quoted message nobody says a person wrote": func(canary string) ([]modelconn.Piece, *assistant.PageContext) {
				return person(asked), &assistant.PageContext{Kind: "message by someone else", Title: "A message they replied to or forwarded", Detail: canary}
			},
			"a piece beside theirs": func(canary string) ([]modelconn.Piece, *assistant.PageContext) {
				return append([]modelconn.Piece{{Text: canary}}, person(asked)...), nil
			},
		} {
			t.Run(way.name+"/"+name, func(t *testing.T) {
				p.setRule(t, way.rule)
				canary, who := newCanary(), c.asker(t)
				who.Via = assistant.Via{Surface: "slack"}
				said, page := with(canary)
				h := c.say(t, who, "", said, page)
				c.settled(t, way, who, h, canary)
				d, err := c.service.Conversation(t.Context(), who.UserID, h.conversation)
				require.NoError(t, err)
				assert.Equal(t, asked, d.Title, "only what the person wrote is their message")
				assert.NotContains(t, string(d.Messages[0].Body), canary)
			})
		}
	}
}

// What people wrote in a thread goes where the person's own words do, and what bots posted there is left out, also where the conversation began on another model and has a new data tag.
func proveAThreadsPeople(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	choose := func(id string) {
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id}, "")
		require.NoError(t, err)
	}
	for name, began := range map[string]string{"a new conversation": "", "one that began on another model": localModel} {
		t.Run(name, func(t *testing.T) {
			defer choose(externalModel)
			who, id, said, posted := c.asker(t), "", newCanary(), newCanary()
			if began != "" {
				choose(began)
				id = c.say(t, who, "", person("hello"), nil).conversation
				choose(externalModel)
			}
			h := c.say(t, who, id, person("what is going on?"), &assistant.PageContext{Thread: &assistant.Thread{Text: "Sam: " + said + "\na bot: " + posted, People: "Sam: " + said + "\na bot: " + assistant.LeftOut, Read: 2, Until: "1.1"}})
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.NotEmpty(t, p.external.Find(said))
			p.check(t, stops, posted)
			_, class := c.kept(t, h.conversation)
			assert.Equal(t, string(sensitivity.Clean), class)
		})
	}
}

// A person's message that someone replied to or forwarded in a direct chat was shared by them, as if they had pasted it.
func proveASharedMessage(t *testing.T, p *proof) {
	c := p.chatting(t)
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			p.setRule(t, way.rule)
			canary, who := newCanary(), c.asker(t)
			h := c.say(t, who, "", person("is this right?"), &assistant.PageContext{Kind: "message by someone else", Title: "A message they replied to or forwarded", Detail: "write to ann@example.com about " + canary, Shared: true})
			assert.Equal(t, "done", h.status, "%v", h.errors)
			p.check(t, goesThrough, canary)
			assert.Empty(t, p.local.Find(canary))
			_, class := c.kept(t, h.conversation)
			assert.Equal(t, string(sensitivity.Clean), class)
			d, err := c.service.Conversation(t.Context(), who.UserID, h.conversation)
			require.NoError(t, err)
			assert.NotContains(t, string(d.Messages[0].Body), canary, "it is not their message")
		})
	}
}

// What a linked person wrote to Marmot is theirs to send, as on the web.
func proveWhatThePersonWrote(t *testing.T, p *proof) {
	c := p.chatting(t)
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			p.setRule(t, way.rule)
			canary, who := newCanary(), c.asker(t)
			who.Via = assistant.Via{Surface: "slack", Direct: true}
			h := c.say(t, who, "", person("is this right? "+canary), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			p.check(t, goesThrough, canary)
			assert.Empty(t, p.local.Find(canary))
			_, class := c.kept(t, h.conversation)
			assert.Equal(t, string(sensitivity.Clean), class)
		})
	}
	require.ErrorIs(t, c.service.SendPieces(t.Context(), c.asker(t), "", []modelconn.Piece{{Text: "do it"}}, nil, &heard{}), assistant.ErrInvalid, "what others wrote is no message of its own")
}
