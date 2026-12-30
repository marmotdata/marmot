package cockroachdb

import (
	"net"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/stretchr/testify/require"
)

// fakeAnswer is what the fake server says to one statement: rows of text, or an error with a code.
type fakeAnswer struct {
	columns []string
	rows    [][]string
	code    string
}

// fakeServer speaks enough of the PostgreSQL protocol to answer statements with text. answer is asked with the database the connection named; a code for an empty statement refuses the connection.
func fakeServer(t *testing.T, answer func(database, sql string) fakeAnswer) (port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	var mu sync.Mutex
	locked := func(database, sql string) fakeAnswer {
		mu.Lock()
		defer mu.Unlock()
		return answer(database, sql)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveFake(conn, locked)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func serveFake(conn net.Conn, answer func(database, sql string) fakeAnswer) {
	defer func() { _ = conn.Close() }()
	b := pgproto3.NewBackend(conn, conn)
	start, err := b.ReceiveStartupMessage()
	if err != nil {
		return
	}
	startup, ok := start.(*pgproto3.StartupMessage)
	if !ok {
		return
	}
	database := startup.Parameters["database"]
	if a := answer(database, ""); a.code != "" {
		b.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: a.code, Message: "refused"})
		_ = b.Flush()
		return
	}
	b.Send(&pgproto3.AuthenticationOk{})
	b.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	b.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	send := func(sql string) {
		a := answer(database, sql)
		if a.code != "" {
			b.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: a.code, Message: "failed"})
			return
		}
		fields := make([]pgproto3.FieldDescription, len(a.columns))
		for i, c := range a.columns {
			fields[i] = pgproto3.FieldDescription{Name: []byte(c), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}
		}
		b.Send(&pgproto3.RowDescription{Fields: fields})
		for _, r := range a.rows {
			values := make([][]byte, len(r))
			for i, v := range r {
				values[i] = []byte(v)
			}
			b.Send(&pgproto3.DataRow{Values: values})
		}
		b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT")})
	}
	var parsed string
	for {
		if err := b.Flush(); err != nil {
			return
		}
		msg, err := b.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Query:
			send(m.String)
			b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		case *pgproto3.Parse:
			parsed = m.Query
			b.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Bind:
			b.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			send(parsed)
		case *pgproto3.Sync:
			b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		case *pgproto3.Terminate:
			return
		}
	}
}
