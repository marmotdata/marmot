package oracle

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func silent(c net.Conn) { _, _ = io.Copy(io.Discard, c) }

// The driver leaves its socket open when a sign-in fails, so each wrong password would hold one until the garbage collector comes by.
func TestAFailedSignInLeavesNoSocketOpen(t *testing.T) {
	var open atomic.Int64
	config := listen(t, silent, func(c net.Conn) {
		open.Add(1)
		defer open.Add(-1)
		// A packet of a type that is no answer to a connect packet.
		_, _ = c.Write([]byte{0, 8, 0, 0, 9, 0, 0, 0})
		silent(c)
	})
	config.SSL = false
	for range 10 {
		_, err := openConnection(t.Context(), config)
		require.Error(t, err)
	}
	time.Sleep(300 * time.Millisecond)
	assert.Zero(t, open.Load())
}

// The driver watches the context in a goroutine that takes the socket away while the other one starts TLS on it. A cancel at that moment would be a panic, which ends the plugin.
func TestACancelWhileTLSStartsIsNoPanic(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	config := listen(t, func(c net.Conn) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
		if s.Handshake() == nil {
			silent(s)
		}
	}, silent)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 1000 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(mrand.IntN(4000))*time.Microsecond) //nolint:gosec // G404: any moment will do
				_, _ = openConnection(ctx, config)
				cancel()
			}
		})
	}
	wg.Wait()
}
