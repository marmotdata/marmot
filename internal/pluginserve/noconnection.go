package pluginserve

import (
	"strings"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
)

// A connection that gives a call no token is told to Marmot with its reason beside the message, so that whoever asked hears it in the words they hear anywhere else.
const (
	connectionDomain = "connection.marmotdata.io"
	missingKey       = "missing"
	retryKey         = "retry_after"
)

func noConnection(refused *githubconnect.Error) error {
	st := status.New(codes.PermissionDenied, "refused by the serving process: "+refused.Message)
	with, err := st.WithDetails(&errdetails.ErrorInfo{Reason: string(refused.Reason), Domain: connectionDomain, Metadata: map[string]string{
		missingKey: strings.Join(refused.Missing, ","), retryKey: refused.RetryAfter.String(),
	}})
	if err != nil {
		return st.Err()
	}
	return with.Err()
}

// NoConnection is why a connection gave a call no token, as the runner said it, or nil for any other failure. It names nobody.
func NoConnection(err error) *githubconnect.Error {
	st := status.Convert(err)
	if err == nil || st.Code() != codes.PermissionDenied {
		return nil
	}
	for _, d := range st.Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != connectionDomain || info.GetReason() == "" {
			continue
		}
		out := &githubconnect.Error{Op: "tool token", Message: strings.TrimPrefix(st.Message(), "refused by the serving process: "), Reason: githubconnect.Reason(info.GetReason())}
		if missing := info.GetMetadata()[missingKey]; missing != "" {
			out.Missing = strings.Split(missing, ",")
		}
		out.RetryAfter, _ = time.ParseDuration(info.GetMetadata()[retryKey])
		return out
	}
	return nil
}
