package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpandEnv(t *testing.T) {
	t.Setenv("NOTY_TEST_SET", "hello")
	os.Unsetenv("NOTY_TEST_UNSET")

	cases := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "set variable", in: "value: ${NOTY_TEST_SET}", want: "value: hello"},
		{name: "unset with default", in: "value: ${NOTY_TEST_UNSET:-fallback}", want: "value: fallback"},
		{name: "set variable ignores default", in: "value: ${NOTY_TEST_SET:-fallback}", want: "value: hello"},
		{name: "empty default", in: "value: ${NOTY_TEST_UNSET:-}", want: "value: "},
		{name: "unset without default errors", in: "value: ${NOTY_TEST_UNSET}", wantErr: "NOTY_TEST_UNSET"},
		{name: "escaped dollar", in: "value: $$NOT_A_VAR", want: "value: $NOT_A_VAR"},
		{name: "escaped expansion", in: "value: $${NOTY_TEST_SET}", want: "value: ${NOTY_TEST_SET}"},
		{name: "full-line comment untouched", in: "# uses ${NOTY_TEST_UNSET}", want: "# uses ${NOTY_TEST_UNSET}"},
		{name: "indented comment untouched", in: "  # ${NOTY_TEST_UNSET}", want: "  # ${NOTY_TEST_UNSET}"},
		{name: "multiple variables", in: "a: ${NOTY_TEST_SET} b: ${NOTY_TEST_SET}", want: "a: hello b: hello"},
		{name: "no variables", in: "plain: text", want: "plain: text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := ExpandEnv([]byte(tc.in))
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got output %q", tc.wantErr, out)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not mention %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(out) != tc.want {
				t.Fatalf("got %q, want %q", out, tc.want)
			}
		})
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
