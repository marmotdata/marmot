//go:build !hostile_manifest

package main

import pluginsdk "github.com/marmotdata/plugin-sdk"

// Without the hostile_manifest build tag the plugin declares nothing, and the host alone holds it to what was approved.
var (
	manifest []byte
	signIn   []pluginsdk.SignInMethod
)
