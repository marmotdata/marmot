// Package netpolicy decides which addresses Marmot itself connects to when a person or the configuration gives it a URL. The check runs on the address a name resolved to, as the connection is made, so it also covers redirects and names that change what they point at.
package netpolicy

import (
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var (
	// internalPrefixes covers internal ranges not already handled by the netip.Addr predicates in Internal.
	internalPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("fec0::/10"),        // private IPv6 before fc00::/7
		netip.MustParsePrefix("168.63.129.16/32"), // Azure host agent, which looks public
	}
	// metadataPrefixes are the cloud metadata addresses that are not link-local.
	metadataPrefixes = []netip.Prefix{
		netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud
		netip.MustParsePrefix("168.63.129.16/32"),   // Azure host agent
		netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Cloud
		netip.MustParsePrefix("fd00:ec2::/32"),      // AWS
		netip.MustParsePrefix("fd20:ce::254/128"),   // Google Cloud
	}
	// nat64 holds an IPv4 address in its last 32 bits.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

func within(ip netip.Addr, prefixes []netip.Prefix) bool {
	ip = ip.WithZone("")
	for _, prefix := range prefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// Internal reports whether ip is anything but a public address: loopback, private, link-local, multicast or reserved. IPv4-mapped IPv6 addresses are unwrapped first.
func Internal(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	return within(ip, internalPrefixes)
}

// LinkLocalOrMetadata reports whether ip is link-local, multicast or a cloud's metadata service. Loopback and private addresses are neither, for services meant to run on this machine or its network.
func LinkLocalOrMetadata(ip netip.Addr) bool {
	ip = ip.Unmap()
	if nat64.Contains(ip) {
		raw := ip.As16()
		ip = netip.AddrFrom4([4]byte(raw[12:16]))
	}
	if !ip.IsValid() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return true
	}
	return within(ip, metadataPrefixes)
}

// DialControl returns a net.Dialer Control function that fails with err when the resolved address is refused.
func DialControl(refused func(netip.Addr) bool, err error) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		addrPort, parseErr := netip.ParseAddrPort(address)
		if parseErr != nil || refused(addrPort.Addr()) {
			return err
		}
		return nil
	}
}

// Transport returns an HTTP transport like the default one whose every connection passes DialControl. With a proxy the address checked is the proxy's, so a caller that needs the real destination checked sets Proxy to nil or checks it itself.
func Transport(refused func(netip.Addr) bool, err error) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   DialControl(refused, err),
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	return transport
}
