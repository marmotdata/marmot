package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestALinkInAWebhooksBodyTakesNothingElseWithIt(t *testing.T) {
	const gone = "[link removed]"
	for _, c := range []struct{ name, body, want string }{
		{"compact", `{"note":"see https://x.example/a","pickup":"44569"}`, `{"note":"see ` + gone + `","pickup":"44569"}`},
		{"the link alone", `{"url":"https://x.example/a","ids":[1,2],"pickup":44569}`, `{"url":"` + gone + `","ids":[1,2],"pickup":44569}`},
		{"in a list", `[["https://x.example","a"],{"b":"www.x.example"},3]`, `[["` + gone + `","a"],{"b":"` + gone + `"},3]`},
		{"signs of the link's own", `{"a":"https://x.example/p,q;r_(s)?t[]=1&u='v'#w","b":2}`, `{"a":"` + gone + `","b":2}`},
		{"an escaped quote", `{"a":"he said \"https://x.example/a\", then left","b":2}`, `{"a":"he said \"` + gone + `\", then left","b":2}`},
		{"escaped slashes", `{"a":"https:\/\/x.example\/a","b":2}`, `{"a":"` + gone + `","b":2}`},
		{"a letter written as a code", `{"a":"\u0068ttps://x.example/a","b":2}`, `{"a":"` + gone + `","b":2}`},
		{"signs of markup in two fields", `{"a":"weight < 5","b":"weight > 3"}`, `{"a":"weight < 5","b":"weight > 3"}`},
		{"a bracket in two fields", `{"a":"see [this","b":"that](x)","c":3}`, `{"a":"see [this","b":"that](x)","c":3}`},
		{"over several lines", "{\n \"a\": \"https://x.example\",\n \"b\": 2\n}", "{\n \"a\": \"" + gone + "\",\n \"b\": 2\n}"},
		{"cut in the middle of a link", `{"b":2,"a":"see https://x.exam`, `{"b":2,"a":"see ` + gone},
		{"cut after an escape", `{"b":2,"a":"see https://x.example\`, `{"b":2,"a":"see ` + gone},
		{"nothing to take out", `{"a":"é & ü", "n": 1.50}`, `{"a":"é & ü", "n": 1.50}`},
		{"no JSON", `pickup 44569, see https://x.example/a, thanks`, `pickup 44569, see ` + gone + `, thanks`},
		{"quoted in no JSON", `"https://x.example/a",44569`, `"` + gone + `",44569`},
		{"JSON in lines", "{\"a\":\"https://x.example\",\"b\":1}\n{\"b\":2}", "{\"a\":\"" + gone + "\",\"b\":1}\n{\"b\":2}"},
	} {
		require.Contains(t, webhookContext("n", &AlertContext{Webhook: true, Payload: c.body}, maxPayloadRunes), "\n"+c.want+"\n", c.name)
	}
}

func TestALinkEndsWhereItsOwnSignsEnd(t *testing.T) {
	const gone = "[link removed]"
	for text, want := range map[string]string{
		"See https://x.example/a.":                    "See " + gone + ".",
		"See https://x.example/a, and b":              "See " + gone + ", and b",
		"Is it https://x.example/a?b=1?":              "Is it " + gone + "?",
		"(https://x.example/a)":                       "(" + gone + ")",
		"https://x.example/Foo_(bar)_baz now":         gone + " now",
		"https://x.example/?a[]=1&b=2 now":            gone + " now",
		"https://x.example/a,b;c now":                 gone + " now",
		"\"www.x.example/a\" now":                     "\"" + gone + "\" now",
		"https://x.example/\"https://y.example/b now": gone + "\"" + gone + " now",
		"https://x.example/(www.y.example":            gone + "(" + gone,
	} {
		require.Equal(t, want, sanitizeText(text), text)
	}
}
