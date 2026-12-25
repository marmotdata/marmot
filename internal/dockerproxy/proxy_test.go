package dockerproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const canary = "MARMOT_CANARY_7d1f"

// fake is a Docker daemon on a socket of the test's own that records every call that reaches it.
type fake struct {
	mu    sync.Mutex
	calls []*http.Request
	reply http.HandlerFunc
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r)
	f.mu.Unlock()
	f.reply(w, r)
}

func (f *fake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func says(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

func start(t *testing.T, level Level, reply http.HandlerFunc) (*fake, string, *bytes.Buffer) {
	t.Helper()
	// A socket's path holds about 100 characters, which t.TempDir can pass by itself.
	dir, err := os.MkdirTemp("", "d")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "d.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	f := &fake{reply: reply}
	daemon := &http.Server{Handler: f, ReadHeaderTimeout: time.Second}
	go func() { _ = daemon.Serve(listener) }()
	var logged bytes.Buffer
	server := httptest.NewUnstartedServer(nil)
	server.Config = newServer(Config{Socket: socket, Level: level, Log: zerolog.New(zerolog.SyncWriter(&logged))})
	server.Start()
	t.Cleanup(func() { server.Close(); _ = daemon.Close() })
	return f, server.URL, &logged
}

func call(t *testing.T, method, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// raw sends bytes as they are and returns the status line.
func raw(t *testing.T, url, request string) string {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", strings.TrimPrefix(url, "http://"))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(conn, request)
	require.NoError(t, err)
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return line
}

func TestInspectLosesEveryEnvironmentValue(t *testing.T) {
	_, url, logged := start(t, LevelRead, says(`{
		"Id":"abc","Name":"/web","RestartCount":2,"Path":"sh","Args":["-c","`+canary+`"],
		"State":{"Status":"running","Error":"bad `+canary+`","Health":{"Status":"unhealthy","Log":[{"ExitCode":1,"Output":"login with `+canary+`=x failed"},{"Output":"cut `+canary[:9]+`"}]}},
		"Config":{"Image":"nginx","Env":["PASSWORD=`+canary+`","URL=a=`+canary+`=x","LINES=1\n`+canary+`","FLAG=1","NO_VALUE=","BARE","1ST=`+canary+`"],"Cmd":["`+canary+`"],"Entrypoint":["env","A=`+canary+`"],"Healthcheck":{"Test":["`+canary+`"]},"CreateCommand":["-e","A=`+canary+`"],"Labels":{"env":"prod"}},
		"ContainerConfig":{"Env":["A=`+canary+`"]},
		"HostConfig":{"NetworkMode":"bridge","RestartPolicy":{"Name":"always"},"LogConfig":{"Config":{"splunk-token":"`+canary+`"}},"Env":["A=`+canary+`"]},
		"Later":{"Environment":{"A":"`+canary+`"}}}`))
	status, body := call(t, "GET", url+"/v1.47/containers/web/json")
	require.Equal(t, 200, status)
	assert.NotContains(t, body, canary[:9], "whole or cut short")
	assert.NotContains(t, logged.String(), canary)
	var got containerDetail
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	assert.Equal(t, []string{"PASSWORD", "URL", "LINES", "FLAG", "NO_VALUE"}, got.Config.Env)
	assert.Equal(t, "prod", got.Config.Labels["env"])
	assert.Equal(t, "always", got.HostConfig.RestartPolicy.Name)
	assert.NotEmpty(t, got.State.Error)
	assert.Equal(t, "unhealthy", got.State.Health.Status)
	assert.Equal(t, 1, got.State.Health.Log[0].ExitCode)
}

func TestInspectSaysThatAContainerIsDeletedWhenItStops(t *testing.T) {
	for _, want := range []bool{true, false} {
		_, url, _ := start(t, LevelRead, says(fmt.Sprintf(`{"HostConfig":{"AutoRemove":%t,"Binds":["/secret:/a"]}}`, want)))
		status, body := call(t, "GET", url+"/containers/web/json")
		assert.Equal(t, 200, status)
		assert.Contains(t, body, fmt.Sprintf(`"AutoRemove":%t`, want))
		assert.NotContains(t, body, "Binds")
	}
}

func namesOf(entries ...string) []string {
	var c containerDetail
	c.Config.Env = entries
	c.clean()
	return c.Config.Env
}

func TestOnlyNamesOfVariablesPass(t *testing.T) {
	for _, name := range []string{
		"PATH", "__CF_USER", "S3_BUCKET", "OAUTH2", "http_proxy", "npm_config_cache", "LC_ALL", "MSSQL_SA_PASSWORD_",
		"discovery.type", "xpack.security.enabled", "cluster.routing.allocation.disk.threshold_enabled",
		"NEO4J_server_memory_heap_initial__size", "GITEA__server__ROOT_URL", "OVERWRITE_SETTING_Accounts_TwoFactorAuthentication_By_Email_Enabled",
		"ConnectionStrings__Default", "Logging__LogLevel__Default", "accessKey",
	} {
		assert.Equal(t, []string{name}, namesOf(name+"=a=b"), name)
	}
	for _, entry := range []string{
		"", "=", "=a", "_=a", "BARE", "QUJD=", "EMPTY=", "QUJD=\r", "QUJD=\v", "QUJD== ", "AB_CD==", `QUJD=="`, "QUJD== # key", "bGFzdA==", "bGFzdDE=", "QUJD==", "1ST=a", "a b=c", "A-B=c", "A/B=c", "a+b=c", "A:B=c", "\tA=b", "A\n=b", "Ä=b", `"key": "a=b"`, "-----BEGIN PRIVATE KEY-----", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln=",
	} {
		assert.Empty(t, namesOf(entry), "%q", entry)
	}
	assert.NotNil(t, namesOf(), "an empty list and not null")
}

// The keys are made up from numbers, so that no real one is in the repository. PEM breaks lines at 64 characters and OpenSSH at 70.
func TestNoLineOfAPastedKeyPasses(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the test needs the same bytes every time
	padded := 0
	for n := range 10000 {
		der := make([]byte, 1180+n%50)
		for i := range der {
			der[i] = byte(random.UintN(256)) //nolint:gosec // G115: always below 256
		}
		text, width := base64.StdEncoding.EncodeToString(der), 64+n%2*6
		entries := []string{"BEFORE=1", "-----BEGIN PRIVATE KEY-----"}
		for len(text) > width {
			entries, text = append(entries, text[:width]), text[width:]
		}
		if strings.HasSuffix(text, "=") {
			padded++
		}
		require.Equal(t, []string{"BEFORE", "AFTER"}, namesOf(append(entries, text, "-----END PRIVATE KEY-----", "AFTER=1")...), "%q", text)
	}
	assert.Greater(t, padded, 5000)
}

// The texts are Docker 29's own, with parts of a value that was split, rewritten, joined or too short to look for.
func TestErrorsNeverRepeatDockersText(t *testing.T) {
	for text, want := range map[string]string{
		"":                              "",
		"unable to find user LEAK":      "its user does not exist in the image",
		"unable to find group LEAK":     "its group does not exist in the image",
		`invalid tmpfs option \"LEAK\"`: "Docker reported an error: run docker inspect on the host to read it",
		`error mounting \"/a\" to rootfs at \"proto:/LEAK@h/db\"`:                "a mount failed",
		`error during container init: exec: \"/bin/nope --password=LEAK\": stat`: "its command could not be run",
		`error during container init: exec: \"/bin/mount-LEAK\": stat`:           "its command could not be run",
		"open sysctl LEAK: unsafe procfs detected: fsmount:fscontext:proc":       "Docker reported an error: run docker inspect on the host to read it",
		"Bind for 0.0.0.0:80 failed: port is already allocated LEAK":             "a port it publishes is already in use",
	} {
		_, url, logged := start(t, LevelLifecycle, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"message":"`+text+`"}`)
				return
			}
			_, _ = io.WriteString(w, `{"Path":"LEAK","Args":["LEAK"],"State":{"Error":"`+text+`"},"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"","HostPort":"8080"}]}}}`)
		})
		status, failed := call(t, "POST", url+"/containers/web/start")
		assert.Equal(t, 400, status)
		_, body := call(t, "GET", url+"/containers/web/json")
		assert.NotContains(t, failed+body+logged.String(), "LEAK")
		var got containerDetail
		require.NoError(t, json.Unmarshal([]byte(body), &got))
		assert.Equal(t, want, got.State.Error)
		assert.Equal(t, "8080", got.HostConfig.PortBindings["80/tcp"][0].HostPort)
	}
}

func TestOtherAnswersLoseWhatIsNotNamed(t *testing.T) {
	answers := map[string]string{
		"/info":            `{"Name":"nas","HttpProxy":"http://u:` + canary + `@p","Labels":["a=` + canary + `"],"RegistryConfig":{"Mirrors":["` + canary + `"]}}`,
		"/volumes":         `{"Volumes":[{"Name":"nas","Options":{"o":"username=u,password=` + canary + `"},"Status":{"a":"` + canary + `"}}],"Warnings":["driver nfs: ` + canary + `"]}`,
		"/networks":        `[{"Name":"nas","Options":{"key":"` + canary + `"}}]`,
		"/containers/json": `[{"Names":["/nas"],"Command":"run --token ` + canary + `"}]`,
		"/images/json":     `[{"RepoTags":["nas"],"History":"` + canary + `"}]`,
		"/version":         `{"Version":"nas","Components":[{"Details":{"a":"` + canary + `"}}]}`,
		"/events":          `{"Type":"container","Action":"start","Actor":{"Attributes":{"name":"nas"}}}` + "\n" + `{"Type":"container","Action":"exec_create: login ` + canary + `","status":"exec_create: login ` + canary + `"}` + "\n",
	}
	for target, answer := range answers {
		_, url, _ := start(t, LevelRead, says(answer))
		status, body := call(t, "GET", url+target)
		assert.Equal(t, 200, status, target)
		assert.Contains(t, body, "nas", target)
		assert.NotContains(t, body, canary, target)
	}
}

// The plugin has to know that a volume driver did not answer, or it takes that driver's volumes for deleted.
func TestAWarningAboutVolumesGoesThrough(t *testing.T) {
	for answer, want := range map[string]int{`{"Volumes":[],"Warnings":["driver nfs: ` + canary + `"]}`: 1, `{"Volumes":[],"Warnings":null}`: 0, `{"Volumes":[]}`: 0} {
		_, url, _ := start(t, LevelRead, says(answer))
		_, body := call(t, "GET", url+"/volumes")
		var got struct{ Warnings []string }
		require.NoError(t, json.Unmarshal([]byte(body), &got), body)
		assert.Len(t, got.Warnings, want, body)
	}
}

func TestAnswersThatCannotBeReadAreRefused(t *testing.T) {
	for name, answer := range map[string]string{
		"text":             canary,
		"empty":            "",
		"cut short":        `{"Config":{"Env":["A=` + canary,
		"env as an object": `{"Config":{"Env":{"A":"` + canary + `"}}}`,
		"env as a string":  `{"Config":{"Env":"A=` + canary + `"}}`,
		"two documents":    `{"Id":"a"}{"Config":{"Env":["A=` + canary + `"]}}`,
		"a list":           `[{"Config":{"Env":["A=` + canary + `"]}}]`,
		"too large":        `{"Id":"` + canary + strings.Repeat("a", maxJSON) + `"}`,
	} {
		_, url, logged := start(t, LevelRead, says(answer))
		status, body := call(t, "GET", url+"/containers/web/json")
		assert.Equal(t, 502, status, name)
		assert.NotContains(t, body, canary, name)
		assert.NotContains(t, logged.String(), canary, name)
	}
}

func TestStrangeStatusesAreRefused(t *testing.T) {
	for _, status := range []int{201, 204, 206, 301, 302, 304} {
		_, url, _ := start(t, LevelRead, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/containers/web/archive")
			w.WriteHeader(status)
		})
		got, _ := call(t, "GET", url+"/containers/web/json")
		assert.Equal(t, 502, got, "%d", status)
	}
}

func TestDockersStatusPassesWithoutItsText(t *testing.T) {
	_, url, _ := start(t, LevelRead, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"No such container: web"}`)
	})
	status, body := call(t, "GET", url+"/containers/web/json")
	assert.Equal(t, 404, status)
	assert.JSONEq(t, `{"message":"Docker answered 404 Not Found"}`, body)
}

func TestRequestsWithMoreThanARequestLineNeverReachDocker(t *testing.T) {
	f, url, logged := start(t, LevelLifecycle, says(`{}`))
	const get, post = "GET /info HTTP/1.1\r\nHost: d\r\n", "POST /containers/web/stop HTTP/1.1\r\nHost: d\r\n"
	for name, request := range map[string]string{
		"body":                  post + "Content-Length: 5\r\n\r\n" + canary[:5],
		"body on a get":         get + "Content-Length: 5\r\n\r\n" + canary[:5],
		"chunked":               post + "Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
		"both lengths":          post + "Content-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n",
		"two lengths":           post + "Content-Length: 0\r\nContent-Length: 5\r\n\r\n",
		"upgrade":               post + "Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n",
		"websocket":             get + "Connection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		"http/2 upgrade":        get + "Connection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAAA\r\n\r\n",
		"http/2":                "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n",
		"expect":                post + "Expect: 100-continue\r\n\r\n",
		"web page":              post + "Origin: http://example.com\r\n\r\n",
		"whole address":         "GET http://docker/info HTTP/1.1\r\nHost: d\r\n\r\n",
		"options for all":       "OPTIONS * HTTP/1.1\r\nHost: d\r\n\r\n",
		"connect":               "CONNECT docker:2375 HTTP/1.1\r\nHost: d\r\n\r\n",
		"escaped slash":         "GET /containers%2fjson HTTP/1.1\r\nHost: d\r\n\r\n",
		"method in a header":    "GET /containers/web/stop HTTP/1.1\r\nHost: d\r\nX-HTTP-Method-Override: POST\r\n\r\n",
		"space before a header": "GET /info HTTP/1.1\r\nHost: d\r\nContent-Length : 5\r\n\r\n",
	} {
		line := raw(t, url, request)
		assert.Regexp(t, `^HTTP/1\.1 (4\d\d|505) `, line, name)
	}
	assert.Zero(t, f.count())
	assert.NotContains(t, logged.String(), canary[:5])
}

func TestDockerSeesOnlyMethodAndAddress(t *testing.T) {
	f, url, _ := start(t, LevelLifecycle, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	raw(t, url, "POST /v1.47/containers/web/stop?t=5 HTTP/1.1\r\nHost: evil\r\nX-Registry-Auth: a\r\nConnection: keep-alive, X-A\r\nX-A: b\r\n\r\n")
	require.Equal(t, 1, f.count())
	got := f.calls[0]
	assert.Equal(t, "POST /v1.47/containers/web/stop?t=5 docker", got.Method+" "+got.RequestURI+" "+got.Host)
	assert.Empty(t, got.Header.Get("X-Registry-Auth")+got.Header.Get("X-A"))
	assert.Zero(t, got.ContentLength)
}

func TestChangesPassOnTheStatus(t *testing.T) {
	for _, want := range []int{204, 304} {
		_, url, logged := start(t, LevelLifecycle, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(want) })
		status, body := call(t, "POST", url+"/containers/web/start")
		assert.Equal(t, want, status)
		assert.Empty(t, body)
		assert.Contains(t, logged.String(), "Passed on a change")
	}
}

func TestLogsAreBoundedAndKeepTheirFraming(t *testing.T) {
	_, url, _ := start(t, LevelRead, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		for {
			if _, err := w.Write(make([]byte, 64<<10)); err != nil {
				return
			}
		}
	})
	res, err := http.Get(url + "/containers/web/logs?stdout=1&tail=5") //nolint:noctx // a test
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	n, err := io.Copy(io.Discard, res.Body)
	require.NoError(t, err)
	assert.EqualValues(t, maxLogs, n)
	assert.Equal(t, "application/vnd.docker.multiplexed-stream", res.Header.Get("Content-Type"))
}

func TestStreamsEnd(t *testing.T) {
	for i := range routes {
		if strings.Contains(routes[i].path.String(), "events") || strings.Contains(routes[i].path.String(), "logs") {
			old := routes[i].limit
			routes[i].limit = 200 * time.Millisecond
			t.Cleanup(func() { routes[i].limit = old })
		}
	}
	for _, target := range []string{"/events", "/containers/web/logs?stdout=1&tail=5"} {
		_, url, _ := start(t, LevelRead, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintln(w, `{"Type":"container","Action":"start"}`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		began := time.Now()
		_, body := call(t, "GET", url+target)
		assert.Contains(t, body, "start")
		assert.Less(t, time.Since(began), 3*time.Second)
	}
}

func TestTooManyCallsAreTurnedAway(t *testing.T) {
	release := make(chan struct{})
	f, url, _ := start(t, LevelRead, func(w http.ResponseWriter, _ *http.Request) { <-release; _, _ = io.WriteString(w, `{}`) })
	var wg sync.WaitGroup
	for range maxCalls {
		wg.Go(func() { call(t, "GET", url+"/info") })
	}
	require.Eventually(t, func() bool { return f.count() == maxCalls }, 5*time.Second, 10*time.Millisecond)
	status, _ := call(t, "GET", url+"/info")
	assert.Equal(t, 503, status)
	close(release)
	wg.Wait()
	status, _ = call(t, "GET", url+"/info")
	assert.Equal(t, 200, status)
}

func TestHeldEventsLeaveTheReadsFree(t *testing.T) {
	f, url, _ := start(t, LevelRead, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	for range maxHeld {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/events", nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
	}
	for range maxCalls {
		status, _ := call(t, "GET", url+"/events")
		assert.Equal(t, 503, status)
	}
	assert.Equal(t, maxHeld, f.count())
	full, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/events", nil)
	require.NoError(t, err)
	refused, err := http.DefaultClient.Do(full)
	require.NoError(t, err)
	_ = refused.Body.Close()
	assert.Equal(t, "8", refused.Header.Get("Marmot-Watchers"), "the plugin tells a person this number")
	status, _ := call(t, "GET", url+"/info")
	assert.Equal(t, 200, status)

	hangUp()
	require.Eventually(t, func() bool {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/events", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == 200
	}, 5*time.Second, 20*time.Millisecond, "a caller that hangs up frees its place")
}

func TestListenAddress(t *testing.T) {
	for _, listen := range []string{":2375", "0.0.0.0:2375", "[::]:2375", "[::ffff:0.0.0.0]:2375", "0:2375"} {
		_, err := listenAddress(listen, false)
		assert.Error(t, err, listen)
	}
	for _, listen := range []string{":2375", "0.0.0.0:2375", "[::]:2375"} {
		_, err := listenAddress(listen, true)
		assert.NoError(t, err, listen)
	}
	addr, err := listenAddress("localhost:2375", false)
	require.NoError(t, err)
	assert.True(t, addr.IP.IsLoopback())
}

func TestServeStartsWithNothingAndStops(t *testing.T) {
	assert.Error(t, Serve(t.Context(), Config{Listen: "127.0.0.1:0", Level: "all"}))
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- Serve(ctx, Config{Listen: "127.0.0.1:0", Level: LevelRead, Socket: filepath.Join(t.TempDir(), "none"), Log: zerolog.Nop()})
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	assert.NoError(t, <-ended)
}

func TestServeOnASocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "docker.sock")
	serve := func() (func(), chan error) {
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- Serve(ctx, Config{Listen: "unix://" + path, Socket: "/nowhere.sock", Level: LevelRead, Log: zerolog.Nop()})
		}()
		return stop, done
	}
	answers := func() bool {
		conn, err := net.Dial("unix", path)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}

	// What a filter that was killed leaves.
	left, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	require.NoError(t, err)
	left.SetUnlinkOnClose(false)
	require.NoError(t, left.Close())

	stop, done := serve()
	require.Eventually(t, answers, 5*time.Second, 10*time.Millisecond)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	_, second := serve()
	require.ErrorContains(t, <-second, "something already listens")
	assert.True(t, answers(), "the first goes on")
	stop()
	require.NoError(t, <-done)

	require.ErrorContains(t, Serve(t.Context(), Config{Listen: "unix:///run/docker.sock", Socket: "/run/docker.sock", Level: LevelRead}), "Docker's own socket")

	// Docker is down, its socket is still there and has another path as well.
	dir := t.TempDir()
	docker, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "docker.sock"), Net: "unix"})
	require.NoError(t, err)
	docker.SetUnlinkOnClose(false)
	require.NoError(t, docker.Close())
	require.NoError(t, os.Symlink(dir, filepath.Join(dir, "run")))
	for _, other := range []string{"/run/docker.sock", "//docker.sock", "/./docker.sock"} {
		require.ErrorContains(t, Serve(t.Context(), Config{Listen: "unix://" + dir + other, Socket: filepath.Join(dir, "docker.sock"), Level: LevelRead}), "Docker's own socket")
	}
	assert.FileExists(t, filepath.Join(dir, "docker.sock"))

	if os.Getuid() != 0 {
		// Somebody listens who does not let us in.
		closed, err := net.Listen("unix", filepath.Join(dir, "closed.sock"))
		require.NoError(t, err)
		defer func() { _ = closed.Close() }()
		require.NoError(t, os.Chmod(filepath.Join(dir, "closed.sock"), 0))
		require.ErrorContains(t, Serve(t.Context(), Config{Listen: "unix://" + dir + "/closed.sock", Socket: "/nowhere.sock", Level: LevelRead}), "something already listens")
	}

	file := filepath.Join(t.TempDir(), "a file")
	require.NoError(t, os.WriteFile(file, []byte("mine"), 0o600))
	require.Error(t, Serve(t.Context(), Config{Listen: "unix://" + file, Socket: "/run/docker.sock", Level: LevelRead}))
	assert.FileExists(t, file)
}
