package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestRunRetries(t *testing.T) {
	orig := retryDelay
	retryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryDelay = orig })

	cases := []struct {
		name      string
		defaults  string
		channel   string
		flags     []string
		statuses  []int
		wantHits  int32
		wantError string
	}{
		{name: "defaults.retries recovers", defaults: "retries: 2", statuses: []int{503, 502, 200}, wantHits: 3},
		{name: "gives up after retries", defaults: "retries: 1", statuses: []int{503, 503, 200}, wantHits: 2, wantError: "after 2 attempts"},
		{name: "channel overrides defaults", defaults: "retries: 3", channel: "retries: 0", statuses: []int{503, 200}, wantHits: 1, wantError: "503"},
		{name: "flag overrides channel", channel: "retries: 0", flags: []string{"--retries", "1"}, statuses: []int{429, 200}, wantHits: 2},
		{name: "permanent errors not retried", defaults: "retries: 3", statuses: []int{404, 200}, wantHits: 1, wantError: "404"},
		{name: "no retries by default", statuses: []int{503, 200}, wantHits: 1, wantError: "503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := int(hits.Add(1))
				w.WriteHeader(tc.statuses[min(n, len(tc.statuses))-1])
			}))
			t.Cleanup(srv.Close)
			cfg := fmt.Sprintf("defaults:\n  channel: hook\n  %s\nchannels:\n  hook:\n    type: http\n    url: %s\n    %s\n", tc.defaults, srv.URL, tc.channel)
			path := filepath.Join(t.TempDir(), "noty.yaml")
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			err := Run(append([]string{"-c", path, "-m", "hi"}, tc.flags...), nil, io.Discard, &stderr)
			if got := hits.Load(); got != tc.wantHits {
				t.Errorf("requests = %d, want %d", got, tc.wantHits)
			}
			if tc.wantError == "" && err != nil {
				t.Errorf("unexpected error: %v (%s)", err, stderr.String())
			}
			if tc.wantError != "" && !strings.Contains(stderr.String(), tc.wantError) {
				t.Errorf("stderr %q does not mention %q (err %v)", stderr.String(), tc.wantError, err)
			}
		})
	}
}

func TestRetryDelay(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 6: 30 * time.Second, 60: 30 * time.Second} {
		if got := retryDelay(attempt); got != want {
			t.Errorf("retryDelay(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestRunChannelSubjectWrapsBase(t *testing.T) {
	outDir := t.TempDir()
	cfg := `
defaults:
  subject: "default {{ .Channel }}"
channels:
  c:
    type: exec
    command: /bin/sh
    args: ["-c", "cat > ` + outDir + `/c.out"]
    subject: "[prod] {{ .Subject }}"
    body: "{{ .Subject }}"
  plain:
    type: exec
    command: /bin/sh
    args: ["-c", "cat > ` + outDir + `/plain.out"]
    body: "{{ .Subject }}"
`
	path := filepath.Join(t.TempDir(), "noty.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		flags      []string
		file, want string
	}{
		{[]string{"-s", "disk full", "--channel", "c"}, "c.out", "[prod] disk full"},
		{[]string{"--channel", "c"}, "c.out", "[prod] default c"},
		{[]string{"-s", "disk full", "--channel", "plain"}, "plain.out", "disk full"},
		{[]string{"--channel", "plain"}, "plain.out", "default plain"},
	}
	for _, tc := range cases {
		if err := run(append([]string{"-c", path, "-m", "x"}, tc.flags...)...); err != nil {
			t.Fatal(err)
		}
		if got := readOut(t, filepath.Join(outDir, tc.file)); got != tc.want {
			t.Errorf("%v: subject = %q, want %q", tc.flags, got, tc.want)
		}
	}
}

func TestRunRejectsNonPositiveTimeout(t *testing.T) {
	cfg := writeTestConfig(t, t.TempDir())
	if err := run("-c", cfg, "-m", "hi", "--timeout", "-1s"); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("negative --timeout should be rejected, got %v", err)
	}
	zero := filepath.Join(t.TempDir(), "noty.yaml")
	if err := os.WriteFile(zero, []byte("defaults:\n  timeout: 0s\nchannels:\n  c:\n    type: exec\n    command: \"true\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("-c", zero, "-m", "hi", "--channel", "c"); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("defaults.timeout 0s should be rejected, got %v", err)
	}
}

func TestSecretMasker(t *testing.T) {
	mask := secretMasker(map[string]string{"SHORT": "abc", "TOKEN": "s3cr3t", "LONG": "s3cr3t-and-more", "ESC": "ab+cd/ef=="})
	got := mask("abc s3cr3t s3cr3t-and-more ab%2Bcd%2Fef%3D%3D ab+cd%2Fef==")
	if want := "abc ${TOKEN} ${LONG} ${ESC} ${ESC}"; got != want {
		t.Errorf("mask = %q, want %q", got, want)
	}
	if got := secretMasker(nil)("unchanged"); got != "unchanged" {
		t.Errorf("empty masker changed input: %q", got)
	}
}

func TestRunMasksEnvSecrets(t *testing.T) {
	t.Setenv("NOTY_TEST_TOKEN", "tok-123456")
	cfg := `
channels:
  hook:
    type: http
    url: http://127.0.0.1:1/hooks/${NOTY_TEST_TOKEN}
  cmd:
    type: exec
    command: /bin/sh
    args: ["-c", "echo $0; exit 1", "${NOTY_TEST_TOKEN}"]
`
	path := filepath.Join(t.TempDir(), "noty.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"-c", path, "-m", "hi", "--channel", "hook,cmd", "--dry-run"}, nil, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	_ = Run([]string{"-c", path, "-m", "hi", "--channel", "hook,cmd"}, nil, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	if strings.Contains(out, "tok-123456") {
		t.Errorf("secret leaked:\n%s", out)
	}
	if strings.Count(out, "${NOTY_TEST_TOKEN}") < 4 {
		t.Errorf("expected masked references in dry-run and both errors:\n%s", out)
	}
}

func TestRunDryRunValidatesLikeSend(t *testing.T) {
	cases := map[string]string{
		"negative retries":  "defaults:\n  retries: -1\nchannels:\n  c:\n    type: exec\n    command: \"true\"\n",
		"invalid recipient": "channels:\n  c:\n    type: smtp\n    host: h\n    from: a@b.c\n    to: [\"not an address\"]\n",
	}
	for name, cfg := range cases {
		path := filepath.Join(t.TempDir(), "noty.yaml")
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run("-c", path, "-m", "x", "--channel", "c", "--dry-run"); err == nil {
			t.Errorf("%s: --dry-run must fail like a real send", name)
		}
	}
}
