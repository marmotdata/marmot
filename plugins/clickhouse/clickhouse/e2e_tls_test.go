package clickhouse_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	chplugin "github.com/marmotdata/marmot/plugins/clickhouse/clickhouse"
)

// These tests start their own ClickHouse in Docker that serves HTTPS on 8443 and native TLS on 9440, both requiring a client certificate signed by a CA the test generates, with users that sign in by certificate alone:
//
//	MARMOT_TEST_CLICKHOUSE_TLS=1 go test ./clickhouse/ -run TestE2E_TLS -v
//
// MARMOT_TEST_CLICKHOUSE_IMAGE picks another image. The container is removed when the test ends.

const defaultTLSImage = "clickhouse/clickhouse-server:25.8.33.6"

const tlsServerConfig = `<clickhouse>
    <https_port>8443</https_port>
    <tcp_port_secure>9440</tcp_port_secure>
    <openSSL>
        <server>
            <certificateFile>/certs/server.crt</certificateFile>
            <privateKeyFile>/certs/server.key</privateKeyFile>
            <caConfig>/certs/ca.crt</caConfig>
            <verificationMode>strict</verificationMode>
            <loadDefaultCAFile>false</loadDefaultCAFile>
        </server>
    </openSSL>
</clickhouse>
`

// Each user signs in by the common name of its certificate and has a different readonly level in its profile, which changes which per-query settings ClickHouse lets the plugin send.
const tlsUsersConfig = `<clickhouse>
    <profiles>
        <readonly_settable>
            <readonly>2</readonly>
        </readonly_settable>
    </profiles>
    <users>
        <marmot_ro>
            <ssl_certificates><common_name>marmot_ro</common_name></ssl_certificates>
            <profile>readonly</profile>
            <networks><ip>::/0</ip></networks>
            <quota>default</quota>
        </marmot_ro>
        <marmot_ro2>
            <ssl_certificates><common_name>marmot_ro2</common_name></ssl_certificates>
            <profile>readonly_settable</profile>
            <networks><ip>::/0</ip></networks>
            <quota>default</quota>
        </marmot_ro2>
        <marmot_rw>
            <ssl_certificates><common_name>marmot_rw</common_name></ssl_certificates>
            <profile>default</profile>
            <networks><ip>::/0</ip></networks>
            <quota>default</quota>
        </marmot_rw>
    </users>
</clickhouse>
`

type tlsServer struct {
	pki                         *chplugin.TestPKI
	httpsPort, nativeSecurePort int
}

func startTLSClickHouse(t *testing.T) *tlsServer {
	t.Helper()
	if os.Getenv("MARMOT_TEST_CLICKHOUSE_TLS") == "" {
		t.Skip("MARMOT_TEST_CLICKHOUSE_TLS is not set, skipping the ClickHouse client certificate tests")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}

	pki := chplugin.NewTestPKI(t, "marmot_ro")
	for _, cn := range []string{"marmot_ro2", "marmot_rw"} {
		pki.IssueClient(t, cn, filepath.Join(pki.Dir, cn+".crt"), filepath.Join(pki.Dir, cn+".key"))
	}
	writeWorldReadable(t, filepath.Join(pki.Dir, "tls.xml"), tlsServerConfig)
	writeWorldReadable(t, filepath.Join(pki.Dir, "users.xml"), tlsUsersConfig)

	image := envOr("MARMOT_TEST_CLICKHOUSE_IMAGE", defaultTLSImage)
	out, err := exec.Command("docker", "run", "-d", "--rm",
		"-p", "127.0.0.1::8443", "-p", "127.0.0.1::9440", "-p", "127.0.0.1::9000",
		"-e", "CLICKHOUSE_USER=admin", "-e", "CLICKHOUSE_PASSWORD=admin",
		"-v", pki.Dir+":/certs:ro",
		"-v", filepath.Join(pki.Dir, "tls.xml")+":/etc/clickhouse-server/config.d/marmot-tls.xml:ro",
		"-v", filepath.Join(pki.Dir, "users.xml")+":/etc/clickhouse-server/users.d/marmot-users.xml:ro",
		image).CombinedOutput()
	require.NoError(t, err, "starting ClickHouse: %s", out)
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", "--tail", "50", id).CombinedOutput()
			t.Logf("ClickHouse logs:\n%s", logs)
		}
		_ = exec.Command("docker", "rm", "-f", id).Run()
	})

	s := &tlsServer{pki: pki, httpsPort: mappedPort(t, id, "8443"), nativeSecurePort: mappedPort(t, id, "9440")}
	admin := e2eParams{host: "127.0.0.1", port: mappedPort(t, id, "9000"), user: "admin", password: "admin"}
	waitForClickHouse(t, admin)
	admin.seed(t)
	return s
}

func writeWorldReadable(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644)) //nolint:gosec // G306: the ClickHouse container's own user reads it
}

func mappedPort(t *testing.T, id, port string) int {
	t.Helper()
	out, err := exec.Command("docker", "port", id, port+"/tcp").Output()
	require.NoError(t, err)
	line := strings.Fields(strings.TrimSpace(string(out)))[0]
	p, err := strconv.Atoi(line[strings.LastIndex(line, ":")+1:])
	require.NoError(t, err)
	return p
}

func waitForClickHouse(t *testing.T, p e2eParams) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		conn, err := clickhouse.Open(&clickhouse.Options{
			Addr: []string{"127.0.0.1:" + strconv.Itoa(p.port)},
			Auth: clickhouse.Auth{Username: p.user, Password: p.password},
		})
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err = conn.Ping(ctx)
			cancel()
			_ = conn.Close()
		}
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ClickHouse did not start: %v", err)
		}
		time.Sleep(time.Second)
	}
}

// config signs in as user with that user's certificate and no password.
func (s *tlsServer) config(protocol, user string) pluginsdk.RawConfig {
	certFile, keyFile := s.pki.ClientCertFile, s.pki.ClientKeyFile
	if user != "marmot_ro" {
		certFile, keyFile = filepath.Join(s.pki.Dir, user+".crt"), filepath.Join(s.pki.Dir, user+".key")
	}
	port := s.httpsPort
	if protocol == "native" {
		port = s.nativeSecurePort
	}
	return pluginsdk.RawConfig{
		"host":        "127.0.0.1",
		"port":        port,
		"protocol":    protocol,
		"user":        user,
		"database":    "shop",
		"secure":      true,
		"ca_file":     s.pki.CAFile,
		"cert_file":   certFile,
		"key_file":    keyFile,
		"server_name": "localhost",
	}
}

func TestE2E_TLS_ClientCertificateUsers(t *testing.T) {
	s := startTLSClickHouse(t)
	bin := buildBinary(t)

	// readonly is the level each query runs at: Marmot asks for 1, and a profile already at 2 keeps its own.
	cases := []struct {
		protocol, user string
		readonly       string
	}{
		{"http", "marmot_ro", "1"},
		{"http", "marmot_ro2", "2"},
		{"http", "marmot_rw", "1"},
		{"native", "marmot_ro", "1"},
		{"native", "marmot_ro2", "2"},
		{"native", "marmot_rw", "1"},
	}
	for _, tc := range cases {
		t.Run(tc.protocol+" "+tc.user, func(t *testing.T) {
			cfg := s.config(tc.protocol, tc.user)

			result, err := bin.Discover(t.Context(), cfg)
			require.NoError(t, err)
			assert.Equal(t, ordersMRN, *requireAsset(t, result, "Table", "orders").MRN)
			assert.Equal(t, customerTotalsMRN, *requireAsset(t, result, "View", "customer_totals").MRN)

			plan, chunks, err := bin.Query(t.Context(), cfg, pluginsdk.QueryRequest{
				Statement: "SELECT id, amount FROM shop.orders ORDER BY id",
				MaxRows:   2,
			})
			require.NoError(t, err)
			assert.Equal(t, []string{ordersMRN}, plan.ReferencedMRNs)
			var rows int
			for _, c := range chunks {
				rows += len(c.Rows)
			}
			assert.Equal(t, 2, rows)

			_, chunks, err = bin.Query(t.Context(), cfg, pluginsdk.QueryRequest{Statement: "SELECT toString(getSetting('readonly')) AS readonly"})
			require.NoError(t, err)
			require.NotEmpty(t, chunks)
			require.Len(t, chunks[0].Rows, 1)
			assert.Equal(t, tc.readonly, chunks[0].Rows[0][0])

			_, _, err = bin.Query(t.Context(), cfg, pluginsdk.QueryRequest{Statement: "SELECT 1; SELECT 2"})
			require.Error(t, err, "one statement per call")
		})
	}
}

func TestE2E_TLS_RefusesAConnectionWithoutAClientCertificate(t *testing.T) {
	s := startTLSClickHouse(t)
	bin := buildBinary(t)

	cfg := s.config("http", "marmot_ro")
	delete(cfg, "cert_file")
	delete(cfg, "key_file")

	_, err := bin.Discover(t.Context(), cfg)
	require.Error(t, err)
}
