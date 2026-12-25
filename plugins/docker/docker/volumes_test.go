package docker

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logged returns what discovery writes to the log of the run while the test lasts.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := logger
	t.Cleanup(func() { logger = old })
	logger = hclog.New(&hclog.LoggerOptions{Output: &out})
	return &out
}

func TestVolumesWithoutAName(t *testing.T) {
	out := logged(t)
	hash := func(c string) string { return strings.Repeat(c, 64) }
	mounts := func(names ...string) func(obj) {
		return func(c obj) {
			list := []obj{}
			for _, n := range names {
				list = append(list, obj{"Type": "volume", "Name": n, "Destination": "/" + n[:1], "RW": true})
			}
			c["Mounts"] = list
		}
	}
	f := newFake(t)
	f.containers = []obj{
		container("c1", "up", "a:1", nil, mounts(hash("a"), hash("c"))),
		container("c2", "down", "a:1", nil, func(c obj) { mounts(hash("b"), hash("c"))(c); c["State"].(obj)["Status"] = "exited" }),
		container("c3", "media-db-run-1", "a:1", map[string]string{labelOneOff: "True"}, mounts(hash("d"))),
	}
	volume := func(name string, labels map[string]string) obj {
		return obj{"Name": name, "Driver": "local", "Labels": labels}
	}
	f.volumes = []obj{
		volume(hash("a"), nil), volume(hash("b"), map[string]string{labelAnonymous: ""}), volume(hash("c"), nil), volume(hash("d"), nil),
		// Nobody uses these.
		volume(hash("e"), nil), volume(hash("f"), map[string]string{labelAnonymous: ""}),
		volume("backup", nil), volume(hash("e")[1:], nil), volume(strings.ToUpper(hash("e")), nil), volume(hash("e")+"-old", nil),
	}

	res := discoverFake(t, f)
	var got []string
	for _, a := range res.Assets {
		if a.Type == typeVolume {
			got = append(got, *a.Name)
		}
	}
	assert.ElementsMatch(t, []string{hash("a"), hash("b"), hash("c"), hash("d"), "backup", hash("e")[1:], strings.ToUpper(hash("e")), hash("e") + "-old"}, got)
	assert.Contains(t, out.String(), "2 unused volumes without a name were left out")
	assert.Equal(t, 1, strings.Count(out.String(), "\n"))

	// Its containers stay linked to a nameless volume, and so to each other when they share it.
	d := discovery{config: &Config{}, host: "tower"}
	users := map[string][]string{}
	for _, e := range res.Lineage {
		if e.Type == edgeDependsOn {
			users[e.Source] = append(users[e.Source], e.Target)
		}
	}
	assert.ElementsMatch(t, []string{d.mrn(typeContainer, "up"), d.mrn(typeContainer, "down")}, users[d.mrn(typeVolume, hash("c"))])

	out.Reset()
	f.volumes = f.volumes[:4]
	discoverFake(t, f)
	assert.Empty(t, out.String(), "nothing was left out")
}

func TestLeftOut(t *testing.T) {
	assert.Equal(t, "1 unused volume without a name was left out", leftOut(1))
	assert.Equal(t, "3,319 unused volumes without a name were left out", leftOut(3319))
}

// Docker answers 200 with a warning when a volume driver does not answer. Its volumes are not in the list and still there.
func TestVolumesOfADriverThatDoesNotAnswerAreNotGone(t *testing.T) {
	f := newFake(t)
	f.volumes = []obj{{"Name": "local-one", "Driver": "local"}}
	res, err := (&Source{}).Discover(t.Context(), f.config())
	require.NoError(t, err)
	assert.Empty(t, res.NotRead)

	f.volumeWarnings = []string{"error while listing volumes of driver nfs: user u at 10.0.0.9"}
	res, err = (&Source{}).Discover(t.Context(), f.config())
	require.NoError(t, err)
	require.Len(t, res.NotRead, 1)
	assert.Equal(t, typeVolume, res.NotRead[0].Type)
	assert.NotContains(t, res.NotRead[0].Reason, "10.0.0.9")
}

// An update removes a container and creates it again under its name, which may fall between the list and the read of it.
func TestAContainerCreatedAgainDuringTheReadIsFound(t *testing.T) {
	f := home(t)
	inner, lists := f.Config.Handler, 0
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			if lists++; lists == 1 {
				answer(w, 200, []obj{{"Id": strings.Repeat("e", 64), "Names": []string{"/vpn"}}})
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
	res, err := (&Source{}).Discover(t.Context(), f.config())
	require.NoError(t, err)
	assert.Equal(t, 2, lists)
	assert.True(t, slices.ContainsFunc(res.Assets, func(a pluginsdk.Asset) bool { return a.Type == typeContainer && *a.Name == "vpn" }))
}
