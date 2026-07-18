package provider

import (
	"strings"
	"testing"

	"github.com/suprbdev/noty/internal/render"
)

func TestSMTPFactoryValidation(t *testing.T) {
	if _, err := New("smtp", chanNode(t, "type: smtp\nfrom: a@b.c"), &render.Renderer{}); err == nil {
		t.Error("expected error when host missing")
	}
	if _, err := New("smtp", chanNode(t, "type: smtp\nhost: mail.example.com"), &render.Renderer{}); err == nil {
		t.Error("expected error when from missing")
	}
}

func TestSMTPDefaults(t *testing.T) {
	s, err := New("smtp", chanNode(t, "type: smtp\nhost: mail.example.com\nfrom: a@b.c"), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	out := s.Describe(testMsg("body"))
	if !strings.Contains(out, "mail.example.com:587") {
		t.Errorf("default port 587 expected: %q", out)
	}
	if !strings.Contains(out, "(starttls)") {
		t.Errorf("default tls mode starttls expected: %q", out)
	}
}

func TestSMTPRecipientOverride(t *testing.T) {
	cfg := "type: smtp\nhost: h\nfrom: a@b.c\nto: [config@example.com]"
	s, err := New("smtp", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}

	// --to flag wins.
	msg := testMsg("x")
	msg.To = []string{"flag@example.com"}
	if out := s.Describe(msg); !strings.Contains(out, "flag@example.com") {
		t.Errorf("flag recipients should override config: %q", out)
	}

	// Config to used when no flag.
	msg.To = nil
	if out := s.Describe(msg); !strings.Contains(out, "config@example.com") {
		t.Errorf("config recipients expected: %q", out)
	}
}
