package firehose

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestJDBCURLsKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`jdbc:redshift://c.example.com:5439/shop`:          `c.example.com:5439`,
		`jdbc:redshift://C.example.com/shop?ssl=true`:      `c.example.com:5439`,
		`jdbc:redshift:iam://c.example.com:5439/shop`:      `c.example.com:5439`,
		`jdbc:redshift://c.example.com:5439/shop;ssl=true`: `c.example.com:5439`,
	} {
		assert.Equal(t, want, hostPortFromJDBC(in, "5439"), "%q", in)
	}
}

func TestHonestURLsKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`https://h.example.com`:                    `h.example.com:443`,
		`https://H.example.com:9200/x@v1?page=1#a`: `h.example.com:9200`,
		`h.example.com`:                            `h.example.com:443`,
		`h.example.com:9200/x`:                     `h.example.com:9200`,
		``:                                         ``,
	} {
		assert.Equal(t, want, hostPortFromURL(in, "443"), "%q", in)
	}
}
