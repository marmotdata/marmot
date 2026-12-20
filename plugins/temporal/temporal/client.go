package temporal

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// callTimeout bounds one call to the frontend service, so a server that stops answering fails the run instead of hanging it.
const callTimeout = 30 * time.Second

// client talks to the Temporal frontend service over gRPC with the generated service stubs of go.temporal.io/api, without the SDK's worker machinery.
type client struct {
	conn     *grpc.ClientConn
	wf       workflowservice.WorkflowServiceClient
	op       operatorservice.OperatorServiceClient
	apiKey   string
	identity string
}

// dial opens a client for the config. gRPC connects lazily, so nothing is sent until the first call.
func dial(ctx context.Context, config *Config, identity string) (*client, error) {
	creds, err := config.transportCredentials()
	if err != nil {
		return nil, err
	}
	opts := append(pluginsdk.GRPCDialOptions(ctx),
		grpc.WithTransportCredentials(creds),
		grpc.WithUserAgent("marmot-plugin-temporal"),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)),
	)
	conn, err := grpc.NewClient("dns:///"+config.HostPort, opts...)
	if err != nil {
		return nil, fmt.Errorf("connecting to Temporal at %s: %w", config.HostPort, err)
	}
	return &client{
		conn:     conn,
		wf:       workflowservice.NewWorkflowServiceClient(conn),
		op:       operatorservice.NewOperatorServiceClient(conn),
		apiKey:   config.APIKey,
		identity: identity,
	}, nil
}

func (c *client) Close() error { return c.conn.Close() }

// call returns a context for one call on namespace: bounded in time, carrying the API key, and naming the namespace as Temporal Cloud's shared endpoints need to route an API key request.
func (c *client) call(ctx context.Context, namespace string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	md := metadata.MD{}
	if namespace != "" {
		md.Set("temporal-namespace", namespace)
	}
	if c.apiKey != "" {
		md.Set("authorization", "Bearer "+c.apiKey)
	}
	return metadata.NewOutgoingContext(ctx, md), cancel
}

// transportCredentials builds TLS from the config, or plaintext when TLS is off. An API key or a client certificate always means TLS, which Validate has already checked.
func (c *Config) transportCredentials() (credentials.TransportCredentials, error) {
	if !c.useTLS() {
		return insecure.NewCredentials(), nil
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
	if tc.ServerName == "" {
		if host, _, err := net.SplitHostPort(c.HostPort); err == nil {
			tc.ServerName = host
		}
	}
	if c.CACertificate != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CACertificate)) {
			return nil, errors.New("the CA certificate holds no PEM certificate")
		}
		tc.RootCAs = pool
	}
	if c.ClientCertificate != "" {
		pair, err := tls.X509KeyPair([]byte(c.ClientCertificate), []byte(c.ClientKey))
		if err != nil {
			return nil, fmt.Errorf("reading the client certificate and key: %w", err)
		}
		tc.Certificates = []tls.Certificate{pair}
	}
	return credentials.NewTLS(tc), nil
}

func (c *Config) useTLS() bool {
	return c.TLS || c.APIKey != "" || c.ClientCertificate != ""
}

// codeOf returns the gRPC code of err, or OK for nil.
func codeOf(err error) codes.Code {
	return status.Code(err)
}

// describeErr wraps a failed call with what it was for, keeping the gRPC status so a caller can still read its code.
func describeErr(what string, err error) error {
	if err == nil {
		return nil
	}
	if s, ok := status.FromError(err); ok {
		msg := s.Message()
		switch s.Code() {
		case codes.Unauthenticated, codes.PermissionDenied:
			msg += " (check the API key or client certificate and its namespace permissions)"
		case codes.Unavailable, codes.DeadlineExceeded:
			msg += " (check the address and TLS settings)"
		}
		return status.Error(s.Code(), what+": "+strings.TrimSpace(msg))
	}
	return fmt.Errorf("%s: %w", what, err)
}
