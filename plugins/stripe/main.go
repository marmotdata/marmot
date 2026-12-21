package main

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/stripe/stripe"
)

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   stripe.Meta(),
		Source: &stripe.Source{},
	})
}
