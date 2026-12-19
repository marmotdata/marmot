package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// maxSRVRecords caps the records of one SRV answer.
const maxSRVRecords = 64

// notFound is the answer for a name with nothing the plugin may have.
func notFound(name string) error {
	return &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

// nameLine is the manifest line that would let a name be looked up.
func nameLine(name string) string {
	return fmt.Sprintf(`"- {host: %s, port: <port>}"`, name)
}

// checkLookup holds one question to the run's cap and the plugin's rules. domain is the name the rules are checked against. unnamed is set when only an any_public_host rule lets the question through.
func (b *Broker) checkLookup(question, domain string) (unnamed bool, err error) {
	if !b.cfg.Permissions.AllowsName(b.cfg.Config, domain) && !b.run.knowsSRVName(domain) {
		if !b.cfg.Permissions.AnyPublicHost() {
			return false, b.refuse(EventLookup, question, "", "this plugin is not allowed to look up %s. Its author allows it by adding %s under permissions.network in marmot-plugin.yaml, with the port the plugin connects to", domain, nameLine(domain))
		}
		unnamed = true
	}
	if err := b.run.takeLookup(); err != nil {
		return false, b.refuse(EventLookup, question, "", "refused to look up %s: %v", domain, err)
	}
	return unnamed, nil
}

// LookupHost answers with the addresses of a name the plugin's rules cover, after the same filter a connection goes through: addresses that are never reachable are left out, and private ones too unless the pipeline allows the host, whether a rule names it or an any_public_host rule lets it through. An answer grants nothing: connecting to an address still needs a rule that covers it.
func (b *Broker) LookupHost(ctx context.Context, name string) ([]string, error) {
	t, err := parseTarget(name)
	if err != nil {
		return nil, b.refuse(EventLookup, "host "+quoteName(name), "", "refused to look up a name: %v", err)
	}
	question := "host " + t.name
	if t.isAddr() {
		return nil, b.refuse(EventLookup, question, "", "refused to look up %s: it is an address, not a name", t.name)
	}
	if _, err := b.checkLookup(question, t.name); err != nil {
		return nil, err
	}
	addrs, err := b.cfg.Resolver.LookupNetIP(ctx, "ip", t.name)
	if err != nil {
		b.run.record(Event{Kind: EventLookup, Target: question, Reason: "the name did not resolve"})
		return nil, lookupError(t.name, err)
	}
	var out []string
	for _, addr := range addrs {
		addr = addr.Unmap()
		switch classify(addr) {
		case addrNever:
			continue
		case addrPrivate:
			if b.cfg.DenyPrivate || !b.run.allowsPrivateName(t.name) {
				continue
			}
		}
		out = append(out, addr.String())
	}
	if len(out) == 0 {
		b.run.record(Event{Kind: EventLookup, Target: question, Reason: "every address of the name is private, local or unroutable, and the pipeline allows none of them"})
		return nil, notFound(t.name)
	}
	b.run.record(Event{Kind: EventLookup, Target: question, Address: strings.Join(out, ","), Allowed: true})
	return out, nil
}

// LookupSRV answers an SRV question about a domain the plugin's rules cover. Every target must sit under the parent of the queried domain, as drivers that find their servers this way demand; the targets are then remembered for the run, so the plugin may connect to them without a wildcard in its manifest, through every other check a connection gets. Targets of a domain only an any_public_host rule lets through are not remembered, so connecting to them stays within that rule's port.
func (b *Broker) LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error) {
	var full, domain string
	var err error
	if service == "" && proto == "" {
		full, domain, err = parseServiceName(name)
	} else {
		var t target
		if t, err = parseTarget(name); err == nil && t.isAddr() {
			err = fmt.Errorf("%q is an address, not a DNS name", name)
		}
		full, domain = t.name, t.name
		if err == nil && (!ldhLabel.MatchString(strings.ToLower(service)) || !ldhLabel.MatchString(strings.ToLower(proto))) {
			err = fmt.Errorf("%q and %q are not a service and a protocol", service, proto)
		}
	}
	if err != nil {
		return "", nil, b.refuse(EventLookup, "srv "+quoteName(name), "", "refused to look up a name: %v", err)
	}
	question := "srv " + full
	if service != "" || proto != "" {
		question = fmt.Sprintf("srv _%s._%s.%s", strings.ToLower(service), strings.ToLower(proto), full)
	}
	unnamed, err := b.checkLookup(question, domain)
	if err != nil {
		return "", nil, err
	}
	cname, records, err := b.cfg.Resolver.LookupSRV(ctx, service, proto, full)
	if err != nil {
		b.run.record(Event{Kind: EventLookup, Target: question, Reason: "the name did not resolve"})
		return "", nil, lookupError(full, err)
	}
	if len(records) > maxSRVRecords {
		return "", nil, b.refuse(EventLookup, question, "", "refused the SRV answer for %s: it holds %d records, more than the %d a plugin is given", domain, len(records), maxSRVRecords)
	}
	parent := srvParent(domain)
	for _, record := range records {
		t, err := parseTarget(record.Target)
		if err != nil || t.isAddr() || (t.name != parent && !strings.HasSuffix(t.name, "."+parent)) {
			return "", nil, b.refuse(EventLookup, question, "", "refused the SRV answer for %s: it points at %s, which is outside %s. A plugin is only sent to servers under the domain it asked about", domain, quoteName(record.Target), parent)
		}
		record.Target = t.name + "."
	}
	targets := make([]string, 0, len(records))
	for _, record := range records {
		host := strings.TrimSuffix(record.Target, ".")
		if !unnamed {
			b.run.rememberSRV(host, int(record.Port))
		}
		targets = append(targets, fmt.Sprintf("%s:%d", host, record.Port))
	}
	b.run.record(Event{Kind: EventLookup, Target: question, Address: strings.Join(targets, ","), Allowed: true})
	return cname, records, nil
}

// srvParent is the domain SRV targets must sit under: the queried domain without its first label, or the domain itself when it has only two.
func srvParent(domain string) string {
	labels := strings.Split(domain, ".")
	if len(labels) < 3 {
		return domain
	}
	return strings.Join(labels[1:], ".")
}

// LookupTXT answers a TXT question about a name the plugin's rules cover, up to a cap on its size.
func (b *Broker) LookupTXT(ctx context.Context, name string) ([]string, error) {
	full, domain, err := parseServiceName(name)
	if err != nil {
		return nil, b.refuse(EventLookup, "txt "+quoteName(name), "", "refused to look up a name: %v", err)
	}
	question := "txt " + full
	if _, err := b.checkLookup(question, domain); err != nil {
		return nil, err
	}
	records, err := b.cfg.Resolver.LookupTXT(ctx, full)
	if err != nil {
		b.run.record(Event{Kind: EventLookup, Target: question, Reason: "the name did not resolve"})
		return nil, lookupError(full, err)
	}
	size, limit := 0, b.run.Limits.withDefaults().TXTBytes
	for _, record := range records {
		size += len(record)
	}
	if size > limit {
		return nil, b.refuse(EventLookup, question, "", "refused the TXT answer for %s: it holds %d bytes, more than the %d a plugin is given", full, size, limit)
	}
	b.run.record(Event{Kind: EventLookup, Target: question, Allowed: true})
	return records, nil
}

// lookupError passes on that a name does not exist and hides everything else a resolver says, which may name the host's own DNS servers.
func lookupError(name string, err error) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return notFound(name)
	}
	return status.Errorf(codes.Unavailable, "could not look up %s", name)
}

// quoteName makes a name a plugin sent safe to print.
func quoteName(name string) string {
	if len(name) > 80 {
		name = name[:80]
	}
	return strings.Trim(fmt.Sprintf("%+q", name), `"`)
}
