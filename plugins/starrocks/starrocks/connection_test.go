package starrocks

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDriverConfig_KeepsALoginApartFromTheHost(t *testing.T) {
	const odd = "a:b@tcp(other.example:1)/d?e#f%41 g"
	cfg := (&Source{config: &Config{Host: "fe", Port: 9030, User: odd, Password: odd, TLS: "false"}}).driverConfig()

	assert.Equal(t, []string{odd, odd, "fe:9030"}, []string{cfg.User, cfg.Passwd, cfg.Addr})
	assert.False(t, cfg.AllowCleartextPasswords)
	assert.True(t, cfg.InterpolateParams)
}

func TestDriverConfig_BracketsAnIPv6Host(t *testing.T) {
	for _, host := range []string{"::1", "[::1]"} {
		cfg := (&Source{config: &Config{Host: host, Port: 9030, TLS: "false"}}).driverConfig()

		assert.Equal(t, "[::1]:9030", cfg.Addr)
	}
}
