package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/fivetran/fivetran"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   fivetran.Meta(),
		Source: &fivetran.Source{},
	})
}
