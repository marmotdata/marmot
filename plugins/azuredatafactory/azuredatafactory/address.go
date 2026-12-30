package azuredatafactory

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// This file is the same in every plugin that stores an address it read from its source.

// addressScheme is what may stand before the :// of an address, such as https or jdbc:postgresql.
var addressScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.:-]*$`)

// containerSchemes write a storage container where other addresses have a user.
var containerSchemes = []string{"abfs", "abfss", "wasb", "wasbs"}

// cleanAddress keeps the scheme, host and port of an address, and its path when asked. The user, password, query, fragment and settings after a semicolon are cut, as each can hold a secret; only the user git stays, which every Git server has. An address that can't be read gives "", and what it says belongs in no error or log.
func cleanAddress(raw string, withPath bool) string {
	raw = strings.TrimSpace(raw)
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return ""
	}
	scheme, rest, hasScheme := strings.Cut(raw, "://")
	if !hasScheme {
		scheme, rest = "", raw
	} else if !addressScheme.MatchString(scheme) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(scheme), "jdbc:") {
		rest, _, _ = strings.Cut(rest, ";")
	}
	if !hasScheme && (strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "./") || strings.HasPrefix(rest, "../")) {
		// A path on a disk
		if !withPath {
			return ""
		}
		return rest[:cutAt(rest, "?#;")]
	}

	end := cutAt(rest, "/?#")
	hosts, path := rest[:end], rest[end:]
	user := ""
	at := strings.LastIndex(hosts, "@")
	if at >= 0 {
		user, hosts = hosts[:at], hosts[at+1:]
	}
	hosts = hosts[:cutAt(hosts, ";")]
	if !strings.Contains(hosts, ".") && splitsPassword(path) {
		return ""
	}
	path = path[:cutAt(path, "?#;")]
	if !hasScheme && at >= 0 && !strings.Contains(user, ":") {
		// git@host:owner/repository
		if host, first, ok := strings.Cut(hosts, ":"); ok && !strings.HasPrefix(hosts, "[") && !isPort(first) {
			hosts, path = host, ":"+first+path
		}
	}
	if !readableHosts(hosts) && (hosts != "" || !hasScheme || path == "") {
		return ""
	}

	out := hosts
	if user == "git" || user != "" && !strings.Contains(user, ":") && slices.Contains(containerSchemes, strings.ToLower(scheme)) {
		out = user + "@" + out
	}
	if hasScheme {
		out = scheme + "://" + out
	}
	if withPath {
		out += path
	}
	return out
}

// splitsPassword reports whether what follows a host without a dot has an @ that may end a password with a / or ? in it. One right after a / begins a name, as in /@scope/package.
func splitsPassword(tail string) bool {
	if strings.HasPrefix(tail, "/") {
		tail = tail[:cutAt(tail, "?#")]
	}
	return strings.Contains(strings.ReplaceAll(tail, "/@", "/"), "@")
}

// cutAt is the place of the first of the characters in s, or its length.
func cutAt(s, characters string) int {
	if i := strings.IndexAny(s, characters); i >= 0 {
		return i
	}
	return len(s)
}

// readableHosts reports whether s is one host or several separated by commas, each with a port or without. A password with a / or # in it leaves its beginning where the port should be, so anything but a number there is refused.
func readableHosts(s string) bool {
	for host := range strings.SplitSeq(s, ",") {
		if inside, ok := strings.CutPrefix(host, "["); ok {
			inside, port, closed := strings.Cut(inside, "]")
			address, zone, _ := strings.Cut(inside, "%")
			if !closed || address == "" || strings.Trim(address, "0123456789abcdefABCDEF:.") != "" || strings.ContainsFunc(zone, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) || port != "" && (port[0] != ':' || !isPort(port[1:])) {
				return false
			}
			continue
		}
		name, port, hasPort := strings.Cut(host, ":")
		if name == "" || hasPort && !isPort(port) {
			return false
		}
		if strings.ContainsFunc(name, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !strings.ContainsRune(".-_*{}$", r)
		}) {
			return false
		}
	}
	return true
}

// isPort accepts a number and what a template has in its place, such as {port} or ${port}.
func isPort(s string) bool {
	if name, ok := strings.CutPrefix(strings.TrimLeft(s, "$"), "{"); ok {
		name, closed := strings.CutSuffix(name, "}")
		return closed && !strings.ContainsFunc(name, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r)
		})
	}
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}
