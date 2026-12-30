package unitycatalog

import (
	"regexp"
	"strings"
)

// This file is the same in every plugin that names an asset after an address or stores one whole.

// loginScheme is a scheme whose addresses may hold a user, so that text where the port should be is one. Others are made up by whoever writes them, as in dataset://team:orders.
var loginScheme = regexp.MustCompile(`(?i)^(https?|s?ftp|ssh|git|s3[an]?|postgres(ql)?|mysql|mariadb|mssql|sqlserver|oracle|redshift|snowflake|mongodb|rediss?|amqps?|kafka|nats|trino|presto|clickhouse|cassandra)(\+[a-z0-9]+)?$`)

// addressName is an address as its source writes it, so that an asset named after it keeps its name. Only when it holds a user or a setting that is a secret does that go. It gives "" when what is left can't be read.
func addressName(raw string) string {
	bare := strings.TrimSpace(raw)
	if driver := oracleDriver.FindString(bare); driver != "" && !strings.HasPrefix(bare[len(driver):], "@") {
		return cleanAddress(raw, true)
	}
	if strings.HasPrefix(strings.ToLower(bare), "jdbc:") && hasSecret(strings.NewReplacer(",", ";", ":", ";", "(", ";").Replace(bare)) {
		return cleanAddress(raw, true)
	}
	scheme, rest, hasScheme := strings.Cut(raw, "://")
	if !hasScheme {
		if startsWithUser(bare) {
			return cleanAddress(raw, true)
		}
		return withoutSecretSettings(raw)
	}
	end := cutAt(rest, "/?#")
	hosts, tail := rest[:end], rest[end:]
	if strings.Contains(hosts, "@") {
		// The container of a storage account and the user git are no secret
		if !strings.Contains(cleanAddress(scheme+"://"+hosts, false), "@") {
			return cleanAddress(raw, true)
		}
	} else if endsPassword(scheme, hosts, tail) {
		return cleanAddress(raw, true)
	}
	return withoutSecretSettings(raw)
}

// endsPassword is splitsPassword for an address whose path may well have an @: only an @ before another host and port counts, or any after text that no port can be.
func endsPassword(scheme, hosts, tail string) bool {
	_, port, hasPort := strings.Cut(hosts, ":")
	if !hasPort {
		return false
	}
	if (!isPort(port) || isBucketScheme(scheme)) && loginScheme.MatchString(scheme) && splitsPassword(scheme, hosts, tail) {
		return true
	}
	return splitsPassword("", "h.example.com", strings.ReplaceAll(tail, "/@", "/.@"))
}
