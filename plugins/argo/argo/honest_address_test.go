package argo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestServersKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`https://k.example.com`:              `k.example.com:443`,
		`https://K.example.com:6443/a?x=1`: `k.example.com:6443`,
		`http://k`:                           `k:80`,
		`https://[::1]:6443`:                 `[::1]:6443`,
	} {
		assert.Equal(t, want, apiServerHost(in), "%q", in)
	}
}
