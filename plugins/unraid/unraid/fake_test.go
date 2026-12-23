package unraid

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// canary is planted wherever Unraid could return a secret, a serial number or a note. It must never come out of the plugin.
	canary = "MARMOT_CANARY_7f3a91"
	key    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type obj = map[string]any

// questions is everything the plugin may ask, with the part it belongs to. The fake refuses any other text, and published_test.go holds the list against Unraid's own schema.
var questions = map[string]part{
	askServer: partServer, askArray: partDisks, askHistory: partDisks, askState: partState, askShares: partShares, askContainers: partContainers, askUpdates: partContainers, askVMs: partVMs,
}

// field is one field of a question with the fields below it.
type field struct {
	name  string
	below []field
}

// parse reads the fields of a question, which hold no arguments, aliases or fragments.
func parse(question string) []field {
	_, body, _ := strings.Cut(question, "{")
	words := strings.Fields(strings.NewReplacer("{", " { ", "}", " } ").Replace(body))
	var read func() []field
	read = func() []field {
		var out []field
		for len(words) > 0 {
			word := words[0]
			words = words[1:]
			switch word {
			case "{":
				out[len(out)-1].below = read()
			case "}":
				return out
			default:
				out = append(out, field{name: word})
			}
		}
		return out
	}
	return read()
}

// pick returns the asked fields of a value, as GraphQL does, and the name of a field that isn't there.
func pick(value any, fields []field) (any, string) {
	if list, ok := value.([]obj); ok {
		out := []any{}
		for _, item := range list {
			got, missing := pick(item, fields)
			if missing != "" {
				return nil, missing
			}
			out = append(out, got)
		}
		return out, ""
	}
	from, ok := value.(obj)
	if !ok || from == nil || len(fields) == 0 {
		return value, ""
	}
	out := obj{}
	for _, f := range fields {
		inner, ok := from[f.name]
		if !ok {
			return nil, f.name
		}
		got, missing := pick(inner, f.below)
		if missing != "" {
			return nil, missing
		}
		out[f.name] = got
	}
	return out, ""
}

// fakeUnraid stands in for the API of one server. Its answers were written by hand from the published schema and Unraid's own sample files of a server's state.
type fakeUnraid struct {
	*httptest.Server
	t     *testing.T
	mu    sync.Mutex
	asked []string
	data  obj
	// refuse answers a part with an error of this code and text.
	refuse map[part][2]string
	// answer takes over the whole reply when it is set.
	answer http.HandlerFunc
}

func (f *fakeUnraid) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.answer != nil {
		f.answer(w, r)
		return
	}
	var body struct {
		Query     string `json:"query"`
		Variables any    `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p, ok := questions[body.Query]
	if r.Method != http.MethodPost || r.URL.RequestURI() != "/graphql" || !ok || body.Variables != nil {
		f.t.Errorf("the plugin asked what it may not: %s %s %s", r.Method, r.URL, body.Query)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	f.asked = append(f.asked, body.Query)
	w.Header().Set("Content-Type", "application/json")
	refuse := func(code, message string) {
		_ = json.NewEncoder(w).Encode(obj{"data": nil, "errors": []obj{{"message": message, "path": []string{canary}, "extensions": obj{"code": code, "stacktrace": []string{canary}}}}})
	}
	if r.Header.Get("x-api-key") != key {
		refuse("UNAUTHENTICATED", "API key validation failed")
		return
	}
	if why, ok := f.refuse[p]; ok {
		refuse(why[0], why[1])
		return
	}
	data, missing := pick(f.data, parse(body.Query))
	if missing != "" {
		w.WriteHeader(http.StatusBadRequest)
		refuse("GRAPHQL_VALIDATION_FAILED", fmt.Sprintf("Cannot query field %q on type %q.", missing, canary))
		return
	}
	_ = json.NewEncoder(w).Encode(obj{"data": data})
}

var denies = [2]string{"FORBIDDEN", "Forbidden resource"}

// config points a pipeline at the fake.
func (f *fakeUnraid) config(extra ...obj) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"host": f.URL, "api_key": key}
	for _, e := range extra {
		maps.Copy(raw, e)
	}
	return raw
}

func with(base obj, extra ...obj) obj {
	for _, e := range extra {
		maps.Copy(base, e)
	}
	return base
}

func diskOf(name string, extra ...obj) obj {
	return with(obj{
		"id": canary, "idx": 1, "name": name, "device": "sdb", "size": 3907018532, "status": "DISK_OK", "rotational": true, "temp": 31, "numReads": 0, "numWrites": 0, "numErrors": 0,
		"fsSize": 3998833471, "fsFree": 1999416735, "fsUsed": 1999416736, "exportable": false, "warning": nil, "critical": nil, "fsType": "xfs", "comment": "the password is " + canary, "format": nil, "transport": "ata", "color": "GREEN_ON", "isSpinning": true,
	}, extra...)
}

func parityOf(name string, extra ...obj) obj {
	return diskOf(name, append([]obj{{"fsSize": nil, "fsFree": nil, "fsUsed": nil, "fsType": nil}}, extra...)...)
}

func shareOf(name string, used, free int64, extra ...obj) obj {
	return with(obj{"id": canary, "name": name, "free": free, "used": used, "size": 0, "include": []string{}, "exclude": []string{}, "cache": true, "nameOrig": name, "comment": canary}, extra...)
}

func containerOf(name, state, status string, extra ...obj) obj {
	return with(obj{
		"id": canary, "names": []string{"/" + name}, "image": "example/" + name + ":latest", "imageId": "sha256:1", "command": "run --password=" + canary, "created": 1, "ports": []obj{}, "labels": obj{"token": canary},
		"state": state, "status": status, "hostConfig": obj{"networkMode": canary}, "networkSettings": obj{"x": canary}, "mounts": []obj{}, "autoStart": true, "templatePath": canary, "isUpdateAvailable": false, "webUiUrl": canary,
	}, extra...)
}

func bind(source string) obj {
	return obj{"Type": "bind", "Source": source, "Destination": "/data/" + canary, "Mode": "rw", "RW": true, "Propagation": "rprivate"}
}

func vmOf(name, state string) obj {
	return obj{"id": canary, "uuid": canary, "name": name, "state": state}
}

// home is a server as many homes have it: one parity disk, two data disks, a pool of two SSDs, a USB stick and a few containers.
func home(t *testing.T) *fakeUnraid {
	t.Helper()
	f := &fakeUnraid{t: t, refuse: map[part][2]string{}, data: obj{
		"info": obj{"os": obj{"hostname": "Tower", "serial": canary, "fqdn": canary}, "versions": obj{"core": obj{"unraid": "7.2.9", "api": "4.37.7", "kernel": "6.12.98-Unraid"}}, "machineId": canary},
		"vars": obj{"csrfToken": canary, "regGuid": canary, "regTo": canary, "fsState": "Started", "startMode": "Normal", "fsNumUnmountable": 0, "mdNumDisabled": 1, "mdNumInvalid": 1, "mdNumMissing": 0},
		"array": obj{
			"state":    "STARTED",
			"parities": []obj{parityOf("parity")},
			"disks":    []obj{diskOf("disk1"), diskOf("disk2", obj{"temp": nil, "isSpinning": false, "fsFree": 79976669, "fsUsed": 3918856802})},
			"caches": []obj{
				diskOf("cache", obj{"rotational": false, "size": 976762584, "temp": 41, "fsType": "btrfs", "fsSize": 1000204886, "fsFree": 600122932, "fsUsed": 400081954}),
				diskOf("cache2", obj{"rotational": false, "size": 976762584, "temp": 42, "fsType": nil, "fsSize": nil, "fsFree": nil, "fsUsed": nil}),
			},
			"boot":              diskOf("flash", obj{"temp": nil, "size": 15631360, "fsType": "vfat", "fsSize": 16002396, "fsFree": 14402156, "fsUsed": 1600240}),
			"parityCheckStatus": obj{"status": "COMPLETED", "date": "2026-12-01T02:00:00.000Z", "progress": 0, "duration": 36000, "speed": "112", "errors": nil},
		},
		"parityHistory": []obj{
			{"date": "2026-12-01T02:00:00.000Z", "duration": 36000, "speed": "112", "status": "COMPLETED", "errors": 0},
			{"date": "2026-11-01T02:00:00.000Z", "duration": 36000, "speed": "112", "status": "COMPLETED", "errors": 12},
		},
		"shares": []obj{
			shareOf("media", 5918273538, 2079393404), shareOf("appdata", 400081954, 600122932), shareOf("isos", 5918273538, 2079393404), shareOf("disk1", 1999416736, 1999416735),
		},
		"docker": obj{"id": "docker", "containers": []obj{
			containerOf("plex", "RUNNING", "Up 3 days (healthy)", obj{"mounts": []obj{bind("/mnt/user/media/films"), bind("/mnt/cache/appdata/plex"), bind("/mnt/user/media")}, "ports": []obj{{"ip": "0.0.0.0", "privatePort": 32400, "publicPort": 32400, "type": "TCP"}, {"ip": "::", "privatePort": 32400, "publicPort": 32400, "type": "TCP"}, {"ip": "", "privatePort": 1900, "publicPort": nil, "type": "UDP"}}, "isUpdateAvailable": true}),
			containerOf("backup", "EXITED", "Exited (1) 2 hours ago", obj{"mounts": []obj{bind("/mnt/user/appdata"), bind("/mnt/remotes/nas/media")}}),
			containerOf("old-wiki", "EXITED", "Exited (0) 5 months ago", obj{"autoStart": false, "isUpdateAvailable": nil}),
		}},
		"vms": obj{"id": "vms", "domains": []obj{vmOf("Home Assistant", "RUNNING"), vmOf("Windows 11", "SHUTOFF")}},
	}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeUnraid) vars() obj { return f.data["vars"].(obj) }

func (f *fakeUnraid) array() obj { return f.data["array"].(obj) }

func (f *fakeUnraid) disk(name string) obj {
	for _, list := range []string{"parities", "disks", "caches"} {
		if disks := f.array()[list].([]obj); slices.ContainsFunc(disks, func(d obj) bool { return d["name"] == name }) {
			return disks[slices.IndexFunc(disks, func(d obj) bool { return d["name"] == name })]
		}
	}
	return f.array()["boot"].(obj)
}

func (f *fakeUnraid) containers() []obj { return f.data["docker"].(obj)["containers"].([]obj) }

// without takes a field away, as in an Unraid that is older than it.
func (f *fakeUnraid) without(name string) {
	for _, c := range f.containers() {
		delete(c, name)
	}
}
