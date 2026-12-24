package brandread

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/marmotdata/marmot/internal/core/netpolicy"
)

// Reading takes 10 seconds in all, whatever a page holds. These are an eighth of what is read and the time grows with the square of it.
func TestReviewAPageOfAddressesTakesNoTime(t *testing.T) {
	const size = maxBytes / 8
	for name, page := range map[string]string{
		"a base that grows": strings.Repeat("<base href=a/a/a/a/a/a/a/>", size/26),
		"a long base":       `<base href="/` + strings.Repeat("a/", size/4) + `">` + strings.Repeat("<link rel=icon href=.svg>", size/2/25),
	} {
		s, _ := serve(t, map[string]string{"/": page})
		begun := time.Now()
		_, err := open().Read(t.Context(), s.URL)
		took := time.Since(begun)
		t.Log(name, took, err)
		assert.Less(t, took, 2*time.Second, name)
	}
}

// names answers every question for a name with its addresses, the first time with the first list, then with the last.
func names(t *testing.T, of map[string][][]string) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	asked := map[string]int{}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			ask := q.Questions[0]
			name := strings.TrimSuffix(ask.Name.String(), ".")
			mu.Lock()
			key := name + ask.Type.String()
			lists := of[name]
			var ips []string
			if len(lists) > 0 {
				ips = lists[min(asked[key], len(lists)-1)]
			}
			asked[key]++
			mu.Unlock()
			a := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, Authoritative: true, RecursionAvailable: true}, Questions: q.Questions}
			if len(lists) == 0 {
				a.RCode = dnsmessage.RCodeNameError
			}
			for _, s := range ips {
				ip := netip.MustParseAddr(s)
				h := dnsmessage.ResourceHeader{Name: ask.Name, Type: ask.Type, Class: ask.Class}
				if ip.Is4() && ask.Type == dnsmessage.TypeA {
					a.Answers = append(a.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.AResource{A: ip.As4()}})
				}
				if ip.Is6() && ask.Type == dnsmessage.TypeAAAA {
					a.Answers = append(a.Answers, dnsmessage.Resource{Header: h, Body: &dnsmessage.AAAAResource{AAAA: ip.As16()}})
				}
			}
			if out, err := a.Pack(); err == nil {
				_, _ = conn.WriteTo(out, from)
			}
		}
	}()
	before := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = before; _ = conn.Close() })
}

// on serves at an address of this machine and a port that is the same for all of a test's servers.
func on(t *testing.T, ip, port string, h http.Handler) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(ip, port))
	require.NoError(t, err)
	s := &httptest.Server{Listener: l, Config: &http.Server{Handler: h, ReadHeaderTimeout: time.Minute}}
	s.Start()
	t.Cleanup(s.Close)
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

// outside is a Reader with the addresses New refuses but for 127.0.0.2, which stands for a public one, and every port.
func outside() *Reader {
	return newReader(func(ip netip.Addr) bool {
		return ip != netip.MustParseAddr("127.0.0.2") && (netpolicy.Internal(ip) || netpolicy.LinkLocalOrMetadata(ip))
	}, func(string) bool { return true })
}

func TestReviewNoNameOrRedirectLeadsInside(t *testing.T) {
	var inside atomic.Int64
	in := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		inside.Add(1)
		_, _ = w.Write([]byte(`<img class=logo src=/own.png>`))
	})
	port := on(t, "127.0.0.1", "0", in)
	on(t, "::1", port, in)
	on(t, "127.0.0.2", port, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to, ok := strings.CutPrefix(r.URL.Path, "/to/"); ok {
			http.Redirect(w, r, "http://"+to+":"+port+"/", http.StatusFound) //nolint:gosec // to the test's own servers
			return
		}
		var page strings.Builder
		host := strings.TrimPrefix(r.URL.Path, "/of/")
		fmt.Fprintf(&page, `<img class=logo src="http://%s:%s/logo.png"><link rel=stylesheet href="http://%s:%s/a.css"><link rel=apple-touch-icon href="//%s:%s/b.png">`, host, port, host, port, host, port)
		_, _ = w.Write([]byte(page.String()))
	}))
	names(t, map[string][][]string{
		"out.test": {{"127.0.0.2"}}, "in.test": {{"127.0.0.1"}}, "in6.test": {{"::1"}}, "both.test": {{"127.0.0.1", "::1"}},
		"changes.test": {{"127.0.0.2"}, {"127.0.0.1"}}, "metadata.test": {{"169.254.169.254", "fd00:ec2::254"}}, "mapped.test": {{"::ffff:127.0.0.1"}},
	})
	hosts := []string{"in.test", "in6.test", "both.test", "metadata.test", "mapped.test", "nowhere.test", "127.0.0.1", "127.1", "2130706433", "0x7f.1", "0177.0.0.1", "017700000001", "[::1]", "[::ffff:7f00:1]", "[::ffff:127.0.0.1]", "[0:0:0:0:0:ffff:127.0.0.1]", "0", "0.0.0.0", "[::]", "[::1%25lo]", "localhost", "in.test.", "%31%32%37.0.0.1", "１２７.0.0.1"}
	r := outside()
	for _, host := range hosts {
		_, err := r.Read(t.Context(), "http://"+host+":"+port)
		require.Error(t, err, host)
		_, err = r.Read(t.Context(), "http://out.test:"+port+"/to/"+host)
		require.Error(t, err, host)
		found, err := r.Read(t.Context(), "http://out.test:"+port+"/of/"+host)
		require.NoError(t, err, host)
		assert.Empty(t, found.Logos, host)
	}
	found, err := r.Read(t.Context(), "http://changes.test:"+port+"/of/changes.test")
	require.NoError(t, err)
	assert.Empty(t, found.Logos)
	assert.Zero(t, inside.Load())
}

func TestReviewASiteLearnsNothingButThatItWasRead(t *testing.T) {
	var proxied atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Add(1) }))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	var mu sync.Mutex
	sent := map[string]bool{}
	port := on(t, "127.0.0.2", "0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		for h, v := range r.Header {
			sent[h+": "+strings.Join(v, ",")] = true
		}
		mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "seen", Value: "you"})
		w.Header().Set("Alt-Svc", `h3=":443"`)
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/next?secret=1", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`<img class=logo src="/logo.png"><link rel=stylesheet href="/a.css"><img src="http://user:word@` + r.Host + `/x">`)) //nolint:gosec // a page of the test
	}))
	_, err := outside().Read(t.Context(), "http://127.0.0.2:"+port)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"User-Agent: Marmot": true, "Connection: close": true, "Accept-Encoding: gzip": true, "Accept: text/html,application/xhtml+xml": true, "Accept: text/css": true, "Accept: image/png,image/webp,image/jpeg,image/gif": true}, sent)
	assert.Zero(t, proxied.Load())
}

func TestReviewWhatIsPackedIsCountedUnpacked(t *testing.T) {
	var bomb bytes.Buffer
	z, _ := gzip.NewWriterLevel(&bomb, gzip.BestCompression)
	zeros := bytes.Repeat([]byte("<b>"), 1<<20)
	for range 100 {
		_, _ = z.Write(zeros)
	}
	_ = z.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(bomb.Bytes())
	}))
	t.Cleanup(s.Close)
	u, _ := url.Parse(s.URL)
	left := int64(maxBytes)
	body, _, err := open().get(t.Context(), u, &left, "text/html")
	require.NoError(t, err)
	assert.Len(t, body, maxBytes)
	assert.Zero(t, left)
}
