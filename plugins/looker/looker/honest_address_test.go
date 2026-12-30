package looker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestHostsKeepTheirHint(t *testing.T) {
	for in, want := range map[string]string{
		`h`:             `h:1433`,
		`H.example.com`: `h.example.com:1433`,
		`h\inst`:        `h\inst:1433`,
		``:              ``,
	} {
		assert.Equal(t, want, hostPort(dbConnection{Host: in}, "1433"), "%q", in)
	}
}
