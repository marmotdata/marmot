package azuredatafactory

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCleanAddress(t *testing.T) {
	for in, want := range map[string]string{
		"http://u:p4ss@h:3100/x?t=1":                          "http://h:3100/x",
		"u:p4ss@h:3100":                                       "h:3100",
		"u:p4ss@h:3100/x?t=1#f":                               "h:3100/x",
		"http://p4ss@h.example.com/x#p4ss":                    "http://h.example.com/x",
		"http://u:p@p4ss@h:3100":                              "http://h:3100",
		"http://u:p%40p4ss@h:3100":                            "http://h:3100",
		"HTTP://u:p4ss@Loki.Example.COM:3100":                 "HTTP://Loki.Example.COM:3100",
		"http://u:p4ss@loki.example.com.:3100/":               "http://loki.example.com.:3100/",
		"http://u:p4ss@[2001:db8::1]:3100/x":                  "http://[2001:db8::1]:3100/x",
		"http://u:p4ss@[fe80::1%25eth0]/x":                    "http://[fe80::1%25eth0]/x",
		"[2001:db8::1]:3100":                                  "[2001:db8::1]:3100",
		"http://u:p4ss@lоki.example.com/x":                    "http://lоki.example.com/x",
		"  http://h:3100 ":                                    "http://h:3100",
		"h:3100":                                              "h:3100",
		"loki.example.com":                                    "loki.example.com",
		"http://h:3100/x;token=p4ss":                          "http://h:3100/x",
		"mongodb://u:p4ss@a.example.com:27017,b:27018/db?x=1": "mongodb://a.example.com:27017,b:27018/db",
		"jdbc:postgresql://h:5432/db?user=u&password=p4ss":    "jdbc:postgresql://h:5432/db",
		"jdbc:sqlserver://h:1433;user=u;password=p4/s@s":      "jdbc:sqlserver://h:1433",
		"https://u:p4ss@github.com/me/app.git":                "https://github.com/me/app.git",
		"https://p4ss@github.com/me/app.git?ref=main":         "https://github.com/me/app.git",
		"git@github.com:me/app.git":                           "git@github.com:me/app.git",
		"p4ss@github.com:me/app.git":                          "github.com:me/app.git",
		"ssh://git@github.com:22/me/app.git":                  "ssh://git@github.com:22/me/app.git",
		"ssh://git:p4ss@github.com/me/app.git":                "ssh://github.com/me/app.git",
		"oci://ghcr.io/me/charts":                             "oci://ghcr.io/me/charts",
		"https://registry.example.com/@me/app":                "https://registry.example.com/@me/app",
		"abfss://raw@store.dfs.core.windows.net/x?sig=p4ss":   "abfss://raw@store.dfs.core.windows.net/x",
		"abfss://raw:p4ss@store.dfs.core.windows.net/x":       "abfss://store.dfs.core.windows.net/x",
		"s3://bucket/key":                                     "s3://bucket/key",
		"file:///srv/git/app.git":                             "file:///srv/git/app.git",
		"/srv/git/app.git":                                    "/srv/git/app.git",
		"https://{region}.example.com/v1":                     "https://{region}.example.com/v1",
		"https://{host}:{port}/v1":                            "https://{host}:{port}/v1",
		"http://${db.host}:${port}/v1?key=p4ss":               "http://${db.host}:${port}/v1",
		// None of these can be read, so nothing of them is kept
		"":                                 "",
		"http://u:p4 ss@h":                 "",
		"http://u:p4ss@h\n:3100":           "",
		"http://u:p4\u200bss@h":            "",
		"http://u:p4/ss@h:3100":            "",
		"http://u:p4?ss@h:3100":            "",
		"http://u:p4#ss@h:3100":            "",
		"http://p4/ss@h:3100":              "",
		"http://u:44/p4ss@h:3100":          "",
		"u:p4/ss@h:3100":                   "",
		"u:p4ss":                           "",
		"http://u:p4ss＠h:3100":             "",
		"http://h:p4ss":                    "",
		"http://h:99999":                   "",
		"http://[2001:db8::1":              "",
		"http://[p4ss]:3100":               "",
		"http://":                          "",
		"u:p4ss@http://h:3100":             "",
		"jdbc:oracle:thin:u/p4ss@//h/shop": "",
		"jdbc:oracle:thin:u/p4ss@h:1521:X": "",
	} {
		assert.Equal(t, want, cleanAddress(in, true), "%q", in)
		assert.NotContains(t, cleanAddress(in, false), "p4", "%q", in)
	}
	assert.Equal(t, "http://h:3100", cleanAddress("http://u:p4ss@h:3100/x?t=1", false))
	assert.Equal(t, "h:3100", cleanAddress("u:p4ss@h:3100/x", false))
}
