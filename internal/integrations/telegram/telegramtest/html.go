package telegramtest

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

// Entity is something special in a text. Offset and Length count UTF-16 units.
type Entity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url,omitempty"`
	// Text is what the entity covers.
	Text string `json:"-"`
}

var (
	tag      = regexp.MustCompile(`^<(/?)([a-z-]+)((?: [a-z]+(?:="[^"<>]*")?)*)>`)
	named    = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&amp;", "&")
	allowed  = regexp.MustCompile(`&(?:lt|gt|quot|amp|#[0-9]+);`)
	entities = map[string]string{"b": "bold", "i": "italic", "s": "strikethrough", "u": "underline", "a": "text_link", "code": "code", "pre": "pre", "blockquote": "blockquote"}
)

func width(s string) int { return len(utf16.Encode([]rune(s))) }

func linkTaken(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && strings.Contains(u.Hostname(), ".")
}

// ReadHTML reads the HTML of a message as Telegram does, and fails on anything it would refuse.
func ReadHTML(in string) (string, []Entity, error) {
	type opened struct {
		name  string
		at    int
		start int
		url   string
	}
	var out strings.Builder
	var stack []opened
	var found []Entity
	for in != "" {
		i := strings.IndexByte(in, '<')
		if i != 0 {
			plain := in
			if i > 0 {
				plain = in[:i]
			}
			in = in[len(plain):]
			if strings.Contains(plain, ">") || strings.Contains(allowed.ReplaceAllString(plain, ""), "&") {
				return "", nil, fmt.Errorf("a character that is not escaped in %q", plain)
			}
			out.WriteString(named.Replace(plain))
			continue
		}
		m := tag.FindStringSubmatch(in)
		if m == nil || entities[m[2]] == "" {
			return "", nil, fmt.Errorf("unsupported start tag at %.20q", in)
		}
		in = in[len(m[0]):]
		if m[1] == "/" {
			if len(stack) == 0 || stack[len(stack)-1].name != m[2] {
				return "", nil, fmt.Errorf("unmatched end tag %q", m[2])
			}
			o := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			e := Entity{Type: entities[o.name], Offset: o.start, URL: o.url, Text: out.String()[o.at:]}
			e.Length = width(e.Text)
			if e.Length > 0 && (e.Type != "text_link" || linkTaken(e.URL)) {
				found = append(found, e)
			}
			continue
		}
		for _, o := range stack {
			if o.name == "code" || o.name == "pre" && m[2] != "code" || (m[2] == "code" || m[2] == "pre") && o.name != "pre" && o.name != "blockquote" {
				return "", nil, fmt.Errorf("%s inside %s", m[2], o.name)
			}
		}
		o := opened{name: m[2], at: out.Len(), start: width(out.String())}
		if m[2] == "a" {
			href, ok := strings.CutPrefix(strings.TrimSpace(m[3]), `href="`)
			if !ok {
				return "", nil, errors.New("a link without an address")
			}
			o.url = named.Replace(strings.TrimSuffix(href, `"`))
		}
		stack = append(stack, o)
	}
	if len(stack) > 0 {
		return "", nil, fmt.Errorf("can't find end tag corresponding to start tag %q", stack[len(stack)-1].name)
	}
	return out.String(), found, nil
}

// auto is what apps make live by themselves, written from the documentation's list of entities and apart from the bot's own pattern.
var auto = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"url", regexp.MustCompile(`(?i)\b(?:https?|tg|ftp)://[\w.-]*\w[^\s"<>]*|\b(?:[a-z0-9-]+\.)+(?:com|org|net|io|sh|example|dev|py|js)\b(?:/\S*)?`)},
	{"email", regexp.MustCompile(`[A-Za-z0-9._+-]+@[A-Za-z0-9-]+\.[A-Za-z0-9.-]+`)},
	{"mention", regexp.MustCompile(`(?:^|\W)(@[A-Za-z0-9_]{3,32})`)},
	{"bot_command", regexp.MustCompile(`(?:^|[^\w/])(/[A-Za-z0-9_]{1,64}(?:@\w+)?)`)},
	{"hashtag", regexp.MustCompile(`(?:^|\W)(#\w*[A-Za-z_]\w*)`)},
	{"cashtag", regexp.MustCompile(`(?:^|\W)(\$[A-Z]{1,8})\b`)},
	{"phone_number", regexp.MustCompile(`\+\d[\d-]{7,}\d`)},
}

// Detect finds what a chat app would make live in text, leaving out what is code or a link already.
func Detect(text string, taken []Entity) []Entity {
	var out []Entity
	for _, a := range auto {
		for _, m := range a.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[0], m[1]
			if len(m) > 2 && m[2] >= 0 {
				start, end = m[2], m[3]
			}
			e := Entity{Type: a.kind, Offset: width(text[:start]), Length: width(text[start:end]), Text: text[start:end]}
			if a.kind == "mention" && slices.ContainsFunc(out, func(o Entity) bool { return overlaps(o, e) }) {
				continue
			}
			if !slices.ContainsFunc(taken, func(o Entity) bool {
				return (o.Type == "code" || o.Type == "pre" || o.Type == "text_link") && overlaps(o, e)
			}) {
				out = append(out, e)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Entity) int { return a.Offset - b.Offset })
	return out
}

func overlaps(a, b Entity) bool { return a.Offset < b.Offset+b.Length && b.Offset < a.Offset+a.Length }

// Live returns the entities that lead somewhere: links, mentions, commands and the like.
func (m Message) Live() []Entity {
	var out []Entity
	for _, e := range m.Entities {
		switch e.Type {
		case "bold", "italic", "strikethrough", "underline", "code", "pre", "blockquote":
		default:
			out = append(out, e)
		}
	}
	return out
}
