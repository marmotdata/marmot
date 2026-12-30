package suggest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
)

// hostCase is one entry of testdata/docker_hosts.yaml.
type hostCase struct {
	Host   string
	Who    string
	OS     string
	Marmot struct {
		Endpoint  string
		Contained bool
		DB        string
		// Answers is what inet_server_addr() and inet_server_port() of Marmot's database say, and Name what the database is called.
		Answers, Name string
		Connected     []struct {
			Plugin string
			Config map[string]any
		}
	}
	Containers []hostContainer
	Want       []struct {
		Of, Plugin, At []string
	}
	May map[string]string
}

type hostContainer struct {
	Name, Image, From, State, Project, Service string
	Ports, Networks, Env                       []string
	// Addresses are the container's own, one for each of its networks. Without them it gets some that are nobody else's.
	Addresses []string
	Labels    map[string]string
}

type imageFacts map[string]struct{ Env, Exposed []string }

func (f imageFacts) of(c hostContainer) (env, exposed []string) {
	ref := c.Image
	if c.From != "" {
		ref = c.From
	}
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/"), "library/")
	return f[ref].Env, f[ref].Exposed
}

// inspected is a container as Docker's API answers for it, with values that must never be kept.
func (f imageFacts) inspected(c hostContainer, number int) map[string]any {
	names, exposed := f.of(c)
	env := []string{}
	for _, n := range slices.Concat(names, c.Env) {
		env = append(env, n+"=canary-value")
	}
	ports := map[string]any{}
	for _, p := range exposed {
		ports[p] = nil
	}
	for _, p := range c.Ports {
		p, proto, ok := strings.Cut(p, "/")
		if !ok {
			proto = "tcp"
		}
		parts := strings.Split(p, ":")
		inside, outer := parts[len(parts)-1]+"/"+proto, parts[len(parts)-2]
		if len(parts) == 3 {
			ports[inside] = []any{map[string]any{"HostIp": parts[0], "HostPort": outer}}
			continue
		}
		ports[inside] = []any{map[string]any{"HostIp": "0.0.0.0", "HostPort": outer}, map[string]any{"HostIp": "::", "HostPort": outer}}
	}
	labels := map[string]string{}
	maps.Copy(labels, c.Labels)
	if c.Project != "" {
		labels["com.docker.compose.project"], labels["com.docker.compose.service"] = c.Project, c.Service
	}
	networks, mode := map[string]any{}, "bridge"
	on := c.Networks
	if len(on) == 0 {
		on = []string{"bridge"}
	}
	for i, n := range on {
		ip := fmt.Sprintf("10.255.%d.%d", i, number+2)
		if i < len(c.Addresses) {
			ip = c.Addresses[i]
		}
		if n == "host" || n == "none" {
			ip = ""
		}
		networks[n], mode = map[string]any{"IPAddress": ip}, n
	}
	state := c.State
	if state == "" {
		state = "running"
	}
	return map[string]any{
		"Id": fmt.Sprintf("%x", sha256.Sum256([]byte(c.Name))), "Name": "/" + c.Name, "Image": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(c.Image))),
		"State":           map[string]any{"Status": state, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "0001-01-01T00:00:00Z"},
		"Config":          map[string]any{"Image": c.Image, "Labels": labels, "Env": env},
		"HostConfig":      map[string]any{"NetworkMode": mode, "RestartPolicy": map[string]any{"Name": "unless-stopped"}},
		"NetworkSettings": map[string]any{"Networks": networks, "Ports": ports},
		"Mounts":          []any{},
	}
}

// fakeDocker answers the Engine API's read calls for one host.
func fakeDocker(t *testing.T, h hostCase, facts imageFacts) string {
	t.Helper()
	var list, images []any
	byID, listed := map[string]any{}, map[string]bool{}
	networks := map[string]bool{"bridge": true, "host": true, "none": true}
	for i, c := range h.Containers {
		full := facts.inspected(c, i)
		for _, n := range c.Networks {
			networks[n] = true
		}
		byID[full["Id"].(string)] = full
		config := full["Config"].(map[string]any)
		list = append(list, map[string]any{"Id": full["Id"], "Names": []string{"/" + c.Name}, "Image": c.Image, "ImageID": full["Image"], "Labels": config["Labels"], "State": full["State"].(map[string]any)["Status"]})
		if listed[c.Image] {
			continue
		}
		listed[c.Image] = true
		images = append(images, map[string]any{"Id": full["Image"], "RepoTags": []string{c.Image}, "Created": 1, "Size": 1})
	}
	var nets []any
	for n := range networks {
		nets = append(nets, map[string]any{"Name": n, "Driver": "bridge", "Scope": "local"})
	}
	system := h.OS
	if system == "" {
		system = "Debian GNU/Linux 13 (trixie)"
	}
	version := regexp.MustCompile(`^/v1\.\d+`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch path := version.ReplaceAllString(r.URL.Path, ""); path {
		case "/version":
			out = map[string]any{"Version": "29.4.0", "ApiVersion": "1.52", "MinAPIVersion": "1.40"}
		case "/info":
			out = map[string]any{"Name": h.Host, "OperatingSystem": system, "Architecture": "x86_64"}
		case "/containers/json":
			out = list
		case "/images/json":
			out = images
		case "/networks":
			out = nets
		case "/volumes":
			out = map[string]any{"Volumes": []any{}}
		default:
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			if out = byID[id]; out == nil {
				http.NotFound(w, r)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return "tcp://" + srv.Listener.Addr().String()
}

// dockerPlugin is the Docker plugin of this tree, built and started the way Marmot does.
func dockerPlugin(t *testing.T) plugin.Source {
	t.Helper()
	return builtPlugin(t, "docker")
}

func builtPlugin(t *testing.T, id string) plugin.Source {
	t.Helper()
	path := filepath.Join(t.TempDir(), "marmot-plugin-"+id)
	cmd := exec.Command("go", "build", "-p", "2", "-o", path, ".")
	cmd.Dir = filepath.Join("..", "..", "..", "plugins", id)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	plugin.LoadBinary(path)
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(id) })
	source, err := plugin.GetRegistry().GetSource(id)
	require.NoError(t, err)
	return source
}

// discovered is what a run of the plugin would send for the endpoint.
func discovered(t *testing.T, source plugin.Source, endpoint string) []runs.CreateAssetInput {
	t.Helper()
	config, err := source.Validate(plugin.RawPluginConfig{"host": endpoint})
	require.NoError(t, err)
	result, err := source.Discover(t.Context(), config)
	require.NoError(t, err)
	var out []runs.CreateAssetInput
	for _, a := range result.Assets {
		out = append(out, runs.CreateAssetInput{Name: *a.Name, MRN: a.MRN, Type: a.Type, Providers: a.Providers, Metadata: a.Metadata, Tags: a.Tags})
	}
	return out
}

// runOnce sends assets through a run of a pipeline that Marmot runs itself and waits until its clues are in.
func runOnce(t *testing.T, e *env, s *runs.Schedule, assets []runs.CreateAssetInput) {
	t.Helper()
	ctx, owner := context.Background(), "schedule:"+s.ID
	run, err := e.runs.StartRunAs(ctx, s.Name, "docker", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.runs.ProcessEntities(ctx, run.RunID, assets, nil, nil, nil, nil, s.Name, "docker")
	require.NoError(t, err)
	for _, a := range response.Assets {
		require.Empty(t, a.Error, a.Name)
	}
	run.Status, run.Owner, run.PipelineName, run.SourceName = plugin.StatusCompleted, owner, s.Name, "docker"
	// The observer works beside the run and could still be at it when the test goes on, so its work is done here instead and waited for.
	e.runs.SetFinishObserver(nil)
	defer e.runs.SetFinishObserver(e.suggest)
	require.NoError(t, e.runs.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	require.NoError(t, e.suggest.refresh(ctx, run))
}

// onlyItsAddress checks that the settings of an offer are its address and nothing else, but for the user of an official image (TestTheUserOfAnOfficialImageIsOffered).
func onlyItsAddress(t *testing.T, manifest *install.Manifest, s Suggestion) {
	t.Helper()
	at := mustAddress(t, s.Address)
	want := manifest.Plugins[s.PluginID].Recognises.Settings.For(at.host, at.port)
	got := maps.Clone(s.Config)
	if user, named := got["user"]; named {
		require.Equal(t, map[string]any{"postgresql": "postgres", "mariadb": "root"}[s.PluginID], user)
		require.Empty(t, s.Seen.Image, "only for the image its makers publish")
		delete(got, "user")
	}
	require.Equal(t, want, got)
}

func mustAddress(t *testing.T, s string) address {
	t.Helper()
	host, port, err := net.SplitHostPort(s)
	require.NoError(t, err)
	n, err := strconv.Atoi(port)
	require.NoError(t, err)
	return address{host, n}
}

// What the engine gets wrong against the truth in docker_hosts.yaml, and why. The truth stays as it was written before the first run.
var (
	knownWrong = []string{
		// Connected under a public name, which nothing on the Docker host shows.
		"19 srv-bi: metabase as metabase at host.docker.internal:3000: nobody wants it",
		"19 srv-bi: warehouse as postgresql at host.docker.internal:5432: nobody wants it",
		// A replica looks like any second database of a project.
		"27 db-ha-lab: ha-postgresql-slave-1 as postgresql at localhost:5433: the same thing twice",
	}
	knownMissed = []string{
		// On the host's own network Docker lists no ports.
		"25 mediabox: mariadb at localhost:3306",
		// It listens on another port than its image does.
		"28 workbench: second-pg at localhost:5433",
	}
)

// TestThirtyDockerHosts runs hosts as people have them through the real Docker plugin, a real run and the real engine, against what was written down beforehand.
func TestThirtyDockerHosts(t *testing.T) {
	wrong, missed := judgeHosts(t, "testdata/docker_hosts.yaml", 30)
	assert.ElementsMatch(t, knownWrong, wrong)
	assert.ElementsMatch(t, knownMissed, missed)
}

// TestTwentyMoreDockerHosts is the second round, whose truth was written before the engine's changes since the first were read.
func TestTwentyMoreDockerHosts(t *testing.T) {
	wrong, missed := judgeHosts(t, "testdata/docker_hosts2.yaml", 20)
	assert.Empty(t, wrong)
	assert.ElementsMatch(t, []string{
		// Only a database counts without a published port, since its image starts workers as well.
		"10 bi02: superset at superset:8088",
		"17 jobs01: jobs-rabbitmq-1 at jobs-rabbitmq-1:15672",
		// A connected 10.20.0.7:5432 may be this machine.
		"14 xps15: scratch-db at localhost:5432",
	}, missed)
}

// judgeHosts runs every host of a file and returns what was offered against its truth and what of it was not.
func judgeHosts(t *testing.T, file string, count int) (wrong, missed []string) {
	t.Helper()
	var hosts []hostCase
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(data, &hosts))
	require.Len(t, hosts, count)
	facts := imageFacts{}
	known, err := filepath.Glob("testdata/image_facts*.json")
	require.NoError(t, err)
	for _, known := range known {
		data, err = os.ReadFile(known)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &facts))
	}
	source := dockerPlugin(t)
	manifest, err := install.CoreManifest()
	require.NoError(t, err)

	var right, open []string
	for i, h := range hosts {
		e := newEnv(t)
		db := mustAddress(t, h.Marmot.DB)
		own := []string{db.String()}
		// The first three rounds were written when the quick start came with a sample database of Marmot's own.
		if h.Marmot.Answers == "" {
			own = append(own, "sample:5432")
		}
		e.suggest = NewService(e.db, manifest, Here{Databases: own, Contained: h.Marmot.Contained, Database: h.Marmot.Name})
		e.suggest.answers = func(context.Context) (ownDatabase, error) {
			if h.Marmot.Answers == "" {
				return ownDatabase{}, nil
			}
			// On the networks of Docker, here or on Marmot's own machine, a container's name leads to the container itself.
			direct := h.Marmot.Contained && !strings.ContainsAny(db.host, ".:") && db.host != "localhost"
			return ownDatabase{answers: mustAddress(t, h.Marmot.Answers), direct: direct}, nil
		}
		docker := e.connect("containers", "docker", map[string]any{"host": h.Marmot.Endpoint})
		for n, c := range h.Marmot.Connected {
			e.connect(fmt.Sprintf("connected-%d", n), c.Plugin, c.Config)
		}
		runOnce(t, e, docker, discovered(t, source, fakeDocker(t, h, facts)))
		got, err := e.suggest.List(t.Context())
		require.NoError(t, err)

		at := fmt.Sprintf("%d %s", i+1, h.Host)
		met := make([]bool, len(h.Want))
		for _, s := range got {
			what := fmt.Sprintf("%s: %s as %s at %s", at, s.Seen.Name, s.PluginID, s.Address)
			onlyItsAddress(t, manifest, s)
			if why, ok := h.May[s.Seen.Name]; ok {
				open = append(open, what+" ("+why+")")
				continue
			}
			n := slices.IndexFunc(h.Want, func(w struct{ Of, Plugin, At []string }) bool { return slices.Contains(w.Of, s.Seen.Name) })
			switch {
			case n < 0:
				wrong = append(wrong, what+": nobody wants it")
			case met[n]:
				wrong = append(wrong, what+": the same thing twice")
			case !slices.Contains(h.Want[n].Plugin, s.PluginID):
				wrong = append(wrong, what+": another plugin")
			case !slices.Contains(h.Want[n].At, s.Address):
				wrong = append(wrong, what+fmt.Sprintf(": not where it answers, %v", h.Want[n].At))
				met[n] = true
			default:
				right = append(right, what)
				met[n] = true
			}
		}
		for n, w := range h.Want {
			if !met[n] {
				missed = append(missed, fmt.Sprintf("%s: %s at %s", at, w.Of[0], w.At[0]))
			}
		}
	}
	t.Logf("right %d, wrong %d, missed %d, open %d\nright:\n  %s\nwrong:\n  %s\nmissed:\n  %s\nopen:\n  %s", len(right), len(wrong), len(missed), len(open), strings.Join(right, "\n  "), strings.Join(wrong, "\n  "), strings.Join(missed, "\n  "), strings.Join(open, "\n  "))
	return wrong, missed
}
