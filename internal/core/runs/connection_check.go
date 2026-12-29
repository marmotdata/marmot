package runs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DefaultConnectionTestTimeout bounds a connection test. Plugins have no way to only connect, so a test is a discovery that is thrown away, and a large source would otherwise hold a request open for as long as a full run takes.
const DefaultConnectionTestTimeout = 30 * time.Second

// MaxConnectionTestTimeout caps the time a plugin may ask for, so a test still never holds a request open for as long as a full run of a large source.
const MaxConnectionTestTimeout = 5 * time.Minute

// ConnectionTestTimeout is how long a test of a plugin may run: the time the plugin asks for, up to MaxConnectionTestTimeout, or DefaultConnectionTestTimeout when it asks for none.
func ConnectionTestTimeout(meta pluginsdk.Meta) time.Duration {
	if meta.ConnectionTestTimeoutSeconds <= 0 {
		return DefaultConnectionTestTimeout
	}
	return min(time.Duration(meta.ConnectionTestTimeoutSeconds)*time.Second, MaxConnectionTestTimeout)
}

// ConnectionTestResult is what a connection test learned. Succeeded means the plugin connected and finished discovering within the time allowed; TimedOut means it was still working when the time ran out, which a large source can do with correct settings.
type ConnectionTestResult struct {
	Succeeded  bool           `json:"succeeded"`
	TimedOut   bool           `json:"timed_out,omitempty"`
	Error      string         `json:"error,omitempty"`
	DurationMs int64          `json:"duration_ms"`
	Assets     int            `json:"assets"`
	Tables     int            `json:"tables"`
	Lineage    int            `json:"lineage"`
	AssetTypes map[string]int `json:"asset_types,omitempty"`
	// Warnings are what the person should settle before relying on settings that work, such as which of several databases queries run in.
	Warnings []string `json:"warnings,omitempty"`
	// Databases names the databases the tables found are in, once each, for plugins that record one.
	Databases []string `json:"-"`
	// Certificate is set when the test stopped at a certificate that is not trusted.
	Certificate *UntrustedCertificate `json:"certificate,omitempty"`
	// LessSafe is set when a new pipeline's test clearly stopped at how the connection is protected and one setting would let it go on with less.
	LessSafe *LessSafeSetting `json:"less_safe,omitempty"`
	// IdentityRefused is set when the settings sign in with Marmot's identity and the source does not trust the pipeline.
	IdentityRefused bool `json:"identity_refused,omitempty"`
} // @name ConnectionTestResult

// TestConnection runs a plugin's discovery against a validated config and reports what it could see, writing nothing to the catalog. The plugin process is stopped when the timeout passes, so a test never outlives its request.
func TestConnection(ctx context.Context, meta pluginsdk.Meta, source plugin.Source, config plugin.RawPluginConfig, timeout time.Duration) *ConnectionTestResult {
	if timeout <= 0 {
		timeout = DefaultConnectionTestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	started := time.Now()
	result, err := source.Discover(pluginsdk.AcceptNotRead(ctx), config)
	out := &ConnectionTestResult{DurationMs: time.Since(started).Milliseconds()}
	if err != nil {
		out.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		if !out.TimedOut {
			out.Error = pluginWords(err)
			out.Certificate = untrustedCertificate(err)
		}
		return out
	}
	if result == nil {
		out.Succeeded = true
		return out
	}

	// The same filters a run applies, so the counts match what the pipeline would catalog.
	leftOut := plugin.FilterDiscoveryResult(result, config)

	out.Succeeded = true
	for _, part := range result.NotRead {
		if !slices.Contains(out.Warnings, part.Reason) {
			out.Warnings = append(out.Warnings, part.Reason)
		}
	}
	if nothing := plugin.FoundNothing(meta, config, result, leftOut); nothing != "" {
		out.Warnings = append(out.Warnings, nothing)
	}
	assets := plugin.Catalogued(result)
	out.Assets = len(assets)
	out.Lineage = len(result.Lineage)
	out.AssetTypes = map[string]int{}
	for _, a := range assets {
		out.AssetTypes[a.Type]++
		if isTableType(a.Type) {
			out.Tables++
			if database, _ := a.Metadata["database"].(string); database != "" && !slices.Contains(out.Databases, database) {
				out.Databases = append(out.Databases, database)
			}
		}
	}
	return out
}

// maxErrorLength is how much of an error is shown, in bytes. A plugin passes on what its source answered, which can be anything at any length.
const maxErrorLength = 8 << 10

// ShortError is an error cut to a length a page can show. Secrets are taken out before, as one that is cut in two is no longer found.
func ShortError(text string) string {
	if len(text) <= maxErrorLength {
		return text
	}
	return strings.ToValidUTF8(text[:maxErrorLength], "") + "…"
}

// pluginWords is an error without gRPC's "rpc error: code = ... desc =" in front of what the plugin said, wherever in it that stands.
func pluginWords(err error) string {
	var remote interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &remote) || remote.GRPCStatus().Code() == codes.OK {
		return err.Error()
	}
	st := remote.GRPCStatus()
	return strings.ReplaceAll(err.Error(), st.Err().Error(), st.Message())
}

// isTableType matches the asset types the data query pages count as tables.
func isTableType(assetType string) bool {
	return strings.EqualFold(assetType, "table") || strings.EqualFold(assetType, "view")
}
