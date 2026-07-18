// Package provider defines the Sender interface and a registry of provider
// factories. Adding a new connection type means implementing Sender and
// registering a factory in init() — nothing else in the codebase changes.
package provider

import (
	"context"
	"fmt"
	"sort"

	"github.com/suprbdev/noty/internal/render"
	"gopkg.in/yaml.v3"
)

// Message is the fully resolved notification handed to a provider.
type Message struct {
	Subject string
	Body    string
	To      []string
	Data    render.Data // full template data, for providers that template more fields
}

// Sender sends a notification. Implementations must be safe to call once;
// the CLI creates a fresh instance per invocation.
type Sender interface {
	// Send delivers the message. Implementations should honor ctx cancellation.
	Send(ctx context.Context, msg Message) error
	// Describe returns a human-readable summary used by --dry-run.
	Describe(msg Message) string
}

// Factory builds a Sender from the channel's raw YAML node. The renderer is
// provided so providers can template their own fields (URLs, payloads, args).
type Factory func(node *yaml.Node, r *render.Renderer) (Sender, error)

var registry = map[string]Factory{}

// Register adds a provider type. Called from provider init() functions.
func Register(typeName string, f Factory) {
	registry[typeName] = f
}

// New builds a Sender for the given provider type.
func New(typeName string, node *yaml.Node, r *render.Renderer) (Sender, error) {
	f, ok := registry[typeName]
	if !ok {
		return nil, fmt.Errorf("unknown provider type %q (available: %v)", typeName, Types())
	}
	return f(node, r)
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
