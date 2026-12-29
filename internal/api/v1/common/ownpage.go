package common

import (
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// privateNames end host names that nobody can register, so that no page on the internet can have one.
var privateNames = []string{".localhost", ".local", ".lan", ".home", ".internal", ".home.arpa"}

// KnownAddress reports whether a request was made to an address that must be this Marmot's own: the root URL's host, an IP address, a name that nobody can register, or any name a browser calls the page's own, which it does only over https and to this machine. Another name over plain http may be of a page elsewhere that had its name lead here, which the browser then takes for Marmot itself.
func KnownAddress(r *http.Request, rootURL string) bool {
	// No page can set this header itself.
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	u, err := url.Parse("//" + r.Host)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if root, err := url.Parse(rootURL); err == nil && root.Hostname() != "" && strings.EqualFold(root.Hostname(), host) {
		return true
	}
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return true
	}
	for _, name := range privateNames {
		if strings.HasSuffix(host, name) {
			return true
		}
	}
	return false
}

// CheckOwnPage refuses a request that a browser may have sent for a page that is not Marmot's own. A route needs it when it takes no credential that such a page could not have.
func CheckOwnPage(r *http.Request, rootURL string) error {
	if !KnownAddress(r, rootURL) {
		return errors.New("the address is not known to be Marmot's own")
	}
	// A page elsewhere can send this type only after asking, and Marmot never says yes.
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return errors.New("the content type is not application/json")
	}
	check := http.NewCrossOriginProtection()
	if root, err := url.Parse(rootURL); err == nil && root.Host != "" {
		// Behind a proxy that passes on another Host.
		if err := check.AddTrustedOrigin(strings.ToLower(root.Scheme + "://" + root.Host)); err != nil {
			return err
		}
	}
	return check.Check(r)
}

// PageMayPost reports whether CheckOwnPage would let the page that sent this read post to the address it read from, so that a form it would refuse is never shown. A browser names the page's origin only when it writes, so for a read it is taken from the referrer.
func PageMayPost(r *http.Request, rootURL string) bool {
	post := &http.Request{Method: http.MethodPost, Host: r.Host, URL: r.URL, Header: http.Header{"Content-Type": {"application/json"}}}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		post.Header.Set("Sec-Fetch-Site", site)
	}
	if page, err := url.Parse(r.Referer()); err == nil && page.Host != "" {
		post.Header.Set("Origin", page.Scheme+"://"+page.Host)
	}
	return CheckOwnPage(post, rootURL) == nil
}

// Origin names where a request came from, for the log. A proxy's word for it is kept apart, as anyone can send that header.
func Origin(r *http.Request) (address, forwardedFor string) {
	forwardedFor = r.Header.Get("X-Forwarded-For")
	return clientAddress(r), forwardedFor[:min(len(forwardedFor), 200)]
}
