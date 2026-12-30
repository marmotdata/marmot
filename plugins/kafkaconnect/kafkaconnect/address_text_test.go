package kafkaconnect

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCleanAddressesIn(t *testing.T) {
	for in, want := range map[string]string{
		"":                                             "",
		"a comment about u:p and a@b":                  "a comment about u:p and a@b",
		"db.public.*":                                  "db.public.*",
		"broker-1:9092,broker-2:9092":                  "broker-1:9092,broker-2:9092",
		"nginx:1.27@sha256:0a1b":                       "nginx:1.27@sha256:0a1b",
		"http://u:p4ss@h:9200/x?a=p4":                  "http://h:9200/x",
		"u:p4ss@h:9200":                                "h:9200",
		"http://u:p4ss@a:1,http://b:2":                 "http://a:1,http://b:2",
		"http://u:p4@a:1, http://p4@b":                 "http://a:1, http://b",
		"see (https://p4@h/x?t=p4).":                   "see (https://h/x).",
		`{"uri": "s3://b/k?sig=p4"}`:                   `{"uri": "s3://b/k"}`,
		"-- http://u:p4ss@h/x\nselect":                 "-- http://h/x\nselect",
		"jdbc:postgresql://h/db?password=p4ss":         "jdbc:postgresql://h/db",
		"jdbc:mysql://u:p4ss@h:3306/db":                "jdbc:mysql://h:3306/db",
		"jdbc:sqlserver://h:1433;password=p4ss;x=y":    "jdbc:sqlserver://h:1433",
		"jdbc:oracle:thin:u/p4ss@//h:1521/shop":        "",
		"http://u:p4 ss@h":                             "",
		"read http://u:p4/ss@h:1 and http://b":         "",
		"http://u:p4ss@a:1 and then http://u:p4 s@b:2": "",
	} {
		assert.Equal(t, want, cleanAddressesIn(in), "%q", in)
	}
}
