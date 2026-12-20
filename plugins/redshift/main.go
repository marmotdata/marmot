package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/redshift/redshift"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   redshift.Meta(),
		Source: &redshift.Source{},
	})
}
