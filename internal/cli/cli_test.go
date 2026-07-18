package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitNonEmpty(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a", []string{"a"}},
		{"a,b", []string{"a", "b"}},
		{" a , b ", []string{"a", "b"}},
		{"a,,b,", []string{"a", "b"}},
		{",", nil},
	}
	for _, tc := range cases {
		if got := splitNonEmpty(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitNonEmpty(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// writeTestConfig writes a config whose channels shell out to capture what
// would be sent, making Run testable end-to-end without network access.
func writeTestConfig(t *testing.T, outDir string) string {
	t.Helper()
	cfg := `
defaults:
  channel: main
  subject: "from {{ .Hostname }}"
vars:
  environment: prod
channels:
  main:
    type: exec
    command: /bin/sh
    args: ["-c", "cat > ` + outDir + `/main.out"]
    body: "[{{ .Vars.environment }}] {{ .Message }}"
  other:
    type: exec
    command: /bin/sh
    args: ["-c", "cat > ` + outDir + `/other.out"]
    vars:
      environment: staging
    body: "[{{ .Vars.environment }}] {{ .Message }}"
  failing:
    type: exec
    command: /bin/sh
    args: ["-c", "exit 1"]
`
	path := filepath.Join(t.TempDir(), "noty.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readOut(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunDefaultChannel(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg, "-m", "hello"}); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "main.out")); got != "[prod] hello" {
		t.Errorf("body = %q, want %q", got, "[prod] hello")
	}
}

func TestRunChannelVarsOverrideGlobals(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg, "-m", "hi", "--channel", "other"}); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "other.out")); got != "[staging] hi" {
		t.Errorf("body = %q, want %q (channel vars must override globals)", got, "[staging] hi")
	}
}

func TestRunFlagVarsWin(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg, "-m", "hi", "--channel", "other", "--var", "environment=dev"}); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "other.out")); got != "[dev] hi" {
		t.Errorf("body = %q, want %q (--var must win over channel vars)", got, "[dev] hi")
	}
}

func TestRunFanOut(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg, "-m", "hi", "--channel", "main,other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "main.out")); err != nil {
		t.Error("main channel not sent")
	}
	if _, err := os.Stat(filepath.Join(outDir, "other.out")); err != nil {
		t.Error("other channel not sent")
	}
}

func TestRunFailureDoesNotStopOthers(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	err := Run([]string{"-c", cfg, "-m", "hi", "--channel", "failing,main"})
	if err == nil {
		t.Fatal("expected non-nil error when a channel fails")
	}
	if !strings.Contains(err.Error(), "failing") {
		t.Errorf("error should name the failed channel: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "main.out")); statErr != nil {
		t.Error("later channel should still send after an earlier failure")
	}
}

func TestRunUnknownChannel(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	err := Run([]string{"-c", cfg, "-m", "hi", "--channel", "nope"})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("expected unknown-channel error, got %v", err)
	}
}

func TestRunInvalidVar(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	err := Run([]string{"-c", cfg, "-m", "hi", "--var", "novalue"})
	if err == nil || !strings.Contains(err.Error(), "key=value") {
		t.Errorf("expected invalid --var error, got %v", err)
	}
}

func TestRunDryRunSendsNothing(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg, "-m", "hi", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "main.out")); !os.IsNotExist(err) {
		t.Error("dry-run must not execute the sender")
	}
}

func TestRunMissingConfig(t *testing.T) {
	err := Run([]string{"-c", filepath.Join(t.TempDir(), "absent.yaml"), "-m", "hi"})
	if err == nil {
		t.Fatal("expected error for missing config file")
	}
}
