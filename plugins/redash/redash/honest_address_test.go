package redash

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHonestHostsKeepTheirHint(t *testing.T) {
	for in, want := range map[string]string{
		`h`:             `h:1433`,
		`H.example.com`: `h.example.com:1433`,
		`tcp:h,1500`:    `[tcp:h,1500]:1433`,
		`h\inst`:        `h\inst:1433`,
	} {
		assert.Equal(t, want, dataSourceTarget{Port: "1433"}.host(map[string]any{"host": in}), "%q", in)
	}
}
