// Package webaddresses keeps what the assets of the catalog point at: the web addresses in their descriptions, documents, links and metadata, whichever plugin or person wrote them. Of an address only the host is kept in the clear.
package webaddresses

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	// maxText is how many characters of one text are looked at, as many as a search finds of a document.
	maxText = 200_000
	// maxAddresses is how many different addresses of one asset are kept.
	maxAddresses = 100
	// maxLooked is how many addresses of one asset are looked at, as a long page may repeat a few.
	maxLooked = 10_000
	// maxAddress is how long an address may be in bytes. A longer one is left out, as part of it would be another.
	maxAddress = 2048
)

// pointer is an address as it is kept.
type pointer struct {
	host string
	// address is the hash of the whole of it, first and second those of the first two parts of its path, or 0.
	address, first, second int64
}

// hasher hashes with a key of the server, so that what is kept tells no path to whoever has a copy of the table.
type hasher struct{ key []byte }

func newHasher(secret []byte) (hasher, error) {
	key, err := hkdf.Key(sha256.New, secret, nil, "marmot what assets point at", sha256.Size)
	if err != nil {
		return hasher{}, fmt.Errorf("making the key for what assets point at: %w", err)
	}
	return hasher{key}, nil
}

func (h hasher) hash(kind, text string) int64 {
	m := hmac.New(sha256.New, h.key)
	_, _ = m.Write([]byte(kind + "\x00" + text))
	return int64(binary.BigEndian.Uint64(m.Sum(nil))) //nolint:gosec // G115: any 64 bits do
}

// part is the hash of a part of a path, or 0 of none.
func (h hasher) part(text string) int64 {
	if text == "" {
		return 0
	}
	return h.hash("part", text)
}

// pointer takes an address apart. It is false of one that is no place on the web or that names this machine or a bare IP address.
func (h hasher) pointer(raw string) (pointer, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return pointer{}, false
	}
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(u.Hostname(), "."))
	if err != nil || host == "" {
		return pointer{}, false
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last == "localhost" || !strings.ContainsFunc(last, unicode.IsLetter) {
		return pointer{}, false
	}
	// A password with a slash in it ends the host early, and what stands before it is then a name or a token
	if u.User == nil && strings.Contains(raw, "@") && (u.Port() != "" || last == host) {
		return pointer{}, false
	}
	host = strings.TrimPrefix(host, "www.")
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	p := pointer{host: host, address: h.hash("address", host+":"+u.Port()+"/"+strings.Join(parts, "/"))}
	if len(parts) > 0 {
		p.first = h.part(parts[0])
	}
	if len(parts) > 1 {
		p.second = h.part(parts[1])
	}
	return p, true
}

// addressesIn calls found with each web address in a text, such as prose, Markdown, HTML or JSON, until it returns false. It reads the text once from start to end.
func addressesIn(text string, found func(string) bool) {
	cut := utf8.RuneCountInString(text) >= maxText
	for {
		at := strings.Index(text, "://")
		if at < 0 {
			return
		}
		scheme := ""
		for _, s := range []string{"https", "http"} {
			if at >= len(s) && strings.EqualFold(text[at-len(s):at], s) {
				scheme = s
				break
			}
		}
		text = text[at+len("://"):]
		if scheme == "" {
			continue
		}
		end := strings.IndexFunc(text, endsAddress)
		if end < 0 {
			if cut {
				return
			}
			end = len(text)
		}
		rest := text[:end]
		text = text[end:]
		if len(rest) > maxAddress {
			continue
		}
		if !found(scheme + "://" + trimmed(rest)) {
			return
		}
	}
}

// endsAddress reports whether a character can't stand in an address, or ends it in the ways texts are written.
func endsAddress(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("\"'<>[]{}|\\^`", r)
}

// trimmed is an address without the punctuation of the sentence around it. A closing bracket belongs to it when it was opened in it.
func trimmed(address string) string {
	open := strings.Count(address, "(") - strings.Count(address, ")")
	for address != "" {
		switch last := address[len(address)-1]; {
		case strings.IndexByte(".,;:!?*_~", last) >= 0:
		case last == ')' && open < 0:
			open++
		default:
			return address
		}
		address = address[:len(address)-1]
	}
	return address
}
