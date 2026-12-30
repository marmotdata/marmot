package modelconn

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSuggestLocation(t *testing.T) {
	for _, tc := range []struct {
		url, model string
		want       Location
	}{
		{"http://localhost:11434/v1", "qwen3", LocationLocal},
		{"http://LOCALHOST:11434/v1", "qwen3", LocationLocal},
		{"http://127.0.0.1:11434/v1", "qwen3", LocationLocal},
		{"http://[::1]:11434/v1", "qwen3", LocationLocal},
		{"http://[::ffff:127.0.0.1]:11434/v1", "qwen3", LocationLocal},
		{"http://10.1.2.3/v1", "qwen3", LocationLocal},
		{"http://172.16.0.1/v1", "qwen3", LocationLocal},
		{"http://172.31.255.255/v1", "qwen3", LocationLocal},
		{"http://192.168.1.20:8000/v1", "qwen3", LocationLocal},
		{"http://169.254.10.10/v1", "qwen3", LocationLocal},
		{"http://100.64.0.1/v1", "qwen3", LocationLocal},
		{"http://100.127.255.255/v1", "qwen3", LocationLocal},
		{"http://nas.local/v1", "qwen3", LocationLocal},
		{"http://ollama:11434/v1", "qwen3", LocationLocal},
		{"http://host.docker.internal:11434/v1", "qwen3", LocationLocal},

		// A hosted model served through a local address
		{"http://localhost:11434/v1", "gpt-oss:120b-cloud", LocationExternal},
		{"http://nas.local/v1", "Qwen-Cloud", LocationExternal},
		{"http://localhost:4000/v1", "claude-haiku-4-5", LocationExternal},
		{"http://localhost:4000/v1", "azure/gpt-5-mini", LocationExternal},
		{"http://localhost:4000/v1", "models/gemini-3-flash", LocationExternal},
		{"http://localhost:4000/v1", "openai/gpt-oss-20b", LocationLocal},

		{"", "claude-haiku-4-5", LocationExternal},
		{"https://api.openai.com/v1", "gpt-5", LocationExternal},
		{"http://8.8.8.8/v1", "qwen3", LocationExternal},
		{"http://172.32.0.1/v1", "qwen3", LocationExternal},
		{"http://100.128.0.1/v1", "qwen3", LocationExternal},
		{"http://100.63.255.255/v1", "qwen3", LocationExternal},
		{"http://192.169.0.1/v1", "qwen3", LocationExternal},
		{"http://localhost.example.com/v1", "qwen3", LocationExternal},
		{"http://nas.local.example.com/v1", "qwen3", LocationExternal},
		{"http://127.0.0.1.example.com/v1", "qwen3", LocationExternal},
		{"http://localhost@models.example.com/v1", "qwen3", LocationExternal},
		// 8.8.8.8 written as one number
		{"http://134744072/v1", "qwen3", LocationExternal},
		{"http://0x08080808/v1", "qwen3", LocationExternal},
		// Stops of other scripts, which a resolver reads as full stops
		{"http://models\u3002example\u3002com/v1", "qwen3", LocationExternal},
		{"http://models%EF%BC%8Eexample%EF%BC%8Ecom/v1", "qwen3", LocationExternal},
		{"not a url", "qwen3", LocationExternal},
		{"http://%zz/v1", "qwen3", LocationExternal},
	} {
		got, why := SuggestLocation(tc.url, tc.model)
		assert.Equal(t, tc.want, got, "%s %s", tc.url, tc.model)
		assert.NotEmpty(t, why, "%s %s", tc.url, tc.model)
	}
}

// The console translates the reason by its code, so each has one.
func TestASuggestedLocationSaysWhyInACode(t *testing.T) {
	for url, want := range map[string]LocationReason{
		"": "no_base_url", "not a url": "unreadable", "https://api.openai.com/v1": "not_your_network", "http://localhost:11434": "this_machine",
		"http://192.168.1.20": "private_network", "http://nas.local": "local_name", "http://ollama:11434": "no_domain",
	} {
		got := SuggestFor(url, "qwen3")
		assert.Equal(t, want, got.LocationReasonCode, url)
		l, why := SuggestLocation(url, "qwen3")
		assert.Equal(t, []string{string(l), why}, []string{string(got.LocationSuggested), got.LocationReason}, url)
		c := Connection{BaseURL: url, Model: "qwen3"}.suggest()
		assert.Equal(t, got, LocationSuggestion{LocationSuggested: c.LocationSuggested, LocationReason: c.LocationReason, LocationReasonCode: c.LocationReasonCode, DefaultPrices: c.DefaultPrices}, url)
	}
	assert.EqualValues(t, "hosted_behind_local", SuggestFor("http://localhost:11434", "gpt-oss:120b-cloud").LocationReasonCode)
}

func TestOnlyADeclaredLocationCounts(t *testing.T) {
	for l, want := range map[Location]Location{
		LocationLocal: LocationLocal, LocationPrivate: LocationPrivate, LocationExternal: LocationExternal,
		"": LocationExternal, "Local": LocationExternal, "on-premises": LocationExternal,
	} {
		assert.Equal(t, want, l.Effective(), "%q", l)
	}
}
