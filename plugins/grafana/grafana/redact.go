package grafana

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// The redactor and text helpers below are the kubernetes plugin's, from
// its pod_logs read. They are copied rather than imported: they are
// unexported there, and importing that module would pull client-go into
// this plugin. Keep the two in step when either changes.

// redactor replaces what looks like a credential in log lines. It keeps
// state across lines only for PEM blocks, whose body spans several, so a
// stream's lines go through one redactor oldest first. It is a best effort
// over common shapes, not a guarantee: logs stay untrusted and are read
// by people with access to Grafana anyway, and the aim is that a secret a
// workload printed by mistake does not travel on to Marmot.
type redactor struct {
	inPEM bool
}

const redactedMark = "[REDACTED]"

var (
	pemBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	pemEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	// Each pattern keeps its first group, the label, and replaces the rest.
	redactions = []*regexp.Regexp{
		// Authorization headers, whatever the scheme, to the end of the
		// quoted value or the line.
		regexp.MustCompile(`(?i)(authorization"?\s*[:=]\s*"?)[^"\r\n]+`),
		regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9\-._~+/]+=*`),
		// JSON and YAML style "password": "value".
		regexp.MustCompile(`(?i)("[a-z0-9_\-]*(?:password|passwd|secret|token|api_?key|access_?key)[a-z0-9_\-]*"\s*:\s*")[^"]*`),
		// key=value and key: value, unquoted or quoted.
		regexp.MustCompile(`(?i)(\b[a-z0-9_\-]*(?:password|passwd|pwd|secret|token|api_?key|access_?key)[a-z0-9_\-]*\s*[=:]\s*"?)[^\s"&,;]+`),
		regexp.MustCompile(`(?i)(aws_secret_access_key\s*[=:]\s*"?)[A-Za-z0-9/+=]+`),
	}
	awsKeyID = regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)
	jwt      = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{4,}\.[A-Za-z0-9_\-]{4,}\.[A-Za-z0-9_\-]{4,}`)
)

// line redacts one line and reports whether anything was replaced.
func (r *redactor) line(s string) (string, bool) {
	if r.inPEM {
		if pemEnd.MatchString(s) {
			r.inPEM = false
		}
		return redactedMark, true
	}
	if loc := pemBegin.FindStringIndex(s); loc != nil {
		r.inPEM = !pemEnd.MatchString(s[loc[1]:])
		return s[:loc[0]] + redactedMark, true
	}
	out := s
	for _, re := range redactions {
		out = re.ReplaceAllString(out, "${1}"+redactedMark)
	}
	out = awsKeyID.ReplaceAllString(out, redactedMark)
	out = jwt.ReplaceAllString(out, redactedMark)
	return out, out != s
}

// cleanText redacts one free-standing piece of text, such as an alert
// annotation, strips control characters and caps it at n bytes. It
// reports whether anything was redacted or cut.
func cleanText(s string, n int) (out string, redacted, cut bool) {
	// Cut generously first, so the redactor never scans an unbounded
	// string, but still sees a secret that straddles the final cut.
	scan := capText(s, 4*n)
	cut = len(scan) < len(s)
	// Annotations are often several lines; keep the words apart once
	// stripControl drops the breaks.
	scan = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(scan)
	var r redactor
	out, redacted = r.line(scan)
	out = stripControl(out)
	cut = cut || len(out) > n
	return capText(out, n), redacted, cut
}

// stripControl drops control characters other than tab, such as terminal
// escapes, which could restyle or hide text where the line is shown.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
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
