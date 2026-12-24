package suggest

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// Suggestion is a source that was seen and that no pipeline reads.
type Suggestion struct {
	ID       string `json:"id" example:"5f2b8c0d1e3a4b69"`
	PluginID string `json:"plugin_id" example:"postgresql"`
	// Name is what the plugin calls the kind of source.
	Name string `json:"name" example:"PostgreSQL"`
	Icon string `json:"icon,omitempty" example:"postgresql"`
	// Address is where Marmot would reach it. It was worked out and not tried.
	Address string `json:"address" example:"localhost:5432"`
	// Config holds the plugin's settings that take the address and nothing else.
	Config map[string]any `json:"config"`
	Seen   Seen           `json:"seen"`

	rank int
} // @name SourceSuggestion

// Seen is where a suggestion comes from.
type Seen struct {
	// Kind is always container for now.
	Kind string `json:"kind" example:"container"`
	Name string `json:"name" example:"shop-db"`
	// Host is the name of the machine it runs on.
	Host string `json:"host" example:"nas"`
} // @name SourceSuggestionSeen

// container is what a clue keeps of a container.
type container struct {
	Name        string   `json:"name"`
	Host        string   `json:"host"`
	Image       string   `json:"image"`
	Service     string   `json:"service,omitempty"`
	Environment []string `json:"environment,omitempty"`
	Ports       []string `json:"ports,omitempty"`
	Networks    []string `json:"networks,omitempty"`
	// Desktop says that Docker runs in Docker Desktop, where a container also reaches what the machine keeps to itself.
	Desktop bool `json:"desktop,omitempty"`
}

func (c container) thing() string { return "container:" + c.Host + "/" + c.Name }

// sighting is a container as one pipeline saw it.
type sighting struct {
	container
	schedule string
}

// pipeline is a source that is connected.
type pipeline struct {
	schedule string
	plugin   string
	config   map[string]any
}

// address is a host and the port on it.
type address struct {
	host string
	port int
}

func (a address) String() string { return net.JoinHostPort(a.host, strconv.Itoa(a.port)) }

const dockerHost = "host.docker.internal"

// thisMachine reports whether a host is a name for the machine Marmot runs on.
func thisMachine(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ip := net.ParseIP(host)
	return host == "localhost" || host == dockerHost || ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// published is a port of a container that the machine passes on.
type published struct {
	// ip is empty where every address of the machine answers.
	ip            string
	outer, inside int
}

// parsePort reads a port as the Docker plugin writes it: [ip:]outer:inside/protocol.
func parsePort(s string) (published, bool) {
	rest, inside, ok := cutLast(s)
	inside, tcp := strings.CutSuffix(inside, "/tcp")
	if !ok || !tcp {
		return published{}, false
	}
	var p published
	outer := rest
	if ip, port, err := net.SplitHostPort(rest); err == nil {
		p.ip, outer = ip, port
	}
	var err1, err2 error
	p.outer, err1 = strconv.Atoi(outer)
	p.inside, err2 = strconv.Atoi(inside)
	return p, err1 == nil && err2 == nil
}

func cutLast(s string) (before, after string, ok bool) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", s, false
	}
	return s[:i], s[i+1:], true
}

// site is one Docker host as one pipeline sees it, and where Marmot is relative to it.
type site struct {
	// machine is how Marmot reaches the Docker host.
	machine string
	// here says that Marmot runs on that machine, and contained that it does so in a container.
	here, contained bool
	// networks are the ones Marmot's container is on, where other containers answer to their names.
	networks map[string]bool
}

// builtIn are the networks of every Docker host, on which containers have no names for each other.
var builtIn = []string{"bridge", "host", "none"}

// marmotImage is the last part of the name of Marmot's own image.
var marmotImage = recognise.Declaration{Images: []string{"marmot"}}

func newSite(endpoint string, containers []sighting, contained bool) site {
	s := site{networks: map[string]bool{}}
	host := ""
	if !strings.HasPrefix(endpoint, "/") && !strings.HasPrefix(endpoint, "unix:") {
		if !strings.Contains(endpoint, "://") {
			endpoint = "tcp://" + endpoint
		}
		if u, err := url.Parse(endpoint); err == nil {
			host = u.Hostname()
		}
	}
	// A filter in front of Docker is most often a container on the same host, named by itself or by its service.
	s.here = host == "" || thisMachine(host) || slices.ContainsFunc(containers, func(c sighting) bool { return c.Name == host || c.Service == host })
	if !s.here {
		s.machine = host
		return s
	}
	s.machine, s.contained = "localhost", contained
	if !contained {
		return s
	}
	s.machine = dockerHost
	for _, c := range containers {
		if marmotImage.MatchesImage(c.Image) == 0 {
			continue
		}
		for _, n := range c.Networks {
			if !slices.Contains(builtIn, n) {
				s.networks[n] = true
			}
		}
	}
	return s
}

// neighbour reports whether Marmot shares a network with the container, on which it answers to its name.
func (s site) neighbour(c container) bool {
	return slices.ContainsFunc(c.Networks, func(n string) bool { return s.networks[n] })
}

// reach returns where Marmot reaches a port of a container, best first, and nothing where it does not.
func (s site) reach(c container, inside int) []address {
	var open, own, loopback []address
	for _, text := range c.Ports {
		p, ok := parsePort(text)
		if !ok || p.inside != inside {
			continue
		}
		ip := net.ParseIP(p.ip)
		switch {
		case ip == nil:
			open = append(open, address{s.machine, p.outer})
		case !ip.IsLoopback():
			own = append(own, address{p.ip, p.outer})
		case s.here && (!s.contained || c.Desktop):
			loopback = append(loopback, address{s.machine, p.outer})
		}
	}
	var out []address
	if s.neighbour(c) {
		out = append(out, address{c.Name, inside})
	}
	return slices.Concat(out, open, own, loopback)
}

// covers reports whether a pipeline's address is that port of that container.
func (s site) covers(at address, c container, inside int) bool {
	if at.port == inside && s.neighbour(c) && (strings.EqualFold(at.host, c.Name) || strings.EqualFold(at.host, c.Service)) {
		return true
	}
	short, _, _ := strings.Cut(at.host, ".")
	machine := s.here && thisMachine(at.host) || strings.EqualFold(at.host, s.machine) || strings.EqualFold(at.host, c.Host) || strings.EqualFold(short, c.Host)
	for _, text := range c.Ports {
		p, ok := parsePort(text)
		if ok && p.inside == inside && p.outer == at.port && (machine || p.ip != "" && at.host == p.ip) {
			return true
		}
	}
	return false
}

// mayBe reports whether a private address could be that port of that container, on a machine Marmot knows by name only. A container cannot tell the address of the machine it is on.
func (s site) mayBe(at address, c container, inside int) bool {
	ip := net.ParseIP(at.host)
	if ip == nil || !ip.IsPrivate() || net.ParseIP(s.machine) != nil {
		return false
	}
	return slices.ContainsFunc(c.Ports, func(text string) bool {
		p, ok := parsePort(text)
		return ok && p.ip == "" && p.inside == inside && p.outer == at.port
	})
}

// addressesOf returns where a pipeline's source is, and whether its settings say so. They may not, as with a connection string that is kept as a secret.
func addressesOf(p pipeline, d *recognise.Declaration) ([]address, bool) {
	settings, usual := recognise.Settings{Host: "host", Port: "port"}, 0
	if d != nil {
		settings, usual = d.Settings, d.Port
	}
	text := func(name string) string {
		switch v := p.config[name].(type) {
		case string:
			return strings.TrimSpace(v)
		case float64:
			return strconv.Itoa(int(v))
		case int:
			return strconv.Itoa(v)
		case json.Number:
			return v.String()
		}
		return ""
	}
	var out []address
	switch {
	case settings.Host != "":
		port, err := strconv.Atoi(text(settings.Port))
		if err != nil {
			port = usual
		}
		if host := text(settings.Host); host != "" {
			out = append(out, address{strings.Trim(host, "[]"), port})
		}
	case settings.Address != "":
		for one := range strings.SplitSeq(text(settings.Address), ",") {
			host, port, err := net.SplitHostPort(strings.TrimSpace(one))
			if n, bad := strconv.Atoi(port); err == nil && bad == nil {
				out = append(out, address{host, n})
			}
		}
	case settings.URL != "":
		if u, err := url.Parse(text(settings.URL)); err == nil && u.Hostname() != "" {
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				port = map[string]int{"https": 443}[u.Scheme]
				if port == 0 {
					port = 80
				}
			}
			out = append(out, address{u.Hostname(), port})
		}
	}
	return out, len(out) > 0
}

// recogniser is what is known of the core plugins.
type recogniser struct {
	manifest     *install.Manifest
	declarations map[string]*recognise.Declaration
}

// plugin returns the plugin that reads what runs in a container, or "". An image's own name is better evidence than what it was built from: a TimescaleDB is also a PostgreSQL. Two plugins with equal evidence are a doubt, and a doubt is no suggestion.
func (r recogniser) plugin(c container) string {
	best, most, tied := "", 0, false
	for id, d := range r.declarations {
		score := d.MatchesImage(c.Image) * 2
		if score == 0 && d.MatchesEnvironment(c.Environment) {
			score = 1
		}
		switch {
		case score > most:
			best, most, tied = id, score, false
		case score == most && score > 0:
			tied = true
		}
	}
	if tied {
		return ""
	}
	return best
}

// rank orders offers by what connecting them brings: answers to queries, then other databases, then the rest, and caches last.
func (r recogniser) rank(id string) int {
	summary := r.manifest.Plugins[id].Summary
	switch {
	case r.declarations[id].Cache:
		return 3
	case summary != nil && summary.SupportsQuery:
		return 0
	case summary != nil && summary.Category == "database":
		return 1
	}
	return 2
}

func settingsFor(s recognise.Settings, at address) map[string]any {
	switch {
	case s.Address != "":
		return map[string]any{s.Address: at.String()}
	case s.URL != "":
		return map[string]any{s.URL: "http://" + at.String()}
	}
	return map[string]any{s.Host: at.host, s.Port: at.port}
}

// input is all that suggestions are worked out from.
type input struct {
	seen      []sighting
	pipelines []pipeline
	ignored   map[string]bool
	// own is Marmot's own database.
	own address
	// contained says that Marmot runs in a container.
	contained bool
}

// suggestions works out what to offer: one for each real thing, best first.
func (r recogniser) suggestions(in input) []Suggestion {
	bySchedule := map[string][]sighting{}
	for _, s := range in.seen {
		bySchedule[s.schedule] = append(bySchedule[s.schedule], s)
	}
	endpoints := map[string]string{}
	connected := []address{in.own}
	byPlugin := map[string][]address{}
	hidden := map[string]bool{}
	for _, p := range in.pipelines {
		if _, ok := bySchedule[p.schedule]; ok && p.schedule != "" {
			endpoints[p.schedule], _ = p.config["host"].(string)
			continue
		}
		d := r.declarations[p.plugin]
		at, known := addressesOf(p, d)
		connected = append(connected, at...)
		byPlugin[p.plugin] = append(byPlugin[p.plugin], at...)
		// Which of several MongoDBs is connected cannot be told when the pipeline does not say, and offering one again is worse than offering none.
		if d != nil && d.Port != 0 && !known {
			hidden[p.plugin] = true
		}
	}

	offers := map[string]Suggestion{}
	for schedule, containers := range bySchedule {
		endpoint, ok := endpoints[schedule]
		if !ok {
			continue
		}
		site := newSite(endpoint, containers, in.contained)
		for _, c := range containers {
			id := r.plugin(c.container)
			if id == "" || hidden[id] || in.ignored[c.thing()] {
				continue
			}
			d := r.declarations[id]
			at := site.reach(c.container, d.Port)
			if len(at) == 0 || slices.ContainsFunc(connected, func(a address) bool { return site.covers(a, c.container, d.Port) }) ||
				slices.ContainsFunc(byPlugin[id], func(a address) bool { return site.mayBe(a, c.container, d.Port) }) {
				continue
			}
			s := Suggestion{ID: idOf(c.thing()), PluginID: id, Name: id, Address: at[0].String(), Config: settingsFor(d.Settings, at[0]), Seen: Seen{Kind: "container", Name: c.Name, Host: c.Host}}
			if summary := r.manifest.Plugins[id].Summary; summary != nil {
				s.Name, s.Icon = summary.Name, summary.Icon
			}
			s.rank = r.rank(id)
			// Two pipelines may read one Docker host, and then the address that sorts first stands, so that the list does not flicker.
			if other, seen := offers[s.ID]; !seen || s.Address < other.Address {
				offers[s.ID] = s
			}
		}
	}

	out := make([]Suggestion, 0, len(offers))
	for _, s := range offers {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Suggestion) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Seen.Name, b.Seen.Name), cmp.Compare(a.Seen.Host, b.Seen.Host))
	})
	return out
}

// idOf names a thing in an address without repeating what it is called.
func idOf(thing string) string {
	sum := sha256.Sum256([]byte(thing))
	return hex.EncodeToString(sum[:8])
}
