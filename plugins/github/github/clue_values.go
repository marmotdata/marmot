package github

import (
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// The kinds of clue discovery leaves on a repository, each named by what its value is.
const (
	clueFile      = "file"
	clueImage     = "image"
	cluePort      = "port"
	clueURL       = "url"
	clueEnv       = "env"
	clueDriver    = "driver"
	clueChart     = "chart"
	clueDbt       = "dbt_project"
	clueAdapter   = "dbt_adapter"
	clueProvider  = "terraform_provider"
	clueResource  = "terraform_resource"
	maxClueLength = 200
)

// clue is one small fact found in a config file that may point at another source. Everything in it was written by whoever writes to the repository, so it is held to the pattern of its kind and never to more.
type clue struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
	// SeenIn is the path of the file, or only its name when the path holds anything unusual.
	SeenIn string `json:"seen_in"`
}

// cluePatterns is what the value of each kind may look like: none lets a space, a quote, a control character or a user name and password through.
var cluePatterns = map[string]*regexp.Regexp{
	clueFile:     regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,60}$`),
	clueImage:    regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5}/)?[a-z0-9._/-]*$`),
	cluePort:     regexp.MustCompile(`^[0-9]{1,5}:[0-9]{1,5}/(?:tcp|udp)$`),
	clueURL:      regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,29}://(?:[A-Za-z0-9][A-Za-z0-9._-]*(?::[0-9]{1,5})?(?:/[A-Za-z0-9_-]+)?)?$`),
	clueEnv:      regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,60}$`),
	clueDriver:   regexp.MustCompile(`^[a-z@][a-zA-Z0-9@._/-]{1,80}$`),
	clueChart:    regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,52}$`),
	clueDbt:      regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,60}$`),
	clueAdapter:  regexp.MustCompile(`^[a-z][a-z0-9_-]{1,29}$`),
	clueProvider: regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`),
	clueResource: regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`),
}

var cleanPath = regexp.MustCompile(`^[A-Za-z0-9._@+-]+(?:/[A-Za-z0-9._@+-]+)*$`)

// allowed reports whether a clue may leave the plugin. It is asked of every clue, also of those read back from the cache.
func (c clue) allowed() bool {
	p := cluePatterns[c.Kind]
	return p != nil && len(c.Value) <= maxClueLength && p.MatchString(c.Value) && !mayBeSecret(c.Value) &&
		len(c.SeenIn) <= maxClueLength && cleanPath.MatchString(c.SeenIn) && !mayBeSecret(c.SeenIn)
}

var (
	// secretPrefix is how well-known credentials start.
	secretPrefix = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:gh[pousr]_|github_pat_|glpat-|(?:sk|pk|rk)[-_](?:live|test|ant|proj|or)[-_]|sk-[a-z0-9]{16}|xox[a-z]-|xapp-|(?-i:A[KS]IA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{10}|eyJ[A-Za-z0-9_-]{10})|hf_[a-z0-9]{10}|npm_[a-z0-9]{10}|pypi-[a-z0-9_-]{16}|dop_v1_|shp(?:at|ss|ca|pa)_|dapi[0-9a-f]{16}|dckr_pat_|atatt|ya29\.|sg\.[a-z0-9_-]{16}|hv[sb]\.|lin_api_|glsa_|nrak-|pul-[0-9a-f]{16}|dt0c01)`)
	uuidPattern  = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	hexRun       = regexp.MustCompile(`(?i)[0-9a-f]{20,}`)
	letterRun    = regexp.MustCompile(`[a-z]{24,}|[A-Z]{24,}`)
	// tokenRun is as long a piece as a token may be, dashes and underscores included, since many hold them.
	tokenRun = regexp.MustCompile(`[A-Za-z0-9_-]{12,}`)
)

// mayBeSecret reports whether a value has the look of a credential: a known prefix, a UUID, a long hexadecimal number, a long word without a break, or characters that change between capitals, small letters and digits more often than in any name. It errs towards dropping a clue. A password that is a plain word cannot be told from a name.
func mayBeSecret(s string) bool {
	if secretPrefix.MatchString(s) || uuidPattern.MatchString(s) || hexRun.MatchString(s) || letterRun.MatchString(s) {
		return true
	}
	for _, run := range tokenRun.FindAllString(s, -1) {
		upper, changes := false, 0
		for i := range len(run) {
			upper = upper || isUpper(run[i])
			if i == 0 || isBreak(run[i]) || isBreak(run[i-1]) {
				continue
			}
			// A capital followed by a small letter begins a word, which is no change.
			if isDigit(run[i]) != isDigit(run[i-1]) || (isUpper(run[i]) && !isUpper(run[i-1])) {
				changes++
			}
		}
		if (upper && changes >= 4) || (changes >= 6 && len(run) >= 16) {
			return true
		}
	}
	return false
}

func isUpper(b byte) bool { return b >= 'A' && b <= 'Z' }
func isBreak(b byte) bool { return b == '-' || b == '_' }
func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// placeholders are hosts an example file names that stand for no host.
var placeholders = regexp.MustCompile(`(?:^|[._-])(?:example|your|changeme|placeholder|hostname|xxx+)(?:$|[._-])|^(?:my|host|server|domain)\.|\.(?:invalid|test)$`)

// cleanHost returns host as an address worth keeping, or "" when it is a placeholder, a bare word that could as well be part of a password, or no host at all.
func cleanHost(host string) string {
	if mayBeSecret(host) {
		return ""
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || host == "host.docker.internal" {
		return host
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4() && !ip.IsUnspecified() {
			return host
		}
		return ""
	}
	if len(host) > 150 || !hostName.MatchString(host) || placeholders.MatchString(host) {
		return ""
	}
	return host
}

// hostName is a name of at least two labels whose last one is a word, as a top-level domain is.
var hostName = regexp.MustCompile(`^(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}$`)

func cleanPort(port string) string {
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || len(port) > 5 {
		return ""
	}
	return port
}

var urlScheme = regexp.MustCompile(`^(?:jdbc:)?([a-z][a-z0-9.-]{1,29})(?:\+[a-z0-9]{1,20})?://`)

// dataSchemes are the schemes of addresses worth telling of. Any other word before :// is dropped, as anything may be written in an example file.
var dataSchemes = words(`postgres postgresql pgsql mysql mysql2 mariadb mongodb redis rediss valkey sqlserver mssql oracle snowflake bigquery redshift databricks spark hive
	impala presto trino athena clickhouse clickhouses ch duckdb cassandra scylla neo4j neo4js bolt couchbase couchdb cockroachdb crdb db2 vertica teradata druid pinot influxdb
	elasticsearch opensearch kafka pulsar nats amqp amqps mqtt mqtts s3 s3a gs gcs abfs abfss wasb wasbs hdfs sftp ftp ftps ldap ldaps http https`)

// addressOf reduces a URL to its scheme and host, such as postgres://db.acme.com:5432. The host is left out, and only the scheme kept, whenever it cannot be told for certain from a password written without escaping.
func addressOf(raw string) string {
	m := urlScheme.FindStringSubmatch(raw)
	if m == nil || !dataSchemes[m[1]] {
		return ""
	}
	scheme, rest := m[1]+"://", raw[len(m[0]):]
	end := strings.IndexAny(rest, "/?#;,")
	if end < 0 {
		end = len(rest)
	}
	authority, after := rest[:end], rest[end:]
	// A password holding a slash or a hash ends the authority early, and what is left of the @ is then no host.
	if strings.Contains(after, "@") || strings.Contains(after, "host=") {
		return scheme
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
		// With neither a port nor a path after it this may be the end of a password with an @ in it, whose host was left out.
		if strings.Trim(after, "/") == "" && !strings.Contains(authority, ":") {
			return scheme
		}
	}
	host, port := authority, ""
	if h, p, err := net.SplitHostPort(authority); err == nil {
		// A user and a password without a host read as a host and a port, so what follows the colon must be a port.
		if host, port = h, cleanPort(p); port == "" {
			return scheme
		}
		port = ":" + port
	}
	if host = cleanHost(host); host == "" {
		return scheme
	}
	return scheme + host + port
}

var (
	// composeDefault is a variable with a default, ${TAG:-16}, and composeVariable one without.
	composeDefault  = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*:?-([^${}]*)\}`)
	composeVariable = regexp.MustCompile(`\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)
)

// imageName is an image reference without its tag and digest, as those say nothing about what the image is, or "" when a variable stands in the name.
func imageName(ref string) string {
	ref = composeDefault.ReplaceAllString(strings.TrimSpace(ref), "$1")
	ref = composeVariable.ReplaceAllString(ref, "$")
	ref, digest, found := strings.Cut(ref, "@")
	if found && !strings.HasPrefix(digest, "sha256:") {
		return ""
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}

// publishedPort is a Compose port as the Docker plugin writes one, 5433:5432/tcp, or "" when it is not published on a port that is known.
func publishedPort(short string) string {
	short = composeDefault.ReplaceAllString(short, "$1")
	short, protocol, found := strings.Cut(short, "/")
	if !found {
		protocol = "tcp"
	}
	parts := strings.Split(short, ":")
	if len(parts) < 2 {
		return ""
	}
	host, container := cleanPort(parts[len(parts)-2]), cleanPort(parts[len(parts)-1])
	if host == "" || container == "" {
		return ""
	}
	return host + ":" + container + "/" + protocol
}
