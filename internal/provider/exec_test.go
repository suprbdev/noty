package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/suprbdev/noty/internal/render"
)

func TestExecFactoryValidation(t *testing.T) {
	if _, err := New("exec", chanNode(t, "type: exec"), &render.Renderer{}); err == nil {
		t.Error("expected error when command missing")
	}
}

func TestExecSendStdinBody(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	cfg := `
type: exec
command: /bin/sh
args: ["-c", "cat > ` + out + `"]
`
	s, err := New("exec", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("the body")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "the body" {
		t.Errorf("stdin body = %q", got)
	}
}

func TestExecTemplatedArgsAndEnv(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	cfg := `
type: exec
command: /bin/sh
args: ["-c", "printf '%s|%s' \"$1\" \"$NOTY_TEST_ENV\" > ` + out + `", "--", "{{ .Subject }}"]
env:
  NOTY_TEST_ENV: "{{ .Vars.topic }}"
stdin_body: false
`
	s, err := New("exec", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("unused")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "subj|alerts" {
		t.Errorf("got %q, want %q", got, "subj|alerts")
	}
}

func TestExecFailureIncludesOutput(t *testing.T) {
	cfg := `
type: exec
command: /bin/sh
args: ["-c", "echo boom >&2; exit 3"]
`
	s, err := New("exec", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Send(context.Background(), testMsg("x"))
	if err == nil {
		t.Fatal("expected error from failing command")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Errorf("error should include command output: %v", err)
	}
}

func TestExecDescribe(t *testing.T) {
	cfg := `
type: exec
command: echo
args: ["{{ .Subject }}"]
`
	s, err := New("exec", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	out := describe(t, s, testMsg("body"))
	if !strings.Contains(out, "echo subj") {
		t.Errorf("Describe should show rendered command line: %q", out)
	}
}

func TestExecTimeoutWithLingeringChild(t *testing.T) {
	s, err := New("exec", chanNode(t, `type: exec
command: /bin/sh
args: ["-c", "sleep 10; echo done"]`), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Send(ctx, testMsg("x")); err == nil {
		t.Error("expected timeout error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Send took %v; timeout not enforced", d)
	}
}

func TestExecBackgroundChildIsSuccess(t *testing.T) {
	s, err := New("exec", chanNode(t, `type: exec
command: /bin/sh
args: ["-c", "sleep 10 & echo started"]`), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.Send(context.Background(), testMsg("x")); err != nil {
		t.Errorf("command exited 0; lingering background child must not fail the send: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Send took %v waiting on a background child", d)
	}
}
