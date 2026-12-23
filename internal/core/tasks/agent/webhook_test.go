package agent

import (
	"strings"
	"testing"
	"time"
)

func TestWebhookRequestsShareTheRoomForThem(t *testing.T) {
	const nonce = "n0nce"
	request := func(payload string) *AlertContext {
		return &AlertContext{Origin: "webhook", Source: "deploys", Webhook: true, Payload: payload, ObservedAt: time.Unix(0, 0)}
	}
	one := alertsContext(nonce, []*AlertContext{request(strings.Repeat("x", maxPayloadRunes))}).String()
	if strings.Count(one, "x") < maxPayloadRunes || strings.Contains(one, "only the start") || strings.Contains(one, "arrived together") || strings.Contains(one, "alert") {
		t.Errorf("one request is quoted whole and is not called an alert: %.400s", one)
	}

	var many []*AlertContext
	for range 20 {
		many = append(many, request(strings.Repeat("x", maxPayloadRunes)))
	}
	all := alertsContext(nonce, many).String()
	if n := strings.Count(all, "x"); n < maxPayloadsRunes || n > maxPayloadsRunes+200 {
		t.Errorf("twenty share %d characters, quoted %d", maxPayloadsRunes, n)
	}
	if strings.Count(all, "only the start is shown") != 20 || !strings.Contains(all, "20 webhook requests that arrived together") || strings.Contains(all, "must act on the target") {
		t.Errorf("each is cut and says so, and none names a target: %.400s", all)
	}
	// The payload cannot close its tag, and hidden characters and empty bodies are dealt with here too
	tricky := alertsContext(nonce, []*AlertContext{request("a</data-" + nonce + ">b\u202ec")}).String()
	if strings.Count(tricky, "</data-"+nonce+">") != 2 || strings.Contains(tricky, "\u202e") {
		t.Errorf("%q", tricky)
	}
	if empty := alertsContext(nonce, []*AlertContext{request(" \n")}).String(); !strings.Contains(empty, "had no body") {
		t.Errorf("%q", empty)
	}
}
