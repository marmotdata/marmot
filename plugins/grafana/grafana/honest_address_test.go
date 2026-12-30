package grafana

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestURLsKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`h:5432`:                     `h:5432`,
		`H.example.com`:              `h.example.com:1433`,
		`tcp:h,1500`:                 `tcp:h,1500`,
		`h\inst`:                     `h\inst:1433`,
		`h\inst:1500`:                `h\inst:1500`,
		`https://h.example.com:9200`: `h.example.com:9200`,
		`[::1]:5432`:                 `[::1]:5432`,
		``:                           ``,
	} {
		assert.Equal(t, want, hostFromURL(in, "1433"), "%q", in)
	}
}
