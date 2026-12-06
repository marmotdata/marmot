package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/markdown/markdown"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   markdown.Meta(),
		Source: &markdown.Source{},
	})
}
