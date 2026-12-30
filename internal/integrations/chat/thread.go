package chat

import (
	"context"
	"errors"
	"time"
)

// ThreadReader is implemented by a Platform that can read back a thread the bot is in. It is asked for the one thread the bot was mentioned in, at that moment, and for no other.
type ThreadReader interface {
	// Thread returns the messages of a thread sent before the message until, oldest first. With after it leaves out that message and all before it. It fails with a *PermissionError when the bot may not read there, with ErrLongThread when there is more than it can go through and with a *RateLimitedError, as Send does.
	Thread(ctx context.Context, creds *Credentials, in Target, after, until string) ([]ThreadMessage, error)
	// PersonName is the name the platform shows for someone who wrote in such a thread, and nothing else about them.
	PersonName(ctx context.Context, creds *Credentials, userID string) (string, error)
}

// ThreadMessage is one message of a thread, as text: untrusted, whoever wrote it.
type ThreadMessage struct {
	ID string
	// Actor is who wrote it. Its Name is empty when the message only says who they are by id.
	Actor Actor
	// Bot is set for a message no person wrote, and Own for one by the bot itself.
	Bot, Own bool
	At       time.Time
	// Text is empty for a message with nothing to read, such as a picture.
	Text string
	// Passed is set when Text is not known to be a person's own words: it came with the message, such as one they passed on, or the platform does not say whether a bot wrote it.
	Passed bool
}

// ErrLongThread means that a thread has more messages than are read back.
var ErrLongThread = errors.New("the thread is too long to read")

// PermissionError means that the bot lacks a permission an administrator can give it on the platform. Fix says how, to end a sentence with.
type PermissionError struct {
	Fix string
	Err error
}

func (e *PermissionError) Error() string { return e.Err.Error() }

func (e *PermissionError) Unwrap() error { return e.Err }
