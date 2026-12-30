// Package origin marks a request the assistant makes on a person's behalf. It is a leaf package so the API's own checks can read the mark without depending on the assistant.
package origin

import "context"

type key struct{}

// WithAssistant marks ctx as a call the assistant makes for its person.
func WithAssistant(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, true)
}

// IsAssistant reports whether the assistant made the call ctx belongs to. Such a call carries the person's sign-in but is not the person acting: it never counts as a recent sign-in and never approves anything.
func IsAssistant(ctx context.Context) bool {
	v, _ := ctx.Value(key{}).(bool)
	return v
}
