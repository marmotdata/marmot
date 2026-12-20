package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/kestra/kestra"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   kestra.Meta(),
		Source: &kestra.Source{},
	})
}
