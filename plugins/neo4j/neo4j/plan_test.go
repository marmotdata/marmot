package neo4j

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The plan goes through the driver's own reading of a server's answer, since the fake connection hands over plans already converted.
func TestAPlanKeepsEveryChildAsTheServerSentIt(t *testing.T) {
	child := func(operator, details string, children ...any) map[string]any {
		return map[string]any{"operatorType": operator + "@neo4j", "args": map[string]any{"Details": details}, "identifiers": []any{}, "children": children}
	}
	uri := boltServer(t, child("ProduceResults", "s.word",
		child("Apply", "",
			child("CartesianProduct", "", child("NodeByLabelScan", "s:Secret"), child("NodeByLabelScan", "a:Open")),
			child("Union", "", child("NodeByLabelScan", "b:Second"), child("NodeByLabelScan", "c:Third"), child("NodeByLabelScan", "d:Fourth")))))

	c, err := dial(context.Background(), &Config{URI: uri, Username: "u", Password: "p"})
	require.NoError(t, err)
	defer c.close(context.Background())
	ex, err := c.explain(context.Background(), "neo4j", "MATCH (s:Secret), (a:Open) RETURN s.word")
	require.NoError(t, err)
	assert.True(t, ex.readOnly)
	assert.Equal(t, op("ProduceResults", "s.word",
		op("Apply", "",
			op("CartesianProduct", "", op("NodeByLabelScan", "s:Secret"), op("NodeByLabelScan", "a:Open")),
			op("Union", "", op("NodeByLabelScan", "b:Second"), op("NodeByLabelScan", "c:Third"), op("NodeByLabelScan", "d:Fourth")))), ex.plan)
}

// boltServer speaks just enough of Bolt 4.4 to answer every statement with no rows and this plan.
func boltServer(t *testing.T, plan map[string]any) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				serveBolt(c, plan)
			}()
		}
	}()
	return "bolt://" + listener.Addr().String()
}

func serveBolt(c net.Conn, plan map[string]any) {
	in := bufio.NewReader(c)
	if _, err := io.CopyN(io.Discard, in, 20); err != nil {
		return
	}
	_, _ = c.Write([]byte{0, 0, 4, 4})
	for {
		var message []byte
		for {
			var size [2]byte
			if _, err := io.ReadFull(in, size[:]); err != nil {
				return
			}
			chunk := make([]byte, binary.BigEndian.Uint16(size[:]))
			if len(chunk) == 0 {
				break
			}
			if _, err := io.ReadFull(in, chunk); err != nil {
				return
			}
			message = append(message, chunk...)
		}
		answer := map[string]any{}
		switch message[1] {
		case 0x01: // HELLO
			answer = map[string]any{"server": "Neo4j/5.26.0", "connection_id": "bolt-1"}
		case 0x02: // GOODBYE
			return
		case 0x10: // RUN
			answer = map[string]any{"fields": []any{}}
		case 0x3F: // PULL
			answer = map[string]any{"type": "r", "db": "neo4j", "plan": plan}
		}
		body := pack([]byte{0xB1, 0x70}, answer)
		out := size(nil, len(body))
		_, _ = c.Write(append(append(out, body...), 0, 0))
	}
}

// pack writes text, lists and maps as PackStream does.
func pack(to []byte, v any) []byte {
	switch v := v.(type) {
	case string:
		to = append(size(append(to, 0xD1), len(v)), v...)
	case []any:
		to = size(append(to, 0xD5), len(v))
		for _, x := range v {
			to = pack(to, x)
		}
	case map[string]any:
		to = size(append(to, 0xD9), len(v))
		for k, x := range v {
			to = pack(pack(to, k), x)
		}
	}
	return to
}

func size(to []byte, n int) []byte {
	return binary.BigEndian.AppendUint16(to, uint16(n)) //nolint:gosec // nothing here is longer than a plan of a few operators
}
