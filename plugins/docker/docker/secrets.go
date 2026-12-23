package docker

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// The rule about secrets is to read less: values of environment variables, commands and driver options never leave this package, and of labels only the values below do. The redactor is for the few texts a person needs to read whatever they hold: log lines, error texts and what a health check printed.

const redactedMark = "[REDACTED]"

// envNames returns the sorted names of environment variables. Nothing else reads Config.Env, so no value goes any further.
func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, e := range env {
		if name, _, _ := strings.Cut(e, "="); name != "" {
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

// redactor replaces what looks like a credential. It keeps state across lines only for private keys, whose body spans several. It is a best effort over common shapes and no guarantee, which the README says.
type redactor struct {
	inKey bool
}

var (
	keyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	keyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	// Each pattern keeps its first group, the label, and replaces the rest.
	redactions = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(authorization"?\s*[:=]\s*"?)[^"\r\n]+`),
		regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9\-._~+/]{8,}=*`),
		regexp.MustCompile(`(?i)("[a-z0-9_.\-]*(?:password|passwd|passphrase|secret|token|api_?key|access_?key|private_?key)[a-z0-9_.\-]*"\s*:\s*")(?:[^"\\]|\\.)*`),
		regexp.MustCompile(`(?i)(\b[a-z0-9_.\-]*(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)[a-z0-9_.\-]*\s*[=:]\s*)(?:"[^"]*"?|'[^']*'?|[^\s"'&,;]+)`),
	}
	// addressPassword is the password in an address, such as postgres://app:secret@db, or a token alone before the @.
	addressPassword = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://(?:[^\s:/@"']*:)?)[^\s/@"']+@`)
	// tokens are credentials that name themselves by how they begin.
	tokens = regexp.MustCompile(`\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[A-Za-z0-9_\-]{4,}\.[A-Za-z0-9_\-]{4,}\.[A-Za-z0-9_\-]{4,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_\-]{16,}|xox[abprs]-[A-Za-z0-9\-]{10,}|sk-[A-Za-z0-9_\-]{20,})`)
)

// line redacts one line and reports whether anything was replaced. ended says the line closed a private key that began before the first line seen, so every line before it was part of the key.
func (r *redactor) line(s string) (out string, changed, ended bool) {
	if r.inKey {
		r.inKey = !keyEnd.MatchString(s)
		return redactedMark, true, false
	}
	if loc := keyBegin.FindStringIndex(s); loc != nil {
		r.inKey = !keyEnd.MatchString(s[loc[1]:])
		return redactedMark, true, false
	}
	if keyEnd.MatchString(s) {
		return redactedMark, true, true
	}
	out = addressPassword.ReplaceAllString(s, "${1}"+redactedMark+"@")
	for _, re := range redactions {
		out = re.ReplaceAllString(out, "${1}"+redactedMark)
	}
	out = tokens.ReplaceAllString(out, redactedMark)
	return out, out != s, false
}

// redact redacts a short text of one or more lines.
func redact(s string) string {
	var r redactor
	lines := strings.Split(s, "\n")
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

// cleanText makes a text from the daemon or a container fit to show: redacted, without control characters and at most n bytes.
func cleanText(s string, n int) string {
	return capText(stripControl(redact(s)), n)
}

// withoutCommand takes a command out of a text that repeats it, as Docker's own errors do, because commands are where people put passwords.
func withoutCommand(s string, command []string) string {
	var parts []string
	for _, arg := range command {
		if len(arg) >= 4 {
			parts = append(parts, arg)
		}
		for _, word := range strings.Fields(arg) {
			if word = strings.Trim(word, `"'`); len(word) >= 8 {
				parts = append(parts, word)
			}
		}
	}
	// Longest first, so a part never breaks up a longer one that holds it.
	slices.SortFunc(parts, func(a, b string) int { return len(b) - len(a) })
	for _, p := range parts {
		s = strings.ReplaceAll(s, p, "[command]")
	}
	return s
}

// stripControl drops control characters other than tab and newline, such as terminal escapes, and the invisible ones that reorder text, which could hide or restyle it where it is shown.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n':
			return r
		case r < 0x20, r >= 0x7f && r < 0xa0, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x2069, r == 0xfeff:
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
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
