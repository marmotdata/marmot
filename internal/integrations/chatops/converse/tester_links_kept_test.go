package converse

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/discord"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
)

// sentBy is what a platform's own client puts on the wire for a message, without the escapes of JSON.
func sentBy(t *testing.T, name string, out chat.Outgoing) string {
	t.Helper()
	var sent []byte
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"id":"1","channel_id":"5","channel":"C1","ts":"1.1","result":{"message_id":1,"chat":{"id":5}}}`)
	}))
	defer fake.Close()
	creds := &chat.Credentials{BotToken: "x"}
	var p chat.Platform
	switch name {
	case "slack":
		c := slack.New()
		c.API, c.HTTP, p = fake.URL, fake.Client(), c
	case "discord":
		c := discord.New()
		c.API, c.HTTP, p = fake.URL, fake.Client(), c
	case "telegram":
		c := telegram.New()
		c.API, c.HTTP, p = fake.URL, fake.Client(), c
		creds.BotToken = "123456789:" + strings.Repeat("a", 35)
	}
	_, err := p.Send(t.Context(), creds, chat.Target{ChannelID: "5"}, out)
	require.NoError(t, err)
	var v any
	require.NoError(t, json.Unmarshal(sent, &v))
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	require.NoError(t, e.Encode(v))
	return strings.ReplaceAll(b.String(), `\"`, `"`)
}

// An answer leads to the pages it speaks of, written out or behind a name, and to nowhere else.
func TestTesterAnAnswerKeepsItsLinksToMarmot(t *testing.T) {
	link := map[string]func(label, to string) string{
		"slack":    func(label, to string) string { return `"text":"` + label + `","type":"link","url":"` + to + `"` },
		"discord":  func(label, to string) string { return "[" + label + "](<" + to + ">)" },
		"telegram": func(label, to string) string { return `<a href="` + to + `">` + label + `</a>` },
	}
	text := "See [orders](/assets/table/orders) and [the run](" + root + "/runs/1), or " + root + "/assets/2. Not https://evil.example/x nor [this](https://evil.example/y)."
	for name, as := range link {
		for where, out := range map[string]chat.Outgoing{
			"text": {LinkBase: root, Text: text}, "card": {LinkBase: root, Card: &chat.Card{Title: "x", Body: text}},
			"field": {LinkBase: root, Card: &chat.Card{Title: "x", Fields: []chat.Field{{Label: "a", Value: "orders", URL: root + "/assets/table/orders"}}}},
		} {
			t.Run(name+" "+where, func(t *testing.T) {
				got := sentBy(t, name, out)
				assert.Contains(t, got, as("orders", root+"/assets/table/orders"))
				if where == "field" {
					return
				}
				assert.Contains(t, got, as("the run", root+"/runs/1"))
				if name == "discord" {
					assert.Contains(t, got, "<"+root+"/assets/2>")
				} else {
					assert.Contains(t, got, as(root+"/assets/2", root+"/assets/2"))
				}
				for _, bad := range []string{`"url":"https://evil`, `href="https://evil`, "<https://evil", "](https://evil"} {
					assert.NotContains(t, got, bad)
				}
			})
		}
	}
}

// No value of a card is a link on any platform, whatever it looks like and wherever a card puts it.
func TestTesterNoValueOfACardIsALink(t *testing.T) {
	for _, name := range []string{"slack", "discord", "telegram"} {
		for _, value := range []string{root + "/actions/another", `"` + root + `/actions/another"`, "(" + root + "/actions/another)", "/logout", `"/logout"`, "x`" + root + "/actions/another`", "[a](/actions/another)", "[a](" + root + "/actions/another)", "HTTPS://MARMOT.EXAMPLE/actions/another"} {
			t.Run(name+" "+value, func(t *testing.T) {
				got := sentBy(t, name, chat.Outgoing{LinkBase: root, Card: &chat.Card{Title: "x", Body: labelled("Depends on it", value), Fields: []chat.Field{{Label: "Depends on it", Value: value}}}})
				for _, live := range []string{`"type":"link"`, "<a href", "](<http", "<https://marmot"} {
					assert.NotContains(t, got, live, got)
				}
			})
		}
	}
}
