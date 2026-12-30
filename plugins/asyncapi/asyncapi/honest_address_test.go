package asyncapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestServersKeepTheirHost(t *testing.T) {
	for in, want := range map[string]string{
		`h:9092`:        `h:9092`,
		`H.example.com`: `h.example.com:9092`,
		`{host}:9092`:   ``,
		`a:1,b:2`:       ``,
		`h/x`:           ``,
	} {
		assert.Equal(t, want, normaliseHost(in, "9092"), "%q", in)
	}
}
