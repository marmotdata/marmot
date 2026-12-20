package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/argo/argo"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   argo.Meta(),
		Source: &argo.Source{},
	})
}
