package install

import (
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin/recognise"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Connects names the settings of a plugin that take an address, a user, a database and an account, for filling them in on the page before the plugin is installed. What a plugin has no single setting for stays empty.
type Connects struct {
	recognise.Settings
	// List says that the setting for the address takes several.
	List     bool   `json:"list,omitempty"`
	User     string `json:"user,omitempty"`
	Database string `json:"database,omitempty"`
	// Account is whose account it is at a service: an account, an organisation or an owner.
	Account string `json:"account,omitempty"`
}

var (
	webSetting = regexp.MustCompile(`^(host|addresses|url|uri|\w+_url|\w+_uri)$`)
	anyScheme  = regexp.MustCompile(`([a-z][a-z0-9+.-]*)://`)
)

// ConnectsBy finds them in a plugin's settings. Only those shown first and not kept as secrets count, as a link fills in no other.
func ConnectsBy(spec []pluginsdk.ConfigField) Connects {
	fields := map[string]pluginsdk.ConfigField{}
	var web []string
	for _, f := range spec {
		if f.Sensitive || f.Hidden || f.Group != "" || f.ShowWhen != nil {
			continue
		}
		fields[f.Name] = f
		// An address of Marmot itself, or one that stands for all the others, is not the one meant
		if webSetting.MatchString(f.Name) && f.Name != "marmot_url" && f.Name != "connection_uri" && takesWeb(f) {
			web = append(web, f.Name)
		}
	}
	first := func(names ...string) string {
		for _, name := range names {
			if _, ok := fields[name]; ok {
				return name
			}
		}
		return ""
	}
	c := Connects{User: first("user", "username"), Database: first("database", "query_database"), Account: first("account", "organization", "owner")}
	switch host, port, address := first("host", "hosts"), first("port"), first("bootstrap_servers", "host_port"); {
	case host != "" && port != "":
		c.Host, c.Port = host, port
	case address != "":
		c.Address = address
	case len(web) == 1:
		c.URL = web[0]
	}
	c.List = fields[c.Address+c.URL].Type == pluginsdk.FieldTypeMultiselect
	return c
}

// takesWeb reports whether a setting takes a web address, by the example its description gives or by being called a URL.
func takesWeb(f pluginsdk.ConfigField) bool {
	says := f.Label + " " + f.Description + " " + f.Placeholder
	if scheme := anyScheme.FindStringSubmatch(says); scheme != nil {
		return scheme[1] == "http" || scheme[1] == "https"
	}
	return f.Name != "host" || strings.Contains(says, "URL")
}
