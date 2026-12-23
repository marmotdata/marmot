package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/tailscale/tailscale"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   tailscale.Meta(),
		Source: &tailscale.Source{},
	})
}
