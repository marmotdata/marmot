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
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

const toolPrepare = "prepare_connection"

// Sources is what is known of the plugins that connect a source: the name of each, what it is recognised by and what it calls its settings.
type Sources struct {
	// Names are the plugins' names by their ids.
	Names        map[string]string
	Declarations map[string]*recognise.Declaration
	Connects     map[string]install.Connects
}

// connects names the settings of a plugin that say where its source is and who signs in. What its declaration names goes first, and a setting it does not have is empty.
func (s *Sources) connects(plugin string) install.Connects {
	c := s.Connects[plugin]
	if d := s.Declarations[plugin]; d != nil && len(d.Settings.Names()) > 0 {
		c.Settings = d.Settings
	}
	return c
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
			"host":     text("Its host name, or its web address with the path it is served under but not that of a page in it, as the person wrote it."),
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
		// Kind is file for one that only a repository's files name, whose Host is that repository
		Kind string `json:"kind"`
		Name string `json:"name"`
		Host string `json:"host"`
	} `json:"seen"`
}

// prepared is a page to offer and what its button says.
type prepared struct{ path, label string }

// maxPrepared is the most buttons one answer gets.
const maxPrepared = 3

// prepare works out the pages to offer for a call. A host has to stand in words, which is what the person wrote in the conversation, or be one that Marmot found. Without any page, say is what the model hears instead.
func (s *Service) prepare(ctx context.Context, tr *transport, in prepareInput, words string) (pages []prepared, say fixedWords) {
	// What they ask for may stand behind the password, which takes the rest of its line with it. Nothing of this is on a page, only which of a plugin's own values it means
	asked := words
	words = withoutPasswords(words)
	seen := foundSources(ctx, tr)
	if in.Host == "" && in.Account == "" && everything.MatchString(strings.TrimSpace(in.Source)) {
		if pages = s.pagesOf(seen); len(pages) == 0 {
			return nil, "Marmot has found nothing to connect yet. Ask the person one question: what do they run? They can name it or paste its address."
		}
		return pages, ""
	}
	account, given := accountIn(in.Account), in.Account
	if isAccountSite(in.Host) {
		// It says whose account it is and not where a source is
		if account == "" {
			account, given = accountIn(in.Host), in.Host
		}
		in.Host, in.Port = "", nil
	}
	at, ok := splitAddress(in.Host, in.Port)
	if !ok || account != "" && !plainName.MatchString(account) {
		return nil, "Nothing was offered: give the host or account alone, as the person wrote it."
	}
	plugin := s.sources.plugin(truncate(in.Source, 60), at.scheme, at.port)
	if plugin == "" {
		return nil, "No plugin of Marmot's is known by that name. Say so, or if the word may mean something else, ask which product it is."
	}
	theirs := func(v string) bool { return wrote(words, v) }
	hostless := at.host == "" && account == ""
	hostWritten := at.host != "" && theirs(at.host)
	var where mention
	if hostWritten {
		if where, ok = s.sources.writtenAddress(words, plugin, at); !ok {
			return nil, "Nothing was offered: the person wrote more than one address on that host. Call again with the whole one that is meant, with its port and path, or ask them which."
		}
		if rest, plain := strings.CutPrefix(where.site, "http://"); plain && asksBeside(asked, at.host) {
			where.site = "https://" + rest
		}
	}

	// What they said besides the address goes with a source that Marmot found as well
	extra, calls := url.Values{}, s.sources.connects(plugin)
	for _, more := range []struct{ setting, value string }{{calls.Database, in.Database}, {calls.User, in.User}} {
		if v := strings.TrimSpace(more.value); more.setting != "" && plainName.MatchString(v) && theirs(v) {
			extra.Set("set."+more.setting, v)
		}
	}
	if v := strings.TrimSpace(in.Name); linkName.MatchString(v) && theirs(v) {
		extra.Set("name", v)
	}
	level, exact := encryptionAsked(asked, at, s.sources.protocolOf(plugin))
	stricter, note := stricterFor(calls.Encrypts, level, exact)
	if stricter != "" {
		extra.Set("set."+calls.Encrypts.Setting, stricter)
	}
	if theirs(in.Like) && s.sources.called(bare(in.Like)) != plugin {
		for setting, v := range alike(ctx, tr, plugin, in.Like, append([]string{calls.User}, calls.Shares...)) {
			if !extra.Has("set." + setting) {
				extra.Set("set."+setting, v)
			}
		}
	}
	// What Marmot saw for itself is offered too, with where it saw it: every one of the plugin when no address was given, and one at the host or under the name that was, unless the person wrote the address in full
	var known []found
	for _, f := range seen {
		if f.PluginID == plugin && (hostless || at.host != "" && (f.isAt(at) || f.isCalled(at.host)) && (!hostWritten || at.scheme == "" && where == (mention{}))) {
			known = append(known, f)
		}
	}
	if hostWritten {
		known = known[:min(len(known), maxPrepared-1)]
	}
	pages = s.pagesOf(known)
	for i := range pages {
		pages[i].path += andAlso(extra)
	}
	if len(pages) > 0 && !hostWritten {
		return pages, note
	}
	if at.host != "" && !hostWritten || account != "" && !theirs(account) && !theirs(account+".snowflakecomputing.com") && !theirs(strings.TrimSpace(given)) {
		return nil, "Nothing was offered: the person did not write that address themselves, and Marmot did not find it. Ask them for the address in one question."
	}

	set := url.Values{"plugin": {plugin}, "schedule": {"daily"}}
	label := "Add " + s.sources.name(plugin)
	if at.host != "" {
		for setting, v := range s.sources.settingsFor(plugin, at.host, where.port, where.site, at.scheme == "https" || level >= encryptionOn || webEncrypted(asked, where.port)) {
			set.Set("set."+setting, v)
		}
	}
	if account != "" && calls.Account != "" {
		set.Set("set."+calls.Account, account)
	}
	if shown := shownOn(calls, set); shown != "" {
		label += " at " + shortened(shown)
	}
	if calls.URL != "" {
		note = "" // its address says how it is encrypted
	}
	// Their own address goes first, as anyone who starts a container chooses its name
	return slices.Insert(pages, 0, prepared{"/pipelines/new?" + set.Encode() + andAlso(extra), truncate(label, 80)}), note
}

// andAlso is what more goes behind a query.
func andAlso(more url.Values) string {
	if len(more) == 0 {
		return ""
	}
	return "&" + more.Encode()
}

// maxOnPage is the longest value the page for a new pipeline takes from a link.
const maxOnPage = 253

// settingsFor fills in where a source is, in the form its plugin takes, and nothing for a plugin that has no setting for it. Only what the person wrote goes in: site is the web address they gave, and port the port, 0 for the usual one.
func (s *Sources) settingsFor(plugin, host string, port int, site string, encrypted bool) map[string]string {
	c, usual := s.connects(plugin), port
	d := s.Declarations[plugin]
	if usual == 0 && d != nil {
		usual = d.Port
	}
	inBrackets := host
	if strings.Contains(host, ":") {
		inBrackets = "[" + host + "]"
	}
	with := func(port int) string {
		if port == 0 {
			return inBrackets
		}
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	switch {
	case c.URL != "" && site != "" && (!plainSite.MatchString(site) || len(site) > maxOnPage):
		return nil // the page would leave it out, and one without its path is another place
	case c.URL != "" && site != "":
		return map[string]string{c.URL: site}
	case c.URL != "" && (encrypted || d == nil || d.Settings.URL == ""):
		// Only a declared one is known to answer without encryption. Without a port it is the usual one of the web, as nothing said that the plugin's own is encrypted
		return map[string]string{c.URL: "https://" + with(port)}
	case c.URL != "":
		return map[string]string{c.URL: "http://" + with(usual)}
	case c.Address != "":
		return map[string]string{c.Address: with(usual)}
	case c.Host != "" && port != 0:
		return map[string]string{c.Host: inBrackets, c.Port: strconv.Itoa(port)}
	case c.Host != "":
		return map[string]string{c.Host: inBrackets} // the page has the usual port already
	}
	return nil
}

// everything is how a call says that no one source is meant.
var everything = regexp.MustCompile(`(?i)^(everything|all|any|all sources|alles)?$`)

var (
	// plainName is a name of a user, a database or an account, as the page takes one from a link. What holds more than a name may hold a password.
	plainName = regexp.MustCompile(`^\w[\w.-]{0,99}$`)
	// plainSite is a web address as the page takes one from a link.
	plainSite = regexp.MustCompile(`^https?://[^/]+(?:/[\w./~-]*)?$`)
	linkName  = regexp.MustCompile(`^[\w.-]{1,63}$`)
	hostName  = regexp.MustCompile(`^(\w([\w.-]{0,251}\w)?|[0-9a-fA-F:.]{2,45})$`)
)

// name is what a plugin is called.
func (s *Sources) name(plugin string) string { return firstOf(s.Names[plugin], plugin) }

// shortFor are the words people use for a product that neither its name nor its declaration has.
var shortFor = map[string]string{
	"pg": "postgresql", "psql": "postgresql", "mongo": "mongodb", "sqlserver": "mssql", "sqlcmd": "mssql", "gh": "github", "ch": "clickhouse", "es": "elasticsearch", "elastic": "elasticsearch", "k8s": "kubernetes", "bq": "bigquery", "gsheets": "googledrive",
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

// misspelt is the one plugin whose id, name or scheme is one slip away from a word long enough to tell. More would take one product for another, such as Spark for Slack.
func (s *Sources) misspelt(w string) string {
	if len(w) < 5 {
		return ""
	}
	var by []string
	for id, name := range s.Names {
		as := []string{id, bare(name)}
		if d := s.Declarations[id]; d != nil {
			as = append(as, d.Schemes...)
		}
		if slices.ContainsFunc(as, func(a string) bool { return len(a) >= 5 && a[0] == w[0] && oneSlip(a, w) }) {
			by = append(by, id)
		}
	}
	if len(by) != 1 {
		return ""
	}
	return by[0]
}

// oneSlip reports whether one letter more, less or changed, or two swapped, make one word the other.
func oneSlip(a, b string) bool {
	for a != "" && b != "" && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for a != "" && b != "" && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	return len(a) <= 1 && len(b) <= 1 || len(a) == 2 && len(b) == 2 && a[0] == b[1] && a[1] == b[0]
}

// shownOn is where a source is as its button says it, from what is on the page. Only https goes without saying, as another path or an unencrypted address may be another place.
func shownOn(c install.Connects, page url.Values) string {
	on := func(setting string) string {
		if setting == "" {
			return ""
		}
		return page.Get("set." + setting)
	}
	if port := on(c.Port); port != "" {
		return on(c.Host) + ":" + port
	}
	return firstOf(strings.TrimPrefix(on(c.URL), "https://"), on(c.Address), on(c.Host), on(c.Account))
}

// maxShown is how much of an address a button has room for.
const maxShown = 50

// shortened is an address for a button. A long one loses its middle, as its end says whose it is.
func shortened(address string) string {
	r := []rune(address)
	if len(r) <= maxShown {
		return address
	}
	return string(r[:maxShown/2-5]) + "…" + string(r[len(r)-maxShown/2-4:])
}

// filledIn says all that a page has filled in, so that a model can tell what of its call is not there.
func filledIn(path string) string {
	u, err := url.Parse(path)
	if err != nil {
		return "nothing"
	}
	var all []string
	for k, v := range u.Query() {
		if k = strings.TrimPrefix(k, "set."); k != "plugin" && k != "schedule" {
			all = append(all, k+" "+strconv.Quote(v[0]))
		}
	}
	slices.Sort(all)
	return firstOf(strings.Join(all, ", "), "nothing")
}

// personWrote is every word the person wrote in a conversation, and their last message by itself. What a chat thread, a page or a tool brought in is not theirs.
func (s *Service) personWrote(ctx context.Context, convID string) (words, last string) {
	var b strings.Builder
	messages, err := s.store.messages(ctx, convID)
	if err != nil {
		return "", ""
	}
	for _, m := range messages {
		if m.Role == "user" {
			var body struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Body, &body) == nil {
				b.WriteString(body.Text + "\n")
				last = body.Text
			}
		}
	}
	return b.String(), last
}

// passwordKept is where the browser took a password out of a pasted connection, which the page then has already.
var passwordKept = regexp.MustCompile(`(?:[:=]["']?|\s(?:-[pPa]|--password)[ =]?)…`)

// keptFor reports whether the password that stayed in the browser is on a page: that of the plugin which reads what was pasted, at the host that stands there.
func (s *Sources) keptFor(pasted, path string) bool {
	u, err := url.Parse(path)
	if err != nil || !passwordKept.MatchString(pasted) {
		return false
	}
	page := u.Query()
	plugin := page.Get("plugin")
	c := s.connects(plugin)
	for _, setting := range []string{c.Host, c.URL, c.Address} {
		at, ok := splitAddress(page.Get("set."+setting), nil)
		if setting == "" || !ok || at.host == "" || !wrote(pasted, at.host) {
			continue
		}
		read := schemeOf.FindStringSubmatch(pasted)
		if read == nil {
			read = clientOf.FindStringSubmatch(pasted)
		}
		return read == nil || s.called(strings.ToLower(read[1])) == plugin || strings.HasPrefix(strings.ToLower(read[1]), "http")
	}
	return false
}

// clientOf is the program a pasted command starts, which says what the address in it is of.
var clientOf = regexp.MustCompile(`(?i)\b(mysql|mariadb|psql|mongo|redis|clickhouse|elastic|sqlcmd)`)

// offerSources runs a call of prepare_connection: the buttons are shown, and the model hears what they are.
func (s *Service) offerSources(ctx, saveCtx context.Context, convID string, tr *transport, in prepareInput, rows *turnRows, sink Sink) spoken {
	words, last := s.personWrote(ctx, convID)
	pages, note := s.prepare(ctx, tr, in, words)
	if len(pages) == 0 {
		return told(note)
	}
	labels := make([]string, 0, len(pages))
	var left fixedWords
	kept := true
	for _, p := range pages {
		if slices.Contains(rows.navigated, p.path) {
			continue
		}
		if rows.prepared++; rows.prepared > maxPrepared {
			left = " Three buttons are the most in one answer, so the rest were not shown: say which, and that they can follow."
			break
		}
		rows.navigated = append(rows.navigated, p.path)
		s.offerPage(ctx, saveCtx, convID, tr, p.path, p.label, sink)
		kept = kept && s.sources.keptFor(last, p.path)
		labels = append(labels, strconv.Quote(p.label)+", with "+filledIn(p.path)+" filled in")
	}
	if len(labels) == 0 {
		if left != "" {
			return told("Not shown.%s", left)
		}
		return told("No other button was shown: the person has the ones above.")
	}
	if note != "" {
		note = " " + note
	}
	var theyDo fixedWords = "they enter the rest and the password or key there"
	if kept {
		theyDo = "the password they pasted stayed in their browser and is on the page already, so they only check it"
	}
	// The name of a container is whatever its owner called it
	return told("Shown to the person:\n%s\nNothing else of what you gave is on the page, as the person did not write it so or the page has no place for it: if something is missing or different, tell them. Nothing is connected yet. Say in one or two short sentences what the page has filled in, that %s, and that it then runs at once and every day unless they change that. Do not repeat the address of the page.%s%s", inTag(strings.Join(labels, "\n")), theyDo, note, left)
}

// foundSources are the sources Marmot has seen that nobody connected, as far as the person may see them.
func foundSources(ctx context.Context, tr *transport) []found {
	var list struct {
		Suggestions []found `json:"suggestions"`
	}
	getJSON(ctx, tr, "/api/v1/ingestion/suggestions?limit=20", &list)
	return list.Suggestions
}

// isAt reports whether a found source is at an address.
func (f found) isAt(at place) bool {
	where, _ := splitAddress(f.Address, nil)
	return (at.port == 0 || at.port == where.port) && strings.EqualFold(where.host, at.host)
}

// isCalled reports whether a found source was seen under a name of one word. A name that looks like an address is taken for one, as anyone who starts a container chooses its name.
func (f found) isCalled(name string) bool {
	return strings.EqualFold(f.Seen.Name, name) && !strings.ContainsAny(name, ".:")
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
		label := "Add " + s.sources.name(f.PluginID)
		if f.Address != "" {
			label += " at " + shortened(f.Address)
		}
		switch {
		case f.Seen.Kind == "file":
			label += ", named in " + f.Seen.Host
		case f.Seen.Name != "":
			label += ", found in " + f.Seen.Name
		}
		pages = append(pages, prepared{path: "/pipelines/new?" + set.Encode(), label: truncate(label, 80)})
	}
	return pages
}

// alike are those of the settings that an existing pipeline of the plugin has for a new one to share: never where that one connects to, nor a secret.
func alike(ctx context.Context, tr *transport, plugin, name string, settings []string) map[string]string {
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
		for _, setting := range settings {
			if v, ok := p.Config[setting].(string); ok && plainName.MatchString(v) {
				out[setting] = v
			}
		}
	}
	return out
}
