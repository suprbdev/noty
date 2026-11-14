package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func run(args ...string) error {
	return Run(args, nil, io.Discard, io.Discard)
}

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
  broken:
    type: exec
    command: /bin/sh
    args: ["-c", "true"]
    body: "{{ .Vars.undefined }}"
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
	if err := run("-c", cfg, "-m", "hello"); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "main.out")); got != "[prod] hello" {
		t.Errorf("body = %q, want %q", got, "[prod] hello")
	}
}

func TestRunChannelVarsOverrideGlobals(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := run("-c", cfg, "-m", "hi", "--channel", "other"); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "other.out")); got != "[staging] hi" {
		t.Errorf("body = %q, want %q (channel vars must override globals)", got, "[staging] hi")
	}
}

func TestRunFlagVarsWin(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := run("-c", cfg, "-m", "hi", "--channel", "other", "--var", "environment=dev"); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "other.out")); got != "[dev] hi" {
		t.Errorf("body = %q, want %q (--var must win over channel vars)", got, "[dev] hi")
	}
}

func TestRunFanOut(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := run("-c", cfg, "-m", "hi", "--channel", "main,other"); err != nil {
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
	err := run("-c", cfg, "-m", "hi", "--channel", "failing,main")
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

func TestRunRenderErrorDoesNotStopOthers(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	err := run("-c", cfg, "-m", "hi", "--channel", "broken,main")
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("expected error naming the broken channel, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "main.out")); statErr != nil {
		t.Error("later channel should still send after an earlier render error")
	}
}

func TestRunUnknownChannel(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	err := run("-c", cfg, "-m", "hi", "--channel", "main,nope")
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("expected unknown-channel error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "main.out")); !os.IsNotExist(statErr) {
		t.Error("no channel may send when any requested channel is unknown")
	}
}

func TestRunInvalidVar(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	err := run("-c", cfg, "-m", "hi", "--var", "novalue")
	if err == nil || !strings.Contains(err.Error(), "key=value") {
		t.Errorf("expected invalid --var error, got %v", err)
	}
}

func TestRunDryRunSendsNothing(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := run("-c", cfg, "-m", "hi", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "main.out")); !os.IsNotExist(err) {
		t.Error("dry-run must not execute the sender")
	}
}

func TestRunMissingConfig(t *testing.T) {
	err := run("-c", filepath.Join(t.TempDir(), "absent.yaml"), "-m", "hi")
	if err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestRunVersion(t *testing.T) {
	Version = "v1.2.3"
	t.Cleanup(func() { Version = "dev" })
	var out bytes.Buffer
	if err := Run([]string{"--version"}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "noty v1.2.3\n" {
		t.Errorf("--version printed %q", got)
	}
}

func TestRunList(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	var out bytes.Buffer
	if err := Run([]string{"-c", cfg, "--list"}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "broken") || !strings.HasSuffix(lines[2], "(default)") {
		t.Errorf("unexpected --list output:\n%s", out.String())
	}
}

func openStdin(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Skipf("cannot open %s: %v", path, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestRunMessageFromPipe(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if _, err := w.WriteString("piped\n\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := Run([]string{"-c", cfg}, r, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "main.out")); got != "[prod] piped" {
		t.Errorf("body = %q, want %q", got, "[prod] piped")
	}
}

func TestRunMessageFromTerminalErrors(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	tty := openStdin(t, "/dev/zero")
	err := Run([]string{"-c", cfg}, tty, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no message") {
		t.Fatalf("expected no-message error for a character-device stdin, got %v", err)
	}
	if err := Run([]string{"-c", cfg, "-m", ""}, tty, io.Discard, io.Discard); err != nil {
		t.Errorf("explicit -m '' must not read stdin: %v", err)
	}
}

func TestRunMessageFromDevNull(t *testing.T) {
	outDir := t.TempDir()
	cfg := writeTestConfig(t, outDir)
	if err := Run([]string{"-c", cfg}, openStdin(t, os.DevNull), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readOut(t, filepath.Join(outDir, "main.out")); got != "[prod] " {
		t.Errorf("body = %q, want %q", got, "[prod] ")
	}
}

func TestRunFanOutIsConcurrent(t *testing.T) {
	dir := t.TempDir()
	wait := func(self, other string) string {
		return `["-c", "touch ` + dir + `/` + self + `; i=0; while [ ! -f ` + dir + `/` + other + ` ]; do i=$((i+1)); [ $i -gt 100 ] && exit 1; sleep 0.05; done"]`
	}
	cfg := `
channels:
  a:
    type: exec
    command: /bin/sh
    args: ` + wait("a", "b") + `
  b:
    type: exec
    command: /bin/sh
    args: ` + wait("b", "a") + `
`
	path := filepath.Join(t.TempDir(), "noty.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("-c", path, "-m", "hi", "--channel", "a,b", "--timeout", "10s"); err != nil {
		t.Fatalf("channels did not run concurrently: %v", err)
	}
}

func TestRunDryRunKeepsChannelOrder(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	var out bytes.Buffer
	if err := Run([]string{"-c", cfg, "-m", "hi", "--dry-run", "--channel", "other,main,failing"}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	o, m, f := strings.Index(out.String(), `"other"`), strings.Index(out.String(), `"main"`), strings.Index(out.String(), `"failing"`)
	if o < 0 || o > m || m > f {
		t.Errorf("dry-run output not in --channel order:\n%s", out.String())
	}
}
