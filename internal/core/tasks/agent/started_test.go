package agent

import (
	"strings"
	"testing"
)

func TestTheModelIsToldWhatStartsItsTask(t *testing.T) {
	hook := &AlertContext{Webhook: true, Payload: `{"order":72}`, Source: "deploys"}
	for name, c := range map[string]struct {
		cfg  Config
		want string
	}{
		"by the event": {Config{Starts: "when a request reaches deploys", Alerts: []*AlertContext{hook}}, "It happened, and it is below"},
		"by hand":      {Config{Starts: "when a request reaches deploys", ByHand: true, Alerts: []*AlertContext{hook}}, "the last event that would have started it"},
		"with nothing": {Config{Starts: "when a request reaches deploys", ByHand: true}, "was not given what happened"},
	} {
		if got := openingMessage(c.cfg, "n", ""); !strings.Contains(got, c.want) || !strings.Contains(got, "when a request reaches deploys") {
			t.Errorf("%s: %s", name, got)
		}
	}
}
