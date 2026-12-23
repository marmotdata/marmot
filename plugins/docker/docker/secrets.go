package docker

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// The rule about secrets is to read less: values of environment variables, commands and driver options never leave this package, and of labels only the values below do. Docker's error texts quote commands and options, so a fixed reason stands in for them. The redactor is for the one text a person needs to read whatever it holds, log lines, and for the values of shown labels.

const redactedMark = "[REDACTED]"

// envName is the shape of a variable's name. A key pasted into an env file leaves lines that Docker takes for variables, and this keeps most of them out.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-]*$`)

// envNames returns the sorted names of environment variables. Nothing else reads Config.Env, so no value goes any further.
func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, e := range env {
		// A value that is only a sign is the padding of base64 text.
		if name, value, _ := strings.Cut(e, "="); envName.MatchString(name) && value != "=" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

const (
	labelProject     = "com.docker.compose.project"
	labelService     = "com.docker.compose.service"
	labelWorkingDir  = "com.docker.compose.project.working_dir"
	labelConfigFiles = "com.docker.compose.project.config_files"
	labelDependsOn   = "com.docker.compose.depends_on"
	labelOneOff      = "com.docker.compose.oneoff"
	labelImageSource = "org.opencontainers.image.source"
	labelWatchtower  = "com.centurylinklabs.watchtower"
	labelWatched     = "com.centurylinklabs.watchtower.enable"
	labelUnraid      = "net.unraid.docker.managed"
)

// shownLabels are the labels whose values are stored without being asked for: each has a fixed meaning that is not a secret.
var shownLabels = []string{
	labelProject, labelService, labelWorkingDir, labelConfigFiles, labelDependsOn, labelOneOff,
	labelImageSource, "org.opencontainers.image.version", "org.opencontainers.image.revision", "org.opencontainers.image.title", "org.opencontainers.image.url",
	labelWatchtower, labelWatched, labelUnraid, "marmot.tools",
}

// splitLabels returns the labels whose values may be stored and the names of all others. Values still pass the redactor, since a source address can carry a build token. A label without a value is its name only.
func splitLabels(labels map[string]string, extra []string) (map[string]string, []string) {
	shown := map[string]string{}
	var names []string
	for k, v := range labels {
		if v != "" && (slices.Contains(shownLabels, k) || slices.Contains(extra, k)) {
			shown[k] = redact(v)
		} else {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return shown, names
}

// redactor replaces what looks like a credential. It keeps state across lines only for private keys, whose body spans several. It is a best effort over common shapes and no guarantee, which the README says. Where a value's end is unclear it takes too much rather than too little.
type redactor struct {
	inKey bool
}

const (
	// hiddenName is a name that says its value is secret. The short words count only as a whole part of a name, so compass and bypass do not.
	hiddenName = `(?:[a-z0-9_.\-]*(?:password|passwd|passphrase|pwd|secret|token|credential|session[_\-]?id|(?:db|root|admin|user|sql|smtp)(?:pass|pw)|(?:api|access|private|jwt|encryption|signing|auth|master|account|pre-?shared|pass)[_\-]?key)[a-z0-9_.\-]*|(?:[a-z0-9_.\-]*[_.\-])?(?:pass|pw|psk)|[a-z0-9]*(?-i:Pass)|(?:api|access|private|encryption) key)`
	// quoted is a list, an object or a quoted text. A quote that is itself escaped ends nowhere certain, so the rest of the line goes.
	quoted = `\\+["'].*|\[[^\]]*\]?|\{[^}]*\}?|"(?:[^"\\]|\\.)*"?|'(?:[^'\\]|\\.)*'?`
	// hiddenValue takes everything up to a space, and after a closing quote what is stuck to it.
	hiddenValue = `((?:` + quoted + `)[^\s,;&)}\]]*|\S+)`
	assigned    = `\s*(?:=>|[:=]+)\s*`
)

var (
	keyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	keyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	// keyText is a line that can be inside a private key: a single word, a header such as Proc-Type, or anything with a long run of base64, whatever a logger wrote before it.
	keyText = regexp.MustCompile(`^\s*\S*\s*$|^\s*[A-Za-z\-]+: |[A-Za-z0-9+/=]{40}`)
	// Each pattern keeps its first group, the label, and replaces its second.
	redactions = []*regexp.Regexp{
		regexp.MustCompile(`(?i)((?:authorization|cookie)` + assigned + `)(.+)`),
		regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9\-._~+/]{8,}=*)`),
		// After a quoted name, as in JSON, a value without quotes ends at the next comma or bracket.
		regexp.MustCompile(`(?i)(\b(?:` + hiddenName + `|authorization|(?:set-)?cookie|auth)\\*["']` + assigned + `)(` + quoted + `|[^\s,}\]]+)`),
		regexp.MustCompile(`(?i)("(?:name|key)"\s*:\s*"` + hiddenName + `"\s*,\s*"value"\s*:\s*)(` + quoted + `)`),
		regexp.MustCompile(`(?i)(\b` + hiddenName + assigned + `)` + hiddenValue),
		regexp.MustCompile(`(?i)((?:^|\s)(?:--?` + hiddenName + `|requirepass)\s+)` + hiddenValue),
		regexp.MustCompile(`(?i)(\b(?:password|identified\s+by)\s+)('(?:[^'\\]|\\.)*'?)`),
		regexp.MustCompile(`(?i)(<` + hiddenName + `(?:\s[^>]*)?>)([^<]+)`),
		regexp.MustCompile(`(?i)([?&](?:sig|signature|x-amz-signature|x-amz-credential|x-goog-signature)=)([^&\s"']+)`),
		regexp.MustCompile(`(?i)([?&](?:key|code)=)([^&\s"']{5,})`),
		regexp.MustCompile(`(?i)(hooks\.slack\.com/[a-z]+/|discord(?:app)?\.com/api/webhooks/)([^\s"']+)`),
		// The password in an address, such as postgres://app:secret@db, or a token alone before the @. A password can hold an @ or a slash, so it ends at the last @.
		regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@"']*:)([^\s"']+)@`),
		regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://)([^\s:/@"']+)@`),
	}
	// harmless values say something about a credential without being one, and hiding them hides the fault: (using password: NO), "token": null.
	harmless = regexp.MustCompile(`(?i)^\W*(?:null|nil|true|false|none|yes|no|missing|invalid|expired|required)\W*$|^\W{0,2}$|^\[REDACTED\]$`)
	// port is what looks like a password in http://vite:5173/@vite/client.
	port = regexp.MustCompile(`^[0-9]{2,5}/$`)
	// counts and files are names whose value is a number of tokens or the place of a secret.
	counts     = regexp.MustCompile(`(?i)tokens\\*["']?` + assigned + `$`)
	files      = regexp.MustCompile(`(?i)[_.\-](?:file|path|dir)\\*["']?` + assigned + `$`)
	number     = regexp.MustCompile(`^[0-9.]+\W?$`)
	pathOnDisk = regexp.MustCompile(`^["']?/[\w./\-]+["']?\W?$`)
	// tokens are credentials that name themselves by how they begin.
	tokens = regexp.MustCompile(`(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|glpat-[\w\-]{16,}|dckr_[a-z]+_[\w\-]{16,}|tskey-[\w\-]{16,}|xox[abprs]-[A-Za-z0-9\-]{10,}|xapp-[A-Za-z0-9\-]{10,}|pypi-[\w\-]{20,}|AIza[\w\-]{30,}|AGE-SECRET-KEY-1[A-Z0-9]{20,}|[sr]k_(?:live|test)_[A-Za-z0-9]{16,}` +
		`|\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[\w\-]{4,}\.[\w\-]{4,}\.[\w\-]{4,}|eyJ[\w\-+/]{40,}=*|gsk_\w{20,}|glrt-[\w\-]{16,}|shp[a-z]{2}_\w{20,}|dop_v1_\w{20,}|ya29\.[\w\-]{20,}|GOCSPX-[\w\-]{16,}|nvapi-[\w\-]{20,}|ntn_\w{20,}|tk_[a-z0-9]{29}\b|sk-[\w\-]{20,}|npm_[A-Za-z0-9]{20,}|hf_[A-Za-z0-9]{20,}|hv[sbr]\.[\w\-]{20,}|SG\.[\w\-]{16,}\.[\w\-]{16,})|[0-9]{8,10}:[\w\-]{35}\b)`)
)

// line redacts one line and reports whether anything was replaced. ended says the line closed a private key that began before the first line seen, so every line before it was part of the key.
func (r *redactor) line(s string) (out string, changed, ended bool) {
	if r.inKey && (keyText.MatchString(s) || keyEnd.MatchString(s)) {
		r.inKey = !keyEnd.MatchString(s)
		return redactedMark, true, false
	}
	r.inKey = false
	if loc := keyBegin.FindStringIndex(s); loc != nil {
		r.inKey = !keyEnd.MatchString(s[loc[1]:])
		return redactedMark, true, false
	}
	if keyEnd.MatchString(s) {
		return redactedMark, true, true
	}
	out = s
	for _, re := range redactions {
		out = replaceValues(re, out)
	}
	out = tokens.ReplaceAllString(out, redactedMark)
	return out, out != s, false
}

// replaceValues puts the mark in place of each match's second group, unless the value is harmless.
func replaceValues(re *regexp.Regexp, s string) string {
	var out strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		name, value := s[m[2]:m[3]], s[m[4]:m[5]]
		if harmless.MatchString(value) || (port.MatchString(value) && strings.Contains(name, "://")) || (counts.MatchString(name) && number.MatchString(value)) || (files.MatchString(name) && pathOnDisk.MatchString(value)) {
			continue
		}
		out.WriteString(s[last:m[4]] + redactedMark)
		last = m[5]
	}
	return out.String() + s[last:]
}

// redact makes a short text of one or more lines plain and redacts it.
func redact(s string) string {
	var r redactor
	lines := strings.Split(plainText(s), "\n")
	for i := range lines {
		clean, _, ended := r.line(lines[i])
		lines[i] = clean
		if ended {
			for j := range i {
				lines[j] = redactedMark
			}
		}
	}
	return strings.Join(lines, "\n")
}

// startErrors are the reasons that stand in for Docker's error of a container that did not start. Docker's text quotes the container's settings, whole, split or escaped, so no replacing of known values makes it safe. marmot docker-proxy sends the same reasons already.
var startErrors = []struct{ part, reason string }{
	{"port is already allocated", "a port it publishes is already in use"},
	{"address already in use", "a port it publishes is already in use"},
	{"unable to find user", "its user does not exist in the image"},
	{"unable to find group", "its group does not exist in the image"},
	{"exec: ", "its command could not be run"},
	{"error mounting", "a mount failed"},
	{"failed to mount", "a mount failed"},
}

func startError(text string) string {
	if text == "" {
		return ""
	}
	for _, e := range startErrors {
		if text == e.reason || strings.Contains(text, e.part) {
			return e.reason
		}
	}
	return "Docker reported an error: run docker inspect on the host to read it"
}

// escapes are whole terminal sequences: colours and cursor moves, titles and links, and the short ones.
var escapes = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[ -/]*[0-~]`)

// plainText drops terminal sequences, control characters other than tab and newline, and the invisible ones that reorder text. It runs before the redactor, which a colour in the middle of a name would blind.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n':
			return r
		case r == '\r':
			return ' '
		case r < 0x20, r >= 0x7f && r < 0xa0, r == 0xad, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x2069, r == 0xfeff:
			return -1
		}
		return r
	}, escapes.ReplaceAllString(strings.ToValidUTF8(s, ""), ""))
}

// capText cuts s to at most n bytes on a character boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
