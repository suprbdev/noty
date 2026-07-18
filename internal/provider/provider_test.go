package provider

import (
	"strings"
	"testing"

	"github.com/suprbdev/noty/internal/render"
	"gopkg.in/yaml.v3"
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
