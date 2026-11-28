// Package provider defines the Sender interface and a registry of provider
// factories. Adding a new connection type means implementing Sender and
// registering a factory in init() — nothing else in the codebase changes.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"

	"github.com/suprbdev/noty/internal/config"
	"github.com/suprbdev/noty/internal/render"
	"go.yaml.in/yaml/v3"
)

// Message is the fully resolved notification handed to a provider.
type Message struct {
	Subject string
	Body    string
	To      []string
	Data    render.Data // full template data, for providers that template more fields
}

// Sender sends a notification. The CLI creates a fresh instance per
// invocation, and may call Send again on it to retry a Temporary failure.
type Sender interface {
	// Send delivers the message. Implementations should honor ctx
	// cancellation and wrap failures worth retrying with Temporary.
	Send(ctx context.Context, msg Message) error
	// Describe returns a human-readable summary used by --dry-run. It reports
	// the configuration and rendering errors Send would fail with, without
	// any network or process activity.
	Describe(msg Message) (string, error)
}

// Factory builds a Sender from the channel's raw YAML node. The renderer in
// deps is provided so providers can template their own fields (URLs,
// payloads, args).
type Factory func(node *yaml.Node, deps Deps) (Sender, error)

// Deps carries what a Sender needs from its environment.
type Deps struct {
	// Renderer renders the provider's templated fields.
	Renderer *render.Renderer
	// HTTPClient, if set, supplies the transport, cookie jar, and timeout
	// for http channels. Redirects always follow the http provider's
	// same-host policy.
	HTTPClient *http.Client
	// Runner, if set, runs exec channel commands instead of os/exec.
	Runner Runner
}

// Command is a process an exec channel asks to run.
type Command struct {
	// Path is the configured command name or path.
	Path string
	// Args are the rendered arguments, not including the command itself.
	Args []string
	// Env is the full environment: the process environment plus the
	// channel's rendered env entries, as KEY=value.
	Env []string
	// Stdin is the rendered body, or nil when stdin_body is false.
	Stdin io.Reader
}

// Runner runs cmd and returns its combined stdout and stderr. It should
// stop the command when ctx is done.
type Runner func(ctx context.Context, cmd Command) ([]byte, error)

var registry = map[string]Factory{}

// Register adds a provider type. Called from provider init() functions.
func Register(typeName string, f Factory) {
	registry[typeName] = f
}

// New builds a Sender for the given provider type with default
// dependencies and renderer r.
func New(typeName string, node *yaml.Node, r *render.Renderer) (Sender, error) {
	return NewWithDeps(typeName, node, Deps{Renderer: r})
}

// NewWithDeps builds a Sender for the given provider type.
func NewWithDeps(typeName string, node *yaml.Node, deps Deps) (Sender, error) {
	f, ok := registry[typeName]
	if !ok {
		return nil, fmt.Errorf("unknown provider type %q (available: %v)", typeName, Types())
	}
	return f(node, deps)
}

// Types lists registered provider types, sorted.
func Types() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Decode decodes a channel node into cfg (a pointer to the provider's config
// struct), rejecting keys that are neither fields of cfg nor common channel
// fields. kind prefixes errors, e.g. "http".
func Decode(node *yaml.Node, kind string, cfg any) error {
	if err := config.CheckKeys(node, cfg, config.CommonChannel{}); err != nil {
		return fmt.Errorf("%s: %w", kind, err)
	}
	if err := node.Decode(cfg); err != nil {
		return fmt.Errorf("%s config: %w", kind, err)
	}
	return nil
}

type temporaryError struct{ error }

func (e temporaryError) Unwrap() error { return e.error }

// Temporary marks err as retryable: the delivery failed in a way that may
// succeed on a later attempt (network error, rate limit, server error).
// A nil err stays nil.
func Temporary(err error) error {
	if err == nil {
		return nil
	}
	return temporaryError{err}
}

// IsTemporary reports whether err, or an error it wraps, was marked by
// Temporary.
func IsTemporary(err error) bool {
	return errors.As(err, new(temporaryError))
}
