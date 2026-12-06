package markdown

import (
	"path"
	"regexp"
	"strings"
)

// redacted replaces every credential the plugin finds. It is a plain word
// so that a value redacted inside frontmatter still parses as YAML, where
// brackets or asterisks would start a list or an alias.
const redacted = "REDACTED"

// secretFileNames are files never read, whatever include says: they hold
// credentials by convention, and a knowledge entry is visible to everyone
// who can view the catalog. Matched against the base name, ignoring case.
var secretFileNames = []string{
	".env", ".env.*", "*.env",
	"*.sops.*", "*.sops",
	"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx",
	"*.age", "*.gpg", "*.pgp", "*.asc",
	"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
	".netrc", ".npmrc", ".pypirc", ".pgpass", ".git-credentials",
	"credentials", "credentials.*", "*.tfstate", "*.tfstate.*", "*.tfvars",
	"secret.*", "secrets.*", "*.secret", "*.secrets",
	"kubeconfig", "*.kubeconfig",
}

// isSecretFile reports whether a path names a file that looks like it holds
// credentials.
func isSecretFile(p string) bool {
	base := strings.ToLower(path.Base(p))
	for _, pattern := range secretFileNames {
		if ok, _ := path.Match(pattern, base); ok {
			return true
		}
	}
	return false
}

// isEncrypted reports whether content is a SOPS or similar encrypted
// document. Its ciphertext is useless as knowledge and its metadata names
// keys, so the whole file is skipped rather than redacted.
func isEncrypted(content string) bool {
	return strings.Contains(content, "ENC[AES256_GCM,") ||
		strings.Contains(content, "-----BEGIN PGP MESSAGE-----") ||
		strings.Contains(content, "-----BEGIN AGE ENCRYPTED FILE-----")
}

// credentialPatterns match credentials with a recognisable shape. Each
// replaces only the secret itself, so the sentence around it still reads.
// They are deliberately specific: a runbook that says "set the password
// in the vault" must stay intact.
var credentialPatterns = []struct {
	re *regexp.Regexp
	// group is the submatch holding the secret, 0 for the whole match.
	group int
	// generated asks that the secret look machine-made, for patterns that
	// match on a key's name rather than the secret's own shape.
	generated bool
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`), 0, false},
	{regexp.MustCompile(`\bAGE-SECRET-KEY-1[0-9A-Z]{20,}`), 0, false},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0, false},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), 0, false},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}\b`), 0, false},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`), 0, false},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`), 0, false},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), 0, false},
	{regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{16,}\b`), 0, false},
	{regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{32,}\b`), 0, false},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`), 0, false},
	{regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/-]{20,}=*)`), 1, false},
	// user:password@ in a URL; the password alone is replaced.
	{regexp.MustCompile(`[a-z][a-z0-9+.-]*://[^\s:/@]+:([^\s/@]{3,})@`), 1, false},
	// key = value pairs whose key names a secret and whose value looks
	// generated: at least 8 characters with both a letter and a digit, and
	// not a placeholder such as <token> or ${TOKEN}.
	{regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|client[_-]?secret|api[_-]?key|apikey|access[_-]?key|secret[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|token)["']?\s*[:=]\s*["']?([^\s"'<>{}$]{8,})`), 1, true},
}

// redact replaces credentials in s and returns how many it replaced.
func redact(s string) (string, int) {
	count := 0
	for _, p := range credentialPatterns {
		s = p.re.ReplaceAllStringFunc(s, func(m string) string {
			if p.group == 0 {
				count++
				return redacted
			}
			sub := p.re.FindStringSubmatchIndex(m)
			if sub == nil || sub[2*p.group] < 0 {
				return m
			}
			start, end := sub[2*p.group], sub[2*p.group+1]
			// A sentence's closing punctuation is not part of the secret.
			for end > start && strings.ContainsRune(".,;:!?)", rune(m[end-1])) {
				end--
			}
			secret := m[start:end]
			if secret == redacted || (p.generated && !looksGenerated(secret)) {
				return m
			}
			count++
			return m[:start] + redacted + m[end:]
		})
	}
	return s, count
}

// looksGenerated tells a credential from prose: it mixes letters and
// digits, which "password: required" or "token: see-the-vault" do not.
func looksGenerated(s string) bool {
	hasLetter, hasDigit := false, false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			hasLetter = true
		}
	}
	return hasLetter && hasDigit
}

// newCredentials returns the credentials in s that do not already occur
// in existing. propose_edit refuses to write any: an edit may move or keep
// text already in the file, which its undo needs, but never add a secret.
func newCredentials(s, existing string) int {
	n := 0
	for _, p := range credentialPatterns {
		for _, m := range p.re.FindAllString(s, -1) {
			if _, c := redact(m); c > 0 && !strings.Contains(existing, m) {
				n++
			}
		}
	}
	return n
}
