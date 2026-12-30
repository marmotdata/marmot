package pluginserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A plugin can repeat the credentials it was given, as when a client library puts its connection string in an error. What it says is therefore redacted here, in the only process that knows its settings, before it is signed, sent, logged or audited. What this process says itself is left alone, since Marmot goes by those words. So are the rows of a query: they are the data someone asked for.
//
// Whoever asks must not be able to find a credential out by typing guesses and seeing which is taken out. So what they typed is never taken out for being a credential, and nor is a word from the plugin's own name or manifest, except where a credential belongs: the password of a URL, or beside a key that names one. There it is taken out whether it is the credential or not.
//
// Two differences are left, and each takes the right guess.
//
// When the plugin itself says the credential, or a word that is the same, with nothing to show what it is, someone who typed that sees it where anyone else sees [redacted]: it cannot be told from an echo. In a target or an undo the same goes for a credential in its place: the plan is refused or the undo dropped for anyone else, and not for them. One long text can hold many guesses, and the credential is shown as it is written, whatever case it was typed in.
//
// And a guess is only known for one in the request it is typed in, as it is typed. One that was stored before and is read back, or that the plugin makes into something else, such as blue horse 7 into blue-horse-7, is taken out when it is right and left when it is wrong. Nothing here can tell it from the plugin's own words, and leaving those alone would show the credential to everyone.

// Known limits: a credential in base64 is not found.
// One that is encoded as JSON twice is not found when that changes how it is written.
// One in a URL with its percent codes in lower case is not found when it has any.
// One in an MRN that is itself escaped, as in a query string, is not found when the MRN changes how it is written.
// Someone who types a guess that the plugin puts in the password of a URL may see from what is taken out whether it was right.

// credential is one credential in a source's settings.
type credential struct {
	// forms are how it is written: as it is, and as a URL and JSON write it.
	forms   []string
	pattern *regexp.Regexp
	// ordinary is set for an everyday word, which says nothing about being a password where it stands.
	ordinary bool
	// ordinaryInMRN is set for one that is an everyday word but for what an MRN loses at its edges, as Kafka@ is.
	ordinaryInMRN bool
}

func credentialsOf(src LocalSource) (out []credential, ordinaryKeys []string) {
	values, ordinaryKeys := plugin.CredentialsForPlugin(src.PluginID, src.Config)
	seen := map[string]bool{}
	for _, v := range values {
		// One read from a file often ends in a newline that nobody says with it.
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, newCredential(v))
	}
	return out, ordinaryKeys
}

func newCredential(v string) credential {
	c := credential{forms: formsOf(v), ordinary: plugin.IsOrdinaryWord(v), ordinaryInMRN: plugin.IsOrdinaryWord(strings.Trim(v, `/@"`))}
	patterns := make([]string, 0, len(c.forms))
	for _, f := range c.forms {
		if c.ordinary || len(f) < minWithinWords {
			patterns = append(patterns, plugin.WholeWordPattern(f).String())
		} else {
			patterns = append(patterns, regexp.QuoteMeta(f))
		}
	}
	c.pattern = regexp.MustCompile(strings.Join(patterns, "|"))
	return c
}

// minWithinWords is the length below which a credential is only looked for as a word of its own, as an everyday word always is: taking one out of other words, such as postgres out of postgresql, spells it out.
const minWithinWords = 8

// formsOf lists the ways v is written, longest first.
func formsOf(v string) []string {
	forms := []string{v, url.QueryEscape(v), url.PathEscape(v), strings.TrimPrefix(url.UserPassword("", v).String(), ":"), jsonForm(v, true), jsonForm(v, false)}
	slices.SortFunc(forms, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(forms)
}

// jsonForm is v as it stands between the quotes of a JSON string.
func jsonForm(v string, escapeHTML bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(v); err != nil {
		return v
	}
	return strings.TrimSuffix(strings.TrimPrefix(b.String(), `"`), "\"\n")
}

// Redactor returns a function that takes the credentials in the sources' settings out of a text their plugins may have written.
func Redactor(sources ...LocalSource) func(string) string {
	r := &redaction{}
	for _, src := range sources {
		found, _ := credentialsOf(src)
		r.credentials = append(r.credentials, found...)
	}
	r.known, r.guessed = make([]bool, len(r.credentials)), make([]bool, len(r.credentials))
	return r.clean
}

// withRedactors returns sources with what each one's credentials are worked out once.
func withRedactors(sources []LocalSource) []LocalSource {
	out := make([]LocalSource, len(sources))
	for i, src := range sources {
		found, ordinary := credentialsOf(src)
		src.credentials = &found
		if len(ordinary) > 0 {
			log.Debug().Str("source", src.Name).Strs("settings", ordinary).Msg("Settings that may hold a credential and do not look like one are not taken out of what the plugin says")
		}
		out[i] = src
	}
	return out
}

// redaction takes a source's credentials out of the answer to one request.
type redaction struct {
	credentials []credential
	// known is set, by index, for the credentials that are words of the request or the manifest.
	known []bool
	// guessed is set, by index, for the ones of those that someone typed, whole or in parts.
	guessed []bool
	// typed are the texts of the request, longest first, and scalars those of them that are a parameter of their own.
	typed   []typedText
	scalars []string
	// said are the words of the manifest, and of what the answer shows anyway.
	said map[string]bool
}

type typedText struct {
	exact, folded string
	forms         []string
}

// redaction is for the answer to a request that holds typed, from a plugin whose manifest is specs.
func (src LocalSource) redaction(typed any, specs []pluginsdk.ToolSpec) *redaction {
	r := &redaction{said: map[string]bool{}}
	if src.credentials != nil {
		r.credentials = *src.credentials
	} else {
		r.credentials, _ = credentialsOf(src)
	}
	add := func(s string) {
		if s != "" {
			r.typed = append(r.typed, typedText{exact: s, folded: strings.ToLower(s), forms: formsOf(s)})
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for k, e := range v {
				add(k)
				walk(e)
			}
		default:
			add(scalarText(v))
		}
	}
	if params, ok := typed.(map[string]any); ok {
		// The names of parameters are the manifest's.
		for _, v := range params {
			walk(v)
			if s := strings.ToLower(scalarText(v)); len(s) >= 3 {
				r.scalars = append(r.scalars, s)
			}
		}
	} else {
		walk(typed)
	}
	slices.SortFunc(r.typed, func(a, b typedText) int { return len(b.exact) - len(a.exact) })
	slices.SortFunc(r.scalars, func(a, b string) int { return len(b) - len(a) })
	r.say(src.PluginID)
	for _, s := range specs {
		r.say(s.Name, s.Title, s.Description, s.Inverse)
		for _, t := range s.Targets {
			r.say(string(t))
		}
		for _, p := range s.Params {
			r.say(p.Name, p.Description)
			r.say(p.Enum...)
		}
	}
	r.learn()
	return r
}

func scalarText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return v.String()
	}
	return ""
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func (r *redaction) say(texts ...string) {
	for _, t := range texts {
		for _, w := range words(t) {
			r.said[w] = true
		}
	}
}

const (
	githubToken = "ghs_"
	// githubTokenStart is how much of a token finds it. A shorter piece says next to nothing of it.
	githubTokenStart = 14
)

// GitHubTokenPattern finds a GitHub installation token, whole or cut off. Every form it is written in, in a URL or JSON too, is the same.
func GitHubTokenPattern(token string) *regexp.Regexp {
	return regexp.MustCompile(regexp.QuoteMeta(token[:min(len(token), githubTokenStart)]) + `(?:\.?[\w-]+)*`)
}

// also takes out the tokens one call was given too. The source's credentials are shared by all of its calls, so they are copied before anything is added.
func (r *redaction) also(tokens ...string) {
	if len(tokens) == 0 {
		return
	}
	r.credentials = slices.Clip(r.credentials)
	for _, t := range tokens {
		c := newCredential(t)
		if strings.HasPrefix(t, githubToken) && len(t) > githubTokenStart {
			// Found by its start as well, for one the plugin cut off
			c.pattern = GitHubTokenPattern(t)
		}
		r.credentials = append(r.credentials, c)
	}
	r.learn()
}

// show makes the words of what the answer shows as it is known, so that taking one out elsewhere does not point to it.
func (r *redaction) show(texts ...string) {
	r.say(texts...)
	r.learn()
}

// learn works out which credentials are known. Every one is looked at each time, so how long it takes says nothing about them.
func (r *redaction) learn() {
	r.known, r.guessed = make([]bool, len(r.credentials)), make([]bool, len(r.credentials))
	for i, c := range r.credentials {
		r.known[i], r.guessed[i] = r.knows(c)
	}
}

// knows reports whether c is within something typed, or put together from whole parameters and words the plugin says anyway, as payments/api is for someone who typed both. guessed leaves out one that nothing typed is part of.
func (r *redaction) knows(c credential) (known, guessed bool) {
	typed := false
	for _, t := range r.typed {
		for _, f := range c.forms {
			if strings.Contains(t.folded, strings.ToLower(f)) {
				typed = true
			}
		}
	}
	whole := strings.ToLower(c.forms[len(c.forms)-1])
	rest := whole
	for _, s := range r.scalars {
		rest = plugin.WholeWordPattern(s).ReplaceAllLiteralString(rest, " ")
	}
	said := func(s string) bool { return !slices.ContainsFunc(words(s), func(w string) bool { return !r.said[w] }) }
	made := len(words(whole)) > 0 && said(rest)
	return typed || made, typed || made && rest != whole
}

// span is a part of a text to take out.
type span struct{ from, to int }

const credentialKey = `(?:password|passwd|pwd|passphrase|secret|token|credentials?|(?:access|account|api|encryption|private|secret|shared|signing)[_. -]?key)`

var (
	// besideKey ends where the value beside a key that names a credential starts. A password is also named in passing.
	besideKey  = regexp.MustCompile(`(?i)` + credentialKey + `(?:\\*["'])?\s*[:=]\s*(?:\\*["'])?|\b(?:password|passwd|pwd|passphrase)\s+(?:is\s+|was\s+)?(?:\\*["'])?`)
	inURL      = regexp.MustCompile(`://[^\s/:@"']*:`)
	keyItself  = regexp.MustCompile(`(?i)` + credentialKey + `$`)
	mrnStart   = regexp.MustCompile(`(?i)mrn://`)
	endOfValue = " \t\r\n,;&\"'`\\}])>"
)

// clean takes the credentials out of a text.
func (r *redaction) clean(s string) string {
	out, _ := r.redact(s, false)
	return out
}

// redact takes the credentials out of a text and reports whether there were any. sure is for where finding one stops something: only a credential that nobody typed counts then, never a typed word for standing where one goes, and an everyday word counts only there.
func (r *redaction) redact(s string, sure bool) (string, bool) {
	if s == "" || len(r.credentials) == 0 {
		return s, false
	}
	var spans []span
	for i, c := range r.credentials {
		if r.known[i] || sure && c.ordinary {
			continue
		}
		for _, m := range c.pattern.FindAllStringIndex(s, -1) {
			spans = append(spans, span{m[0], m[1]})
		}
	}
	for _, m := range inURL.FindAllStringIndex(s, -1) {
		end := len(s)
		if i := strings.IndexAny(s[m[1]:], " \t\r\n"); i >= 0 {
			end = m[1] + i
		}
		n := r.startsWithOne(s[m[1]:], sure)
		if n > 0 && !strings.HasPrefix(s[m[1]+n:], "@") {
			n = 0
		}
		for at := strings.LastIndexByte(s[m[1]:end], '@'); at > n; at = strings.LastIndexByte(s[m[1]:m[1]+at], '@') {
			if r.belongs(s[m[1]:m[1]+at], sure) {
				n = at
				break
			}
		}
		if n > 0 {
			spans = append(spans, span{m[1], m[1] + n})
		}
	}
	for _, m := range besideKey.FindAllStringIndex(s, -1) {
		n := r.startsWithOne(s[m[1]:], sure)
		end := strings.IndexAny(s[m[1]:], endOfValue)
		if end < 0 {
			end = len(s) - m[1]
		}
		if end > n && r.belongs(s[m[1]:m[1]+end], sure) {
			n = end
		}
		if n > 0 {
			spans = append(spans, span{m[1], m[1] + n})
		}
	}
	out := takeOut(s, spans)
	mrns := r.mrnsHolding(out)
	return takeOut(out, mrns), len(spans) > 0 || len(mrns) > 0
}

// mrnsHolding finds the MRNs in a text that hold a credential as an MRN writes it. The credentials that stand there as they are must be out of it already, or one after an MRN would count as part of it.
func (r *redaction) mrnsHolding(s string) (spans []span) {
	starts := mrnStart.FindAllStringIndex(s, -1)
	for i, m := range starts {
		end := len(s)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		text := s[m[0]:end]
		if n := strings.IndexFunc(text, unicode.IsSpace); n >= 0 {
			text = text[:n]
		}
		// What ends an MRN in a text may also be in its name, so it is taken to end at the first such place by which it holds a credential whole.
		for at, tries := 0, 0; at <= len(text); tries++ {
			n := strings.IndexAny(text[at:], endOfValue)
			if n < 0 || tries == maxMRNEnds {
				n = len(text) - at
			}
			if held, _ := r.heldByMRN(text[:at+n]); held {
				spans = append(spans, span{m[0], m[0] + at + n})
				break
			}
			at += n + 1
		}
	}
	return spans
}

// maxMRNEnds bounds how many places an MRN in a text is tried to end at before all of the rest is.
const maxMRNEnds = 32

func takeOut(s string, spans []span) string {
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b span) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		from, to := spans[i].from, spans[i].to
		for i++; i < len(spans) && spans[i].from < to; i++ {
			to = max(to, spans[i].to)
		}
		b.WriteString(s[at:from])
		b.WriteString(plugin.RedactedText)
		at = to
	}
	b.WriteString(s[at:])
	return b.String()
}

// startsWithOne returns how much of s, which stands where a credential does, is a credential or was typed, up to the end of a word. The two are treated alike, so that which it is cannot be seen: with sure neither counts, only a credential that nobody typed.
func (r *redaction) startsWithOne(s string, sure bool) int {
	n := 0
	for i, c := range r.credentials {
		if sure && r.guessed[i] {
			continue
		}
		for _, f := range c.forms {
			if len(f) > n && strings.HasPrefix(s, f) && endsWord(s, len(f)) {
				n = len(f)
			}
		}
	}
	if sure {
		return n
	}
	for _, t := range r.typed {
		for _, f := range t.forms {
			// A longer start of s is only within f when every shorter one is.
			k := sort.Search(min(len(s), len(f)), func(i int) bool { return !strings.Contains(f, s[:i+1]) })
			for ; k > n && !endsWord(s, k); k-- {
			}
			n = max(n, k)
		}
	}
	return n
}

func endsWord(s string, n int) bool {
	last, _ := utf8.DecodeLastRuneInString(s[:n])
	next, _ := utf8.DecodeRuneInString(s[n:])
	inWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	return n == len(s) || !inWord(last) || !inWord(next)
}

// belongs reports whether v, which stands where a credential does, holds a credential or something typed, or with sure a credential that nobody typed.
func (r *redaction) belongs(v string, sure bool) bool {
	if v == "" {
		return false
	}
	found := false
	for i, c := range r.credentials {
		found = c.pattern.MatchString(v) && !(sure && r.guessed[i]) || found
	}
	if sure {
		return found
	}
	folded := strings.ToLower(v)
	for _, t := range r.typed {
		found = strings.Contains(t.folded, folded) || len(t.folded) >= 3 && strings.Contains(folded, t.folded) || found
	}
	return found
}

// err is a plugin's error with its message redacted, keeping its code. An error with nothing to take out is returned as it is.
func (r *redaction) err(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		st = status.FromContextError(err)
	}
	// A ManagedError's details are redacted. Any others are never read, and cannot be redacted without knowing what they are.
	details := r.managed(managedDetails(st))
	msg := r.clean(st.Message())
	if msg == st.Message() && len(st.Details()) == 0 {
		return err
	}
	return failure(st.Code(), msg, details)
}

// json redacts every string in raw, names included. What is not JSON is left for its encoder to refuse.
func (r *redaction) json(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if !json.Valid(raw) || dec.Decode(&v) != nil {
		return raw
	}
	// It is always written again: a name given twice hides what stands beside the first.
	out, err := json.Marshal(r.value(v, ""))
	if err != nil {
		return nil
	}
	return out
}

// value redacts v, which stands beside key.
func (r *redaction) value(v any, key string) any {
	switch t := v.(type) {
	case string:
		if keyItself.MatchString(key) && r.belongs(t, false) {
			return plugin.RedactedText
		}
		return r.clean(t)
	case json.Number:
		if r.holds(t.String()) || keyItself.MatchString(key) && r.belongs(t.String(), false) {
			return plugin.RedactedText
		}
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = r.value(t[i], key)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		var renamed []string
		for _, k := range slices.Sorted(maps.Keys(t)) {
			if _, found := r.redact(k, false); found {
				renamed = append(renamed, k)
				continue
			}
			out[k] = r.value(t[k], k)
		}
		// Each keeps a name of its own, or a change to one would hide another.
		for _, k := range renamed {
			name := r.clean(k)
			free := name
			for n := 2; ; n++ {
				if _, taken := out[free]; !taken {
					break
				}
				free = name + " " + strconv.Itoa(n)
			}
			out[free] = r.value(t[k], k)
		}
		return out
	}
	return v
}

var rawMessage = reflect.TypeFor[json.RawMessage]()

// fields redacts in place what a plugin put in the struct v, apart from the fields named in done. It goes by what each field is, so one that a later SDK adds is redacted before anything here knows of it, and one it cannot look through is left out.
func (r *redaction) fields(v reflect.Value, done ...string) {
	isMRN := func(f reflect.StructField) bool {
		return f.Type.Kind() == reflect.String && strings.HasSuffix(f.Name, "MRN")
	}
	// The MRNs come first, since an everyday word they show is not taken out of the rest.
	for f, field := range v.Fields() {
		if isMRN(f) {
			field.SetString(r.mrn(field.String()))
		}
	}
	for f, field := range v.Fields() {
		if f.IsExported() && !isMRN(f) && !slices.Contains(done, f.Name) {
			r.field(field)
		}
	}
}

func (r *redaction) field(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(r.clean(v.String()))
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
	case reflect.Struct:
		r.fields(v)
	case reflect.Pointer:
		if !v.IsNil() {
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(v.Elem())
			r.field(out.Elem())
			v.Set(out)
		}
	case reflect.Slice:
		switch {
		case v.Type() == rawMessage:
			v.SetBytes(r.json(v.Bytes()))
		case v.Type().Elem().Kind() == reflect.Uint8:
			v.SetZero()
		case !v.IsNil():
			// An empty list is not the same as none.
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(out, v)
			for i := range out.Len() {
				r.field(out.Index(i))
			}
			v.Set(out)
		}
	default:
		v.SetZero()
	}
}

// mrn returns the MRN s, or nothing when it holds a credential: with a part taken out it would name something else. A credential is looked for, there and in what was typed, as an MRN would write it.
func (r *redaction) mrn(s string) string {
	held, guessed := r.heldByMRN(s)
	if held || !guessed && r.holds(s) {
		return ""
	}
	in, write := writtenIn(s)
	for i, c := range r.credentials {
		if c.ordinary && c.writtenIn(in, write) {
			// It is shown here, so taking it out elsewhere would point to it.
			r.known[i] = true
		}
	}
	return s
}

// heldByMRN reports whether the MRN s holds a credential, and whether it holds one that is known, which it may. An everyday word is neither.
func (r *redaction) heldByMRN(s string) (held, known bool) {
	in, write := writtenIn(s)
	for i, c := range r.credentials {
		if c.ordinary || !c.writtenIn(in, write) {
			continue
		}
		if r.known[i] || slices.ContainsFunc(r.typed, func(t typedText) bool { return c.writtenIn(write(t.exact), write) }) {
			known = true
		} else {
			held = true
		}
	}
	return held, known
}

// writtenIn returns the MRN s to look in, and how a text is written in one of its kind.
func writtenIn(s string) (string, func(string) string) {
	write := inMRN
	if m, err := mrn.ParseMRN(s); err == nil && (m.Kind == mrn.KindTeam || m.Kind == mrn.KindDataProduct) {
		write = func(s string) string { return inMRN(mrn.Slug(s)) }
	}
	return write(s), write
}

// writtenIn reports whether c is in the MRN or typed text in. One that is only an everyday word there cannot be told from the word.
func (c credential) writtenIn(in string, write func(string) string) bool {
	if c.ordinaryInMRN && !c.ordinary {
		return false
	}
	return slices.ContainsFunc(c.forms, func(f string) bool { return holdsWritten(in, write(f)) })
}

// inMRN is s in the case of an MRN, with one mark for all that separates its parts or takes the place of what would.
func inMRN(s string) string {
	s = norm.NFC.String(strings.ToLower(norm.NFC.String(s)))
	return strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r == '"':
			return -1
		case r == '/' || r == '@' || r == '.' || unicode.IsSpace(r):
			return '-'
		}
		return r
	}, s), "-")
}

// holdsWritten reports whether w is in s, a short one only as a word of its own.
func holdsWritten(s, w string) bool {
	return w != "" && strings.Contains(s, w) && (len(w) >= minWithinWords || plugin.WholeWordPattern(w).MatchString(s))
}

// holds reports whether any of texts has something in it that must not be shown.
func (r *redaction) holds(texts ...string) bool {
	return slices.ContainsFunc(texts, func(s string) bool { _, found := r.redact(s, true); return found })
}

// errPlanHoldsSecret refuses a plan that cannot be shown as it would run.
var errPlanHoldsSecret = status.Error(codes.FailedPrecondition, "its target or the state it was planned against holds a credential from the pipeline's settings, so it cannot be shown to whoever approves it")

// UndoDroppedWarning is the first warning of a result whose undo was dropped here.
const UndoDroppedWarning = "The undo the plugin returned holds a credential from the pipeline's settings, so it was dropped and this change cannot be undone here."

// plan redacts a plan. What an approval covers must be what runs, so a plan whose target or precondition would change is refused.
func (r *redaction) plan(p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
	if r.holds(p.Target, string(p.TargetKind), p.Precondition) {
		return nil, errPlanHoldsSecret
	}
	r.show(p.Target, string(p.TargetKind), p.Precondition)
	out := *p
	r.fields(reflect.ValueOf(&out).Elem(), "Target", "TargetKind", "Precondition")
	return &out, nil
}

// result redacts what a tool that has run answered. An undo that would change is dropped, since it would put back something else.
func (r *redaction) result(in *pluginsdk.ToolResult) *pluginsdk.ToolResult {
	out := *in
	out.Undo = nil
	dropped := false
	if in.Undo != nil {
		params := jsonParams(in.Undo.Params)
		if dropped = r.undoHolds(params) || r.holds(in.Undo.Tool); !dropped {
			// The rest of an undo is for whoever asks for it to fill in.
			out.Undo = &pluginsdk.ToolRequest{Tool: in.Undo.Tool, Params: in.Undo.Params}
			r.show(plugin.StringLeaves(params)...)
		}
	}
	out.Target, _ = r.redact(in.Target, true)
	kind, _ := r.redact(string(in.TargetKind), true)
	out.TargetKind = pluginsdk.TargetKind(kind)
	r.show(out.Target, kind)
	r.fields(reflect.ValueOf(&out).Elem(), "Target", "TargetKind", "Undo")
	if dropped {
		out.Warnings = append([]string{UndoDroppedWarning}, out.Warnings...)
	}
	return &out
}

// undoHolds looks through the parameters of an undo. One that is what was typed, whole, goes back as it came.
func (r *redaction) undoHolds(v any) bool {
	switch v := v.(type) {
	case string:
		return !slices.ContainsFunc(r.typed, func(t typedText) bool { return t.exact == v }) && r.holds(v)
	case []any:
		return slices.ContainsFunc(v, r.undoHolds)
	case map[string]any:
		for k, e := range v {
			if r.holds(k) || r.undoHolds(e) {
				return true
			}
		}
	}
	return false
}

// jsonParams is params with the types JSON has, so that a list of strings is looked through like any other.
func jsonParams(params map[string]any) any {
	data, err := json.Marshal(params)
	if err != nil {
		return params
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return params
	}
	return v
}

// event redacts a trigger event. Its target and fingerprint say which thing it is about, so an event that holds a credential there is refused.
func (r *redaction) event(ev pluginsdk.TriggerEvent) (pluginsdk.TriggerEvent, error) {
	about := []string{string(ev.Target.Kind), ev.Target.Namespace, ev.Target.Name, ev.Fingerprint}
	if r.holds(about...) {
		return ev, errors.New("its target or fingerprint holds a credential from the pipeline's settings")
	}
	r.show(about...)
	ev.Detail = r.clean(ev.Detail)
	ev.Facts = maps.Clone(ev.Facts)
	for k, v := range ev.Facts {
		if s, ok := v.(string); ok {
			ev.Facts[k] = r.clean(s)
		}
	}
	return ev, nil
}

// clean redacts a text of the source's plugin that answers no request.
func (src LocalSource) clean(s string) string { return src.redaction(nil, nil).clean(s) }

func (src LocalSource) redactError(err error) error {
	if err == nil {
		return nil
	}
	return src.redaction(nil, nil).err(err)
}

func (src LocalSource) redactJSON(raw json.RawMessage) json.RawMessage {
	return src.redaction(nil, nil).json(raw)
}

func (src LocalSource) redactEvent(ev pluginsdk.TriggerEvent) (pluginsdk.TriggerEvent, error) {
	return src.redaction(nil, nil).event(ev)
}
