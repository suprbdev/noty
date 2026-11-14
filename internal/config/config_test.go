package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestExpandString(t *testing.T) {
	t.Setenv("NOTY_TEST_SET", "hello")

	cases := []struct {
		name    string
		in      string
		want    string
		missing []string
	}{
		{name: "set variable", in: "${NOTY_TEST_SET}", want: "hello"},
		{name: "unset with default", in: "${NOTY_TEST_UNSET:-fallback}", want: "fallback"},
		{name: "set variable ignores default", in: "${NOTY_TEST_SET:-fallback}", want: "hello"},
		{name: "empty default", in: "${NOTY_TEST_UNSET:-}", want: ""},
		{name: "unset without default", in: "${NOTY_TEST_UNSET}", want: "${NOTY_TEST_UNSET}", missing: []string{"NOTY_TEST_UNSET"}},
		{name: "unset reported once", in: "${NOTY_TEST_UNSET}${NOTY_TEST_UNSET}", want: "${NOTY_TEST_UNSET}${NOTY_TEST_UNSET}", missing: []string{"NOTY_TEST_UNSET"}},
		{name: "escaped dollar", in: "$$NOT_A_VAR", want: "$NOT_A_VAR"},
		{name: "escaped expansion", in: "$${NOTY_TEST_SET}", want: "${NOTY_TEST_SET}"},
		{name: "multiple variables", in: "a ${NOTY_TEST_SET} b ${NOTY_TEST_SET}", want: "a hello b hello"},
		{name: "template variable untouched", in: "{{ $x := .Message }}", want: "{{ $x := .Message }}"},
		{name: "no variables", in: "plain text", want: "plain text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var e expander
			if got := e.expand(tc.in); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if !reflect.DeepEqual(e.missing, tc.missing) {
				t.Errorf("missing = %v, want %v", e.missing, tc.missing)
			}
		})
	}
}

func TestLoadEnvValuesAreNotParsedAsYAML(t *testing.T) {
	secret := `abc #123: x "y' &z *w`
	t.Setenv("NOTY_TEST_SECRET", secret)
	t.Setenv("NOTY_TEST_PORT", "2525")
	t.Setenv("NOTY_TEST_NULL", "NULL")
	path := writeConfig(t, `
# comments may reference ${NOTY_TEST_DEFINITELY_UNSET}
channels:
  c:
    type: smtp  # or ${NOTY_TEST_DEFINITELY_UNSET}
    plain: ${NOTY_TEST_SECRET}
    quoted: "${NOTY_TEST_SECRET}"
    port: ${NOTY_TEST_PORT}
    nullish: ${NOTY_TEST_NULL}
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Plain  string `yaml:"plain"`
		Quoted string `yaml:"quoted"`
		Port   int    `yaml:"port"`
		Null   string `yaml:"nullish"`
	}
	if err := cfg.Channels["c"].Raw.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Plain != secret || got.Quoted != secret {
		t.Errorf("plain = %q, quoted = %q, want %q", got.Plain, got.Quoted, secret)
	}
	if got.Null != "NULL" {
		t.Errorf("null = %q, want %q (env values must never decode as YAML null)", got.Null, "NULL")
	}
	want := map[string]string{"NOTY_TEST_SECRET": secret, "NOTY_TEST_PORT": "2525", "NOTY_TEST_NULL": "NULL"}
	if !reflect.DeepEqual(cfg.EnvValues, want) {
		t.Errorf("EnvValues = %v, want %v", cfg.EnvValues, want)
	}
	if got.Port != 2525 {
		t.Errorf("port = %d, want 2525 (plain scalars must keep resolving as YAML types)", got.Port)
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "noty.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad(t *testing.T) {
	path := writeConfig(t, `
defaults:
  channel: slack
  timeout: 10s
vars:
  app: demo
channels:
  slack:
    type: http
    url: https://example.com/hook
  mail:
    type: smtp
    host: smtp.example.com
    from: a@example.com
    vars:
      app: mail-app
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Channel != "slack" {
		t.Errorf("defaults.channel = %q", cfg.Defaults.Channel)
	}
	if cfg.Vars["app"] != "demo" {
		t.Errorf("vars.app = %q", cfg.Vars["app"])
	}
	if len(cfg.Channels) != 2 {
		t.Fatalf("channels = %d, want 2", len(cfg.Channels))
	}
	if cfg.Channels["slack"].Type != "http" {
		t.Errorf("slack type = %q", cfg.Channels["slack"].Type)
	}
	if cfg.Channels["mail"].Common.Vars["app"] != "mail-app" {
		t.Errorf("mail channel vars not decoded: %v", cfg.Channels["mail"].Common.Vars)
	}
	if cfg.Channels["slack"].Raw == nil {
		t.Error("raw node not captured")
	}
	// template_dir defaults to the config file's directory.
	if cfg.TemplateDir != filepath.Dir(path) {
		t.Errorf("template_dir = %q, want %q", cfg.TemplateDir, filepath.Dir(path))
	}
}

func TestLoadTemplateDirRelative(t *testing.T) {
	path := writeConfig(t, `
template_dir: tpl
channels:
  c:
    type: http
    url: x
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(path), "tpl")
	if cfg.TemplateDir != want {
		t.Errorf("template_dir = %q, want %q", cfg.TemplateDir, want)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name, content, wantErr string
	}{
		{"missing type", "channels:\n  c:\n    url: x\n", "type"},
		{"no channels", "defaults:\n  channel: x\n", "no channels"},
		{"invalid yaml", "channels: [::", ""},
		{"unset env var", "channels:\n  c:\n    type: http\n    url: ${NOTY_TEST_DEFINITELY_UNSET}\n", "NOTY_TEST_DEFINITELY_UNSET"},
		{"empty file", "", "no channels"},
		{"unknown top-level key", "chanels:\n  c:\n    type: http\n", `line 1: unknown field "chanels"`},
		{"unknown defaults key", "defaults:\n  chanel: c\nchannels:\n  c:\n    type: http\n", `line 2: unknown field "chanel"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.content)
			_, err := Load(path)
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestDefaultPathsEnvFirst(t *testing.T) {
	t.Setenv("NOTY_CONFIG", "/custom/path.yaml")
	paths := DefaultPaths()
	if len(paths) == 0 || paths[0] != "/custom/path.yaml" {
		t.Fatalf("NOTY_CONFIG not first in search order: %v", paths)
	}
}

func TestDiscover(t *testing.T) {
	path := writeConfig(t, "channels:\n  c:\n    type: http\n    url: x\n")
	t.Setenv("NOTY_CONFIG", path)
	got, err := Discover()
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Errorf("Discover = %q, want %q", got, path)
	}
}

func TestDefaultPathsSkipWorkingDirectory(t *testing.T) {
	t.Setenv("NOTY_CONFIG", "")
	for _, p := range DefaultPaths() {
		if !filepath.IsAbs(p) {
			t.Errorf("default search must not include working-directory path %q", p)
		}
	}
}

func TestCheckKeysFollowsMerges(t *testing.T) {
	type fields struct {
		Type string `yaml:"type"`
		URL  string `yaml:"url"`
		Body string `yaml:"body"`
	}
	parse := func(src string) *yaml.Node {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content[0].Content[3]
	}
	if err := CheckKeys(parse("base: &b {type: http, url: x}\nalt: {<<: *b, body: y}\n"), fields{}); err != nil {
		t.Errorf("merge key must be accepted: %v", err)
	}
	if err := CheckKeys(parse("base: &b {type: http, ur: x}\nalt: {<<: [*b], body: y}\n"), fields{}); err == nil || !strings.Contains(err.Error(), `"ur"`) {
		t.Errorf("unknown key inside merged mapping must be reported, got %v", err)
	}
}
