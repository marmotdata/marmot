//go:build e2e

package truenas

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // RFC 6455 answers a handshake with SHA-1.
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
)

// socket is the server's end of a WebSocket (RFC 6455), with only what one JSON message at a time needs, because this module has no dependencies.
type socket struct {
	net.Conn
	in *bufio.Reader
}

func upgrade(w http.ResponseWriter, r *http.Request) (*socket, error) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // see the import
	_, err = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
	return &socket{conn, rw.Reader}, err
}

// read returns the next text message, and an error once the client closes.
func (s *socket) read() ([]byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(s.in, head[:]); err != nil {
		return nil, err
	}
	if head[0] != 0x81 || head[1]&0x80 == 0 {
		return nil, errors.New("not a whole masked text message")
	}
	size := uint64(head[1] & 0x7f)
	if size >= 126 {
		length := make([]byte, 8)
		if _, err := io.ReadFull(s.in, length[8-map[uint64]int{126: 2, 127: 8}[size]:]); err != nil {
			return nil, err
		}
		size = binary.BigEndian.Uint64(length)
	}
	if size > 1<<20 {
		return nil, errors.New("message too long")
	}
	data := make([]byte, 4+size)
	if _, err := io.ReadFull(s.in, data); err != nil {
		return nil, err
	}
	mask, text := data[:4], data[4:]
	for i := range text {
		text[i] ^= mask[i%4]
	}
	return text, nil
}

func (s *socket) write(text []byte) error {
	head := binary.BigEndian.AppendUint64([]byte{0x81, 127}, uint64(len(text)))
	_, err := s.Write(append(head, text...))
	return err
}
