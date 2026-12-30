// Package dockerproxy is a small filter in front of the Docker socket. It passes a fixed list of calls and refuses the rest, so that nothing else in Marmot has to touch the socket.
package dockerproxy

import (
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Level says which calls pass. Creating a container is in no level, because whoever can create one can create one that owns the host.
type Level string

const (
	// LevelCatalog is what the catalog needs and no more: no logs, and of labels only the values that are stored.
	LevelCatalog   Level = "catalog"
	LevelRead      Level = "read"
	LevelLifecycle Level = "lifecycle"
)

const (
	// version starts at 1.40, the oldest API current Docker serves, because older ones read request options from other places.
	version   = `(?:/v1\.[4-9][0-9])?`
	container = `[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}`

	yes    = `1|true`
	yesNo  = `0|1|false|true`
	when   = `[0-9]{1,10}(?:\.[0-9]{1,9})?`
	filter = `\{[ -~]{0,1000}\}`
	// watched is a filter by type and event, which the plugin uses. Any other would tell whether a label has a certain value.
	watched  = `\{(?:"(?:type|event)":\["[a-z_]+"(?:,"[a-z_]+")*\](?:,"(?:type|event)":\["[a-z_]+"(?:,"[a-z_]+")*\])?)?\}`
	seconds  = `[0-9]{1,2}|[1-5][0-9]{2}`
	maxQuery = 4 << 10
)

// passes holds the levels whose calls pass at each level.
var passes = map[Level][]Level{
	LevelCatalog:   {LevelCatalog},
	LevelRead:      {LevelCatalog, LevelRead},
	LevelLifecycle: {LevelCatalog, LevelRead, LevelLifecycle},
}

// key is one query key a call may carry, with the values it may have.
type key struct {
	name   string
	value  *regexp.Regexp
	needed bool
}

type route struct {
	method string
	path   *regexp.Regexp
	level  Level
	limit  time.Duration
	answer answer
	keys   []key
	// catalog is what the values of these keys are held to as well at the level catalog.
	catalog map[string]*regexp.Regexp
	// held marks a call that stays open for minutes, which has a small limit of its own so that it cannot keep the others out.
	held bool
}

func allow(level Level, method, pattern string, limit time.Duration, a answer, keys ...key) route {
	return route{method: method, path: whole(version + pattern), level: level, limit: limit, answer: a, keys: keys}
}

func hold(rt route) route {
	rt.held = true
	return rt
}

// narrow holds the values of one key to a narrower form at the level catalog.
func narrow(rt route, name, value string) route {
	rt.catalog = map[string]*regexp.Regexp{name: whole(value)}
	return rt
}

func whole(pattern string) *regexp.Regexp { return regexp.MustCompile(`\A(?:` + pattern + `)\z`) }

func may(name, value string) key  { return key{name, whole(value), false} }
func must(name, value string) key { return key{name, whole(value), true} }

// routes is everything that passes. The "details" key of logs is left out on purpose: it adds environment values to every line when the log driver is set to carry them.
var routes = []route{
	allow(LevelCatalog, "GET", `/version`, 10*time.Second, only[versionInfo]),
	allow(LevelCatalog, "GET", `/info`, 30*time.Second, only[hostInfo]),
	allow(LevelCatalog, "GET", `/containers/json`, 30*time.Second, only[[]containerSummary], may("all", yesNo)),
	allow(LevelCatalog, "GET", `/containers/`+container+`/json`, 30*time.Second, only[containerDetail]),
	allow(LevelRead, "GET", `/containers/`+container+`/logs`, 30*time.Second, logs, must("tail", `[1-9][0-9]{0,2}`), may("stdout", yes), may("stderr", yes), may("since", when)),
	allow(LevelCatalog, "GET", `/containers/`+container+`/stats`, 30*time.Second, only[containerStats], must("stream", `0|false`)),
	allow(LevelCatalog, "GET", `/images/json`, 30*time.Second, only[[]imageSummary]),
	allow(LevelCatalog, "GET", `/networks`, 30*time.Second, only[[]network]),
	allow(LevelCatalog, "GET", `/volumes`, 30*time.Second, only[volumes]),
	narrow(hold(allow(LevelCatalog, "GET", `/events`, 5*time.Minute, events, may("since", when), may("until", when), may("filters", filter))), "filters", watched),

	allow(LevelLifecycle, "POST", `/containers/`+container+`/restart`, 11*time.Minute, done, may("t", seconds)),
	allow(LevelLifecycle, "POST", `/containers/`+container+`/stop`, 11*time.Minute, done, may("t", seconds)),
	allow(LevelLifecycle, "POST", `/containers/`+container+`/start`, time.Minute, done),
}

// match finds the route of a request line and the address to ask Docker for, which is built from what was matched and never copied. It works on the raw target, so an escaped path never passes and cannot mean something else to Docker.
func match(level Level, method, target string) (*route, *url.URL, error) {
	rawPath, rawQuery, _ := strings.Cut(target, "?")
	if rawPath != path.Clean(rawPath) {
		return nil, nil, errors.New("the path is not in its plain form")
	}
	for i := range routes {
		rt := &routes[i]
		if rt.method != method || !rt.path.MatchString(rawPath) || !slices.Contains(passes[level], rt.level) {
			continue
		}
		query, err := rt.query(level, rawQuery)
		if err != nil {
			return nil, nil, err
		}
		return rt, &url.URL{Scheme: "http", Host: "docker", Path: rawPath, RawQuery: query}, nil
	}
	return nil, nil, errors.New("the call is not on the list")
}

func (rt *route) query(level Level, raw string) (string, error) {
	if len(raw) > maxQuery {
		return "", errors.New("the query is too long")
	}
	given, err := url.ParseQuery(raw)
	if err != nil {
		return "", errors.New("the query cannot be read")
	}
	known := 0
	for _, k := range rt.keys {
		values, ok := given[k.name]
		if !ok {
			if k.needed {
				return "", errors.New("the query lacks " + k.name)
			}
			continue
		}
		if len(values) != 1 || !k.value.MatchString(values[0]) {
			return "", errors.New("the query has a value that is not allowed for " + k.name)
		}
		if held := rt.catalog[k.name]; level == LevelCatalog && held != nil && !held.MatchString(values[0]) {
			return "", errors.New("the query has a value that is not allowed for " + k.name)
		}
		known++
	}
	if known != len(given) {
		return "", errors.New("the query has a key that is not on the list")
	}
	return given.Encode(), nil
}
