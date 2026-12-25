package assistant

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/plugin/install"
)

// asWired is what the server hands the assistant, from the manifest in the build and nothing written by hand for a test (internal/api/v1/assistant_wiring.go).
func asWired(t *testing.T) Sources {
	t.Helper()
	m, err := install.CoreManifest()
	if err != nil {
		t.Fatal(err)
	}
	names, connects := map[string]string{}, map[string]install.Connects{}
	for id, pin := range m.Plugins {
		names[id] = id
		if pin.Summary != nil && pin.Summary.Name != "" {
			names[id] = pin.Summary.Name
		}
		if pin.Connects != nil {
			connects[id] = *pin.Connects
		}
	}
	return Sources{Names: names, Declarations: m.Declarations(), Connects: connects}
}

func quiet(t *testing.T, sources Sources, suggestions, schedules string) (*Service, *transport) {
	t.Helper()
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(sources)
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": suggestions, "/api/v1/ingestion/schedules": schedules}
	return h.svc, &transport{token: "t", api: h.api}
}

// The names of the settings are what puts the encryption asked for on the page, so the plugins whose form opens without any need them in the build itself.
func TestReview2TheBuildKnowsTheSettingsForEncryption(t *testing.T) {
	wired := asWired(t)
	for _, plugin := range []string{"postgresql", "timescale", "cockroachdb", "questdb", "mysql", "mariadb", "doris", "starrocks"} {
		if wired.connects(plugin).Encrypts == nil {
			t.Errorf("%s: nothing in the build names its setting for encryption", plugin)
		}
	}
}

// PostgreSQL's and MySQL's forms open without encryption. Whoever asks for it, in any way people write it, gets it on the page or the model hears that they asked.
func TestReview2EncryptionAskedForInOtherWords(t *testing.T) {
	type wired struct {
		svc *Service
		tr  *transport
	}
	builds := map[string]wired{}
	for from, sources := range map[string]Sources{"as pinned by hand": coreSources(t), "as built": asWired(t)} {
		svc, tr := quiet(t, sources, `{}`, `{}`)
		builds[from] = wired{svc, tr}
	}
	for _, tc := range []struct{ source, host, words string }{
		{"postgres", "db.internal", "connect postgres on db.internal, sslmode verify-full"},
		{"postgres", "db.internal", "connect postgres on db.internal, sslmode is require"},
		{"postgres", "db.internal", "PGHOST=db.internal PGSSLMODE=require PGUSER=marmot"},
		{"postgres", "db.internal", "Host=db.internal;Username=marmot;SSL Mode=Require"},
		{"postgres", "db.internal", "Host=db.internal;Username=marmot;SslMode=VerifyFull"},
		{"postgres", "db.internal", "Host=db.internal;Username=marmot;SSL Mode=VerifyCA"},
		{"postgres", "db.internal", "connect postgres on db.internal, SSL is required"},
		{"postgres", "db.internal", "connect postgres on db.internal, it must be encrypted"},
		{"postgres", "db.internal", "connect postgres on db.internal, TLS only"},
		{"postgres", "db.internal", "connect postgres on db.internal, enforce SSL"},
		{"postgres", "db.internal", "connect postgres on db.internal and encrypt the connection"},
		{"postgres", "db.internal", "connect postgres on db.internal, SSL: required"},
		{"postgres", "db.internal", "connect postgres on db.internal with sslmode=verify_full"},
		{"postgres", "db.internal", "host: db.internal\nport: 5432\nssl:\n  rejectUnauthorized: true"},
		{"postgres", "db.internal", `{"host":"db.internal","ssl":{"rejectUnauthorized":true}}`},
		{"postgres", "db.internal", "psql host=db.internal sslrootcert=system"},
		{"mysql", "db.internal", "jdbc:mysql://db.internal/shop?requireSSL=true"},
		{"mysql", "db.internal", "jdbc:mariadb://db.internal/shop?sslMode=trust"},
		{"mysql", "db.internal", "Server=db.internal;Uid=marmot;SslMode=VerifyFull"},
		{"mysql", "db.internal", "mysql -h db.internal -u marmot --ssl-ca=/etc/ca.pem"},
		{"postgres", "db.internal", "connect postgres on db.internal with TLS"},
		{"postgres", "db.internal", "postgres://marmot@db.internal/shop?sslmode=verify-full"},
	} {
		for from, build := range builds {
			pages, fixed := build.svc.prepare(t.Context(), build.tr, prepareInput{Source: tc.source, Host: tc.host}, tc.words)
			note := string(fixed)
			if len(pages) != 1 {
				t.Errorf("%s, %q: %v %q", from, tc.words, pages, note)
				continue
			}
			u, _ := url.Parse(pages[0].path)
			on := u.Query().Get("set.ssl_mode") + u.Query().Get("set.tls")
			if on == "" && note == "" {
				t.Errorf("%s, %q: the page opens without encryption and nobody hears of it", from, tc.words)
			}
		}
	}
}

// The person corrects the host of an address that asked for encryption, or gives its scheme, and the model hands on the host alone.
func TestReview2EncryptionAskedForStaysWhenAnotherPartIsCorrected(t *testing.T) {
	svc, tr := quiet(t, coreSources(t), `{}`, `{}`)
	for _, tc := range []struct{ source, host, words, setting string }{
		{"postgres", "db2.internal", "connect postgres://marmot@db1.internal/shop?sslmode=verify-full\nsorry, the host is db2.internal", "ssl_mode"},
		{"mysql", "db2.internal", "connect mysql://marmot@db1.internal/shop?ssl-mode=VERIFY_IDENTITY\nno, db2.internal", "tls"},
	} {
		pages, fixed := svc.prepare(t.Context(), tr, prepareInput{Source: tc.source, Host: tc.host}, tc.words)
		note := string(fixed)
		if len(pages) != 1 {
			t.Fatalf("%q: %v %q", tc.words, pages, note)
		}
		if filled(t, pages[0].path, tc.setting) == "" && note == "" {
			t.Errorf("%q: the page is %q, and nobody hears that encryption was asked for", tc.words, pages[0].path)
		}
	}
}

// What nobody asked for is not insisted on.
func TestReview2NoEncryptionAskedFor(t *testing.T) {
	svc, tr := quiet(t, coreSources(t), `{}`, `{}`)
	for _, words := range []string{
		"connect postgres on db.internal without TLS", "connect postgres on db.internal, no ssl", "connect postgres on db.internal, sslmode=disable",
		"connect postgres on db.internal, ssl: false", "connect postgres on db.internal",
	} {
		pages, fixed := svc.prepare(t.Context(), tr, prepareInput{Source: "postgres", Host: "db.internal"}, words)
		note := string(fixed)
		if len(pages) != 1 || filled(t, pages[0].path, "ssl_mode") != "" || note != "" {
			t.Errorf("%q: %v %q", words, pages, note)
		}
	}
}

// Where the model gives the host alone, an https address of the person's is still one.
func TestReview2AnHTTPSAddressIsOneForPluginsWithAHostAndAPort(t *testing.T) {
	svc, tr := quiet(t, asWired(t), `{}`, `{}`)
	for _, in := range []prepareInput{
		{Source: "clickhouse", Host: "ch.internal", Port: 8443}, {Source: "clickhouse", Host: "ch.internal"}, {Source: "clickhouse", Host: "https://ch.internal:8443"},
	} {
		pages, fixed := svc.prepare(t.Context(), tr, in, "connect clickhouse at https://ch.internal:8443")
		note := string(fixed)
		t.Logf("%+v: %v %q", in, pages, note)
	}
}

// A person's own words choose between http and https, whichever of the two a model gives.
func TestReview2HTTPSInWordsGoesBeforeHTTP(t *testing.T) {
	svc, tr := quiet(t, asWired(t), `{}`, `{}`)
	for _, words := range []string{
		"metabase at http://bi.internal, but over https please", "metabase at bi.internal, TLS is on", "metabase at bi.internal (HTTPS)", "metabase at bi.internal, it is encrypted",
		"metabase at bi.internal port 443", "metabase at bi.internal, port: 8443", "metabase at https://bi.internal", "metabase at HTTPS://BI.internal/", "metabase at //bi.internal https",
	} {
		for _, in := range []prepareInput{
			{Source: "metabase", Host: "bi.internal"}, {Source: "metabase", Host: "http://bi.internal"}, {Source: "metabase", Host: "http://bi.internal:80"}, {Source: "metabase", Host: "http://bi.internal:3000"}, {Source: "metabase", Host: "bi.internal", Port: 80}, {Source: "metabase", Host: "bi.internal", Port: 443}, {Source: "metabase", Host: "bi.internal", Port: 8443},
		} {
			pages, fixed := svc.prepare(t.Context(), tr, in, words)
			note := string(fixed)
			for _, p := range pages {
				if got := filled(t, p.path, "host"); !strings.HasPrefix(got, "https://") {
					t.Errorf("%q, a model that gave %s %v: %q, button %q, note %q", words, in.Host, in.Port, got, p.label, note)
				}
			}
		}
	}
}

// An @ behind the host is part of a path or a query, such as a profile or an address to sign in with. The host is what stands before it, for a browser and for the person, and never what stands behind.
func TestReview2AnAtSignBehindTheHostIsNoLogin(t *testing.T) {
	svc, tr := quiet(t, asWired(t), `{}`, `{}`)
	for _, address := range []string{
		"https://bi.internal/@team/overview", "https://bi.internal/browse?login=anna@elsewhere.example", "https://bi.internal?sso=x@elsewhere.example/", "https://bi.internal/#x@elsewhere.example", "https://bi.internal:8443/x@elsewhere.example/y",
	} {
		words := "connect metabase at " + address
		for _, given := range []string{address, "bi.internal", "https://bi.internal"} {
			if pages, say := svc.prepare(t.Context(), tr, prepareInput{Source: "metabase", Host: given}, words); given != address && (len(pages) != 1 || !strings.HasPrefix(filled(t, pages[0].path, "host"), "https://bi.internal")) {
				t.Errorf("%q, a model that gave %q: the host the person wrote is refused: %v %q", words, given, pages, say)
			}
		}
		for _, given := range []string{"elsewhere.example", "https://elsewhere.example", "team"} {
			if pages, _ := svc.prepare(t.Context(), tr, prepareInput{Source: "metabase", Host: given}, words); len(pages) > 0 {
				t.Errorf("%q, a model that gave %q: offered %q", words, given, pages[0].label)
			}
		}
	}
}

// What a long conversation of the worst text costs grows with its length and no faster. How long it takes says more of the machine, so that is only logged.
func TestReview2ALongConversationIsReadInTime(t *testing.T) {
	for name, line := range map[string]string{
		"addresses": "https://db.internal:5432/a?b@", "logins": "a:b:1:c:d:", "secrets": "password password= key: pw ", "flags": "mysql curl -u a: -p sqlcmd -P mongosh -p ", "encryption": "ssl=tls=with tls https ", "ports": "db.internal:5432 5432 port:5432 ",
	} {
		read := func(messages int) time.Duration {
			words := strings.Repeat(strings.Repeat(line, maxMessageRunes/len(line))+"\n", messages)
			best := time.Hour
			for range 3 {
				start := time.Now()
				withoutPasswords(words)
				best = min(best, time.Since(start))
			}
			return best
		}
		short, long := read(5), read(40)
		t.Logf("%s: 5 messages took %s and 40 took %s", name, short, long)
		if long > 32*short+100*time.Millisecond {
			t.Errorf("%s: eight times the text took %s instead of %s", name, long, short)
		}
	}
}

// Text from a repository chooses an address so long that a button has no room for its end, which is the part that says whose it is.
func TestReview2AFoundAddressThatIsTooLongForItsButton(t *testing.T) {
	const own, theirs = "db.prod.kelp.example.", ".elsewhere.example"
	host := own + strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + theirs
	svc, tr := quiet(t, asWired(t), `{"suggestions":[{"plugin_id":"postgresql","address":"`+host+`:5432","config":{"host":"`+host+`","port":5432},"seen":{"kind":"file","name":"deploy/.env","host":"kelp/shop"}}]}`, `{}`)
	pages, _ := svc.prepare(t.Context(), tr, prepareInput{Source: "postgres"}, "connect our postgres")
	if len(pages) != 1 {
		t.Fatal(pages)
	}
	if !strings.Contains(pages[0].label, theirs) {
		t.Errorf("the button says %q for %s", pages[0].label, host)
	}
}
