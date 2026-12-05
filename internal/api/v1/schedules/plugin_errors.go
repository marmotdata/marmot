package schedules

import (
	"errors"
	"strings"

	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// pluginFieldErrors turns a plugin's refusal of a config into the
// field-level errors the form highlights. ValidationErrors keep their
// fields. Any other refusal, as from a plugin built before its errors
// crossed the wire field by field, loses gRPC's "rpc error: code = ...
// desc =" wrapper, and is put on the setting it starts with, such as host
// for "host is required ...", or on config when it names none. redact runs
// over every message.
func pluginFieldErrors(err error, spec []pluginsdk.ConfigField, redact func(string) string) []common.ValidationError {
	var verrs pluginsdk.ValidationErrors
	if errors.As(err, &verrs) {
		out := make([]common.ValidationError, len(verrs.Errors))
		for i, e := range verrs.Errors {
			out[i] = common.ValidationError{Field: e.Field, Message: redact(e.Message)}
		}
		return out
	}
	message := err.Error()
	if st, ok := status.FromError(err); ok {
		message = st.Message()
	}
	return []common.ValidationError{{Field: leadingSetting(message, spec), Message: redact(message)}}
}

// leadingSetting is the setting a message starts with, by its path in spec,
// or "config" when it starts with none.
func leadingSetting(message string, spec []pluginsdk.ConfigField) string {
	word, _, _ := strings.Cut(message, " ")
	word = strings.TrimRight(word, ":,")
	if word != "" && specHasPath(spec, word) {
		return word
	}
	return "config"
}

func specHasPath(spec []pluginsdk.ConfigField, path string) bool {
	name, rest, nested := strings.Cut(path, ".")
	for _, f := range spec {
		if f.Name != name {
			continue
		}
		if !nested {
			return true
		}
		return specHasPath(f.Fields, rest)
	}
	return false
}
