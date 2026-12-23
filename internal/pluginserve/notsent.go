package pluginserve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"
)

const notSentPrefix = "not sent to the runner: "

// notSentError is a failure of Marmot's own before a tool was handed to its runner, such as a database that does not answer. It keeps its meaning between replicas, where only a code and a message travel.
type notSentError struct{ err error }

func (e notSentError) Error() string { return notSentPrefix + e.err.Error() }

func (e notSentError) Unwrap() error { return e.err }

func (e notSentError) GRPCStatus() *status.Status { return status.New(codes.Unavailable, e.Error()) }

// notSent marks err as having come before anything was sent. An answer that already says so is left as it is.
func notSent(err error) error {
	if err == nil || errors.Is(err, ErrNotConnected) {
		return err
	}
	switch status.Code(err) {
	case codes.PermissionDenied, codes.InvalidArgument, codes.NotFound:
		return err
	}
	return notSentError{err}
}

// IsNotSent reports whether err says a tool never left Marmot, so nothing can have run. It says nothing of a connection lost once the tool was on its way, whose outcome nobody knows.
func IsNotSent(err error) bool {
	st := status.Convert(err)
	return st.Code() == codes.Unavailable && strings.HasPrefix(st.Message(), notSentPrefix)
}

// runnerSaid marks an answer that came from the runner and reads like Marmot's own word that nothing was sent, so that no runner can have a call it ran sent to another.
func runnerSaid(err error) error {
	if err == nil || !saysNotConnected(err) && !IsNotSent(err) {
		return err
	}
	st := status.Convert(err)
	return status.Error(st.Code(), "the runner answered: "+st.Message())
}

// peerDialTimeout bounds waiting for another replica to answer before a tool is sent to it.
const peerDialTimeout = 5 * time.Second

// reachPeer waits until conn is up, so a replica that is gone is found before a tool is sent to it. Sending would find it too, with an error that reads like a connection lost on the way.
func reachPeer(ctx context.Context, conn *grpc.ClientConn) error {
	ctx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	defer cancel()
	conn.ResetConnectBackoff()
	for tried := false; ; {
		state := conn.GetState()
		switch {
		case state == connectivity.Ready:
			return nil
		case state == connectivity.Shutdown, state == connectivity.TransientFailure && tried:
			return errors.New("the replica holding the runner's connection does not answer")
		case state == connectivity.Connecting:
			tried = true
		case state == connectivity.Idle:
			conn.Connect()
		}
		if !conn.WaitForStateChange(ctx, state) {
			return fmt.Errorf("the replica holding the runner's connection does not answer: %w", ctx.Err())
		}
	}
}
