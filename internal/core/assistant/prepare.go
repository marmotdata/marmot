package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

const toolPrepare = "prepare_connection"

// Sources is what is known of the plugins that connect a source: the name of each and what it is recognised by.
type Sources struct {
	// Names are the plugins' names by their ids.
	Names        map[string]string
	Declarations map[string]*recognise.Declaration
}

// WithSources lets the assistant prepare a connection for someone who may add one.
func (s *Service) WithSources(sources Sources) *Service {
	s.sources = &sources
	return s
}

// mayConnect reports whether a person may add a source.
func mayConnect(c Caller) bool {
	return c.Principal != nil && c.Principal.HasPermission("ingestion", "manage")
}

func prepareTool() llm.ToolDef {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return llm.ToolDef{
		Name: toolPrepare,
		Description: "Offer the person a button that opens the page to connect a source with its address filled in. Use it, not navigate, whenever they ask to connect or add a source. It connects nothing: they enter the password there. " +
			"Give only what the person wrote themselves, and leave out what they did not say. There is no field for a password, so never ask for one.",
		Schema: map[string]any{
			"source":   text("What it is, in the person's word, such as postgres, kafka or github, or everything when they want all that Marmot found."),
			"host":     text("Its host name or web address, as the person wrote it."),
			"port":     map[string]any{"type": "integer", "description": "Its port, when they gave one."},
			"database": text("The database, when they gave one."),
			"user":     text("The user to sign in as, when they gave one."),
			"account":  text("For a service with accounts, such as Snowflake, the account; for GitHub or GitLab, the organisation."),
			"name":     text("What to call it, when they said."),
			"like":     text("An existing pipeline whose user, role and warehouse it shares, when they named one."),
		},
		Required: []string{"source"},
	}
}

type prepareInput struct {
	Source   string `json:"source"`
	Host     string `json:"host"`
	Port     any    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Account  string `json:"account"`
	Name     string `json:"name"`
	Like     string `json:"like"`
}

// found is a source that Marmot saw in what is connected and nobody has connected.
type found struct {
	PluginID string         `json:"plugin_id"`
	Name     string         `json:"name"`
	Address  string         `json:"address"`
	Config   map[string]any `json:"config"`
	Seen     struct {
		Name string `json:"name"`
		Host string `json:"host"`
	} `json:"seen"`
}

// prepared is a page to offer and what its button says.
type prepared struct{ path, label string }

// maxPrepared is the most buttons one answer gets.
const maxPrepared = 3

// prepare works out the pages to offer for a call. Without any, say is what the model hears instead. words is what the person wrote in the conversation.
func (s *Service) prepare(ctx context.Context, tr *transport, in prepareInput, words string) (pages []prepared, say string) {
	words = withoutPasswords(words)
	seen := foundSources(ctx, tr)
	if in.Host == "" && in.Account == "" && everything.MatchString(strings.TrimSpace(in.Source)) {
		if pages = s.pagesOf(seen); len(pages) == 0 {
			return nil, "Marmot has found nothing to connect yet. Ask the person one question: what do they run? They can name it or paste its address."
		}
		return pages, ""
	}
	at, ok := splitAddress(in.Host, in.Port)
	account := accountIn(in.Account)
	if !ok || account != "" && !plainName.MatchString(account) {
		return nil, "Nothing was offered: give the host or account alone, as the person wrote it."
	}
	plugin := s.sources.plugin(truncate(in.Source, 60), at.scheme, at.port)
	if plugin == "" {
		return nil, "No plugin of Marmot's is known by that name. Say so, or if the word may mean something else, ask which product it is."
	}
	theirs := func(v string) bool { return v == "" || wrote(words, v) }
	// What Marmot saw for itself is offered with where it saw it: by its name, or where the person did not write the address
	var known []found
	for _, f := range seen {
		if f.PluginID == plugin && at.host != "" && f.fits(at, theirs(at.host)) {
			known = append(known, f)
		}
	}
	if len(known) > 0 {
		return s.pagesOf(known), ""
	}
	if !theirs(at.host) || !theirs(account) {
		return nil, "Nothing was offered: the person did not write that address themselves, and Marmot did not find it. Ask them for the address in one question."
	}

	set := url.Values{"plugin": {plugin}, "schedule": {"daily"}}
	label := "Add " + s.sources.name(plugin)
	if at.host != "" {
		site, port := writtenAddress(words, at.host)
		if port == 0 && wrote(words, strconv.Itoa(at.port)) {
			port = at.port
		}
		for setting, v := range s.sources.settingsFor(plugin, at.host, port, site, at.scheme == "https") {
			set.Set("set."+setting, v)
		}
		label += " at " + at.host
		if port != 0 {
			label += ":" + strconv.Itoa(port)
		}
	} else if account != "" {
		label += " at " + account
	}
	for setting, v := range map[string]string{"database": in.Database, "user": in.User, "account": account} {
		if v = strings.TrimSpace(v); plainName.MatchString(v) && theirs(v) {
			set.Set("set."+setting, v)
		}
	}
	if in.Like != "" && theirs(in.Like) {
		for setting, v := range alike(ctx, tr, plugin, in.Like) {
			if !set.Has("set." + setting) {
				set.Set("set."+setting, v)
			}
		}
	}
	if name := strings.TrimSpace(in.Name); linkName.MatchString(name) && theirs(name) {
		set.Set("name", name)
	}
	return []prepared{{"/pipelines/new?" + set.Encode(), truncate(label, 60)}}, ""
}

// settingsFor fills in where a source is. Only what the person wrote goes in: site is the web address they gave, and port the port, 0 for the usual one.
func (s *Sources) settingsFor(plugin, host string, port int, site string, encrypted bool) map[string]string {
	inBrackets := host
	if strings.Contains(host, ":") {
		inBrackets = "[" + host + "]"
	}
	out := map[string]string{}
	d := s.Declarations[plugin]
	if d == nil || len(d.Settings.Names()) == 0 {
		out["host"] = inBrackets
		if port != 0 {
			out["port"] = strconv.Itoa(port)
		}
		return out
	}
	usual := port
	if usual == 0 {
		usual = d.Port
	}
	for setting, v := range d.Settings.For(host, usual) {
		switch {
		case setting == d.Settings.URL && site != "":
			v = site
		case setting == d.Settings.URL && encrypted:
			// Without a port it is the usual one of the web, as nothing said that the plugin's own is encrypted
			v = "https://" + inBrackets
			if port != 0 {
				v = "https://" + net.JoinHostPort(host, strconv.Itoa(port))
			}
		case setting == d.Settings.Host:
			v = inBrackets
		case setting == d.Settings.Port && port == 0:
			continue // the page has the usual port already
		}
		out[setting] = fmt.Sprint(v)
	}
	return out
}

// everything is how a call says that no one source is meant.
var everything = regexp.MustCompile(`(?i)^(everything|all|any|all sources|alles)?$`)

var (
	// plainName is a name of a user, a database or an account. What holds more than a name may hold a password.
	plainName = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}_.@$-]{0,99}$`)
	linkName  = regexp.MustCompile(`^[\w.-]{1,63}$`)
	hostName  = regexp.MustCompile(`^(\w([\w.-]{0,251}\w)?|[0-9a-fA-F:.]{2,45})$`)
)

// accountIn is the account in what a model gives as one, which may be its web address, such as https://github.com/acme.
func accountIn(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(s), ".snowflakecomputing.com")
}

// name is what a plugin is called.
func (s *Sources) name(plugin string) string { return firstOf(s.Names[plugin], plugin) }

// shortFor are the words people use for a product that neither its name nor its declaration has.
var shortFor = map[string]string{
	"pg": "postgresql", "psql": "postgresql", "mongo": "mongodb", "sqlserver": "mssql", "gh": "github", "ch": "clickhouse", "es": "elasticsearch", "elastic": "elasticsearch", "k8s": "kubernetes", "bq": "bigquery", "gsheets": "googledrive",
}

var notWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// bare is a word without case, blanks and signs, so that "SQL Server" is sqlserver.
func bare(s string) string { return notWord.ReplaceAllString(strings.ToLower(s), "") }

// plugin is the one that a word for a source means, by its id, its name, what it is recognised by and then its port, and empty when none or several could be meant.
func (s *Sources) plugin(word, scheme string, port int) string {
	for _, w := range []string{bare(word), bare(scheme)} {
		if w == "" {
			continue
		}
		if id := s.called(w); id != "" {
			return id
		}
	}
	// A word like "our database" says nothing, and the port may
	var by []string
	for id, d := range s.Declarations {
		if port != 0 && d.Port == port {
			by = append(by, id)
		}
	}
	if len(by) == 1 {
		return by[0]
	}
	return s.misspelt(bare(word))
}

func (s *Sources) called(w string) string {
	if _, ok := s.Names[w]; ok {
		return w
	}
	if id := shortFor[w]; id != "" && s.Names[id] != "" {
		return id
	}
	var by []string
	for id, name := range s.Names {
		d := s.Declarations[id]
		if bare(name) == w || d != nil && (slices.Contains(d.Schemes, w) || slices.ContainsFunc(d.Images, func(i string) bool { return bare(i) == w })) {
			by = append(by, id)
		}
	}
	if len(by) == 1 {
		return by[0]
	}
	return ""
}

// misspelt is the one plugin whose id, name or scheme is a letter or two away from a word long enough to tell.
func (s *Sources) misspelt(w string) string {
	if len(w) < 5 {
		return ""
	}
	best, at := 3, []string(nil)
	for id, name := range s.Names {
		as := []string{id, bare(name)}
		if d := s.Declarations[id]; d != nil {
			as = append(as, d.Schemes...)
		}
		near := 3
		for _, a := range as {
			if len(a) >= 5 {
				near = min(near, distance(w, a))
			}
		}
		switch {
		case near < best:
			best, at = near, []string{id}
		case near == best && near < 3:
			at = append(at, id)
		}
	}
	if len(at) != 1 {
		return ""
	}
	return at[0]
}

// distance is how many letters to add, take away or change to make one word the other.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		last := row[0]
		row[0] = i + 1
		for j := range len(b) {
			change := last
			if a[i] != b[j] {
				change++
			}
			last = row[j+1]
			row[j+1] = min(change, row[j]+1, last+1)
		}
	}
	return row[len(b)]
}

// place is where a source is, as a model gave it.
type place struct {
	host, scheme string
	port         int
}

// splitAddress takes the host and port out of what a model gives as a host, which may be a whole address. A login in it is left behind. False when it is no address.
func splitAddress(given string, givenPort any) (at place, ok bool) {
	given = strings.TrimSpace(given)
	port := ""
	if strings.Contains(given, "://") {
		u, err := url.Parse(given)
		if err != nil {
			return place{}, false
		}
		at.scheme, _, _ = strings.Cut(strings.ToLower(u.Scheme), "+")
		at.host, port = u.Hostname(), u.Port()
	} else if h, p, err := net.SplitHostPort(given); err == nil {
		at.host, port = h, p
	} else {
		at.host = strings.Trim(given, "[]")
	}
	if given != "" && !hostName.MatchString(at.host) {
		return place{}, false
	}
	if port == "" {
		port = strings.TrimSuffix(fmt.Sprint(givenPort), ".0")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err == nil {
		at.port = int(n)
	}
	return at, true
}

var (
	writtenSite = regexp.MustCompile(`(?i)https?://[^\s"'<>()|,]+`)
	// afterPassword is a word for a secret and what follows it, and a login with its password behind a slash
	afterPassword = regexp.MustCompile(`(?i)\b(?:pass(?:word|wort|phrase|wd|code)?|pwd|pw|secret|token|kennwort|contraseña|key)\b["'` + "`" + `*]*(?:\s+(?:for|of|für)\s+\S+)?\s*(?:is|ist|es|est|:|=|->)*\s*["'` + "`" + `]?[^\s"'` + "`" + `]+`)
	slashLogin    = regexp.MustCompile(`(?i)(\b(?:user|username|login|credentials?|creds)\W+[\w@-]+)/[^\s/]\S*`)
)

// withoutPasswords is what a person wrote without what looks like a password in it, so that a model which takes one for a name fills in nothing.
func withoutPasswords(words string) string {
	words = llm.RedactSecrets(words)
	words = afterPassword.ReplaceAllString(words, " … ")
	return slashLogin.ReplaceAllString(words, "$1 … ")
}

// writtenAddress is how the person wrote where a host is: the web address in full, without a login, a query or a fragment, and the port behind the host.
func writtenAddress(words, host string) (site string, port int) {
	for _, raw := range writtenSite.FindAllString(words, -1) {
		scheme, rest, _ := strings.Cut(strings.TrimRight(raw, ".!?;:*_"), "://")
		// A login goes before what is parsed, as one cut short is no address any more
		authority, _, _ := strings.Cut(rest, "/")
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			rest = rest[at+1:]
		}
		u, err := url.Parse(strings.ToLower(scheme) + "://" + rest)
		if err != nil || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		port, _ := strconv.ParseUint(u.Port(), 10, 16) //nolint:errcheck // no number is no port
		return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), int(port)
	}
	name := regexp.QuoteMeta(host)
	if strings.Contains(host, ":") {
		name = `\[` + name + `\]`
	}
	for _, m := range regexp.MustCompile(`(?i)(?:^|[^\w.-])`+name+`:(\d{1,5})\b`).FindAllStringSubmatch(words, -1) {
		if n, err := strconv.ParseUint(m[1], 10, 16); err == nil && n > 0 {
			return "", int(n)
		}
	}
	return "", 0
}

// wrote reports whether words hold a value whole: db.internal is not in db.internal.example, nor in a longer word.
func wrote(words, value string) bool {
	words, value = strings.ToLower(words), strings.ToLower(value)
	if value == "" {
		return false
	}
	parts := strings.Contains(value, ":")
	for from := 0; ; {
		at := strings.Index(words[from:], value)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(value)
		// An IPv6 address goes on behind a colon as well
		longer := parts && (strings.HasSuffix(words[:start], ":") || strings.HasPrefix(words[end:], ":"))
		if !longer && !joins(words[:start], true) && !joins(words[end:], false) {
			return true
		}
		from = start + 1
	}
}

// joins reports whether text goes on into a name beside it: a letter, a digit, _ or -, or a dot with one of them behind it.
func joins(text string, before bool) bool {
	r := []rune(text)
	if before {
		slices.Reverse(r)
	}
	inName := func(i int) bool {
		return len(r) > i && (r[i] == '_' || r[i] == '-' || !notWord.MatchString(string(r[i])))
	}
	return inName(0) || len(r) > 0 && r[0] == '.' && inName(1)
}

// personWrote is every word the person wrote in a conversation. What a chat thread, a page or a tool brought in is not theirs.
func (s *Service) personWrote(ctx context.Context, convID string) string {
	var b strings.Builder
	messages, err := s.store.messages(ctx, convID)
	if err != nil {
		return ""
	}
	for _, m := range messages {
		if m.Role == "user" {
			var body struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Body, &body) == nil {
				b.WriteString(body.Text + "\n")
			}
		}
	}
	return b.String()
}

// offerSources runs a call of prepare_connection: the buttons are shown, and the model hears what they are.
func (s *Service) offerSources(ctx, saveCtx context.Context, convID string, tr *transport, in prepareInput, rows *turnRows, sink Sink) string {
	pages, say := s.prepare(ctx, tr, in, s.personWrote(ctx, convID))
	if len(pages) == 0 {
		return say
	}
	labels := make([]string, 0, len(pages))
	for _, p := range pages {
		if slices.Contains(rows.navigated, p.path) {
			continue
		}
		if rows.prepared++; rows.prepared > maxPrepared {
			break
		}
		rows.navigated = append(rows.navigated, p.path)
		s.offerPage(ctx, saveCtx, convID, tr, p.path, p.label, sink)
		labels = append(labels, strconv.Quote(p.label))
	}
	if len(labels) == 0 {
		return "No other button was shown: the person has the ones above."
	}
	return "Shown to the person: " + strings.Join(labels, ", ") + ". Nothing is connected yet. Say in one or two short sentences that the page has the address filled in, that they enter the password or key there, and that it then runs at once and every day unless they change that. Do not repeat the address of the page."
}

// foundSources are the sources Marmot has seen that nobody connected, as far as the person may see them.
func foundSources(ctx context.Context, tr *transport) []found {
	var list struct {
		Suggestions []found `json:"suggestions"`
	}
	getJSON(ctx, tr, "/api/v1/ingestion/suggestions?limit=20", &list)
	return list.Suggestions
}

// fits reports whether a found source is the one meant: by the name it was seen under, or by its address when the person did not write that. A name that looks like an address is taken for one, as anyone who starts a container chooses its name.
func (f found) fits(at place, written bool) bool {
	where, _ := splitAddress(f.Address, nil)
	if at.port != 0 && at.port != where.port {
		return false
	}
	return !written && strings.EqualFold(where.host, at.host) ||
		strings.EqualFold(f.Seen.Name, at.host) && !strings.ContainsAny(at.host, ".:")
}

// pagesOf are the pages for sources Marmot found, whose settings are an address and nothing else, each saying where it is.
func (s *Service) pagesOf(sources []found) []prepared {
	var pages []prepared
	for _, f := range sources[:min(len(sources), maxPrepared)] {
		set := url.Values{"plugin": {f.PluginID}, "schedule": {"daily"}}
		for setting, v := range f.Config {
			switch v.(type) {
			case string, float64:
				set.Set("set."+setting, fmt.Sprint(v))
			}
		}
		label := "Add " + s.sources.name(f.PluginID) + " at " + f.Address
		if f.Seen.Name != "" {
			label += ", found in " + f.Seen.Name
		}
		pages = append(pages, prepared{"/pipelines/new?" + set.Encode(), truncate(label, 80)})
	}
	return pages
}

// alike are the settings a new connection may share with an existing pipeline of its plugin: never where that one connects to, nor a secret.
func alike(ctx context.Context, tr *transport, plugin, name string) map[string]string {
	var list struct {
		Schedules []struct {
			Name     string         `json:"name"`
			PluginID string         `json:"plugin_id"`
			Config   map[string]any `json:"config"`
		} `json:"schedules"`
	}
	out := map[string]string{}
	if !getJSON(ctx, tr, "/api/v1/ingestion/schedules?"+url.Values{"search": {name}, "limit": {"20"}}.Encode(), &list) {
		return out
	}
	for _, p := range list.Schedules {
		if !strings.EqualFold(p.Name, name) || p.PluginID != plugin {
			continue
		}
		for _, setting := range []string{"user", "username", "role", "warehouse"} {
			if v, ok := p.Config[setting].(string); ok && plainName.MatchString(v) {
				out[setting] = v
			}
		}
	}
	return out
}
