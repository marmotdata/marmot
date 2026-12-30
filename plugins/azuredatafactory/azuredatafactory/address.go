package azuredatafactory

import (
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// This file is the same in every plugin that stores an address it read from its source.

var (
	// addressScheme is what may stand before the :// of an address, such as https, jdbc:postgresql or a template.
	addressScheme = regexp.MustCompile(`^[A-Za-z\x{E000}-\x{F8FF}][A-Za-z0-9+.:\x{E000}-\x{F8FF}-]*$`)
	// addressTemplate is a value the source fills in later, such as {port}, ${port} or ${host:trim()}.
	addressTemplate = regexp.MustCompile(`\$\{[^{}@\r\n]*\}|\{[A-Za-z0-9_.-]+\}`)
	// addressVersion is what follows the @ of a name such as app@1.2.3, orders@v1.csv or app@sha256:0a1b.
	addressVersion = regexp.MustCompile(`^(v?[0-9][A-Za-z0-9_.+-]*|latest|sha256:[0-9a-f]+)$`)
	// sqlServerInstance is the name of an instance after a host and a backslash.
	sqlServerInstance = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$#-]*$`)
	// oracleDriver and oracleDescriptor are the two parts of an Oracle JDBC address that writes its server in brackets.
	oracleDriver     = regexp.MustCompile(`(?i)^jdbc:oracle:[a-z0-9]+:`)
	oracleDescriptor = regexp.MustCompile(`^\([A-Za-z0-9_.()=:-]+\)$`)
)

// containerSchemes write a storage container where other addresses have a user.
var containerSchemes = []string{"abfs", "abfss", "wasb", "wasbs"}

// userlessSchemes name files and objects, whose paths may well have an @.
var userlessSchemes = []string{"s3", "s3a", "s3n", "gs", "gcs", "file", "hdfs", "dbfs"}

// cleanAddress keeps the scheme, host and port of an address, and its path when asked. The user, password, query, fragment and settings after a semicolon are cut, as each can hold a secret; only the user git stays, which every Git server has. An address that can't be read gives "", and what it says belongs in no error or log.
func cleanAddress(raw string, withPath bool) string {
	masked, templates := maskTemplates(raw)
	return unmaskTemplates(cleanMasked(masked, withPath), templates)
}

func cleanMasked(raw string, withPath bool) string {
	raw = strings.TrimSpace(raw)
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) && !isTemplate(r) }) {
		return ""
	}
	if driver := oracleDriver.FindString(raw); driver != "" {
		return cleanOracle(driver, raw[len(driver):], withPath)
	}
	scheme, rest, hasScheme := strings.Cut(raw, "://")
	prefix := scheme + "://"
	if !hasScheme {
		scheme, rest, prefix = "", raw, ""
		if len(raw) > len("tcp:") && strings.EqualFold(raw[:len("tcp:")], "tcp:") {
			// SQL Server writes tcp:host,port
			prefix, rest = raw[:len("tcp:")], raw[len("tcp:"):]
		}
	} else if !addressScheme.MatchString(scheme) {
		return ""
	}
	isJDBC := strings.HasPrefix(strings.ToLower(scheme), "jdbc:")
	if isJDBC {
		rest, _, _ = strings.Cut(rest, ";")
	}
	if after, ok := strings.CutPrefix(rest, "//"); ok && !hasScheme && strings.Contains(after, "@") && strings.ContainsAny(after[:cutAt(after, "/?#")], "@:") {
		// An address that leaves its scheme to the reader
		rest, prefix = after, "//"
	} else if !hasScheme && (strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "./") || strings.HasPrefix(rest, "../")) {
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
	if splitsPassword(scheme, hosts, path) {
		return ""
	}
	path = path[:cutAt(path, "?#;")]
	if isJDBC {
		path = withoutJDBCSettings(path)
	}
	if prefix == "" && at >= 0 && !strings.Contains(user, ":") {
		// git@host:owner/repository
		if host, first, ok := strings.Cut(hosts, ":"); ok && !strings.HasPrefix(hosts, "[") && !isPort(first) {
			hosts, path = host, ":"+first+path
		}
	}
	if !readableHosts(hosts) && (hosts != "" || !hasScheme || path == "") {
		return ""
	}

	out := prefix
	if user == "git" || user != "" && !strings.Contains(user, ":") && slices.Contains(containerSchemes, strings.ToLower(scheme)) {
		out += user + "@"
	}
	out += hosts
	if withPath {
		out += path
	}
	return out
}

// cleanOracle cleans what follows the driver of an Oracle JDBC address: a user/password before the last @, then //host:port/service, host:port:SID or a description in brackets.
func cleanOracle(driver, rest string, withPath bool) string {
	rest, settings, _ := strings.Cut(rest, "?")
	if before, _, ok := strings.Cut(settings, "@"); ok && !strings.Contains(before, "=") {
		return ""
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return ""
	}
	target := rest[at+1:]
	lower := strings.ToLower(target)
	if oracleDescriptor.MatchString(target) && !strings.Contains(lower, "passw") && !strings.Contains(lower, "user") {
		if !withPath {
			return ""
		}
		return driver + "@" + target
	}
	lead := ""
	for _, form := range []string{"//", "tcp://", "tcps://"} {
		if strings.HasPrefix(lower, form) {
			lead, target = target[:len(form)], target[len(form):]
		}
	}
	end := cutAt(target, "/;#")
	hosts, path := target[:end], target[end:]
	path = withoutJDBCSettings(path[:cutAt(path, ";#")])
	if parts := strings.Split(hosts, ":"); len(parts) == 3 && path == "" && sqlServerInstance.MatchString(parts[2]) {
		hosts, path = parts[0]+":"+parts[1], ":"+parts[2]
	}
	if !readableHosts(hosts) {
		return ""
	}
	if !withPath {
		path = ""
	}
	return driver + "@" + lead + hosts + path
}

// withoutJDBCSettings cuts the settings some drivers write into the path, such as /USER=u,DATABASE=shop or /shop:user=u, and keeps the database.
func withoutJDBCSettings(path string) string {
	first := strings.Index(path, "=")
	if first < 0 {
		return path
	}
	start := strings.LastIndexAny(path[:first], "/:,")
	if start < 0 {
		return ""
	}
	kept := path[:start]
	for setting := range strings.SplitSeq(path[start+1:], ",") {
		if name, _, ok := strings.Cut(setting, "="); ok && strings.EqualFold(name, "database") {
			kept += "/" + setting
		}
	}
	return kept
}

// splitsPassword reports whether what follows a host has an @ that ends a password with a / or ? in it, so that the host is really a user. The @ of a version or of a name such as /@scope/package ends none, nor does one after a host with a dot and no port, where it is taken for a part of the path.
func splitsPassword(scheme, hosts, tail string) bool {
	_, port, hasPort := strings.Cut(hosts, ":")
	unlikely := strings.Contains(hosts, ".") && !hasPort
	if slices.Contains(userlessSchemes, strings.ToLower(scheme)) && (!hasPort || isPort(port) && !isBucketScheme(scheme)) {
		return false
	}
	if strings.HasPrefix(tail, "/") {
		tail = tail[:cutAt(tail, "?#")]
	} else if before, _, ok := strings.Cut(tail, "@"); ok && strings.Contains(before, "=") {
		return false
	}
	_, tail, _ = strings.Cut(strings.ReplaceAll(tail, "/@", "/"), "@")
	for tail != "" {
		var host string
		host, tail, _ = strings.Cut(tail, "@")
		host = host[:cutAt(host, "/?#;")]
		if host != "" && !isVersion(host) && (!unlikely || hasNumberedPort(host)) {
			return true
		}
	}
	return false
}

// isBucketScheme reports whether a bucket stands where other addresses have a host, so that a : there is a key and its secret and no port.
func isBucketScheme(scheme string) bool { return strings.HasPrefix(strings.ToLower(scheme), "s3") }

func isVersion(s string) bool { return addressVersion.MatchString(s) && net.ParseIP(s) == nil }

func hasNumberedPort(host string) bool {
	_, port, ok := strings.Cut(host, ":")
	return ok && isPort(port)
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
		name, instance, hasInstance := strings.Cut(name, `\`)
		if name == "" || hasPort && !isPort(port) || hasInstance && !sqlServerInstance.MatchString(instance) {
			return false
		}
		if strings.ContainsFunc(name, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !isTemplate(r) && !strings.ContainsRune(".-_*$", r)
		}) {
			return false
		}
	}
	return true
}

// isPort accepts a number and a template in its place.
func isPort(s string) bool {
	if r := []rune(strings.TrimLeft(s, "$")); len(r) == 1 && isTemplate(r[0]) {
		return true
	}
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}

// maskTemplates puts one character in the place of each template, so that a : or / in it is not read as part of the address.
func maskTemplates(s string) (string, []string) {
	var templates []string
	next := rune(0xE000)
	masked := addressTemplate.ReplaceAllStringFunc(s, func(template string) string {
		if !isTemplate(next) {
			return template
		}
		templates = append(templates, template)
		next++
		return string(next - 1)
	})
	return masked, templates
}

func unmaskTemplates(s string, templates []string) string {
	var out strings.Builder
	for _, r := range s {
		if i := int(r) - 0xE000; i >= 0 && i < len(templates) {
			out.WriteString(templates[i])
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// isTemplate reports whether r stands for a template, for which Unicode's private characters are used.
func isTemplate(r rune) bool { return r >= 0xE000 && r <= 0xF8FF }
