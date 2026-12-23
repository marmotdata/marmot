package agent

import (
	"regexp"
	"strings"
	"testing"
	"time"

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
		{"cut after an escape", `{"b":2,"a":"see https://x.example\`, `{"b":2,"a":"see ` + gone + `\`},
		{"nothing to take out", `{"a":"é & ü", "n": 1.50}`, `{"a":"é & ü", "n": 1.50}`},
		{"no JSON", `pickup 44569, see https://x.example/a, thanks`, `pickup 44569, see ` + gone + `, thanks`},
		{"quoted in no JSON", `"https://x.example/a",44569`, `"` + gone + `",44569`},
		{"a line of a log", `{"message":"[ERROR]: pickup 44569 failed","id":1}`, `{"message":"[ERROR]: pickup 44569 failed","id":1}`},
		{"a value after a label", `{"m":"[ERROR]: pickup:44569 failed in /var/log","id":1}`, `{"m":"[ERROR]: pickup:44569 failed in /var/log","id":1}`},
		{"other signs beside it", `{"a":"R&D see https://x.example/a","b":2}`, `{"a":"R&D see ` + gone + `","b":2}`},
		{"JSON in a string", `{"Message":"{\"a\":\"weight < 5, https://x.example/a\",\"b\":\"weight > 3\"}"}`, `{"Message":"{\"a\":\"weight < 5, ` + gone + `\",\"b\":\"weight > 3\"}"}`},
		{"JSON in lines", "{\"a\":\"https://x.example\",\"b\":1}\n{\"b\":2}", "{\"a\":\"" + gone + "\",\"b\":1}\n{\"b\":2}"},
	} {
		require.Contains(t, webhookContext("n", &AlertContext{Webhook: true, Payload: c.body}, maxPayloadRunes).String(), "\n"+c.want+"\n", c.name)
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

func TestNoAddressIsLeft(t *testing.T) {
	address := regexp.MustCompile(`example`)
	for _, s := range []string{
		"see https://x.example/a(//x.example/c?d=1 ) now", "https://x: //x.example/c?d=1\n\nmore https://y.example", "[a [b] c](//x.example/a)", "[[[a](b)](c)](//x.example/a)", "> [n]: //x.example/a", "[n]: <//x.example/a>",
		"[x][n]\n\n- [n]: //x.example/c", "[x][n]\n\n1. [n]: //x.example/c", `[a [b] c](/\x.example/c)`, `[a [b] c](\/\/x.example/c)`, "[a [b] c](&#47;/x.example/c)", "[a [b] c](https&#58;//x.example/c)", "[x][n]\n\n[n]: /\\x.example/c",
		`{"a":"see https:\u002f\u002fx.example`, `[1, <a href="//x.example/a">click</a>]`,
		`[click "here"](//x.example/a)`, `[<a href="//x.example/a">click</a>]`, `["a"](//x.example/a)`,
		"_https://x.example/c_", "_www.x.example/c_", "https:<b></b>//x.example/c", `{"a":"see https:\/\/x.example\/a`, `{"a":"bad \x https:\/\/x.example\/a"}`, `{"a":"{\"b\":\"https:\\/\\/x.example\"}"}`,
	} {
		require.NotRegexp(t, address, sanitizePayload(s), s)
		require.NotRegexp(t, address, sanitizeText(s), s)
	}
}

func TestSignsInsideSignsAreQuick(t *testing.T) {
	start := time.Now()
	for _, s := range []string{strings.Repeat("<", 30_000) + strings.Repeat(">", 30_000), strings.Repeat("[", 4000) + "a" + strings.Repeat("](b)", 4000), strings.Repeat(`{"a":`, 4000), strings.Repeat("https:<b>", 4000)} {
		sanitizeText(s)
		sanitizePayload(s)
	}
	require.Less(t, time.Since(start), 5*time.Second)
}
