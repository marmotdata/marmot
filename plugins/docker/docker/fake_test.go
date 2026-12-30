package docker

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// canary is planted wherever Docker could return a secret. It must never come out of the plugin.
const canary = "MARMOT_CANARY_7f3a91"

type obj = map[string]any

// changes are the only calls that may not be a GET, and they carry nothing.
var changes = regexp.MustCompile(`^/v1\.\d+(/containers/[a-zA-Z0-9]+/(restart|stop|start))$`)

type refusal struct {
	status  int
	message string
}

// allowed are the only calls the plugin may make, with the query keys each may carry. The filter Marmot ships allows the same.
var allowed = []struct {
	path *regexp.Regexp
	keys []string
}{
	{regexp.MustCompile(`^/version$`), nil},
	{regexp.MustCompile(`^/v1\.\d+/(info|images/json|networks|volumes)$`), nil},
	{regexp.MustCompile(`^/v1\.\d+/containers/json$`), []string{"all"}},
	{regexp.MustCompile(`^/v1\.\d+/containers/[a-zA-Z0-9][a-zA-Z0-9_.-]*/json$`), nil},
	{regexp.MustCompile(`^/v1\.\d+/containers/[a-zA-Z0-9][a-zA-Z0-9_.-]*/logs$`), []string{"stdout", "stderr", "tail", "since"}},
	{regexp.MustCompile(`^/v1\.\d+/containers/[a-zA-Z0-9][a-zA-Z0-9_.-]*/stats$`), []string{"stream"}},
	{regexp.MustCompile(`^/v1\.\d+/events$`), []string{"since", "filters"}},
}

// fakeDocker stands in for the Engine API. It never touches a real socket.
type fakeDocker struct {
	*httptest.Server
	mu             sync.Mutex
	calls          []string
	version        obj
	info           obj
	containers     []obj
	images         []obj
	networks       []obj
	volumes        []obj
	volumeWarnings []string
	logs           []byte
	stats          obj
	// events is what the call for events answers at once, before it is held until the caller leaves or f.drop is closed.
	events string
	drop   chan struct{}
	// watchers is the number the filter gives when it holds no more calls for events.
	watchers string
	// readOnly refuses every change, as the filter does at its lowest level.
	readOnly bool
	posts    []string
	// afterPost is what a change does to its container beyond the usual.
	afterPost func(c obj)
	// fail answers a path with a status and a message.
	fail map[string]refusal
}

func newFake(t *testing.T) *fakeDocker {
	t.Helper()
	f := &fakeDocker{
		version: obj{"Version": "29.4.0", "ApiVersion": "1.54", "MinAPIVersion": "1.40", "Os": "linux", "Arch": "amd64"},
		info:    obj{"Name": "tower", "OperatingSystem": "Debian GNU/Linux 13", "Architecture": "x86_64", "Driver": "overlay2", "SecurityOptions": []string{"name=seccomp,profile=builtin"}, "ContainersRunning": 2, "ContainersStopped": 1, "Images": 3},
		fail:    map[string]refusal{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDocker) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	if m := changes.FindStringSubmatch(r.URL.RequestURI()); m != nil && r.Method == http.MethodPost && r.ContentLength == 0 {
		f.change(w, m[1], m[2])
		return
	}
	i := slices.IndexFunc(allowed, func(a struct {
		path *regexp.Regexp
		keys []string
	}) bool {
		return a.path.MatchString(r.URL.EscapedPath())
	})
	if r.Method != http.MethodGet || i < 0 {
		t.Errorf("the plugin made a call it may not: %s %s", r.Method, r.URL)
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	for key := range r.URL.Query() {
		if !slices.Contains(allowed[i].keys, key) {
			t.Errorf("the plugin sent query key %q on %s", key, r.URL.Path)
		}
	}
	path := regexp.MustCompile(`^/v1\.\d+`).ReplaceAllString(r.URL.Path, "")
	if e, ok := f.fail[path]; ok {
		if f.watchers != "" {
			w.Header().Set("Marmot-Watchers", f.watchers)
		}
		answer(w, e.status, obj{"message": e.message})
		return
	}
	switch path {
	case "/version":
		answer(w, 200, f.version)
	case "/info":
		answer(w, 200, f.info)
	case "/events":
		_, _ = w.Write([]byte(f.events))
		w.(http.Flusher).Flush()
		drop := f.drop
		f.mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-drop:
		}
		f.mu.Lock()
	case "/images/json":
		answer(w, 200, f.images)
	case "/networks":
		answer(w, 200, f.networks)
	case "/volumes":
		answer(w, 200, obj{"Volumes": f.volumes, "Warnings": f.volumeWarnings})
	case "/containers/json":
		list := []obj{}
		for _, c := range f.containers {
			config, state := c["Config"].(obj), c["State"].(obj)
			list = append(list, obj{"Id": c["Id"], "Names": []any{c["Name"]}, "Image": config["Image"], "ImageID": c["Image"], "Labels": config["Labels"], "State": state["Status"], "Mounts": c["Mounts"], "Command": "from the list " + canary})
		}
		answer(w, 200, list)
	default:
		m := regexp.MustCompile(`^/containers/([^/]+)/(json|logs|stats)$`).FindStringSubmatch(path)
		for _, c := range f.containers {
			if c["Id"] != m[1] && c["Name"] != "/"+m[1] {
				continue
			}
			switch m[2] {
			case "json":
				answer(w, 200, c)
			case "logs":
				_, _ = w.Write(f.logs)
			case "stats":
				answer(w, 200, f.stats)
			}
			return
		}
		answer(w, 404, obj{"message": "No such container: " + m[1]})
	}
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// config points a pipeline at the fake.
func (f *fakeDocker) config(extra ...obj) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"host": "tcp://" + f.Listener.Addr().String()}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	return raw
}

// container builds what inspect answers for a container; change edits it.
func container(id, name, image string, labels map[string]string, change func(c obj)) obj {
	c := obj{
		"Id": id, "Name": "/" + name, "Image": "sha256:" + repository(image), "RestartCount": 0,
		"State":           obj{"Status": "running", "Running": true, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "0001-01-01T00:00:00Z"},
		"Config":          obj{"Image": image, "Labels": labels, "Env": []string{"PATH=/usr/bin"}},
		"HostConfig":      obj{"NetworkMode": "bridge", "RestartPolicy": obj{"Name": "unless-stopped"}},
		"NetworkSettings": obj{"Networks": obj{"bridge": obj{}}},
		"Mounts":          []obj{},
	}
	if change != nil {
		change(c)
	}
	return c
}

func (f *fakeDocker) change(w http.ResponseWriter, path, verb string) {
	if f.readOnly {
		answer(w, 403, obj{"message": "marmot docker-proxy: " + canary})
		return
	}
	if e, ok := f.fail[path]; ok {
		answer(w, e.status, obj{"message": e.message})
		return
	}
	for _, c := range f.containers {
		if path != "/containers/"+c["Id"].(string)+"/"+verb {
			continue
		}
		f.posts = append(f.posts, path)
		if c["RestartCount"] = 0; verb == "stop" {
			c["State"] = obj{"Status": "exited", "ExitCode": 143, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T11:00:00Z"}
		} else {
			c["State"] = obj{"Status": "running", "StartedAt": "2026-12-01T12:00:00Z"}
		}
		if f.afterPost != nil {
			f.afterPost(c)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	answer(w, 404, obj{"message": "No such container"})
}
