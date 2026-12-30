// Package recognise reads what a core plugin says it can be recognised by: the images its source runs from, the port it answers on and the like. It is data in plugins/<name>/recognises.json, so a new image name needs no new plugin. A declaration only matches what was seen and names the settings an address goes in: it has nowhere to put an address, a value or a secret.
package recognise

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Declaration is what one core plugin is recognised by.
type Declaration struct {
	// Plugin is the ID of the plugin the file belongs to, and must be the one it is filed under.
	Plugin string `json:"plugin"`
	// Images are the ends of image names without registry and tag: "postgres" is the last part of the name in any registry, "mssql/server" the last two.
	Images []string `json:"images,omitempty"`
	// Environment names variables that the official image sets for itself, all of which are there in an image built from it under another name.
	Environment []string `json:"environment,omitempty"`
	// Port is the one the source answers the plugin on, inside its container.
	Port int `json:"port,omitempty"`
	// Schemes start an address of the source, such as postgres in postgres://.
	Schemes []string `json:"schemes,omitempty"`
	// Charts are names of Helm charts that start the source.
	Charts []string `json:"charts,omitempty"`
	// Providers and Resources are names in Terraform, such as snowflake and aws_s3_bucket.
	Providers []string `json:"terraform_providers,omitempty"`
	Resources []string `json:"terraform_resources,omitempty"`
	// OtherPorts are ports of the source on which it speaks another protocol than the settings take.
	OtherPorts []int `json:"other_ports,omitempty"`
	// Files are names of files that show the source is used where they are.
	Files []string `json:"files,omitempty"`
	// Addresses are the forms of the web addresses its own things are at, such as docs.google.com/document/d/ and {account}.atlassian.net/browse/. A form that also holds pages the plugin doesn't read is worse than none.
	Addresses []string `json:"addresses,omitempty"`
	// Cache says that the source mostly holds copies of what is elsewhere, so it is offered last.
	Cache bool `json:"cache,omitempty"`
	// Settings says which settings of the plugin take the address.
	Settings Settings `json:"settings,omitzero"`
}

// Settings names settings of a plugin. A plugin takes an address in one of four ways: host and port apart, host:port in one, a web address, or the name of an account.
type Settings struct {
	Host    string `json:"host,omitempty"`
	Port    string `json:"port,omitempty"`
	Address string `json:"address,omitempty"`
	URL     string `json:"url,omitempty"`
	// Account takes the name of an account or project, for a source in a cloud that has no address of its own.
	Account string `json:"account,omitempty"`
}

// Names returns the settings named.
func (s Settings) Names() []string {
	return slices.DeleteFunc([]string{s.Host, s.Port, s.Address, s.URL, s.Account}, func(n string) bool { return n == "" })
}

// For returns the plugin's settings for an address and nothing else.
func (s Settings) For(host string, port int) map[string]any {
	at := net.JoinHostPort(host, strconv.Itoa(port))
	switch {
	case s.Address != "":
		return map[string]any{s.Address: at}
	case s.URL != "":
		return map[string]any{s.URL: "http://" + at}
	}
	return map[string]any{s.Host: host, s.Port: port}
}

const (
	maxSize  = 16 << 10
	maxItems = 50
)

var (
	pluginID    = regexp.MustCompile(`^[a-z][a-z0-9]{0,62}$`)
	image       = regexp.MustCompile(`^[a-z0-9]+([._-]+[a-z0-9]+)*(/[a-z0-9]+([._-]+[a-z0-9]+)*){0,2}$`)
	variable    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{2,63}$`)
	scheme      = regexp.MustCompile(`^[a-z][a-z0-9+]{1,31}$`)
	fileName    = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$`)
	chart       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,52}$`)
	resource    = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)+$`)
	setting     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	secretWords = regexp.MustCompile(`(^|_)(pass|passwd|password|passphrase|secret|token|key|credential|credentials|cert|certificate)(_|$)`)
)

// Parse reads the declaration filed under a plugin and refuses it whole for anything it does not know. That the plugin is one of ours is for the caller to know: a community plugin has no declaration, since "postgres means me" would be a way to be handed passwords.
func Parse(plugin string, data []byte) (*Declaration, error) {
	if len(data) > maxSize {
		return nil, fmt.Errorf("longer than %d bytes", maxSize)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var d Declaration
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("reading: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more follows the declaration")
	}
	if err := d.Check(plugin); err != nil {
		return nil, err
	}
	return &d, nil
}

// Check applies the rules of Parse to a declaration read as part of something else.
func (d *Declaration) Check(plugin string) error {
	if !pluginID.MatchString(plugin) {
		return fmt.Errorf("%q is not a core plugin", plugin)
	}
	if d.Plugin != plugin {
		return fmt.Errorf("it speaks for %q and is filed under %q", d.Plugin, plugin)
	}
	for _, list := range []struct {
		what   string
		values []string
		form   *regexp.Regexp
	}{
		{"image", d.Images, image},
		{"environment variable", d.Environment, variable},
		{"scheme", d.Schemes, scheme},
		{"chart", d.Charts, chart},
		{"Terraform provider", d.Providers, chart},
		{"Terraform resource", d.Resources, resource},
		{"file", d.Files, fileName},
		{"setting", d.Settings.Names(), setting},
	} {
		if len(list.values) > maxItems {
			return fmt.Errorf("more than %d of one kind", maxItems)
		}
		for _, v := range list.values {
			if !list.form.MatchString(v) {
				return fmt.Errorf("%q is not the name of a %s", v, list.what)
			}
		}
	}
	for _, i := range d.Images {
		// A first part with a dot is a registry, which is an address.
		if first, _, more := strings.Cut(i, "/"); more && strings.Contains(first, ".") {
			return fmt.Errorf("%q names a registry", i)
		}
	}
	for _, s := range d.Settings.Names() {
		if secretWords.MatchString(s) {
			return fmt.Errorf("the setting %q may hold a secret", s)
		}
	}
	for _, port := range append([]int{d.Port}, d.OtherPorts...) {
		if port < 0 || port > 65535 {
			return fmt.Errorf("%d is not a port", port)
		}
	}
	if _, err := d.Forms(); err != nil {
		return err
	}
	if len(d.Images)+len(d.Environment)+len(d.Schemes)+len(d.Files)+len(d.Charts)+len(d.Providers)+len(d.Resources)+len(d.Addresses) == 0 {
		return errors.New("it recognises nothing")
	}
	if len(d.Images)+len(d.Environment) > 0 && (d.Port == 0 || !d.Settings.whole() || d.Settings.Account != "") {
		return errors.New("an image needs its port and the settings the address goes in")
	}
	if len(d.Settings.Names()) > 0 && !d.Settings.whole() {
		return errors.New("the settings are host and port, or address, or url, or account")
	}
	return nil
}

func (s Settings) whole() bool {
	switch len(s.Names()) {
	case 1:
		return s.Address != "" || s.URL != "" || s.Account != ""
	case 2:
		return s.Host != "" && s.Port != ""
	}
	return false
}

// MatchesImage returns how many parts of an image's name the declaration recognises, and 0 for none. The registry, tag and digest do not count, so a mirror of an image is that image.
func (d *Declaration) MatchesImage(ref string) int {
	name, _, _ := strings.Cut(ref, "@")
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		name = name[:colon]
	}
	parts := strings.Split(strings.ToLower(name), "/")
	best := 0
	for _, i := range d.Images {
		want := strings.Split(i, "/")
		if len(want) > best && len(want) <= len(parts) && slices.Equal(parts[len(parts)-len(want):], want) {
			best = len(want)
		}
	}
	return best
}

// MatchesEnvironment reports whether every variable the declaration names is among names.
func (d *Declaration) MatchesEnvironment(names []string) bool {
	return len(d.Environment) > 0 && !slices.ContainsFunc(d.Environment, func(v string) bool { return !slices.Contains(names, v) })
}
