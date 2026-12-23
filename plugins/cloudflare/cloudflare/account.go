package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
)

// The structs here hold every field the plugin reads. What Cloudflare sends beside them, such as tunnel credentials, client secrets, the people a policy names and the notes on records, is never decoded.

type zone struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Type    string `json:"type"`
	Paused  bool   `json:"paused"`
	Account struct {
		ID string `json:"id"`
	} `json:"account"`
	Plan struct {
		Name string `json:"name"`
	} `json:"plan"`
	Permissions []string `json:"permissions"`
}

type record struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Content string   `json:"content"`
	Proxied bool     `json:"proxied"`
	TTL     float64  `json:"ttl"`
	Tags    []string `json:"tags"`
	// PrivateRouting makes a private address reachable from the internet through a tunnel.
	PrivateRouting bool `json:"private_routing"`
}

const configuredLocally = "local"

type tunnel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Source string `json:"config_src"`

	rules      []rule
	connectors []connector
	// unset is set when Cloudflare has no settings for a tunnel it lists.
	unset bool
	// partial is set when the token was refused something about the tunnels of its account.
	partial bool
}

// known says whether Cloudflare can tell where the tunnel leads. For one configured in a file on its machine it can't, which is also what a tunnel without a source is.
func (t *tunnel) known() bool {
	return t.Source != configuredLocally && t.Source != "" && !t.unset && !t.partial
}

type access struct {
	Required bool `json:"required"`
}

type originRequest struct {
	Access *access `json:"access"`
}

// rule is one line of what a tunnel publishes.
type rule struct {
	Hostname string        `json:"hostname"`
	Path     string        `json:"path"`
	Service  string        `json:"service"`
	Origin   originRequest `json:"originRequest"`
}

type connector struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Conns   []struct {
		OriginIP string `json:"origin_ip"`
	} `json:"conns"`
}

type application struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Domain     string   `json:"domain"`
	OldDomains []string `json:"self_hosted_domains"`
	Dests      []struct {
		Type      string `json:"type"`
		URI       string `json:"uri"`
		Overrides []struct {
			Path     string `json:"path_pattern"`
			Behavior string `json:"behavior"`
		} `json:"overrides"`
	} `json:"destinations"`
	// Policies is nil when Cloudflare didn't send any list, which is not the same as an empty one.
	Policies *[]policy `json:"policies"`

	account string
	// hidden is set when a policy rests on a rule group and the token may not read those.
	hidden bool
}

// group is a rule group, which policies share. Its conditions work as those of a policy do.
type group struct {
	ID      string      `json:"id"`
	Include []condition `json:"include"`
	Require []condition `json:"require"`
}

// gap is a part the token could not read, and the domain it was refused for when it isn't all of them.
type gap struct {
	part part
	zone string
	// account is a domain of the account that was refused, when there are several accounts.
	account string
}

func (g gap) String() string {
	where := ""
	if g.zone != "" {
		where = " of " + g.zone
	}
	if g.account != "" {
		where = " of the account that has " + g.account
	}
	return fmt.Sprintf("the token can't read the %s%s, which needs the permission %s", g.part.what(), where, g.part.permission())
}

// estate is all that was read with one token.
type estate struct {
	zones   []zone
	records map[string][]record
	tunnels []*tunnel
	apps    []*application
	// left are the parts the config leaves out, and gaps the ones the token could not read.
	left map[part]bool
	gaps []gap
}

// has says whether a part was read in full.
func (e *estate) has(p part) bool {
	return !e.left[p] && !slices.ContainsFunc(e.gaps, func(g gap) bool { return g.part == p })
}

// gather reads every part the config doesn't leave out. A refused part becomes a gap, and any other failure ends the read, since what came before it would be taken for everything.
func gather(ctx context.Context, c *client, config *Config) (*estate, error) {
	e := &estate{records: map[string][]record{}, left: map[part]bool{}}
	for _, p := range optionalParts {
		e.left[p] = config.leavesOut(p)
	}
	var err error
	e.zones, err = list(ctx, c, "/zones", url.Values{"per_page": {"50"}, "order": {"name"}}, func(z zone) string { return z.ID })
	switch {
	case hasStatus(err, http.StatusForbidden):
		return nil, errors.New("Cloudflare refused the token. Check that you copied all of it, that it hasn't expired, that it may be used from this machine's address and that it has the permission Zone Read") //nolint:staticcheck // a sentence that starts with a name
	case err != nil:
		return nil, err
	case len(e.zones) == 0:
		return nil, errors.New("the token sees no domain. In Cloudflare, edit the token and give it the permission Zone Read on your domains")
	}

	var mu sync.Mutex
	var accounts, first []string
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxCalls)
	// try runs one read, and takes a refusal for a gap.
	try := func(g gap, read func() error) {
		if e.left[g.part] {
			return
		}
		group.Go(func() error {
			err := read()
			if hasStatus(err, http.StatusForbidden) || hasStatus(err, http.StatusUnauthorized) {
				mu.Lock()
				defer mu.Unlock()
				e.gaps = append(e.gaps, g)
				return nil
			}
			return err
		})
	}
	for _, z := range e.zones {
		if !slices.Contains(accounts, z.Account.ID) {
			accounts, first = append(accounts, z.Account.ID), append(first, z.Name)
		}
		try(gap{part: partDNS, zone: z.Name}, func() error {
			records, err := list(ctx, c, path("zones", z.ID, "dns_records"), url.Values{"per_page": {"5000"}}, func(r record) string { return r.ID })
			mu.Lock()
			defer mu.Unlock()
			e.records[z.ID] = records
			return err
		})
	}
	for i, account := range accounts {
		at := first[i]
		if len(accounts) == 1 {
			at = ""
		}
		try(gap{part: partTunnels, account: at}, func() error {
			tunnels, err := c.tunnels(ctx, account)
			for _, t := range tunnels {
				// Rules of which some may be missing say nothing for sure.
				if t.partial = err != nil; t.partial {
					t.rules = nil
				}
			}
			mu.Lock()
			defer mu.Unlock()
			e.tunnels = append(e.tunnels, tunnels...)
			return err
		})
		try(gap{part: partAccess, account: at}, func() error {
			apps, err := list(ctx, c, path("accounts", account, "access", "apps"), url.Values{"per_page": {"1000"}}, func(a *application) string { return a.ID })
			if errors.Is(err, errNoAccess) {
				return nil
			}
			for _, a := range apps {
				a.account = account
			}
			if err == nil {
				err = c.lookIntoGroups(ctx, account, apps, e.zones)
			}
			mu.Lock()
			defer mu.Unlock()
			e.apps = append(e.apps, apps...)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	e.tidy()
	return e, nil
}

// tidy puts everything in an order of its own, since the calls end in any, and says once what all domains lack.
func (e *estate) tidy() {
	slices.SortFunc(e.zones, func(a, b zone) int { return strings.Compare(a.Name+" "+a.ID, b.Name+" "+b.ID) })
	slices.SortFunc(e.tunnels, func(a, b *tunnel) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(e.apps, func(a, b *application) int { return strings.Compare(a.ID, b.ID) })
	for _, a := range e.apps {
		if a.Policies != nil {
			slices.SortStableFunc(*a.Policies, func(x, y policy) int { return x.Precedence - y.Precedence })
			for _, p := range *a.Policies {
				settle(p.Include, e.zones)
				settle(p.Require, e.zones)
			}
		}
	}
	dns := 0
	for _, g := range e.gaps {
		if g.part == partDNS {
			dns++
		}
	}
	for i := range e.gaps {
		if dns == len(e.zones) {
			e.gaps[i].zone = ""
		}
	}
	slices.SortFunc(e.gaps, func(a, b gap) int {
		return strings.Compare(string(a.part)+a.zone+a.account, string(b.part)+b.zone+b.account)
	})
	e.gaps = slices.Compact(e.gaps)
}

// lookIntoGroups gives each condition that names a rule group the scope of what is in it. The permission for that is one nobody needs to give: without it such a condition stays unsure.
func (c *client) lookIntoGroups(ctx context.Context, account string, apps []*application, zones []zone) error {
	var with []*application
	for _, a := range apps {
		if a.Policies != nil && slices.ContainsFunc(*a.Policies, func(p policy) bool {
			return slices.ContainsFunc(slices.Concat(p.Include, p.Require), func(c condition) bool { return c.group != "" })
		}) {
			with = append(with, a)
		}
	}
	if len(with) == 0 {
		return nil
	}
	all, err := list(ctx, c, path("accounts", account, "access", "groups"), url.Values{"per_page": {"1000"}}, func(g *group) string { return g.ID })
	refused := hasStatus(err, http.StatusForbidden) || hasStatus(err, http.StatusUnauthorized)
	if err != nil && !refused {
		return err
	}
	groups := map[string]*group{}
	for _, g := range all {
		settle(g.Include, zones)
		settle(g.Require, zones)
		groups[g.ID] = g
	}
	for _, a := range with {
		a.hidden = refused
		for _, p := range *a.Policies {
			resolve(p.Include, groups, nil)
			resolve(p.Require, groups, nil)
		}
	}
	return nil
}

// tunnels reads the tunnels of one account, what each publishes and what connects it.
func (c *client) tunnels(ctx context.Context, account string) ([]*tunnel, error) {
	base := []string{"accounts", account, "cfd_tunnel"}
	all, err := list(ctx, c, path(base...), url.Values{"is_deleted": {"false"}, "per_page": {"1000"}}, func(t *tunnel) string { return t.ID })
	if err != nil {
		return nil, err
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxCalls)
	for _, t := range all {
		group.Go(func() error {
			connectors, err := list(ctx, c, path("accounts", account, "cfd_tunnel", t.ID, "connections"), nil, func(c connector) string { return c.ID })
			if hasStatus(err, http.StatusNotFound) {
				return nil
			}
			t.connectors = connectors
			return err
		})
		if t.Source == configuredLocally {
			continue
		}
		group.Go(func() error {
			var out struct {
				Source string `json:"source"`
				Config *struct {
					Ingress []rule        `json:"ingress"`
					Origin  originRequest `json:"originRequest"`
				} `json:"config"`
			}
			_, err := c.get(ctx, path("accounts", account, "cfd_tunnel", t.ID, "configurations"), nil, &out)
			if hasStatus(err, http.StatusNotFound) {
				t.unset = true
				return nil
			}
			if err != nil {
				return err
			}
			if out.Source != "" {
				t.Source = out.Source
			}
			if out.Config != nil {
				t.rules = out.Config.Ingress
				if t.Source == "" && len(t.rules) > 0 {
					t.Source = "cloudflare"
				}
				for i := range t.rules {
					if t.rules[i].Origin.Access == nil {
						t.rules[i].Origin.Access = out.Config.Origin.Access
					}
				}
			}
			return nil
		})
	}
	return all, group.Wait()
}

// toChange returns the rights to change something that Cloudflare lists for the token. It calls that list a legacy one, so it is a hint and never a reason to refuse.
func (e *estate) toChange() []string {
	var out []string
	for _, z := range e.zones {
		for _, p := range z.Permissions {
			if strings.HasSuffix(p, ":edit") && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out
}

// changeWarning is empty when the token seems to have only what it needs.
func (e *estate) changeWarning() string {
	rights := e.toChange()
	if len(rights) == 0 {
		return ""
	}
	if len(rights) > 5 {
		rights = append(rights[:5:5], "and others")
	}
	return "The token may be able to change things: Cloudflare lists " + strings.Join(rights, ", ") + " for it. Marmot only reads, so check that the token has nothing but Read permissions"
}
