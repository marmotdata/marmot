package cassandra

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ring is one Cassandra node speaking just enough of the native protocol, version 4, for the driver to connect and read system_schema.
type ring struct {
	mu        sync.Mutex
	keyspaces []string
	// broken fails a query on a table for a keyspace, both named as "tables shop".
	broken   map[string]uint32
	prepared []string
	port     int
}

const (
	cqlVarchar = 0x0D
	cqlUUID    = 0x0C
	cqlBool    = 0x04
	cqlInt     = 0x09
	cqlDouble  = 0x07
	cqlInet    = 0x10
	cqlMap     = 0x21
	cqlSet     = 0x22
)

type cell struct {
	name string
	kind uint16
	data []byte
}

func str(n, v string) cell { return cell{n, cqlVarchar, []byte(v)} }
func texts(n string, kind uint16, vs ...string) cell {
	count := len(vs)
	if kind == cqlMap {
		count /= 2
	}
	b := binary.BigEndian.AppendUint32(nil, uint32(count))
	for _, v := range vs {
		b = append(binary.BigEndian.AppendUint32(b, uint32(len(v))), v...)
	}
	return cell{n, kind, b}
}
func uuid(n string, last byte) cell {
	b := make([]byte, 16)
	b[6], b[8], b[15] = 0x40, 0x80, last
	return cell{n, cqlUUID, b}
}
func num(n string, v uint32) cell { return cell{n, cqlInt, binary.BigEndian.AppendUint32(nil, v)} }
func double(n string) cell        { return cell{n, cqlDouble, make([]byte, 8)} }
func inet(n string) cell          { return cell{n, cqlInet, []byte{127, 0, 0, 1}} }

func (r *ring) rows(table, ks string) [][]cell {
	switch table {
	case "system.local":
		return [][]cell{{str("key", "local"), str("release_version", "5.0.2"), str("cluster_name", "test"), str("data_center", "dc1"), str("rack", "r1"), uuid("host_id", 1), uuid("schema_version", 2),
			str("partitioner", "org.apache.cassandra.dht.Murmur3Partitioner"), inet("rpc_address"), inet("broadcast_address"), inet("listen_address"), texts("tokens", cqlSet, "0")}}
	case "system_schema.keyspaces":
		var out [][]cell
		for _, k := range r.keyspaces {
			out = append(out, []cell{str("keyspace_name", k), {"durable_writes", cqlBool, []byte{1}}, texts("replication", cqlMap, "class", "org.apache.cassandra.locator.SimpleStrategy", "replication_factor", "1")})
		}
		return out
	case "system_schema.tables":
		var out [][]cell
		for i, n := range []string{"orders", "users"} {
			out = append(out, []cell{str("table_name", n), uuid("id", byte(9+i)), str("comment", ""), texts("compaction", cqlMap), texts("compression", cqlMap), num("default_time_to_live", 0), num("gc_grace_seconds", 1), double("bloom_filter_fp_chance"), texts("caching", cqlMap), texts("flags", cqlSet)})
		}
		return out
	case "system_schema.views":
		return [][]cell{{str("view_name", "orders_by_day"), str("base_table_name", "orders"), {"include_all_columns", cqlBool, []byte{1}}, str("where_clause", ""), str("comment", ""), uuid("id", 20)}}
	}
	return nil
}

var cqlFrom = regexp.MustCompile(`(?s)SELECT\s+(.*?)\s+FROM\s+(\S+)`)

func (r *ring) answer(op byte, body []byte) (byte, []byte) {
	short := func(b []byte, v int) []byte { return binary.BigEndian.AppendUint16(b, uint16(v)) }
	long := func(b []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(b, v) }
	word := func(b []byte, s string) []byte { return append(short(b, len(s)), s...) }
	fail := func(code uint32, msg string) (byte, []byte) {
		b := word(long(nil, code), msg)
		switch code {
		case 0x1200: // a read timeout: consistency, received, wanted, data present
			b = append(long(long(short(b, 0x0A), 0), 1), 0)
		}
		return 0x00, b
	}
	query, ks := "", ""
	switch op {
	case 0x05:
		return 0x06, short(nil, 0)
	case 0x01, 0x0B:
		return 0x02, nil
	case 0x07, 0x09:
		query = string(body[4 : 4+binary.BigEndian.Uint32(body)])
	case 0x0A:
		n := int(binary.BigEndian.Uint16(body))
		id := body[2 : 2+n]
		r.mu.Lock()
		query = r.prepared[int(id[0])]
		r.mu.Unlock()
		rest := body[2+n+2+1:]
		if count := binary.BigEndian.Uint16(rest); count > 0 {
			ks = string(rest[6 : 6+binary.BigEndian.Uint32(rest[2:])])
		}
	}
	m := cqlFrom.FindStringSubmatch(query)
	if m == nil {
		return 0x08, long(nil, 1)
	}
	table := m[2]
	if op == 0x09 {
		r.mu.Lock()
		r.prepared = append(r.prepared, query)
		id := byte(len(r.prepared) - 1)
		r.mu.Unlock()
		b := append(short(long(nil, 4), 1), id)
		if !strings.Contains(query, "?") {
			return 0x08, long(long(long(long(long(b, 0), 0), 0), 4), 0) // nothing to bind
		}
		b = long(long(long(b, 1), 1), 0)
		b = short(word(word(b, "system_schema"), "x"), 0)
		b = b[:len(b)-2]
		b = short(word(b, "keyspace_name"), cqlVarchar)
		return 0x08, long(long(b, 4), 0) // no result metadata
	}
	if code, ok := r.broken[strings.TrimPrefix(table, "system_schema.")+" "+ks]; ok {
		return fail(code, "refused by the fake")
	}
	if table == "system.peers_v2" {
		return fail(0x2200, "unconfigured table peers_v2")
	}
	rows := r.rows(table, ks)
	if m[1] != "*" {
		for i, row := range rows {
			var picked []cell
			for _, want := range strings.Split(m[1], ",") {
				for _, c := range row {
					if c.name == strings.TrimSpace(want) {
						picked = append(picked, c)
					}
				}
			}
			rows[i] = picked
		}
	}
	b := long(long(nil, 2), 1)
	if len(rows) == 0 {
		b = long(b, 1)
		b = short(word(word(word(b, "s"), "t"), "c"), cqlVarchar)
		return 0x08, long(b, 0)
	}
	b = word(word(long(b, uint32(len(rows[0]))), "s"), "t")
	for _, c := range rows[0] {
		b = short(word(b, c.name), int(c.kind))
		switch c.kind {
		case cqlMap:
			b = short(short(b, cqlVarchar), cqlVarchar)
		case cqlSet:
			b = short(b, cqlVarchar)
		}
	}
	b = long(b, uint32(len(rows)))
	for _, row := range rows {
		for _, c := range row {
			b = append(long(b, uint32(len(c.data))), c.data...)
		}
	}
	return 0x08, b
}

func (r *ring) start(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	r.port = l.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				for {
					head := make([]byte, 9)
					if _, err := io.ReadFull(c, head); err != nil {
						return
					}
					body := make([]byte, binary.BigEndian.Uint32(head[5:]))
					if _, err := io.ReadFull(c, body); err != nil {
						return
					}
					op, out := byte(0), []byte(nil)
					if head[0] > 4 {
						msg := fmt.Sprintf("Invalid or unsupported protocol version (%d); the lowest supported version is 3 and the greatest is 4", head[0])
						out = append(binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint32(nil, 0x0A), uint16(len(msg))), msg...)
					} else {
						op, out = r.answer(head[4], body)
					}
					reply := append([]byte{0x84, 0, head[2], head[3], op}, binary.BigEndian.AppendUint32(nil, uint32(len(out)))...)
					if _, err := c.Write(append(reply, out...)); err != nil {
						return
					}
				}
			}()
		}
	}()
}

func (r *ring) read(t *testing.T, extra pluginsdk.RawConfig) (map[string]string, []pluginsdk.NotRead, error) {
	t.Helper()
	r.start(t)
	raw := pluginsdk.RawConfig{"hosts": []any{"127.0.0.1"}, "port": r.port, "connect_timeout_seconds": 5, "ssl": false}
	for k, v := range extra {
		raw[k] = v
	}
	s := &Source{}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	result, err := s.Discover(t.Context(), raw)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]string{}
	for _, a := range result.Assets {
		out[*a.MRN] = a.Type
	}
	return out, result.NotRead, nil
}

func TestTester_RefusedReads(t *testing.T) {
	whole, notRead, err := (&ring{keyspaces: []string{"crm", "shop"}}).read(t, nil)
	require.NoError(t, err)
	require.Empty(t, notRead)
	require.Len(t, whole, 8, "%v", whole)

	for name, code := range map[string]uint32{"unauthorised": 0x2100, "server error": 0x0000, "timeout": 0x1200} {
		t.Run(name, func(t *testing.T) {
			_, _, err := (&ring{keyspaces: []string{"crm", "shop"}, broken: map[string]uint32{"keyspaces ": code}}).read(t, nil)

			require.Error(t, err)

			got, notRead, err := (&ring{keyspaces: []string{"crm", "shop"}, broken: map[string]uint32{"tables shop": code}}).read(t, nil)
			require.NoError(t, err)
			assert.Len(t, got, 4)
			require.Len(t, notRead, 1)
			assert.Equal(t, "Keyspace", notRead[0].Type)
			assert.Equal(t, "Keyspace", whole[notRead[0].Under])

			got, notRead, err = (&ring{keyspaces: []string{"crm", "shop"}, broken: map[string]uint32{"views shop": code}}).read(t, nil)
			require.NoError(t, err)
			assert.Len(t, got, 7)
			require.Len(t, notRead, 1)
			assert.Equal(t, "View", notRead[0].Type)
			assert.Equal(t, "Keyspace", whole[notRead[0].Under])
		})
	}
}

// DataStax Enterprise leaves keyspaces a role may not describe out of system_schema, and a restored cluster may lack one.
func TestTester_AConfiguredKeyspaceThatIsNotThere(t *testing.T) {
	config := pluginsdk.RawConfig{"keyspaces": []any{"shop"}}
	whole, _, err := (&ring{keyspaces: []string{"crm", "shop"}}).read(t, config)
	require.NoError(t, err)
	require.Len(t, whole, 4)
	got, notRead, err := (&ring{keyspaces: []string{"crm"}}).read(t, config)
	if err == nil {
		assert.NotEmpty(t, notRead, "%d assets instead of %d, no error, nothing named", len(got), len(whole))
	}
}
