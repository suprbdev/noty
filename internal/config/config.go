// Package config loads the YAML configuration file, expands environment
// variables, and exposes channel definitions as raw YAML nodes so that each
// provider can decode its own settings.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is the top-level configuration.
type Config struct {
	// Defaults applied when flags don't specify them.
	Defaults Defaults `yaml:"defaults"`
	// Vars are global template variables, available as {{ .Vars.key }}.
	Vars map[string]string `yaml:"vars"`
	// TemplateDir is prepended to relative template paths. Defaults to the
	// directory containing the config file.
	TemplateDir string `yaml:"template_dir"`
	// Channels maps a channel name to its provider configuration. The only
	// universally required key inside is "type"; everything else is
	// provider-specific and decoded by the provider itself.
	Channels map[string]Channel `yaml:"channels"`

	// Path is the file the config was loaded from, empty when it was parsed
	// from data (not part of YAML).
	Path string `yaml:"-"`
	// EnvValues maps each environment variable substituted into the config
	// to its value, so output can mask secrets (not part of YAML).
	EnvValues map[string]string `yaml:"-"`
}

// Defaults holds fallback values.
type Defaults struct {
	Channel string `yaml:"channel"`
	Subject string `yaml:"subject"`
	Timeout string `yaml:"timeout"`
	// Retries is how many times a temporary send failure is retried.
	Retries int `yaml:"retries"`
}

// Channel keeps the provider type plus the raw node for provider-specific
// decoding, and the common template-related fields every provider shares.
type Channel struct {
	Type string
	// Common, provider-agnostic fields.
	Common CommonChannel
	// Raw is the full YAML node of the channel for provider-specific decode.
	Raw *yaml.Node
}

// CommonChannel holds fields understood by the core, regardless of provider.
type CommonChannel struct {
	Type            string            `yaml:"type"`
	BodyTemplate    string            `yaml:"body_template"`    // path to template file
	Body            string            `yaml:"body"`             // inline template (alternative)
	SubjectTemplate string            `yaml:"subject_template"` // path to template file
	Subject         string            `yaml:"subject"`          // inline template (alternative)
	Vars            map[string]string `yaml:"vars"`             // per-channel vars, override globals
	Retries         *int              `yaml:"retries"`          // overrides defaults.retries
}

// UnmarshalYAML captures both the decoded common fields and the raw node.
func (c *Channel) UnmarshalYAML(node *yaml.Node) error {
	var common CommonChannel
	if err := node.Decode(&common); err != nil {
		return err
	}
	if common.Type == "" {
		return fmt.Errorf("channel is missing required field 'type'")
	}
	c.Type = common.Type
	c.Common = common
	c.Raw = node
	return nil
}

// UnmarshalYAML rejects unknown top-level keys.
func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	type plain Config
	if err := CheckKeys(node, plain{}); err != nil {
		return err
	}
	return node.Decode((*plain)(c))
}

// UnmarshalYAML rejects unknown keys under defaults.
func (d *Defaults) UnmarshalYAML(node *yaml.Node) error {
	type plain Defaults
	if err := CheckKeys(node, plain{}); err != nil {
		return err
	}
	return node.Decode((*plain)(d))
}

// CheckKeys returns an error naming the first key of the mapping node that
// is not a yaml field of any of the given structs (values or pointers), so
// typos fail loudly instead of being silently ignored. Keys pulled in with a
// YAML merge (<<) are checked too. Non-mapping nodes are left for Decode to
// report.
func CheckKeys(node *yaml.Node, structs ...any) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	known := map[string]bool{}
	for _, v := range structs {
		t := reflect.TypeOf(v)
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		for i := 0; i < t.NumField(); i++ {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				name = strings.ToLower(t.Field(i).Name)
			}
			known[name] = true
		}
	}
	var check func(n *yaml.Node) error
	check = func(n *yaml.Node) error {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		switch n.Kind {
		case yaml.SequenceNode:
			for _, c := range n.Content {
				if err := check(c); err != nil {
					return err
				}
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.ShortTag() == "!!merge" {
					if err := check(n.Content[i+1]); err != nil {
						return err
					}
				} else if !known[k.Value] {
					return fmt.Errorf("line %d: unknown field %q", k.Line, k.Value)
				}
			}
		}
		return nil
	}
	return check(node)
}

// envPattern matches $$, ${VAR}, and ${VAR:-default}.
var envPattern = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expander replaces ${VAR} and ${VAR:-default} in every scalar of the
// parsed YAML tree, so values are never re-parsed as YAML. $$ escapes a
// literal dollar sign. Unset variables without a default are collected in
// missing so misconfigured secrets fail loudly instead of silently; values
// taken from the environment are recorded in used. A nil lookup reads the
// process environment.
type expander struct {
	lookup  func(string) (string, bool)
	missing []string
	used    map[string]string
}

func (e *expander) node(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode {
		if v := e.expand(n.Value); v != n.Value {
			n.Value = v
			if n.Style == 0 {
				n.Tag = ""
				if v == "~" || strings.EqualFold(v, "null") {
					n.Tag = "!!str"
				}
			}
		}
	}
	for _, c := range n.Content {
		e.node(c)
	}
}

func (e *expander) expand(s string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	return envPattern.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		groups := envPattern.FindStringSubmatch(m)
		name, hasDefault, def := groups[1], groups[2] != "", groups[3]
		lookup := e.lookup
		if lookup == nil {
			lookup = os.LookupEnv
		}
		if v, ok := lookup(name); ok {
			if e.used == nil {
				e.used = map[string]string{}
			}
			e.used[name] = v
			return v
		}
		if hasDefault {
			return def
		}
		if !slices.Contains(e.missing, name) {
			e.missing = append(e.missing, name)
		}
		return m
	})
}

// Load reads, parses, and env-expands the config at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw, path, nil)
}

// Parse parses and env-expands raw config data. path is the file the data
// came from: it prefixes errors and anchors a relative template_dir. With an
// empty path errors are prefixed with "config" and template paths resolve
// against the working directory. lookup resolves ${VAR} references; nil
// means os.LookupEnv.
func Parse(raw []byte, path string, lookup func(string) (string, bool)) (*Config, error) {
	name := path
	if name == "" {
		name = "config"
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var cfg Config
	if len(doc.Content) > 0 {
		e := expander{lookup: lookup}
		e.node(&doc)
		if len(e.missing) > 0 {
			return nil, fmt.Errorf("%s: environment variable(s) not set: %v (use ${VAR:-default} to allow a fallback)", name, e.missing)
		}
		cfg.EnvValues = e.used
		if err := doc.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	cfg.Path = path
	if cfg.TemplateDir == "" {
		cfg.TemplateDir = filepath.Dir(path)
	} else if !filepath.IsAbs(cfg.TemplateDir) {
		cfg.TemplateDir = filepath.Join(filepath.Dir(path), cfg.TemplateDir)
	}
	if len(cfg.Channels) == 0 {
		return nil, fmt.Errorf("%s: no channels defined", name)
	}
	return &cfg, nil
}

// DefaultPaths returns the config search order.
func DefaultPaths() []string {
	paths := []string{}
	if env := os.Getenv("NOTY_CONFIG"); env != "" {
		paths = append(paths, env)
	}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths,
			filepath.Join(home, ".config", "noty", "config.yaml"),
			filepath.Join(home, ".config", "noty", "config.yml"),
		)
	}
	paths = append(paths, "/etc/noty/config.yaml")
	return paths
}

// Discover finds the first existing config file from the search order.
func Discover() (string, error) {
	paths := DefaultPaths()
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("no config file found (searched: %v); pass --config or set NOTY_CONFIG", paths)
}
