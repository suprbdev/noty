package provider

import (
	"strings"
	"testing"

	"github.com/suprbdev/noty/internal/render"
	"go.yaml.in/yaml/v3"
)

// chanNode parses a YAML channel definition into the node form providers
// receive from the config loader.
func chanNode(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}

func describe(t *testing.T, s Sender, msg Message) string {
	t.Helper()
	out, err := s.Describe(msg)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRegistryTypes(t *testing.T) {
	types := Types()
	for _, want := range []string{"exec", "http", "smtp"} {
		found := false
		for _, ty := range types {
			if ty == want {
				found = true
			}
		}
		if !found {
			t.Errorf("provider type %q not registered (have %v)", want, types)
		}
	}
}

func TestNewUnknownType(t *testing.T) {
	_, err := New("carrier-pigeon", chanNode(t, "type: carrier-pigeon"), &render.Renderer{})
	if err == nil {
		t.Fatal("expected error for unknown provider type")
	}
	if !strings.Contains(err.Error(), "carrier-pigeon") {
		t.Errorf("error should name the unknown type: %v", err)
	}
}

func TestDecodeRejectsUnknownKeys(t *testing.T) {
	cases := map[string]string{
		"http": "type: http\nurl: x\nheders:\n  A: b\n",
		"smtp": "type: smtp\nhost: h\nfrom: a@b.c\nusrname: u\n",
		"exec": "type: exec\ncommand: true\nargz: [x]\n",
	}
	for kind, src := range cases {
		_, err := New(kind, chanNode(t, src), &render.Renderer{})
		if err == nil || !strings.Contains(err.Error(), "unknown field") || !strings.Contains(err.Error(), "line ") {
			t.Errorf("%s: expected unknown-field error with line, got %v", kind, err)
		}
	}
}

func TestDecodeAcceptsCommonKeys(t *testing.T) {
	src := "type: exec\ncommand: true\nbody: x\nbody_template: f\nsubject: s\nsubject_template: f\nvars: {a: b}\n"
	if _, err := New("exec", chanNode(t, src), &render.Renderer{}); err != nil {
		t.Errorf("common channel keys must be accepted: %v", err)
	}
}
