package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	out := s.Describe(testMsg("body"))
	if !strings.Contains(out, "echo subj") {
		t.Errorf("Describe should show rendered command line: %q", out)
	}
}
