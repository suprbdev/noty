package notify

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrInvalidConfig is wrapped by every [Load] and [Parse] error that is
	// not a file read error: malformed YAML, unknown keys, missing
	// environment variables, no channels, and so on.
	ErrInvalidConfig = errors.New("invalid config")
	// ErrNoChannel is returned by [Client.Send] when the message names no
	// channels and the config has no defaults.channel.
	ErrNoChannel = errors.New("no channel specified")
	// ErrUnknownChannel is wrapped by the error [Client.Send] returns when
	// the message names a channel the config does not define. Nothing is
	// sent in that case.
	ErrUnknownChannel = errors.New("unknown channel")
)

type invalidConfigError struct{ err error }

func (e invalidConfigError) Error() string   { return e.err.Error() }
func (e invalidConfigError) Unwrap() []error { return []error{ErrInvalidConfig, e.err} }

// SendError is returned by [Client.Send] when one or more channels failed.
// The other channels were still attempted; [Result] has every outcome.
type SendError struct {
	// Failed holds the results of the failed channels, in request order.
	Failed []ChannelResult
}

// Error lists each failed channel with its error.
func (e *SendError) Error() string {
	parts := make([]string, len(e.Failed))
	for i, r := range e.Failed {
		parts[i] = fmt.Sprintf("channel %q: %v", r.Channel, r.Err)
	}
	return strings.Join(parts, "; ")
}

// Unwrap returns the per-channel errors, so [errors.Is] and [errors.As]
// match any of them.
func (e *SendError) Unwrap() []error {
	errs := make([]error, len(e.Failed))
	for i, r := range e.Failed {
		errs[i] = r.Err
	}
	return errs
}

// maskedError presents err with environment-sourced secrets masked while
// keeping it unwrappable.
type maskedError struct {
	err error
	msg string
}

func (e maskedError) Error() string { return e.msg }
func (e maskedError) Unwrap() error { return e.err }
