package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change.

type linksEnv struct {
	t        *testing.T
	db       *pgxpool.Pool
	svc      asset.Service
	h        *Handler
	accounts map[string]string
}

func newLinksEnv(t *testing.T) *linksEnv {
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	e := &linksEnv{t: t, db: db, svc: svc, h: &Handler{assetService: svc}, accounts: map[string]string{}}
	for _, name := range []string{"ana", "ben"} {
		var id string
		require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ($1, $1) RETURNING id::text`, name).Scan(&id))
		e.accounts[name] = id
	}
	return e
}

func (e *linksEnv) create(name string) string {
	mrn := "mrn://asset/table/postgresql/" + name
	a, err := e.svc.Create(e.t.Context(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test", Writer: "run:nightly/postgresql", Role: asset.RoleNative})
	require.NoError(e.t, err)
	return a.ID
}

func (e *linksEnv) save(caller, id string, names string) (int, string) {
	return e.saveLinks(caller, id, linksOf(names))
}

func (e *linksEnv) saveLinks(caller, id string, links []asset.ExternalLink) (int, string) {
	data, err := json.Marshal(map[string]any{"external_links": links})
	require.NoError(e.t, err)
	r := httptest.NewRequest(http.MethodPut, "/api/v1/assets/"+id, bytes.NewReader(data)).
		WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: e.accounts[caller], Username: caller, Name: caller, Active: true})))
	r.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	e.h.updateAsset(rec, r)
	return rec.Code, rec.Body.String()
}

func (e *linksEnv) saves(caller, id string, names string) {
	e.t.Helper()
	code, body := e.save(caller, id, names)
	require.Equal(e.t, http.StatusOK, code, body)
}

func (e *linksEnv) run(id, writer, role, text, names string) {
	e.t.Helper()
	_, err := e.svc.Contribute(e.t.Context(), id, writer, role, asset.ContributionFields{Description: &text, ExternalLinks: linksOf(names)}, true)
	require.NoError(e.t, err)
}

func (e *linksEnv) shows(id string) string {
	e.t.Helper()
	a, err := e.svc.Get(e.t.Context(), id)
	require.NoError(e.t, err)
	return namesOf(a.ExternalLinks)
}

// linksOf makes one link of each letter.
func linksOf(names string) []asset.ExternalLink {
	out := []asset.ExternalLink{}
	for _, n := range names {
		out = append(out, asset.ExternalLink{Name: string(n), URL: "https://docs.example.com/" + string(n)})
	}
	return out
}

func namesOf(links []asset.ExternalLink) string {
	var out []string
	for _, l := range links {
		out = append(out, l.Name)
	}
	slices.Sort(out)
	return strings.Join(out, "")
}

const nightly, models = "run:nightly/postgresql", "run:models/dbt"

// Nobody wrote either link, so each may be taken off by whoever wants to, as with tags.
func TestTheLastLinkAPipelineSendsComesOffThoughSomebodyElseTookOffTheFirst(t *testing.T) {
	e := newLinksEnv(t)
	id := e.create("orders")
	e.run(id, nightly, asset.RoleNative, "one", "AB")
	e.saves("ana", id, "B")
	require.Equal(t, "B", e.shows(id))
	code, body := e.save("ben", id, "")
	assert.Equal(t, http.StatusOK, code, body)
	assert.Empty(t, e.shows(id))
}

func TestLinksTakenOffStayOffWhenTheAssetIsMerged(t *testing.T) {
	for name, off := range map[string]string{"off the old one": "old", "off the new one": "new"} {
		t.Run(name, func(t *testing.T) {
			e := newLinksEnv(t)
			ids := map[string]string{"old": e.create("old"), "new": e.create("new")}
			for _, id := range ids {
				e.run(id, nightly, asset.RoleNative, "one", "AB")
			}
			e.saves("ana", ids[off], "")
			_, err := e.svc.Merge(t.Context(), ids["old"], ids["new"])
			require.NoError(t, err)
			assert.Empty(t, e.shows(ids["new"]))
			e.run(ids["new"], nightly, asset.RoleNative, "one", "AB")
			assert.Empty(t, e.shows(ids["new"]), "after a run")
			e.saves("ben", ids["new"], "A")
			e.run(ids["new"], nightly, asset.RoleNative, "two", "AB")
			assert.Equal(t, "A", e.shows(ids["new"]), "put back")
		})
	}
}

// A run that writes news while somebody takes the links off must not leave them on, as no later run takes them away.
func TestLinksTakenOffDuringARunStayOff(t *testing.T) {
	e := newLinksEnv(t)
	const tries = 150
	back := 0
	for i := range tries {
		id := e.create(fmt.Sprintf("c%d", i))
		e.run(id, nightly, asset.RoleNative, "one", "AB")
		text := "news"
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := e.svc.Contribute(t.Context(), id, nightly, asset.RoleNative, asset.ContributionFields{Description: &text, ExternalLinks: linksOf("AB")}, true)
			assert.NoError(t, err)
		})
		wg.Go(func() { e.saves("ana", id, "") })
		wg.Wait()
		e.run(id, nightly, asset.RoleNative, "last", "AB")
		if e.shows(id) != "" {
			back++
		}
	}
	assert.Zero(t, back, "of %d, still there after another run", tries)
}

// Whatever one person adds, takes off and puts back is what the asset shows, and a run that sends the same as before changes nothing, also with a second source below the first.
func TestOnePersonsLinksAreWhatTheySaved(t *testing.T) {
	e := newLinksEnv(t)
	for seed := range 150 {
		rnd := rand.New(rand.NewSource(int64(seed))) //nolint:gosec // the same sequence every time
		id := e.create(fmt.Sprintf("r%d", seed))
		sent := map[string]string{nightly: "AB", models: []string{"", "BC"}[seed%2]}
		roles := map[string]string{nightly: asset.RoleNative, models: asset.RoleFederated}
		for w := range roles {
			e.run(id, w, roles[w], "same", sent[w])
		}
		var log []string
		for range 10 {
			before, w := e.shows(id), []string{nightly, models}[rnd.Intn(2)]
			switch k := rnd.Intn(6); k {
			case 0, 1:
				if k == 1 {
					sent[w] = ""
					for _, l := range "ABCD" {
						if rnd.Intn(2) == 0 {
							sent[w] += string(l)
						}
					}
				}
				e.run(id, w, roles[w], "same", sent[w])
				log = append(log, fmt.Sprintf("%s sends %q", w, sent[w]))
				if k == 0 {
					require.Equal(t, before, e.shows(id), "%v", log)
				}
			default:
				want := before
				if add := string("ABCDXY"[rnd.Intn(6)]); want == "" || rnd.Intn(3) == 0 && !strings.Contains(want, add) {
					want += add
				} else {
					i := rnd.Intn(len(want))
					want = want[:i] + want[i+1:]
				}
				e.saves("ana", id, want)
				log = append(log, fmt.Sprintf("saves %q", want))
				require.Equal(t, namesOf(linksOf(want)), e.shows(id), "%v", log)
			}
		}
	}
}

// Two people and two sources, at random. A link only sources sent goes for everybody and nobody is refused for it; what another person wrote stays theirs.
func TestTwoPeoplesLinks(t *testing.T) {
	e := newLinksEnv(t)
	for seed := range 200 {
		rnd := rand.New(rand.NewSource(int64(seed))) //nolint:gosec // the same sequence every time
		id := e.create(fmt.Sprintf("t%d", seed))
		roles := map[string]string{nightly: asset.RoleNative, models: asset.RoleFederated}
		sent := map[string]string{nightly: "AB", models: []string{"", "BC"}[seed%2]}
		for w := range roles {
			e.run(id, w, roles[w], "same", sent[w])
		}
		var log []string
		for range 12 {
			before := e.shows(id)
			if rnd.Intn(5) == 0 {
				w := []string{nightly, models}[rnd.Intn(2)]
				e.run(id, w, roles[w], "same", sent[w])
				log = append(log, w+" runs")
				require.Equal(t, before, e.shows(id), "%v", log)
				continue
			}
			who, want := []string{"ana", "ben"}[rnd.Intn(2)], before
			if add := string("ABCXY"[rnd.Intn(5)]); want == "" || rnd.Intn(3) == 0 && !strings.Contains(want, add) {
				want += add
			} else {
				i := rnd.Intn(len(want))
				want = want[:i] + want[i+1:]
			}
			code, _ := e.save(who, id, want)
			now := e.shows(id)
			log = append(log, fmt.Sprintf("%s saves %q: %d %q", who, want, code, now))
			if code == http.StatusOK && now == namesOf(linksOf(want)) {
				continue
			}
			require.Empty(t, want, "%v", log)
			require.NotEmpty(t, strings.Trim(now, sent[nightly]+sent[models]), "only sources sent what is left: %v", log)
		}
	}
}

// A link is its address: it comes off whatever name or icon the sources gave it, and a name somebody changed is theirs.
func TestALinkIsItsAddress(t *testing.T) {
	e := newLinksEnv(t)
	guide := func(name, icon string) asset.ExternalLink {
		return asset.ExternalLink{Name: name, Icon: icon, URL: "https://docs.example.com/guide"}
	}
	send := func(id, writer, role string, links ...asset.ExternalLink) {
		_, err := e.svc.Contribute(t.Context(), id, writer, role, asset.ContributionFields{ExternalLinks: links}, true)
		require.NoError(t, err)
	}
	put := func(who, id string, links ...asset.ExternalLink) int {
		code, _ := e.saveLinks(who, id, append([]asset.ExternalLink{}, links...))
		return code
	}
	other := linksOf("B")[0]
	t.Run("two sources name it differently", func(t *testing.T) {
		id := e.create("names")
		send(id, nightly, asset.RoleNative, guide("Guide", ""), other)
		send(id, models, asset.RoleFederated, guide("Docs", "mdi:book"))
		require.Equal(t, 200, put("ana", id, other))
		send(id, models, asset.RoleFederated, guide("Docs, new", "mdi:book"))
		assert.Equal(t, "B", e.shows(id), "the other source sends the same address")
		send(id, nightly, asset.RoleNative, guide("Guide, new", ""), other)
		assert.Equal(t, "B", e.shows(id), "a new name is not a new link")
		require.Equal(t, 200, put("ben", id, other, guide("Guide", "")))
		assert.Equal(t, "BGuide", e.shows(id))
		send(id, nightly, asset.RoleNative)
		require.Equal(t, 200, put("ben", id))
		assert.Empty(t, e.shows(id))
	})
	t.Run("a person gave it another name", func(t *testing.T) {
		id := e.create("renamed")
		send(id, nightly, asset.RoleNative, guide("Guide", ""), other)
		require.Equal(t, 200, put("ana", id, guide("Handbook", ""), other))
		require.Equal(t, 200, put("ben", id, guide("Handbook", "")))
		assert.Equal(t, "Handbook", e.shows(id))
		assert.Equal(t, http.StatusConflict, put("ben", id), "ana wrote it")
		require.Equal(t, 200, put("ana", id))
		assert.Empty(t, e.shows(id))
	})
	t.Run("an older release stored all of them as a person's", func(t *testing.T) {
		id := e.create("older")
		send(id, nightly, asset.RoleNative, guide("Guide", ""), other)
		send(id, "api:user:"+e.accounts["ana"], asset.RoleManual, guide("Guide", ""), other)
		require.Equal(t, 200, put("ben", id, other))
		assert.Equal(t, "B", e.shows(id))
		require.Equal(t, 200, put("ben", id))
		assert.Empty(t, e.shows(id))
	})
	t.Run("twice in one list", func(t *testing.T) {
		id := e.create("twice")
		send(id, nightly, asset.RoleNative, guide("One", ""), guide("Two", ""))
		require.Equal(t, 200, put("ana", id, guide("Two", "")))
		assert.Equal(t, "Two", e.shows(id))
		require.Equal(t, 200, put("ben", id))
		assert.Empty(t, e.shows(id))
		require.Equal(t, 200, put("ben", id, guide("Two", "")))
		assert.Equal(t, "Two", e.shows(id))
	})
}
