package suggest

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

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
	// Address is where Marmot would reach it. It was worked out and not tried, and it is empty when nothing says where the source is.
	Address string `json:"address" example:"localhost:5432"`
	// Config holds the plugin's settings that take the address, and user where a container runs a Docker official image that makes one by default and names no other.
	Config map[string]any `json:"config"`
	Seen   Seen           `json:"seen"`

	rank int
	// key names the container on its machine for good.
	key string
} // @name SourceSuggestion

// Seen is where a suggestion comes from.
type Seen struct {
	// Kind is container for one that runs, and file when only the files of a repository name it.
	Kind string `json:"kind" enums:"container,file" example:"container"`
	// Name is the container's, or the path of the file.
	Name string `json:"name" example:"shop-db"`
	// Host is the name of the machine it runs on, or of the repository the file is in.
	Host string `json:"host" example:"nas"`
	// Others is how many more repositories name it.
	Others int `json:"others,omitempty" example:"2"`
	// Image is what it was started from, when that is not the image the makers of the source publish.
	Image string `json:"image,omitempty" example:"registry.example.com/data/postgres:17"`
} // @name SourceSuggestionSeen

// container is what a clue keeps of a container.
type container struct {
	Name        string   `json:"name"`
	Host        string   `json:"host"`
	Image       string   `json:"image"`
	Service     string   `json:"service,omitempty"`
	Project     string   `json:"project,omitempty"`
	Environment []string `json:"environment,omitempty"`
	Ports       []string `json:"ports,omitempty"`
	Networks    []string `json:"networks,omitempty"`
	Addresses   []string `json:"addresses,omitempty"`
	// Desktop says that Docker runs in Docker Desktop, where a container also reaches what the machine keeps to itself.
	Desktop bool `json:"desktop,omitempty"`
	// From stands for the endpoint it was seen at, so that a pipeline moved to another host does not offer it there.
	From string `json:"from,omitempty"`
}

// swarmTask is the name Swarm gives a container: its service, a number or a node, and a last part that is new each time the service is started.
var swarmTask = regexp.MustCompile(`^(.+)\.(\d+|[a-z0-9]{25})\.[a-z0-9]{25}$`)

func (c container) thing() string {
	name := c.Name
	if m := swarmTask.FindStringSubmatch(name); m != nil {
		name = m[1] + "." + m[2]
	}
	return "container:" + c.Host + "/" + name
}

// networkName is what other containers on its networks reach it by for as long as it is there.
func (c container) networkName() string {
	if m := swarmTask.FindStringSubmatch(c.Name); m != nil {
		return m[1]
	}
	return c.Name
}

// answers returns the names that Docker gives the container on its networks, in lower case. A stack's service goes by its name in the file as well.
func (c container) answers() []string {
	out := []string{c.Name, c.Service}
	if service := c.networkName(); service != c.Name {
		_, short, _ := strings.Cut(service, "_")
		out = append(out, service, short)
	}
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	return slices.DeleteFunc(out, func(n string) bool { return n == "" })
}

func (c container) answersTo(host string) bool {
	return slices.Contains(c.answers(), strings.ToLower(host))
}

// sighting is a container as one pipeline saw it.
type sighting struct {
	container
	schedule string
	// current says that it was seen after Marmot's own database last started. A container that has not restarted has kept its address.
	current bool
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
		p.ip, outer = plain(ip), port
	}
	var err1, err2 error
	p.outer, err1 = strconv.Atoi(outer)
	p.inside, err2 = strconv.Atoi(inside)
	return p, err1 == nil && err2 == nil && p.outer > 0 && p.outer <= math.MaxUint16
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
	// project is the Compose project Marmot's container belongs to.
	project string
	// marmots are the containers that look like a Marmot, on whatever machine.
	marmots []sighting
	// beside says that Marmot runs there too, also when that shows only by the address of its own container.
	beside bool
	// named are the names containers there answer to, in their Compose project and in any, and open the ports the machine passes on.
	named map[inProject]bool
	open  map[int]bool
}

type inProject struct{ project, name string }

// plain is the one spelling of an address, which IPv6 has many of. A name stays as it is.
func plain(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// builtIn are the networks of every Docker host, on which containers have no names for each other.
var builtIn = []string{"bridge", "host", "none", "ingress"}

// marmotImage is the last part of the name of Marmot's own image.
var marmotImage = recognise.Declaration{Images: []string{"marmot"}}

// isMarmot reports whether a container looks like a Marmot: by its image, by an image built from it as Compose names one or by its settings.
func (c container) isMarmot() bool {
	image, _, _ := strings.Cut(c.Image[strings.LastIndex(c.Image, "/")+1:], ":")
	return marmotImage.MatchesImage(c.Image) > 0 || strings.HasSuffix(image, "-marmot") || slices.Contains(c.Environment, "MARMOT_DATABASE_HOST")
}

// newSite works out where Marmot is. names are what the machine it runs on goes by: its host name and addresses, as far as Marmot sees them.
func newSite(endpoint string, containers []sighting, contained bool, names []string) site {
	s := site{networks: map[string]bool{}, named: map[inProject]bool{}, open: map[int]bool{}}
	for _, c := range containers {
		for _, name := range c.answers() {
			s.named[inProject{"", name}], s.named[inProject{c.Project, name}] = true, true
		}
		for _, text := range c.Ports {
			if p, ok := parsePort(text); ok {
				s.open[p.outer] = true
			}
		}
	}
	host := ""
	if !strings.HasPrefix(endpoint, "/") && !strings.HasPrefix(endpoint, "unix:") {
		if !strings.Contains(endpoint, "://") {
			endpoint = "tcp://" + endpoint
		}
		if u, err := url.Parse(endpoint); err == nil {
			host = plain(u.Hostname())
		}
	}
	// A filter in front of Docker is most often a container on the same host, named by itself or by its service.
	s.here = host == "" || thisMachine(host) || slices.ContainsFunc(containers, func(c sighting) bool { return c.answersTo(host) })
	s.marmots = slices.DeleteFunc(slices.Clone(containers), func(c sighting) bool { return !c.isMarmot() || c.answersTo(host) })
	// In a container the names are the container's own, unless it is on the host's network.
	named := slices.ContainsFunc(names, func(n string) bool {
		return strings.EqualFold(n, host) || !contained && slices.ContainsFunc(containers, func(c sighting) bool { return strings.EqualFold(n, c.Host) })
	})
	s.here = s.here || named
	s.beside = s.here || contained && slices.ContainsFunc(s.marmots, func(c sighting) bool {
		return slices.ContainsFunc(c.Addresses, func(a string) bool { return slices.Contains(names, a) })
	})
	if !s.here {
		s.machine = host
		return s
	}
	// On the host's own network a container reaches what the machine itself reaches. Marmot is there when it finds Docker at its own loopback address, or when every container of its image is.
	ip := net.ParseIP(host)
	onHost := named || host == "localhost" || ip != nil && ip.IsLoopback() ||
		len(s.marmots) > 0 && !slices.ContainsFunc(s.marmots, func(c sighting) bool { return !slices.Contains(c.Networks, "host") })
	s.machine, s.contained = "localhost", contained && !onHost
	if !s.contained {
		return s
	}
	s.machine = dockerHost
	for _, c := range s.marmots {
		s.project = cmp.Or(s.project, c.Project)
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

// key names a container on this machine. Two machines may call themselves the same, so one that is not Marmot's own goes by how Marmot reaches it as well, unless that is the name it gives itself.
func (s site) key(c container) string {
	if s.here || strings.EqualFold(s.machine, c.Host) {
		return c.thing()
	}
	return c.thing() + "@" + strings.ToLower(s.machine)
}

// addressLike is a container's name that leads elsewhere once it is used as an address: a domain, an IP address in any of its spellings or the machine itself.
var addressLike = regexp.MustCompile(`(?i)\.|^localhost$|^\d+$|^0x`)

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
	if s.neighbour(c) && !addressLike.MatchString(c.networkName()) {
		out = append(out, address{c.networkName(), inside})
	}
	return slices.Concat(out, open, own, loopback)
}

// covers reports whether a pipeline's address is that port of that container.
func (s site) covers(at address, c container, inside int) bool {
	if at.port == inside && (s.neighbour(c) && c.answersTo(at.host) || s.here && slices.Contains(c.Addresses, at.host)) {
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

// isOwn reports whether an address Marmot itself uses is that container. A service name counts in Marmot's own Compose project only, since every other one may have a service called postgres as well.
func (s site) isOwn(d ownDatabase, at address, c container, inside int, located bool) bool {
	if at.port == inside && c.answersTo(at.host) && s.besideMarmot(c) {
		return true
	}
	if s.project != "" && c.Project != s.project && c.Name != at.host && c.Service == at.host && s.hasNamed(at.host, s.project) {
		return false
	}
	// On another machine a private address says too little, unless the container goes by Marmot's name.
	return s.covers(at, c, inside) || s.here && !located && !d.isDirect(at) && s.mayBe(at, c, inside)
}

// isWhere reports whether Marmot's database, configured as at, says of itself that it answers in this container, and whether that is certain. Docker gives an address once on a machine and again on the next, so the setting has to lead there as well.
func (s site) isWhere(d ownDatabase, at address, c sighting) (is, certain bool) {
	if !slices.Contains(c.Addresses, d.answers.host) {
		return false, false
	}
	// A setting that names another container there names a pooler.
	if s.beside && (d.isDirect(at) || thisMachine(at.host) || s.hasNamed(at.host, "")) || strings.EqualFold(at.host, s.machine) || strings.EqualFold(at.host, c.Host) {
		return true, c.current
	}
	return c.answersTo(at.host) || !d.isDirect(at) && c.opens(at.port), false
}

// hasNamed reports whether a container there answers to a name, in one Compose project or in any.
func (s site) hasNamed(host, project string) bool {
	return s.named[inProject{project, strings.ToLower(host)}]
}

// mayHaveMoved reports whether a container could be Marmot's database although it had another address when it was seen, as after a restart: the database is behind a published port, and this container has that one, or behind a pooler, or it goes by an alias of a network they share, which Docker does not tell.
func (s site) mayHaveMoved(d ownDatabase, at address, c container) bool {
	if d.answers.host == "" || d.faraway {
		return false
	}
	near := s.beside && c.near(d.answers.host)
	if d.isDirect(at) {
		named := !strings.Contains(at.host, ".") && s.nextToMarmot(c) && (c.answersTo(at.host) || !s.hasNamed(at.host, ""))
		return d.direct && !thisMachine(at.host) && (named || near && at.host == d.answers.host)
	}
	if c.opens(at.port) && (s.beside || !thisMachine(at.host)) {
		return true
	}
	// Behind a pooler, which another container there is or which is no container at all.
	return near && (s.hasNamed(at.host, "") || thisMachine(at.host) && !s.open[at.port])
}

// nextToMarmot reports whether a container shares a network with Marmot's own, whatever projects they are of.
func (s site) nextToMarmot(c container) bool {
	return s.neighbour(c) || s.beside && slices.ContainsFunc(s.marmots, func(m sighting) bool {
		return slices.ContainsFunc(m.Networks, func(n string) bool { return !slices.Contains(builtIn, n) && slices.Contains(c.Networks, n) })
	})
}

// near reports whether an address is of the same /16 as one of the container's, as another one on its network is.
func (c container) near(ip string) bool {
	_, network, err := net.ParseCIDR(ip + "/16")
	return err == nil && slices.ContainsFunc(c.Addresses, func(a string) bool { return network.Contains(net.ParseIP(a)) })
}

// opens reports whether the machine passes this port of its own on to the container.
func (c container) opens(outer int) bool {
	return slices.ContainsFunc(c.Ports, func(text string) bool {
		p, ok := parsePort(text)
		return ok && p.outer == outer
	})
}

// ownDatabase is what Marmot's database says of itself.
type ownDatabase struct {
	// answers is where it says it answers, or nothing over a socket.
	answers address
	// direct says that this is the address Marmot dialled, with no published port or pooler in between.
	direct bool
	// faraway says that Marmot dialled an address on the internet, as that of a managed database.
	faraway bool
	name    string
}

func (d ownDatabase) isDirect(at address) bool {
	return d.direct || d.answers.host != "" && (d.answers.host == at.host || thisMachine(d.answers.host))
}

// isCalledLike reports whether a container goes by the name of Marmot's database. Docker does not tell what the databases in a container are called.
func (c container) isCalledLike(database string) bool {
	words := strings.FieldsFunc(strings.ToLower(strings.Join([]string{c.Name, c.Project, c.Service}, " ")), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	// The server's own default says nothing, and nor does a name as short as db or app.
	return len(database) > 3 && database != "postgres" && slices.Contains(words, strings.ToLower(database))
}

// isCalledMarmot reports whether a container goes by Marmot's name.
func (c container) isCalledMarmot() bool {
	return strings.Contains(strings.ToLower(strings.Join([]string{c.Name, c.Project, c.Service}, " ")), "marmot")
}

// besideMarmot reports whether a container was started with a Marmot. That holds on a machine Marmot does not know for its own too, as when the pipeline gives it by its address on the network.
func (s site) besideMarmot(c container) bool {
	return slices.ContainsFunc(s.marmots, func(m sighting) bool {
		if m.Project != "" || c.Project != "" {
			return m.Project == c.Project
		}
		return slices.ContainsFunc(m.Networks, func(n string) bool { return !slices.Contains(builtIn, n) && slices.Contains(c.Networks, n) })
	})
}

// shared are the addresses that networks such as Tailscale give to machines.
var shared = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// mayBe reports whether a private address could be that port of that container. A container cannot tell the address of the machine it is on. Its own address is not in the catalog either, and one that could be any container's hides none.
func (s site) mayBe(at address, c container, inside int) bool {
	ip := net.ParseIP(at.host)
	if ip == nil || !ip.IsPrivate() && !shared.Contains(ip) || net.ParseIP(s.machine) != nil {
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
			out = append(out, address{plain(strings.Trim(host, "[]")), port})
		}
	case settings.Address != "":
		for one := range strings.SplitSeq(text(settings.Address), ",") {
			host, port, err := net.SplitHostPort(strings.TrimSpace(one))
			if n, bad := strconv.Atoi(port); err == nil && bad == nil {
				out = append(out, address{plain(host), n})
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
			out = append(out, address{plain(u.Hostname()), port})
		}
	}
	return out, len(out) > 0
}

// publishers are who makes the sources Marmot knows, as Docker Hub calls them.
var publishers = []string{"library", "apache", "astronomerinc", "clickhouse", "confluentinc", "metabase", "mongodb", "percona", "pgvector", "postgis", "redis", "timescale"}

// isOfficial reports whether an image is one its makers publish. A mirror of it or another's build of the same name is not, and nor is an image that only its variables tell.
func isOfficial(image string, d *recognise.Declaration) bool {
	if d.MatchesImage(image) == 0 {
		return false
	}
	image = strings.TrimPrefix(image, "docker.io/")
	if strings.HasPrefix(image, "mcr.microsoft.com/") {
		return true
	}
	publisher, _, named := strings.Cut(image, "/")
	return !named || strings.Count(image, "/") == 1 && slices.Contains(publishers, publisher)
}

// recogniser is what is known of the core plugins.
type recogniser struct {
	manifest     *install.Manifest
	declarations map[string]*recognise.Declaration
}

// plugin returns the plugin that reads what runs in a container, or "". An image's own name is better evidence than what it was built from: a TimescaleDB is also a PostgreSQL. Two plugins with equal evidence are a doubt, and a doubt is no suggestion. named says that the image's name told.
func (r recogniser) plugin(c container) (id string, named bool) {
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
		return "", false
	}
	return best, most > 1
}

func (r recogniser) isDatabase(id string) bool { return r.category(id) == "database" }

func (r recogniser) isBroker(id string) bool { return r.category(id) == "streaming" }

func (r recogniser) category(id string) string {
	if summary := r.manifest.Plugins[id].Summary; summary != nil {
		return summary.Category
	}
	return ""
}

// helper is a part of a service's or container's name that says it works beside a server, whatever image it was started from.
var helper = regexp.MustCompile(`(^|[-_.])(backup|cron|dump|exporter|init|job|migrat(e|ion|ions|or)|restore|seed)s?([-_.0-9]|$)`)

// serves reports whether a container that publishes nothing is likely to answer on its port. Nothing that Docker shows says so, and what starts from an image may be a worker or a dump, so only a database counts, under its image's own name and not called a helper.
func (r recogniser) serves(c container, id string, named bool) bool {
	return named && r.isDatabase(id) && !helper.MatchString(strings.ToLower(cmp.Or(c.Service, c.networkName())))
}

// rank orders offers by what connecting them brings: answers to queries, then other databases, then the rest, and caches last.
func (r recogniser) rank(id string) int {
	summary := r.manifest.Plugins[id].Summary
	switch {
	case r.declarations[id].Cache:
		return 3
	case summary != nil && summary.SupportsQuery:
		return 0
	case r.isDatabase(id):
		return 1
	}
	return 2
}

// index finds addresses by their port and by their host, so that not every container is held against every address.
type index map[string][]address

func (x index) add(all []address) {
	for _, a := range all {
		port, host := strconv.Itoa(a.port), strings.ToLower(a.host)
		x[":"+port], x[host] = append(x[":"+port], a), append(x[host], a)
	}
}

// near returns the addresses that can lead to a container: those with a port it publishes, and those with a name or address of its own.
func (x index) near(c container) []address {
	service := c.networkName()
	_, short, _ := strings.Cut(service, "_")
	var out []address
	for _, host := range slices.Concat([]string{c.Name, c.Service, service, short}, c.Addresses) {
		out = append(out, x[strings.ToLower(host)]...)
	}
	for _, text := range c.Ports {
		if p, ok := parsePort(text); ok {
			out = append(out, x[":"+strconv.Itoa(p.outer)]...)
		}
	}
	return out
}

// input is all that suggestions are worked out from.
type input struct {
	seen []sighting
	// repositories are those whose files name a source.
	repositories []repository
	pipelines    []pipeline
	ignored      map[string]bool
	// ignoredPlugins are the kinds of source that were ignored, wherever they were.
	ignoredPlugins []string
	// own are the databases Marmot itself runs on.
	own []address
	// contained says that Marmot runs in a container.
	contained bool
	// names are the host name and addresses of the machine, as Marmot sees them.
	names []string
	ownDatabase
}

// plain returns the input with Marmot's own addresses in their one spelling, which is also how Docker writes a container's.
func (in input) plain() input {
	in.own, in.names = slices.Clone(in.own), slices.Clone(in.names)
	for i := range in.own {
		in.own[i].host = plain(in.own[i].host)
	}
	for i := range in.names {
		in.names[i] = plain(in.names[i])
	}
	in.answers.host = plain(in.answers.host)
	return in
}

// isOther reports whether a container is certainly not Marmot's own database, which says that it answers elsewhere.
func (in input) isOther(c sighting) bool {
	ip := net.ParseIP(in.answers.host)
	if ip.To4() == nil || len(c.Addresses) == 0 {
		return false
	}
	// One that answers at the machine's own loopback address is in no container with a network of its own, unless a pooler is in there with it.
	if ip.IsLoopback() {
		return in.direct && !in.contained && !slices.ContainsFunc(in.own, func(a address) bool { return c.opens(a.port) })
	}
	return c.current && !slices.Contains(c.Addresses, in.answers.host)
}

// isOwn reports whether a container is Marmot's own database or may well be. located says that another one is for certain.
func (in input) isOwn(s site, c sighting, port int, located bool) bool {
	if in.isOther(c) {
		// The database of another Marmot is no source either.
		return port == postgresPort && c.isCalledMarmot() && c.Project != s.project && s.besideMarmot(c.container)
	}
	if port == postgresPort && (c.isCalledMarmot() || !located && c.isCalledLike(in.name)) {
		return true
	}
	return slices.ContainsFunc(in.own, func(a address) bool {
		// A program knows the addresses of its machine, so another private one leads to another machine.
		if ip := net.ParseIP(a.host); s.here && !in.contained && len(in.names) > 0 && ip != nil && ip.IsPrivate() && !in.isDirect(a) && !slices.Contains(in.names, a.host) {
			return false
		}
		is, certain := s.isWhere(in.ownDatabase, a, c)
		return certain || is && !located || s.isOwn(in.ownDatabase, a, c.container, port, located) || port == postgresPort && !located && s.mayHaveMoved(in.ownDatabase, a, c.container)
	})
}

// candidate is a container that may be offered. Of those with the same one, a single one is.
type candidate struct {
	container
	plugin, one string
	at          address
}

// numbered is a service that is one of several by its name, such as mongo2.
var numbered = regexp.MustCompile(`^(.*[^-_\d])[-_]?\d+$`)

// oneOf returns what all containers of one source share. The tasks of a Swarm service answer at one address. Several brokers of one image in one project are one cluster, and so are databases that only a number tells apart. Nothing else is: a project may well have two databases, or a Metabase for each customer.
func (r recogniser) oneOf(c container, id string) string {
	if service := c.networkName(); service != c.Name {
		return "container:" + c.Host + "/" + service
	}
	if c.Project == "" {
		return c.thing()
	}
	if r.isBroker(id) {
		return strings.Join([]string{c.Host, c.Project, c.Image}, "\n")
	}
	if m := numbered.FindStringSubmatch(c.Service); m != nil && r.isDatabase(id) {
		return strings.Join([]string{c.Host, c.Project, c.Image, m[1]}, "\n")
	}
	return c.thing()
}

// postgresPort is the port of PostgreSQL and of what is built on it.
const postgresPort = 5432

// publishes reports whether the machine passes a port of the container on.
func (c container) publishes(inside int) bool {
	return slices.ContainsFunc(c.Ports, func(text string) bool {
		p, ok := parsePort(text)
		return ok && p.inside == inside
	})
}

// suggestions works out what to offer: one for each real thing, best first.
func (r recogniser) suggestions(in input) []Suggestion {
	in = in.plain()
	bySchedule := map[string][]sighting{}
	for _, s := range in.seen {
		bySchedule[s.schedule] = append(bySchedule[s.schedule], s)
	}
	endpoints := map[string]string{}
	connected, byPlugin := index{}, map[string]index{}
	hidden := map[string]bool{}
	// known are the plugins that files have nothing to add to: those that are connected, offered already or ignored.
	known := map[string]bool{}
	for _, id := range in.ignoredPlugins {
		known[id] = true
	}
	for _, p := range in.pipelines {
		known[p.plugin] = true
		if readers[p.plugin] != nil {
			if p.schedule != "" {
				endpoints[p.schedule], _ = p.config["host"].(string)
			}
			continue
		}
		d := r.declarations[p.plugin]
		at, known := addressesOf(p, d)
		if byPlugin[p.plugin] == nil {
			byPlugin[p.plugin] = index{}
		}
		connected.add(at)
		byPlugin[p.plugin].add(at)
		// Which of several MongoDBs is connected cannot be told when the pipeline does not say, and offering one again is worse than offering none.
		if d != nil && d.Port != 0 && !known {
			hidden[p.plugin] = true
		}
	}

	sites := map[string]site{}
	// located says that one of the containers is Marmot's database for certain, so that no other has to be left out for doubt.
	located := false
	for schedule, containers := range bySchedule {
		endpoint, ok := endpoints[schedule]
		if !ok {
			continue
		}
		containers = slices.DeleteFunc(containers, func(c sighting) bool { return c.From != "" && c.From != idOf(endpoint) })
		site := newSite(endpoint, containers, in.contained, in.names)
		bySchedule[schedule], sites[schedule] = containers, site
		located = located || slices.ContainsFunc(containers, func(c sighting) bool {
			return slices.ContainsFunc(in.own, func(a address) bool {
				_, certain := site.isWhere(in.ownDatabase, a, c)
				return certain
			})
		})
	}

	offers := map[string]Suggestion{}
	for schedule, site := range sites {
		containers := bySchedule[schedule]
		var found []candidate
		settled := map[string]bool{}
		for _, c := range containers {
			id, named := r.plugin(c.container)
			if id == "" || hidden[id] {
				continue
			}
			// A broker tells its clients where to go on to, most often localhost, and Docker does not show it.
			if id == "kafka" && (site.contained || !site.here && in.contained) {
				continue
			}
			port := r.declarations[id].Port
			// A row from before the plugin was kept in it still tells as much while the container is there.
			if in.ignored[site.key(c.container)] {
				known[id] = true
			}
			k := candidate{container: c.container, plugin: id}
			k.one = r.oneOf(c.container, id)
			if in.ignored[site.key(c.container)] || in.isOwn(site, c, port, located) ||
				slices.ContainsFunc(connected.near(c.container), func(a address) bool { return site.covers(a, c.container, port) }) ||
				slices.ContainsFunc(byPlugin[id].near(c.container), func(a address) bool { return site.mayBe(a, c.container, port) }) {
				settled[k.one] = true
				continue
			}
			at := site.reach(c.container, port)
			if len(at) == 0 || !c.publishes(port) && !r.serves(c.container, id, named) {
				continue
			}
			k.at = at[0]
			found = append(found, k)
		}
		slices.SortFunc(found, func(a, b candidate) int { return cmp.Compare(a.Name, b.Name) })
		for _, k := range found {
			if settled[k.one] {
				continue
			}
			settled[k.one] = true
			key := site.key(k.container)
			s := Suggestion{ID: idOf(key), key: key, PluginID: k.plugin, Name: k.plugin, Address: k.at.String(), Config: r.declarations[k.plugin].Settings.For(k.at.host, k.at.port), Seen: Seen{Kind: "container", Name: k.Name, Host: k.Host}}
			if user := k.user(); user != "" {
				s.Config["user"] = user
			}
			if !isOfficial(k.Image, r.declarations[k.plugin]) {
				s.Seen.Image = k.Image
			}
			if summary := r.manifest.Plugins[k.plugin].Summary; summary != nil {
				s.Name, s.Icon = summary.Name, summary.Icon
			}
			s.rank = r.rank(k.plugin)
			// Two pipelines may read one Docker host, and then the address that sorts first stands, so that the list does not flicker.
			if other, seen := offers[s.ID]; !seen || s.Address < other.Address {
				offers[s.ID] = s
			}
		}
	}

	out := make([]Suggestion, 0, len(offers))
	for _, s := range offers {
		out, known[s.PluginID] = append(out, s), true
	}
	out = append(out, r.fromFiles(in, known)...)
	slices.SortFunc(out, func(a, b Suggestion) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.Seen.Others, a.Seen.Others), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Seen.Name, b.Seen.Name), cmp.Compare(a.Seen.Host, b.Seen.Host))
	})
	return out
}

// idOf names a thing in an address without repeating what it is called.
func idOf(thing string) string {
	sum := sha256.Sum256([]byte(thing))
	return hex.EncodeToString(sum[:8])
}
