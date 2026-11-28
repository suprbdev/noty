package notify

import (
	"os"
	"sort"

	"github.com/suprbdev/noty/internal/config"
)

// Config is a parsed noty configuration, in the same YAML format the noty
// CLI reads. Create one with [Load] or [Parse]; it is immutable and safe to
// share between clients and goroutines.
type Config struct {
	c *config.Config
}

// Channel describes a configured channel.
type Channel struct {
	// Name is the channel's key under channels.
	Name string
	// Type is the provider type: smtp, http, or exec.
	Type string
	// Default reports whether the channel is defaults.channel.
	Default bool
}

// ConfigOption customizes [Load] and [Parse].
type ConfigOption func(*configOptions)

type configOptions struct {
	lookup func(string) (string, bool)
}

// WithLookupEnv makes ${VAR} references in the config resolve through
// lookup instead of [os.LookupEnv]. lookup reports whether the variable is
// set, so ${VAR:-default} falls back only when it returns false. The env
// template function still reads the process environment.
func WithLookupEnv(lookup func(string) (string, bool)) ConfigOption {
	return func(o *configOptions) { o.lookup = lookup }
}

// Load reads and parses the config file at path. A relative template_dir,
// and template paths when template_dir is unset, resolve against the file's
// directory. Read errors are returned as is (test them with
// [errors.Is](err, [fs.ErrNotExist])); everything else wraps
// [ErrInvalidConfig].
func Load(path string, opts ...ConfigOption) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(raw, path, opts)
}

// Parse parses config data. It behaves like [Load], except that relative
// template paths resolve against the working directory and errors are
// prefixed with "config" instead of a file name. Errors wrap
// [ErrInvalidConfig].
func Parse(data []byte, opts ...ConfigOption) (*Config, error) {
	return parse(data, "", opts)
}

func parse(data []byte, path string, opts []ConfigOption) (*Config, error) {
	var o configOptions
	for _, opt := range opts {
		opt(&o)
	}
	c, err := config.Parse(data, path, o.lookup)
	if err != nil {
		return nil, invalidConfigError{err}
	}
	return &Config{c: c}, nil
}

// Path returns the file the config was loaded from, or "" for a config
// created with [Parse].
func (c *Config) Path() string { return c.c.Path }

// DefaultChannel returns defaults.channel, the channel a [Message] without
// Channels is sent through, or "" when it is unset.
func (c *Config) DefaultChannel() string { return c.c.Defaults.Channel }

// Channels returns the configured channels sorted by name.
func (c *Config) Channels() []Channel {
	out := make([]Channel, 0, len(c.c.Channels))
	for name, ch := range c.c.Channels {
		out = append(out, Channel{Name: name, Type: ch.Type, Default: name == c.c.Defaults.Channel})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
