package llm

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// ErrLooksLikeSecret is matched by every *SecretError.
var ErrLooksLikeSecret = errors.New("the text looks like it holds a credential")

// SecretError is returned for text that looks like it holds a credential and that others read or a model is sent again and again, such as an agent's instructions. It is refused and the person is told where credentials belong.
type SecretError struct {
	// Kind names what was recognised, such as "an AWS access key"; it never holds the value.
	Kind string
}

func (e *SecretError) Error() string {
	return "this looks like it contains " + e.Kind + ". Remove it and keep credentials in a connection's settings, where they are stored encrypted"
}

// Is makes errors.Is(err, ErrLooksLikeSecret) hold.
func (e *SecretError) Is(target error) bool { return target == ErrLooksLikeSecret }

type secretPattern struct {
	kind string
	re   *regexp.Regexp
	// value, when set, is the submatch that holds the credential, checked against placeholders; otherwise the whole match is the credential.
	value int
	// guess marks a pattern that goes by a name beside the value, which ordinary text has too
	guess bool
}

// passwordInURL is the kind of a password in an address.
const passwordInURL = "a password in a URL"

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
	{kind: passwordInURL, re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:([^/\s@]+(?:@[^/\s@?]+)*)@`), value: 1},
	{kind: "a password or secret", re: regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|api[_-]?key|access[_-]?key|auth[_-]?token|client[_-]?secret|token)\\*["']?\s*[:=]\s*\\*["']?((?:\\*[^\s"',;\\]){8,})`), value: 1, guess: true},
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

// CheckNoSecrets refuses text that looks like it holds a credential, going by a name beside a value too, for text nobody is asked about, such as a thread's.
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

// likelyPatterns are looked for in a person's own message besides secretPatterns: a name that ends in a word for a password, such as DB_PASSWORD, PGPASSWORD or AWS_SECRET_ACCESS_KEY, and an address with a password and no user. The message is sent all the same, so a wrong guess costs a line of text and no more.
var likelyPatterns = []secretPattern{
	{re: regexp.MustCompile(`(?i)\b\w+(?:password|passwd|pwd|secret|secret_access_key)["']?\s*[:=]\s*["']?([^\s"',;\\]{8,})`), value: 1, guess: true},
	{kind: passwordInURL, re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://:([^/\s@]+(?:@[^/\s@?]+)*)@`), value: 1},
	// Among the settings of an address, and in the form of Go's MySQL driver
	{kind: passwordInURL, re: regexp.MustCompile(`(?i)://[^\s"']*?[?&;](?:password|pwd)=([^\s"'&;]+)`), value: 1, guess: true},
	{kind: passwordInURL, re: regexp.MustCompile(`[^\s:@/"']+:([^\s@/]+)@tcp\(`), value: 1, guess: true},
}

// addressMark is what stands where a password goes in an address without being one, as the web app reads it too (isMark in web/marmot/src/lib/connect/parse.ts).
var addressMark = regexp.MustCompile(`(?i)^(?:<.*>|\$?\{.*\}|\[.*\]|\$\(.*\)|\$\w+|%[a-z]|%\w+%|%3C.*%3E|[*•.…x_-]+|\*{3}.*\*{3}|(?-i:[A-Z_]*(?:PASSWORD|PASS|PWD|SECRET)[A-Z_]*)|(?:your|enter|insert|replace)(?:[_-]|pass)[a-z_-]*|null|none|undefined|redacted|hidden|masked|removed)$`)

// inMessage reports whether a match in a person's message is likely a credential. In an address the place alone tells, whatever the word: very many local databases have postgres:postgres.
func inMessage(p secretPattern, match []string) bool {
	if p.kind == passwordInURL {
		return !addressMark.MatchString(match[p.value])
	}
	return credentialValue(p, match)
}

// messagePatterns are all that a person's own message is looked through for.
var messagePatterns = slices.Concat(secretPatterns, likelyPatterns)

// MayHoldSecret reports whether a message a person wrote looks like it holds a credential, for them to be told so.
func MayHoldSecret(text string) bool {
	return slices.ContainsFunc(messagePatterns, func(p secretPattern) bool {
		return slices.ContainsFunc(p.re.FindAllStringSubmatch(text, -1), func(m []string) bool { return inMessage(p, m) })
	})
}

// minSure is the shortest password in an address that is told from an ordinary word by itself.
const minSure = 8

// template is a mark for where a password goes, as people write it when they document an address: {password}, db_password or a masked one.
var template = regexp.MustCompile(`(?i)^(?:\{.*\}|\[.*\]|\$\(.*\)|%.*%|\*{3}.*|[a-z_.-]*(?:password|passwd|pwd|pass|secret|token))$`)

// masked is a key of a known format with its characters crossed out.
var masked = regexp.MustCompile(`(?i)x{8}`)

// sureSecret reports whether a match is surely a credential, and not a stand-in for one.
func sureSecret(p secretPattern, match []string) bool {
	return !p.guess && credentialValue(p, match) && !template.MatchString(match[p.value]) && !masked.MatchString(match[p.value])
}

// CheckNoSureSecrets refuses text a person wrote for others or for later, such as an agent's instructions or a knowledge entry, when it holds a credential that needs no guessing. "password: varchar(255)" describes a column, so it passes.
func CheckNoSureSecrets(text string) error {
	for _, p := range messagePatterns {
		for _, m := range p.re.FindAllStringSubmatch(text, -1) {
			if sureSecret(p, m) {
				return &SecretError{Kind: p.kind}
			}
		}
	}
	return nil
}

// SureSecrets returns the credentials in a message that need no guessing: those of a published format and the passwords in addresses. A value beside a word such as password may be a column's type or where the password is kept, so it is not among them.
func SureSecrets(text string) []string {
	var out []string
	for _, p := range messagePatterns {
		for _, m := range p.re.FindAllStringSubmatch(text, -1) {
			if sureSecret(p, m) && len(m[p.value]) >= minSure {
				out = append(out, m[p.value])
			}
		}
	}
	return out
}

// RedactMessage takes out of a person's message what MayHoldSecret goes by, for where Marmot repeats it, such as a title.
func RedactMessage(text string) string { return redact(messagePatterns, text, inMessage) }

// RedactSecrets replaces what looks like a credential in text from outside the conversation, such as a tool's result, so it never reaches the model. Refusing would stop a run over text nobody in it wrote, so the value is removed instead.
func RedactSecrets(text string) string { return redact(secretPatterns, text, credentialValue) }

func redact(patterns []secretPattern, text string, isOne func(p secretPattern, match []string) bool) string {
	for _, p := range patterns {
		if !p.re.MatchString(text) {
			continue
		}
		text = p.re.ReplaceAllStringFunc(text, func(s string) string {
			m := p.re.FindStringSubmatchIndex(s)
			groups := p.re.FindStringSubmatch(s)
			if !isOne(p, groups) {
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
