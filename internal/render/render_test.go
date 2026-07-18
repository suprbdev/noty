package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testData() Data {
	return Data{
		Message:  "disk 92% full",
		Subject:  "alert",
		To:       []string{"+15551234567", "b@example.com"},
		Channel:  "slack",
		Vars:     map[string]string{"environment": "prod", "empty": ""},
		Now:      time.Date(2026, 7, 18, 10, 30, 0, 0, time.UTC),
		Hostname: "web-1",
	}
}

func TestRenderString(t *testing.T) {
	r := &Renderer{}
	cases := []struct {
		name, tmpl, want string
	}{
		{"message", "{{ .Message }}", "disk 92% full"},
		{"json escapes", `{{ json .Message }}`, `"disk 92% full"`},
		{"json quotes inner", `{{ json "say \"hi\"" }}`, `"say \"hi\""`},
		{"vars", "{{ .Vars.environment }}", "prod"},
		{"index to", "{{ index .To 0 }}", "+15551234567"},
		{"upper", "{{ upper .Channel }}", "SLACK"},
		{"lower", `{{ lower "ABC" }}`, "abc"},
		{"trim", `{{ trim "  x  " }}`, "x"},
		{"replace", `{{ replace .Subject "a" "o" }}`, "olert"},
		{"join", `{{ join .To "," }}`, "+15551234567,b@example.com"},
		{"default used", `{{ .Vars.empty | default "fallback" }}`, "fallback"},
		{"default skipped", `{{ .Vars.environment | default "fallback" }}`, "prod"},
		{"urlquery", `{{ urlquery "a b&c" }}`, "a+b%26c"},
		{"truncate short", `{{ truncate 100 .Message }}`, "disk 92% full"},
		{"truncate long", `{{ truncate 4 .Message }}`, "disk"},
		{"truncate multibyte", `{{ truncate 2 "héllo" }}`, "hé"},
		{"timefmt", `{{ timefmt "2006-01-02 15:04" .Now }}`, "2026-07-18 10:30"},
		{"hostname", "{{ .Hostname }}", "web-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.RenderString(tc.name, tc.tmpl, testData())
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderStringErrors(t *testing.T) {
	r := &Renderer{}
	if _, err := r.RenderString("bad", "{{ .Message", testData()); err == nil {
		t.Error("expected parse error for unclosed action")
	}
	if _, err := r.RenderString("missing", "{{ .Vars.nope }}", testData()); err == nil {
		t.Error("expected error for missing map key (missingkey=error)")
	}
}

func TestRenderFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "body.tmpl"), []byte("host={{ .Hostname }}"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Renderer{TemplateDir: dir}

	got, err := r.RenderFile("body.tmpl", testData())
	if err != nil {
		t.Fatal(err)
	}
	if got != "host=web-1" {
		t.Errorf("got %q", got)
	}

	// Absolute path bypasses TemplateDir.
	abs := filepath.Join(dir, "body.tmpl")
	if got, err = (&Renderer{TemplateDir: "/nonexistent"}).RenderFile(abs, testData()); err != nil || got != "host=web-1" {
		t.Errorf("absolute path: got %q, err %v", got, err)
	}

	if _, err := r.RenderFile("missing.tmpl", testData()); err == nil {
		t.Error("expected error for missing template file")
	}
}

func TestResolvePriority(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.tmpl"), []byte("from-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Renderer{TemplateDir: dir}
	d := testData()

	if got, _ := r.Resolve("f.tmpl", "from-inline", "fallback", d); got != "from-file" {
		t.Errorf("file should win, got %q", got)
	}
	if got, _ := r.Resolve("", "from-inline", "fallback", d); got != "from-inline" {
		t.Errorf("inline should win over fallback, got %q", got)
	}
	if got, _ := r.Resolve("", "", "fallback", d); got != "fallback" {
		t.Errorf("fallback expected, got %q", got)
	}
	// Fallback is verbatim, not a template.
	if got, _ := r.Resolve("", "", "{{ .Message }}", d); got != "{{ .Message }}" {
		t.Errorf("fallback must not be rendered, got %q", got)
	}
}

func TestJSONInPayload(t *testing.T) {
	r := &Renderer{}
	d := testData()
	d.Message = "line1\nline2 \"quoted\""
	got, err := r.RenderString("payload", `{"text": {{ json .Message }}}`, d)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"text": "line1\nline2 \"quoted\""}`
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if strings.Contains(got, "\n") {
		t.Error("newline not escaped in JSON payload")
	}
}
