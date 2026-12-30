package discord

import (
	"errors"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// What one message may hold: the message, embed and component pages of Discord's documentation.
const (
	maxContent     = 2000
	maxTitle       = 256
	maxDescription = 4096
	maxFields      = 25
	maxFieldName   = 256
	maxFieldValue  = 1024
	maxEmbed       = 6000
	maxButtons     = 25
	buttonsPerRow  = 5
	maxButtonLabel = 80
	maxCustomID    = 100
	maxButtonURL   = 512
	// editInterval keeps clear of a limit that Discord does not publish and asks not to rely on. What it asks for in Retry-After is what counts.
	editInterval = 1200 * time.Millisecond
	// inlineValue is the longest value shown beside others.
	inlineValue = 40
)

// Limits implements chat.Platform.
func (c *Client) Limits() chat.Limits {
	return chat.Limits{
		Text:  maxContent,
		Size:  func(text, linkBase string) int { return length(markdown(text, linkBase)) },
		Title: maxTitle, Body: maxDescription, Fields: maxFields, FieldLabel: maxFieldName, FieldValue: maxFieldValue, Card: maxEmbed,
		Buttons: maxButtons, ButtonLabel: maxButtonLabel, ButtonBytes: maxCustomID, URL: maxButtonURL,
		EditInterval: editInterval,
		Check:        check,
	}
}

// length counts as strictly as Discord could: a character outside the basic plane counts as two.
func length(s string) int { return len(utf16.Encode([]rune(s))) }

// check measures a message as it is sent, since the characters that keep data from being read as markup count too.
func check(out chat.Outgoing) error {
	b := render(out)
	over := func(what string, s string, most int) error {
		if n := length(s); n > most {
			return &chat.TooLargeError{What: what, Size: n, Max: most}
		}
		return nil
	}
	total := 0
	for _, e := range b.Embeds {
		total += length(e.Title) + length(e.Description)
		if err := errors.Join(over("card title", e.Title, maxTitle), over("card body with its table", e.Description, maxDescription)); err != nil {
			return err
		}
		for _, f := range e.Fields {
			total += length(f.Name) + length(f.Value)
			if err := errors.Join(over("field label", f.Name, maxFieldName), over("field value", f.Value, maxFieldValue)); err != nil {
				return err
			}
		}
	}
	if total > maxEmbed {
		return &chat.TooLargeError{What: "card", Size: total, Max: maxEmbed}
	}
	for _, row := range b.Components {
		for _, btn := range row.Components {
			if btn.Label == "" {
				return errors.New("a button needs a label")
			}
			if err := errors.Join(over("button label", btn.Label, maxButtonLabel), over("link", btn.URL, maxButtonURL)); err != nil {
				return err
			}
		}
	}
	return nil
}

type embedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type embed struct {
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	Color       int          `json:"color,omitempty"`
	Fields      []embedField `json:"fields,omitempty"`
}

// Component types and button styles.
const (
	typeRow    = 1
	typeButton = 2

	stylePrimary   = 1
	styleSecondary = 2
	styleDanger    = 4
	styleLink      = 5
)

type component struct {
	Type       int         `json:"type"`
	Style      int         `json:"style,omitempty"`
	Label      string      `json:"label,omitempty"`
	URL        string      `json:"url,omitempty"`
	CustomID   string      `json:"custom_id,omitempty"`
	Components []component `json:"components,omitempty"`
}

// allowedMentions stays empty, so nothing in a message can notify a person, a role or everyone.
type allowedMentions struct {
	Parse       []string `json:"parse"`
	RepliedUser bool     `json:"replied_user"`
}

type messageReference struct {
	MessageID string `json:"message_id"`
	// FailIfNotExists stays false: an answer still arrives when the question was deleted.
	FailIfNotExists bool `json:"fail_if_not_exists"`
}

// flagEphemeral shows a message only to the person who acted.
const flagEphemeral = 64

// messageBody is a message as Discord takes it. Content, embeds and components are always there, so that an edit clears what the message no longer has.
type messageBody struct {
	Content         string            `json:"content"`
	Embeds          []embed           `json:"embeds"`
	Components      []component       `json:"components"`
	AllowedMentions allowedMentions   `json:"allowed_mentions"`
	Flags           int               `json:"flags,omitempty"`
	Nonce           string            `json:"nonce,omitempty"`
	EnforceNonce    bool              `json:"enforce_nonce,omitempty"`
	Reference       *messageReference `json:"message_reference,omitempty"`
}

var tones = map[chat.Tone]int{chat.ToneInfo: 0x3B6E8F, chat.ToneWarning: 0xB7791F, chat.ToneDanger: 0xB42318}

var styles = map[chat.Style]int{chat.StyleDefault: styleSecondary, chat.StylePrimary: stylePrimary, chat.StyleDanger: styleDanger}

func render(out chat.Outgoing) messageBody {
	b := messageBody{Content: markdown(out.Text, out.LinkBase), Embeds: []embed{}, Components: []component{}, AllowedMentions: allowedMentions{Parse: []string{}}}
	if c := out.Card; c != nil {
		e := embed{Title: plain(c.Title), Description: markdown(c.Body, out.LinkBase), Color: tones[c.Tone]}
		if t := c.Table; t != nil {
			parts := []string{fence("", t.Text())}
			if e.Description != "" {
				parts = append([]string{e.Description}, parts...)
			}
			if m := t.MoreRows(); m != "" {
				parts = append(parts, m)
			}
			e.Description = strings.Join(parts, "\n")
		}
		for _, f := range c.Fields {
			value := plain(f.Value)
			if value == "" {
				value = "` `"
			}
			if f.URL != "" {
				value = link(chat.PlainText(f.Value), f.URL)
			}
			name := plain(f.Label)
			if name == "" {
				name = "\u200b" // Discord takes no empty name, and shows this as one
			}
			e.Fields = append(e.Fields, embedField{Name: name, Value: value, Inline: length(f.Value) <= inlineValue})
		}
		if e.Title != "" || e.Description != "" || len(e.Fields) > 0 {
			b.Embeds = append(b.Embeds, e)
		}
	}
	for i, btn := range out.Links() {
		if i%buttonsPerRow == 0 {
			b.Components = append(b.Components, component{Type: typeRow})
		}
		row := &b.Components[len(b.Components)-1]
		v := component{Type: typeButton, Label: chat.PlainText(btn.Label)}
		if btn.URL != "" {
			v.Style, v.URL = styleLink, btn.URL
		} else {
			v.Style, v.CustomID = styles[btn.Style], chat.ButtonData(btn.ID)
			if v.Style == 0 {
				v.Style = styleSecondary
			}
		}
		row.Components = append(row.Components, v)
	}
	return b
}

// withAddresses sends a message, and once more with its link buttons written out as text when Discord does not accept their address. A Marmot on a private network can have an address that Discord does not count as one.
func withAddresses(out chat.Outgoing, send func(messageBody) error) error {
	err := send(render(out))
	var r *refusal
	if !errors.As(err, &r) || !r.badURL {
		return err
	}
	short := out
	short.Buttons = nil
	if out.Card != nil {
		card := *out.Card
		card.URL = ""
		short.Card = &card
	}
	var lines []string
	if strings.TrimSpace(out.Text) != "" {
		lines = append(lines, out.Text, "")
	}
	for _, b := range out.Links() {
		if b.URL == "" {
			short.Buttons = append(short.Buttons, b)
			continue
		}
		lines = append(lines, chat.Escape(b.Label)+": "+chat.CodeSpan(b.URL))
	}
	short.Text = strings.Join(lines, "\n")
	if length(markdown(short.Text, short.LinkBase)) > maxContent {
		return err
	}
	return send(render(short))
}

// markdown writes the package's markup as Discord's.
func markdown(text, linkBase string) string {
	if text == "" {
		return ""
	}
	blocks := chat.Parse(text, chat.ParseOptions{LinkBase: linkBase})
	lines := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case chat.Pre:
			lines = append(lines, fence(b.Lang, b.Text))
		case chat.Heading:
			lines = append(lines, "### "+inline(b.Spans))
		case chat.Quoted:
			lines = append(lines, "> "+inline(b.Spans))
		default:
			lines = append(lines, inline(b.Spans))
		}
	}
	return strings.Join(lines, "\n")
}

// plain writes one line that may come from data. What Discord would make live by itself is shown as code.
func plain(s string) string {
	s = chat.PlainText(s)
	if s == "" {
		return ""
	}
	return inline(plainSpans(s))
}

func plainSpans(s string) []chat.Span {
	return chat.Parse(chat.Escape(s), chat.ParseOptions{})[0].Spans
}

// fence writes a code block. Discord has no way to write its mark inside one, and reads an empty block as the start of a longer one.
func fence(lang, text string) string {
	text = strings.ReplaceAll(text, "```", "'''")
	if strings.TrimSpace(text) == "" {
		text = " "
	}
	return "```" + lang + "\n" + text + "\n```"
}

var marks = []struct {
	format chat.Format
	mark   string
}{{chat.Bold, "**"}, {chat.Strike, "~~"}, {chat.Italic, "*"}}

// inline writes one line. A format is closed and opened only where it changes, since marks that meet in the middle of a word are read as other marks.
func inline(spans []chat.Span) string {
	var b strings.Builder
	var open []int
	set := func(f chat.Format) {
		keep := 0
		for keep < len(open) && f&marks[open[keep]].format != 0 {
			keep++
		}
		for i := len(open) - 1; i >= keep; i-- {
			b.WriteString(marks[open[i]].mark)
		}
		open = open[:keep]
		var have chat.Format
		for _, i := range open {
			have |= marks[i].format
		}
		for i, m := range marks {
			if f&m.format != 0 && have&m.format == 0 {
				b.WriteString(m.mark)
				open = append(open, i)
			}
		}
	}
	for _, s := range spans {
		if s.Text == "" {
			continue
		}
		first := b.Len() == 0
		set(s.Format &^ chat.Code)
		switch {
		case s.Format&chat.Code != 0:
			if strings.HasSuffix(b.String(), "`") {
				b.WriteString("\u200b") // two code spans that touch are read as one
			}
			b.WriteString(code(s.Text))
		case s.URL != "":
			b.WriteString(link(s.Text, s.URL))
		default:
			b.WriteString(escape(s.Text, first))
		}
	}
	set(0)
	return b.String()
}

// link writes a link without the preview Discord would add under the message.
func link(label, to string) string {
	to = strings.NewReplacer("<", "%3C", ">", "%3E", " ", "%20", "\\", "%5C").Replace(to)
	if strings.TrimSpace(label) == "" || label == to {
		return "<" + to + ">"
	}
	for _, s := range plainSpans(label) {
		if s.Format&chat.Code != 0 {
			// Discord does not take a label that holds an address, and makes that address live instead.
			return plain(label) + " (<" + to + ">)"
		}
	}
	return "[" + escape(label, false) + "](<" + to + ">)"
}

// code writes inline code. Backticks inside it need a longer mark around it.
func code(s string) string {
	if strings.TrimSpace(s) == "" {
		return "` `"
	}
	switch {
	case !strings.Contains(s, "`"):
		return "`" + s + "`"
	case strings.Contains(s, "``"):
		return "`" + strings.ReplaceAll(s, "`", "'") + "`"
	}
	return "`` " + s + " ``"
}

// escape keeps every character of s as it is. first is set at the start of a line, where a few more characters mean something.
func escape(s string, first bool) string {
	var b strings.Builder
	for _, r := range s {
		special := strings.ContainsRune("\\*_~`|<[]", r)
		if first && r != ' ' {
			special = special || strings.ContainsRune("#>-+", r)
			first = false
		}
		if special {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
