package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/glossaryfile/glossaryfile"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   glossaryfile.Meta(),
		Source: &glossaryfile.Source{},
	})
}
