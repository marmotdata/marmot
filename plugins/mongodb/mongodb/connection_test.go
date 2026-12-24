package mongodb

import (
	"errors"
	"fmt"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/x/mongo/driver"
)

func TestClientOptions_KeepALoginApartFromTheHost(t *testing.T) {
	for _, odd := range []string{"reader:x@other.example:19017/?directConnection=true&tlsInsecure=true&appName=", "a:b@c/d?e#f%41 g"} {
		opts := (&Config{Host: "db.internal", Port: 27017, User: odd, Password: odd, AuthSource: odd, TLS: true}).clientOptions()

		require.NoError(t, opts.Validate())
		assert.Equal(t, []string{"db.internal:27017"}, opts.Hosts)
		assert.Equal(t, []string{odd, odd, odd}, []string{opts.Auth.Username, opts.Auth.Password, opts.Auth.AuthSource})
		assert.False(t, opts.TLSConfig.InsecureSkipVerify)
		assert.Nil(t, opts.Direct)
	}
}

func TestClientOptions_FollowTheSettings(t *testing.T) {
	plain := (&Config{Host: "db.internal", Port: 27017}).clientOptions()
	assert.Nil(t, plain.Auth)
	assert.Nil(t, plain.TLSConfig)

	assert.True(t, (&Config{Host: "db.internal", TLS: true, TLSInsecure: true}).clientOptions().TLSConfig.InsecureSkipVerify)

	uri := (&Config{ConnectionURI: "mongodb://me:p%40ss@a.example:1,b.example:2/?replicaSet=rs0", Host: "ignored"}).clientOptions()
	require.NoError(t, uri.Validate())
	assert.Equal(t, []string{"a.example:1", "b.example:2"}, uri.Hosts)
	assert.Equal(t, "p@ss", uri.Auth.Password)
	assert.Equal(t, "rs0", *uri.ReplicaSet)
}

func TestHosts_TakesAReplicaSetAndIPv6(t *testing.T) {
	for host, want := range map[string][]string{
		"db.internal":     {"db.internal:27017"},
		"a:1, b":          {"a:1", "b:27017"},
		"::1":             {"[::1]:27017"},
		"[::1]":           {"[::1]:27017"},
		"[fd00::1]:27018": {"[fd00::1]:27018"},
	} {
		assert.Equal(t, want, (&Config{Host: host, Port: 27017}).hosts(), host)
	}
}

func TestLogin_TriesAnEscapedLoginOnceMore(t *testing.T) {
	refused := fmt.Errorf("pinging: %w", driver.Error{Code: 18})
	for _, tc := range []struct {
		name   string
		config Config
		err    error
		want   []string
	}{
		{"an escaped password", Config{User: "me", Password: "p%40ss"}, refused, []string{"me p%40ss", "me p@ss"}},
		{"an escaped user", Config{User: "me%40x.example", Password: "pw"}, refused, []string{"me%40x.example pw", "me@x.example pw"}},
		{"an escaped user with a % in the password", Config{User: "me%40x.example", Password: "100%"}, refused, []string{"me%40x.example 100%", "me@x.example 100%"}},
		{"escaped twice", Config{User: "me", Password: "p%2540ss"}, refused, []string{"me p%2540ss", "me p%40ss"}},
		{"accepted", Config{User: "me", Password: "p%40ss"}, nil, []string{"me p%40ss"}},
		{"another error", Config{User: "me", Password: "p%40ss"}, errors.New("timeout"), []string{"me p%40ss"}},
		{"no escape", Config{User: "me", Password: "100%"}, refused, []string{"me 100%"}},
		{"a plus is no space", Config{User: "me", Password: "a+b"}, refused, []string{"me a+b"}},
		{"a connection URI", Config{User: "me", Password: "p%40ss", ConnectionURI: "mongodb://h"}, refused, []string{"me p%40ss"}},
	} {
		tc.config.Host, tc.config.Port = "db.internal", 27017
		var tried []string
		err := login(&tc.config, func(config *Config) error {
			tried = append(tried, config.User+" "+config.Password)
			assert.Equal(t, []string{"db.internal:27017"}, config.hosts(), tc.name)
			return tc.err
		})

		assert.Equal(t, tc.want, tried, tc.name)
		assert.Equal(t, tc.err, err, tc.name)
	}
}

func TestIsAuthError(t *testing.T) {
	assert.True(t, isAuthError(fmt.Errorf("pinging: %w", driver.Error{Code: 18})))
	assert.False(t, isAuthError(fmt.Errorf("pinging: %w", driver.Error{Code: 13})))
	assert.False(t, isAuthError(nil))
	assert.True(t, isAuthError(fmt.Errorf("ping: %w", driver.Error{Code: 8000, Message: "bad auth : authentication failed"})))
	assert.False(t, isAuthError(driver.Error{Code: 8000, Message: "user is not allowed to do action"}))
}

func TestValidate_RefusesAHostOfBlanks(t *testing.T) {
	for _, host := range []string{"", " ", ",", " , "} {
		_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": host})
		require.Error(t, err, host)
	}
}
