package docker

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgreeAPI(t *testing.T) {
	for _, tc := range []struct{ newest, oldest, want, says string }{
		{"1.54", "1.40", "1.52", ""},
		{"1.52", "1.44", "1.52", ""},
		{"1.41", "1.12", "1.41", ""},
		{"1.40", "", "1.40", ""},
		{"1.39", "1.12", "", "too old"},
		{"1.70", "1.60", "", "too new"},
		{"", "", "", "not as Docker does"},
		{"2", "", "", "not as Docker does"},
	} {
		got, err := agreeAPI(versionInfo{APIVersion: tc.newest, MinAPIVersion: tc.oldest})
		assert.Equal(t, tc.want, got, tc.newest)
		if tc.says != "" {
			assert.ErrorContains(t, err, tc.says)
		}
	}
}

func dial(t *testing.T, raw pluginsdk.RawConfig) (*client, error) {
	t.Helper()
	_, ep, err := parseConfig(raw)
	require.NoError(t, err)
	c, err := connect(t.Context(), ep)
	if err == nil {
		t.Cleanup(c.close)
	}
	return c, err
}

func TestConnectOverASocket(t *testing.T) {
	f := newFake(t)
	path := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	server := &http.Server{Handler: f.Config.Handler} //nolint:gosec // G112: a test server
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })

	c, err := dial(t, pluginsdk.RawConfig{"host": "unix://" + path})
	require.NoError(t, err)
	info, err := c.info(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "tower", info.Name)
}

func TestConnectSaysWhatIsWrong(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	_, err := dial(t, pluginsdk.RawConfig{"host": closed.Listener.Addr().String()})
	assert.ErrorContains(t, err, "Docker does not answer at tcp://127.0.0.1:")

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>" + canary)) }))
	defer web.Close()
	_, err = dial(t, pluginsdk.RawConfig{"host": web.URL})
	assert.ErrorContains(t, err, "not Docker")
	assert.NotContains(t, err.Error(), canary)

	for status, says := range map[int]string{400: "write https://", 404: "not Docker", 502: "Check that Docker runs", 403: "does not allow GET /version", 500: "answered 500"} {
		f := newFake(t)
		f.fail["/version"] = refusal{status, canary}
		_, err = dial(t, f.config())
		assert.ErrorContains(t, err, says)
		assert.NotContains(t, err.Error(), canary)
	}

	// A redirect would send the plugin somewhere its config does not name.
	away := httptest.NewServer(http.RedirectHandler("http://192.0.2.1/", http.StatusFound))
	defer away.Close()
	_, err = dial(t, pluginsdk.RawConfig{"host": away.URL})
	assert.ErrorContains(t, err, "not Docker")

	f := newFake(t)
	f.fail["/info"] = refusal{403, "no"}
	c, err := dial(t, f.config())
	require.NoError(t, err)
	_, err = c.info(t.Context())
	assert.EqualError(t, err, "the endpoint does not allow GET /info")
}

func TestAnEndpointThatNeverAnswers(t *testing.T) {
	for name, start := range map[string]string{"nothing": "", "half an answer": `{"Version":`} {
		silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if start != "" {
				_, _ = w.Write([]byte(start))
				_ = http.NewResponseController(w).Flush()
			}
			<-r.Context().Done()
		}))
		_, ep, err := parseConfig(pluginsdk.RawConfig{"host": silent.URL})
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		_, err = connect(ctx, ep)
		cancel()
		assert.ErrorContains(t, err, "did not answer in time", name)
		silent.Close()
	}
}

func TestLogsThatAreNotShared(t *testing.T) {
	at := func(level, call string) string {
		return (&apiError{status: http.StatusForbidden, call: call, level: level}).Error()
	}
	assert.Equal(t, "container logs are not shared with Marmot: add MARMOT_DOCKER_LEVEL=read to the .env file beside its compose.yaml, or --level read to the filter's command, and run docker compose up -d", at("catalog", "GET /containers/web/logs"))
	assert.Equal(t, "the endpoint does not allow GET /containers/web/logs", at("", "GET /containers/web/logs"), "another filter")
	assert.Equal(t, "the endpoint does not allow GET /info", at("catalog", "GET /info"))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Marmot-Level", "catalog")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	c := &client{http: server.Client(), base: server.URL}
	_, err := c.open(t.Context(), "/containers/web/logs", nil)
	assert.ErrorContains(t, err, "container logs are not shared with Marmot")
}
