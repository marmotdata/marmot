package kafka

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
)

// defaultPort is where a broker is looked for when its address names no port, as the Kafka client does.
const defaultPort = "9092"

// errPlainText is what Go's TLS client says of a server that answers without TLS. Marmot knows a connection test that stopped there by it.
var errPlainText = tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}

// speaksPlainText reports whether every bootstrap server that can be reached speaks no TLS and answers a Kafka request sent without it, as turning TLS off is no help while one of them wants it. The request holds nothing secret.
func (s *Source) speaksPlainText(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found := false
	for _, addr := range s.bootstrapServers() {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(strings.Trim(addr, "[]"), defaultPort)
		}
		conn, err := dial(ctx, addr)
		if err != nil {
			continue
		}
		plain := refusesTLS(ctx, conn) && answersPlainText(ctx, addr)
		conn.Close()
		if !plain {
			return false
		}
		found = true
	}
	// Out of time, some servers may not have been asked
	return found && ctx.Err() == nil
}

// bootstrapServers lists the configured servers without the spaces people leave around the commas.
func (s *Source) bootstrapServers() []string {
	var servers []string
	for _, server := range strings.Split(s.config.BootstrapServers, ",") {
		if server = strings.TrimSpace(server); server != "" {
			servers = append(servers, server)
		}
	}
	return servers
}

func dial(ctx context.Context, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// refusesTLS reports whether the server hangs up on a TLS handshake or answers it with something else. One that completes it or sends an alert, as for want of a client certificate, does speak TLS.
func refusesTLS(ctx context.Context, conn net.Conn) bool {
	// Nothing is sent over it, so whose certificate it is does not matter.
	err := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).HandshakeContext(ctx) //nolint:gosec // G402: the handshake alone, to see whether there is one
	var other tls.RecordHeaderError
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.As(err, &other)
}

// answersPlainText asks for the versions a broker supports, which every broker answers before a client signs in, and reports whether the answer is to that request.
func answersPlainText(ctx context.Context, addr string) bool {
	conn, err := dial(ctx, addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	const correlation = 0x4d41524d
	request := binary.BigEndian.AppendUint32(nil, 10)    // What follows is ten bytes long
	request = binary.BigEndian.AppendUint16(request, 18) // ApiVersions
	request = binary.BigEndian.AppendUint16(request, 0)  // The first version of it
	request = binary.BigEndian.AppendUint32(request, correlation)
	request = binary.BigEndian.AppendUint16(request, 0xffff) // No client ID
	if _, err := conn.Write(request); err != nil {
		return false
	}
	answer := make([]byte, 8)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return false
	}
	return binary.BigEndian.Uint32(answer[4:]) == correlation
}
