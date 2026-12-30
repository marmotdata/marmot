//go:build e2e

package slack

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// socket is the server's end of a websocket, as much of one as Socket Mode needs: whole text messages each way, pings and a close.
type socket struct {
	conn net.Conn
	mu   sync.Mutex
	gone chan struct{}
}

// errGone is for a connection that ended before what was sent on it was acknowledged.
var errGone = errors.New("Marmot closed its connection to Slack")

const (
	opText  = 1
	opClose = 8
	opPing  = 9
	opPong  = 10
)

// maxFrame is more than Marmot ever sends in one message.
const maxFrame = 1 << 20

func (c *socket) write(op byte, data []byte) error {
	head := []byte{0x80 | op}
	switch n := len(data); {
	case n < 126:
		head = append(head, byte(n))
	case n < 1<<16:
		head = binary.BigEndian.AppendUint16(append(head, 126), uint16(n))
	default:
		head = binary.BigEndian.AppendUint64(append(head, 127), uint64(n))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.conn.Write(append(head, data...))
	return err
}

func read(r io.Reader) (op byte, data []byte, err error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	if head[0]&0x80 == 0 || head[1]&0x80 == 0 {
		return 0, nil, errors.New("a message in parts or without a mask, which Marmot does not send")
	}
	n := uint64(head[1] & 0x7f)
	switch n {
	case 126:
		var size uint16
		err = binary.Read(r, binary.BigEndian, &size)
		n = uint64(size)
	case 127:
		err = binary.Read(r, binary.BigEndian, &n)
	}
	if err != nil {
		return 0, nil, err
	}
	if n > maxFrame {
		return 0, nil, fmt.Errorf("a message of %d bytes", n)
	}
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return 0, nil, err
	}
	data = make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	for i := range data {
		data[i] ^= mask[i%4]
	}
	return head[0] & 0x0f, data, nil
}

// connect takes the websocket Marmot opens and says hello.
func (s *Slack) connect(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" || r.URL.Query().Get("ticket") != "e2e" {
		s.t.Errorf("Marmot opened %s without a websocket's key or the ticket it was given", r.URL.Path)
		http.Error(w, "not a websocket", http.StatusBadRequest)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.t.Errorf("taking over the websocket: %v", err)
		return
	}
	defer conn.Close()
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	c := &socket{conn: conn, gone: make(chan struct{})}
	defer close(c.gone)
	if c.write(opText, []byte(`{"type":"hello","num_connections":1}`)) != nil {
		return // Marmot went away, and opens another
	}
	s.mu.Lock()
	s.socket = c
	s.mu.Unlock()
	s.listen(c, buf.Reader)
	s.mu.Lock()
	if s.socket == c {
		s.socket = nil
	}
	s.mu.Unlock()
}

// listen reads what Marmot acknowledges until the connection ends.
func (s *Slack) listen(c *socket, r *bufio.Reader) {
	for {
		op, data, err := read(r)
		switch {
		case err != nil || op == opClose:
			return
		case op == opPing:
			_ = c.write(opPong, data)
		case op == opText:
			var ack struct {
				ID      string          `json:"envelope_id"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(data, &ack); err != nil {
				s.t.Errorf("Marmot said something over Socket Mode that is not JSON: %v", err)
				return
			}
			s.mu.Lock()
			waiting := s.acks[ack.ID]
			delete(s.acks, ack.ID)
			s.mu.Unlock()
			if waiting != nil {
				waiting <- ack.Payload
			}
		}
	}
}

// deliver sends Marmot one envelope once it is connected, waits until it is acknowledged and returns what came with that.
func (s *Slack) deliver(kind string, payload map[string]any) json.RawMessage {
	s.t.Helper()
	for deadline := time.Now().Add(patience); ; time.Sleep(50 * time.Millisecond) {
		s.mu.Lock()
		c := s.socket
		s.mu.Unlock()
		if c != nil {
			got, err := s.send(c, kind, payload)
			if err != nil {
				s.t.Fatal(err)
			}
			return got
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("Marmot opened no connection to Slack within %s", patience)
		}
	}
}

// send sends an envelope on a connection and returns what came with its acknowledgement, or errGone when the connection ends first.
func (s *Slack) send(c *socket, kind string, payload map[string]any) (json.RawMessage, error) {
	acked := make(chan json.RawMessage, 1)
	s.mu.Lock()
	s.n++
	id := fmt.Sprintf("envelope-%d", s.n)
	s.acks[id] = acked
	s.mu.Unlock()
	raw, err := json.Marshal(map[string]any{"type": kind, "envelope_id": id, "accepts_response_payload": kind == "slash_commands", "payload": payload})
	if err != nil {
		return nil, err
	}
	if c.write(opText, raw) != nil {
		return nil, errGone
	}
	select {
	case got := <-acked:
		return got, nil
	case <-c.gone:
		return nil, errGone
	case <-time.After(ackWithin):
		return nil, fmt.Errorf("Marmot did not acknowledge %s within %s, and Slack gives it three seconds", kind, ackWithin)
	}
}
