package dremio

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
		assert.Equal(t, want, hostPort(map[string]any{"hostname": in}, "hostname", "port", 1433), "%q", in)
	}
}
