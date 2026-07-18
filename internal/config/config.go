// Package config loads the YAML configuration file, expands environment
// variables, and exposes channel definitions as raw YAML nodes so that each
// provider can decode its own settings.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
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

	// Path is the file the config was loaded from (not part of YAML).
	Path string `yaml:"-"`
}

// Defaults holds fallback values.
type Defaults struct {
	Channel string `yaml:"channel"`
	Subject string `yaml:"subject"`
	Timeout string `yaml:"timeout"`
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

// envPattern matches ${VAR} and ${VAR:-default}.
var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// ExpandEnv replaces ${VAR} and ${VAR:-default} in the raw config bytes.
// $$ escapes a literal dollar sign. Unset variables without a default
// produce an error so misconfigured secrets fail loudly instead of silently.
// Full-line YAML comments are left untouched.
func ExpandEnv(raw []byte) ([]byte, error) {
	lines := strings.Split(string(raw), "\n")
	var missing []string
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		lines[i] = expandLine(line, &missing)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("environment variable(s) not set: %v (use ${VAR:-default} to allow a fallback)", missing)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func expandLine(line string, missing *[]string) string {
	// Protect escaped dollars first.
	const marker = "\x00ESCAPED_DOLLAR\x00"
	s := strings.ReplaceAll(line, "$$", marker)

	s = envPattern.ReplaceAllStringFunc(s, func(m string) string {
		groups := envPattern.FindStringSubmatch(m)
		name, hasDefault, def := groups[1], groups[2] != "", groups[3]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		if hasDefault {
			return def
		}
		*missing = append(*missing, name)
		return m
	})
	return strings.ReplaceAll(s, marker, "$")
}

// Load reads, env-expands, and parses the config at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	expanded, err := ExpandEnv(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(expanded, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.Path = path
	if cfg.TemplateDir == "" {
		cfg.TemplateDir = filepath.Dir(path)
	} else if !filepath.IsAbs(cfg.TemplateDir) {
		cfg.TemplateDir = filepath.Join(filepath.Dir(path), cfg.TemplateDir)
	}
	if len(cfg.Channels) == 0 {
		return nil, fmt.Errorf("%s: no channels defined", path)
	}
	return &cfg, nil
}

// DefaultPaths returns the config search order.
func DefaultPaths() []string {
	paths := []string{}
	if env := os.Getenv("NOTY_CONFIG"); env != "" {
		paths = append(paths, env)
	}
	paths = append(paths, "noty.yaml", "noty.yml")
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
