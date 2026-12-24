package nats

import (
	"net"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddress(t *testing.T) {
	for host, want := range map[string]string{
		"nats.internal": "nats://nats.internal:4222",
		"10.0.0.4":      "nats://10.0.0.4:4222",
		"::1":           "nats://[::1]:4222",
		"[::1]":         "nats://[::1]:4222",
		"a,b":           "nats://a:4222,nats://b:4222",
		"a:4333, b":     "nats://a:4333,nats://b:4222",
		"[::1]:4333":    "nats://[::1]:4333",
	} {
		got, err := (&Config{Host: host, Port: 4222}).address()
		require.NoError(t, err, host)
		assert.Equal(t, want, got)
	}
}

func TestAddress_RefusesMoreThanAHostWithoutRepeatingIt(t *testing.T) {
	for _, host := range []string{"me:s3cret@127.0.0.1", "nats://s3cret", "a/s3cret", "a,", " ", "a:s3cret", "a b", "a%20s3cret"} {
		_, err := (&Config{Host: host, Port: 4222}).address()
		require.Error(t, err, host)
		assert.NotContains(t, err.Error(), "s3cret")
	}
}

func TestConnect_NeverReadsAnotherHostOutOfTheHost(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:4222")
	if err != nil {
		t.Skip("port 4222, which an address without a port means, is taken")
	}
	defer l.Close()
	var calls atomic.Int32
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			calls.Add(1)
			_ = conn.Close()
		}
	}()

	for _, host := range []string{"127.0.0.1://nats.internal.example/", "127.0.0.1/nats.internal.example", "nats.internal.example@127.0.0.1"} {
		s := &Source{config: &Config{Host: host, Port: 4222}}
		_, err := s.connect()
		require.Error(t, err, host)
	}
	assert.Zero(t, calls.Load())
}
