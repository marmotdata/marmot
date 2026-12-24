package redshift

import (
	"regexp"
	"strings"
)

var (
	// credential finds the usual ways to write one in a string or a comment: password=x and its like, a URL with a password, an Authorization header and a private key.
	credential = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|pwd|secret\w*|token|(?:api|access|account|private)[_-]?key)["']*\s*[=:]\s*["']*[^\s"'&]|\bpass\s*=\s*[^\s"'&]|://[^\s/@]*:[^\s/@]+@|\bbearer\s+\S|\bauthorization\W+basic\s+\S|-----BEGIN [A-Z ]*PRIVATE KEY`)
	// crypto finds a call that takes a key.
	crypto = regexp.MustCompile(`(?i)(?:(?:de|en)crypt(?:_\w+)?|\bhmac)\s*\(`)
)

// showsSecret reports whether a view's SQL holds a password, a token or a key in a form that is known. One that only compares a column called password does not.
func showsSecret(sql string) bool {
	var code strings.Builder
	for i := 0; i < len(sql); {
		end := i + 1
		switch {
		case sql[i] == '\'':
			end = quoteEnd(sql, i)
			if credential.MatchString(strings.TrimSuffix(sql[i+1:end], "'")) {
				return true
			}
			code.WriteString("''")
		case sql[i] == '"' || sql[i] == '`':
			// A name
			end = quoteEnd(sql, i)
			code.WriteString(strings.Trim(sql[i:end], sql[i:i+1]))
		case strings.HasPrefix(sql[i:], "--"), strings.HasPrefix(sql[i:], "/*"):
			closing := map[byte]string{'-': "\n", '/': "*/"}[sql[i]]
			if n := strings.Index(sql[i+2:], closing); n >= 0 {
				end = i + 2 + n + len(closing)
			} else {
				end = len(sql)
			}
			if credential.MatchString(sql[i:end]) {
				return true
			}
			code.WriteByte(' ')
		default:
			code.WriteByte(sql[i])
		}
		i = end
	}
	return crypto.MatchString(code.String())
}

// quoteEnd is the place past the quote that closes the one at i, where a doubled one and one behind a backslash are part of the text.
func quoteEnd(sql string, i int) int {
	quote := sql[i]
	for i++; i < len(sql); i++ {
		if sql[i] == '\\' && quote == '\'' {
			i++
		} else if sql[i] == quote {
			if i+1 == len(sql) || sql[i+1] != quote {
				return i + 1
			}
			i++
		}
	}
	return len(sql)
}
