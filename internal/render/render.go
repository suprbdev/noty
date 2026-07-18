// Package render handles template rendering for message bodies, subjects,
// and any provider fields that support templating (URLs, HTTP bodies, exec
// args, ...). Templates use Go text/template syntax and may live in files
// outside the binary.
package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"
)

// Data is what every template is executed against.
type Data struct {
	// Message is the raw message text (from --message, stdin, or empty).
	Message string
	// Subject is the resolved subject line (may itself have been templated).
	Subject string
	// To is the resolved recipient list.
	To []string
	// Channel is the channel name being sent through.
	Channel string
	// Vars merges global vars, channel vars, and --var flags (later wins).
	Vars map[string]string
	// Now is the send timestamp.
	Now time.Time
	// Hostname of the machine sending the notification.
	Hostname string
}

// Funcs returns the function map available inside templates.
func Funcs() template.FuncMap {
	return template.FuncMap{
		// json encodes any value as a JSON string, including the quotes.
		// Essential for building JSON payloads safely: {"text": {{ json .Message }}}
		"json": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
		"upper":    strings.ToUpper,
		"lower":    strings.ToLower,
		"title":    strings.Title, //nolint:staticcheck // fine for notifications
		"trim":     strings.TrimSpace,
		"replace":  strings.ReplaceAll,
		"join":     strings.Join,
		"split":    strings.Split,
		"contains": strings.Contains,
		"urlquery": url.QueryEscape,
		"default": func(def, val string) string {
			if val == "" {
				return def
			}
			return val
		},
		"env":     os.Getenv,
		"timefmt": func(layout string, t time.Time) string { return t.Format(layout) },
		"truncate": func(n int, s string) string {
			// Rune-safe: never cut a multi-byte character in half.
			r := []rune(s)
			if len(r) <= n {
				return s
			}
			return string(r[:n])
		},
	}
}

// Renderer resolves and renders templates.
type Renderer struct {
	// TemplateDir is prepended to relative template file paths.
	TemplateDir string
}

// RenderString renders an inline template string.
func (r *Renderer) RenderString(name, tmpl string, data Data) (string, error) {
	t, err := template.New(name).Funcs(Funcs()).Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", fmt.Errorf("parse template %q: %w", name, err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render template %q: %w", name, err)
	}
	return buf.String(), nil
}

// RenderFile renders a template loaded from a file. Relative paths are
// resolved against TemplateDir.
func (r *Renderer) RenderFile(path string, data Data) (string, error) {
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(r.TemplateDir, full)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("read template: %w", err)
	}
	return r.RenderString(filepath.Base(full), string(raw), data)
}

// Resolve renders from a file path if filePath is set, otherwise from the
// inline template, otherwise returns fallback verbatim.
func (r *Renderer) Resolve(filePath, inline, fallback string, data Data) (string, error) {
	switch {
	case filePath != "":
		return r.RenderFile(filePath, data)
	case inline != "":
		return r.RenderString("inline", inline, data)
	default:
		return fallback, nil
	}
}
