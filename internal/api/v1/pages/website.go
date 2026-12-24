package pages

import (
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/marmotdata/marmot/internal/core/user"
)

// mailHosts are where anyone can have an email address, by the part of the domain before its ending: yahoo.com, yahoo.fr and yahoo.co.uk are one.
var mailHosts = []string{"gmail", "googlemail", "outlook", "hotmail", "live", "msn", "yahoo", "ymail", "rocketmail", "aol", "icloud", "me", "mac", "proton", "protonmail", "pm", "gmx", "web", "mail", "email", "zoho", "yandex", "ya", "fastmail", "tutanota", "tutamail", "tuta", "hey", "qq", "163", "126", "sina", "naver", "daum", "hanmail", "orange", "wanadoo", "free", "laposte", "sfr", "libero", "virgilio", "t-online", "freenet", "btinternet", "comcast", "verizon", "att", "rediffmail", "duck", "mailinator", "seznam", "wp", "o2", "onet", "interia", "inbox", "bk", "rambler", "foxmail", "uol", "bol", "cox", "bellsouth", "sbcglobal", "posteo", "mailbox", "runbox", "bluewin", "telenet", "skynet", "ziggo", "kpnmail", "xs4all", "tin", "tiscali", "walla", "talktalk", "ntlworld", "virginmedia", "sympatico", "bigpond", "optusnet", "hushmail", "startmail", "simplelogin", "aliyun", "sohu", "docomo", "ezweb"}

// website is the company's domain, by the address Marmot is opened at or else by that of the person who asks. It is empty when neither tells, and nothing is asked of it.
func website(rootURL string, who *user.User) string {
	if u, err := url.Parse(rootURL); err == nil {
		// Hosted instances are under Marmot's own
		if d := companyOf(u.Hostname()); d != "" && d != "marmotdata.io" {
			return d
		}
	}
	if who == nil {
		return ""
	}
	if _, host, ok := strings.Cut(who.Username, "@"); ok {
		d := companyOf(host)
		if name, _, _ := strings.Cut(d, "."); !slices.Contains(mailHosts, name) {
			return d
		}
	}
	return ""
}

// companyOf is the domain someone registered that a host is under, such as example.co.uk for data.example.co.uk. It is empty for a host inside a network and for one under a domain that a hosting service gives out.
func companyOf(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	if _, icann := publicsuffix.PublicSuffix(host); !icann {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return d
}
