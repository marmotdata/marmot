package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/cloudflare/cloudflare"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   cloudflare.Meta(),
		Source: &cloudflare.Source{},
	})
}
