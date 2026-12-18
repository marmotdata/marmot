package sandbox

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// addrClass says what the broker does with an address a name resolved to.
type addrClass int

const (
	// addrPublic is reachable whenever a rule covers the name.
	addrPublic addrClass = iota
	// addrPrivate is on a private, local or loopback network and needs the pipeline's own allowance.
	addrPrivate
	// addrNever is never reachable: link-local and metadata addresses, multicast and addresses that are not hosts at all.
	addrNever
)

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		out[i] = netip.MustParsePrefix(cidr)
	}
	return out
}

var (
	// neverPrefixes are refused whatever a pipeline allows. Link-local covers the metadata services of AWS, Google Cloud and Azure at 169.254.169.254; the others are the metadata addresses outside it and ranges that never name one host.
	neverPrefixes = mustPrefixes(
		"0.0.0.0/8",          // this network
		"169.254.0.0/16",     // link-local, cloud metadata
		"100.100.100.200/32", // Alibaba Cloud metadata
		"168.63.129.16/32",   // Azure host agent
		"192.0.0.192/32",     // Oracle Cloud metadata
		"224.0.0.0/4",        // multicast
		"240.0.0.0/4",        // reserved, broadcast
		"::/128",             // unspecified
		"fe80::/10",          // link-local
		"fd00:ec2::/32",      // AWS metadata and its link-local services
		"ff00::/8",           // multicast
	)
	// privatePrefixes are reachable only with the pipeline's allowance for that host and port.
	privatePrefixes = mustPrefixes(
		"127.0.0.0/8",     // loopback
		"10.0.0.0/8",      // RFC 1918
		"172.16.0.0/12",   // RFC 1918
		"192.168.0.0/16",  // RFC 1918
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"::1/128",         // loopback
		"fc00::/7",        // unique local
		"fec0::/10",       // site-local
		"2001:db8::/32",   // documentation
	)
	// embeddingPrefixes carry an IPv4 address in their last 32 bits or, for 6to4, after the first 16; the embedded address decides. IPv4-mapped addresses (::ffff:0:0/96) are undone before these are checked, and IPv4-translated ones (::ffff:0:0:0/96) are listed here.
	nat64Prefixes = mustPrefixes("64:ff9b::/96", "64:ff9b:1::/48", "::/96", "::ffff:0:0:0/96")
	sixToFour     = netip.MustParsePrefix("2002::/16")
	teredo        = netip.MustParsePrefix("2001::/32")
)

// HostReachable reports whether Marmot itself may connect to addr on a community plugin's behalf, as when it signs a plugin in: never a link-local, metadata, multicast or reserved address, and a private, local or loopback one only when allowPrivate.
func HostReachable(addr netip.Addr, allowPrivate bool) bool {
	switch classify(addr) {
	case addrPublic:
		return true
	case addrPrivate:
		return allowPrivate
	}
	return false
}

// classify decides what an address is, after undoing every way of writing an IPv4 address as an IPv6 one.
func classify(addr netip.Addr) addrClass {
	if !addr.IsValid() || addr.Zone() != "" {
		return addrNever
	}
	addr = addr.Unmap()
	if addr.Is6() {
		raw := addr.As16()
		for _, prefix := range nat64Prefixes {
			if prefix.Contains(addr) && addr != netip.IPv6Loopback() && addr != netip.IPv6Unspecified() {
				if embedded := classify(netip.AddrFrom4([4]byte(raw[12:16]))); embedded != addrPublic {
					return embedded
				}
				// An address reached through a translator is still not one this host can vouch for.
				return addrPrivate
			}
		}
		if sixToFour.Contains(addr) {
			if embedded := classify(netip.AddrFrom4([4]byte(raw[2:6]))); embedded != addrPublic {
				return embedded
			}
		}
		if teredo.Contains(addr) {
			return addrNever
		}
	}
	for _, prefix := range neverPrefixes {
		if prefix.Contains(addr) {
			return addrNever
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() {
		return addrNever
	}
	for _, prefix := range privatePrefixes {
		if prefix.Contains(addr) {
			return addrPrivate
		}
	}
	if addr.IsLoopback() || addr.IsPrivate() {
		return addrPrivate
	}
	return addrPublic
}

var (
	ldhLabel        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	serviceLabel    = regexp.MustCompile(`^_[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	allDigits       = regexp.MustCompile(`^[0-9]+$`)
	numericLooking  = regexp.MustCompile(`^(0x[0-9a-f]*|[0-9]+)$`)
	maxHostNameSize = 253
)

// target is a host a plugin named, checked and reduced to one spelling.
type target struct {
	// name is the lower-case DNS name without a trailing dot, or the address in its canonical text form.
	name string
	// addr is set when the plugin named an address rather than a DNS name.
	addr netip.Addr
}

func (t target) isAddr() bool { return t.addr.IsValid() }

// parseTarget accepts exactly two things: a DNS name made of letters, digits and hyphens, and an IP address in its canonical form. Everything a resolver or a C library might read as something else is refused: a zero byte or any other character outside that set, an address written in decimal, octal or hexadecimal, a shortened IPv4 address, a zone and a name whose last label is numeric.
func parseTarget(host string) (target, error) {
	if host == "" {
		return target{}, fmt.Errorf("an empty host name")
	}
	if len(host) > maxHostNameSize+1 {
		return target{}, fmt.Errorf("a host name of %d characters is not a DNS name", len(host))
	}
	for i := 0; i < len(host); i++ {
		if c := host[i]; c == 0 || c < 0x20 || c > 0x7e {
			return target{}, fmt.Errorf("the host name holds a byte (0x%02x) that no DNS name can", c)
		}
	}
	lowered := strings.ToLower(host)
	if strings.ContainsAny(lowered, ":[]") {
		// Only an IPv6 address may hold a colon, and only in the one form this host writes it in.
		addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(lowered, "["), "]"))
		if err != nil || addr.Zone() != "" {
			return target{}, fmt.Errorf("%q is neither a DNS name nor an IP address", host)
		}
		return target{name: addr.String(), addr: addr}, nil
	}
	if addr, err := netip.ParseAddr(lowered); err == nil {
		if addr.String() != lowered {
			return target{}, fmt.Errorf("%q is not an IP address in its usual form (%s)", host, addr)
		}
		return target{name: lowered, addr: addr}, nil
	}
	name := strings.TrimSuffix(lowered, ".")
	if name == "" || len(name) > maxHostNameSize {
		return target{}, fmt.Errorf("%q is not a DNS name", host)
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if !ldhLabel.MatchString(label) {
			return target{}, fmt.Errorf("%q is not a DNS name: names are letters, digits and hyphens separated by dots", host)
		}
	}
	// Every other spelling of an IPv4 address (2130706433, 0x7f.1, 017700000001, 127.1) ends in a numeric label, and no top-level domain does.
	if last := labels[len(labels)-1]; numericLooking.MatchString(last) || allDigits.MatchString(last) {
		return target{}, fmt.Errorf("%q is not a DNS name, and not an IP address in its usual form", host)
	}
	return target{name: name}, nil
}

// parseServiceName is parseTarget for the name of an SRV or TXT question asked as written, which may start with service labels such as _mongodb._tcp. It returns the whole name and the domain behind the service labels, which is the name the plugin's rules are checked against.
func parseServiceName(host string) (full, domain string, err error) {
	lowered := strings.ToLower(strings.TrimSuffix(host, "."))
	labels := strings.Split(lowered, ".")
	skip := 0
	for skip < len(labels) && skip < 2 && serviceLabel.MatchString(labels[skip]) {
		skip++
	}
	t, err := parseTarget(strings.Join(labels[skip:], "."))
	if err != nil {
		return "", "", err
	}
	if t.isAddr() {
		return "", "", fmt.Errorf("%q is an address, not a DNS name", host)
	}
	if skip == 0 {
		return t.name, t.name, nil
	}
	return strings.Join(labels[:skip], ".") + "." + t.name, t.name, nil
}
