package llm

import (
	"errors"
	"regexp"
	"strings"
)

// ErrLooksLikeSecret is matched by every *SecretError.
var ErrLooksLikeSecret = errors.New("the text looks like it holds a credential")

// SecretError is returned for text a person wrote that looks like it holds a credential. Marmot never sends a credential to a model, so the text is refused and the person is told where credentials belong.
type SecretError struct {
	// Kind names what was recognised, such as "an AWS access key"; it never holds the value.
	Kind string
}

func (e *SecretError) Error() string {
	return "this looks like it contains " + e.Kind + ". Marmot never sends credentials to a language model: remove it and keep credentials in a connection's settings, where they are stored encrypted"
}

// Is makes errors.Is(err, ErrLooksLikeSecret) hold.
func (e *SecretError) Is(target error) bool { return target == ErrLooksLikeSecret }

type secretPattern struct {
	kind string
	re   *regexp.Regexp
	// value, when set, is the submatch that holds the credential, checked against placeholders; otherwise the whole match is the credential.
	value int
}

// secretPatterns recognise credentials by their published formats, plus a password inside a URL and a value assigned to a credential's name. They are tuned to miss rather than refuse ordinary text: a value that is a placeholder, such as <password> or ${TOKEN}, is never matched. A quote may be escaped, as in JSON that is a string in other JSON.
var secretPatterns = []secretPattern{
	// The whole key, or what follows the header when the text was cut before the key's end
	{kind: "a private key", re: regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----(?:[\s\S]*?-----END (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----|(?:\s|\\[nr]|[A-Za-z0-9+/=]{16,})*(?:[A-Za-z0-9+/=]+$)?)`)},
	{kind: "an AWS access key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: "a GitHub token", re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})\b`)},
	{kind: "a GitLab token", re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{kind: "a Slack token", re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{kind: "an Anthropic API key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{kind: "an API key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|or-v1-)?[A-Za-z0-9_-]{32,}`)},
	{kind: "a Google API key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{kind: "a Stripe key", re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{20,}`)},
	{kind: "a Marmot API key", re: regexp.MustCompile(`\bmrmt_[a-z]_[A-Za-z0-9_-]{16,}`)},
	{kind: "a signed token (JWT)", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{kind: "a password in a URL", re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:([^/\s@]+)@`), value: 1},
	{kind: "a password or secret", re: regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|api[_-]?key|access[_-]?key|auth[_-]?token|client[_-]?secret|token)\\*["']?\s*[:=]\s*\\*["']?((?:\\*[^\s"',;\\]){8,})`), value: 1},
}

// placeholders are values people write in examples, which are never credentials.
var placeholders = regexp.MustCompile(`(?i)^(?:<[^>]*>|\$\{[^}]*\}|\$[A-Z_][A-Z0-9_]*|\{\{[^}]*\}\}|\*+|x+|\.+|password|passwd|secret|changeme|example|placeholder|redacted|\[redacted[^\]]*\]|your[_-]?[a-z_-]*|my[_-]?[a-z_-]*)$`)

// credentialValue reports whether a matched value is likely a real credential: not a placeholder, and for the loose patterns mixing letters with digits or symbols as generated secrets do.
func credentialValue(p secretPattern, match []string) bool {
	if p.value == 0 {
		return true
	}
	v := strings.Trim(match[p.value], `"'`)
	if placeholders.MatchString(v) {
		return false
	}
	letters, others := false, false
	for _, r := range v {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters = true
		default:
			others = true
		}
	}
	return letters && others
}

// CheckNoSecrets refuses text a person wrote, such as a chat message or an agent's instructions, when it looks like it holds a credential.
func CheckNoSecrets(text string) error {
	for _, p := range secretPatterns {
		for _, m := range p.re.FindAllStringSubmatch(text, -1) {
			if credentialValue(p, m) {
				return &SecretError{Kind: p.kind}
			}
		}
	}
	return nil
}

// RedactSecrets replaces what looks like a credential in text from outside the conversation, such as a tool's result, so it never reaches the model. Refusing would stop a run over text nobody in it wrote, so the value is removed instead.
func RedactSecrets(text string) string {
	for _, p := range secretPatterns {
		if !p.re.MatchString(text) {
			continue
		}
		text = p.re.ReplaceAllStringFunc(text, func(s string) string {
			m := p.re.FindStringSubmatchIndex(s)
			groups := p.re.FindStringSubmatch(s)
			if !credentialValue(p, groups) {
				return s
			}
			if p.value == 0 {
				return "[redacted credential]"
			}
			// By position: the same characters may stand earlier in the match, as in a URL whose user name is also its password
			return s[:m[2*p.value]] + "[redacted]" + s[m[2*p.value+1]:]
		})
	}
	return text
}
