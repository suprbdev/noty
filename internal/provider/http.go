package provider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/suprbdev/noty/internal/render"
	"go.yaml.in/yaml/v3"
)

// httpConfig is a generic HTTP sender. It covers webhooks (Slack, Discord,
// Teams), REST APIs, SMS gateways (Twilio, Vonage), push services
// (Pushover, ntfy, Gotify, FCM legacy), PagerDuty events — anything that is
// "send an HTTP request with a payload".
//
// The url, headers, and body/body_template are all templates, so recipient
// numbers, tokens-by-var, and message content can be interpolated anywhere.
type httpConfig struct {
	URL     string            `yaml:"url"`
	Method  string            `yaml:"method"`
	Headers map[string]string `yaml:"headers"`
	// Form, if set, is url-encoded as the request body (values are templates).
	// Mutually exclusive with body/body_template.
	Form      map[string]string `yaml:"form"`
	BasicAuth *struct {
		Username string `yaml:"username"`
		Password string `yaml:"password"`
	} `yaml:"basic_auth"`
	// ExpectStatus lists acceptable response codes. Default: any 2xx.
	ExpectStatus []int `yaml:"expect_status"`
	// InsecureSkipVerify disables TLS verification. Testing only.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`

	// Common fields also live in the node; body/body_template are read by
	// the core and arrive rendered in Message.Body.
}

type httpSender struct {
	cfg  httpConfig
	r    *render.Renderer
	base *http.Client
}

func init() {
	Register("http", func(node *yaml.Node, deps Deps) (Sender, error) {
		var cfg httpConfig
		if err := Decode(node, "http", &cfg); err != nil {
			return nil, err
		}
		if cfg.URL == "" {
			return nil, fmt.Errorf("http: 'url' is required")
		}
		if cfg.Method == "" {
			cfg.Method = http.MethodPost
		}
		return &httpSender{cfg: cfg, r: deps.Renderer, base: deps.HTTPClient}, nil
	})
}

// form renders the configured form fields.
func (h *httpSender) form(msg Message) (url.Values, error) {
	keys := make([]string, 0, len(h.cfg.Form))
	for k := range h.cfg.Form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	vals := url.Values{}
	for _, k := range keys {
		rv, err := h.r.RenderString("form."+k, h.cfg.Form[k], msg.Data)
		if err != nil {
			return nil, err
		}
		vals.Set(k, rv)
	}
	return vals, nil
}

func (h *httpSender) build(msg Message) (*http.Request, string, error) {
	u, err := h.r.RenderString("url", h.cfg.URL, msg.Data)
	if err != nil {
		return nil, "", err
	}

	var body string
	headers := map[string]string{}
	if len(h.cfg.Form) > 0 {
		vals, err := h.form(msg)
		if err != nil {
			return nil, "", err
		}
		body = vals.Encode()
		headers["Content-Type"] = "application/x-www-form-urlencoded"
	} else {
		body = msg.Body
	}

	req, err := http.NewRequest(strings.ToUpper(h.cfg.Method), u, strings.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for k, v := range h.cfg.Headers {
		rv, err := h.r.RenderString("header."+k, v, msg.Data)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set(k, rv)
	}
	if req.Header.Get("Content-Type") == "" && looksLikeJSON(body) {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.cfg.BasicAuth != nil {
		req.SetBasicAuth(h.cfg.BasicAuth.Username, h.cfg.BasicAuth.Password)
	}
	return req, body, nil
}

const redacted = "REDACTED"

// sensitive reports whether a header, query, or form field name looks like
// it carries a credential.
func sensitive(name string) bool {
	n := strings.ToLower(name)
	for _, s := range []string{"auth", "key", "token", "secret", "pass", "cookie", "session", "signature", "credential"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

func redactValues(vals url.Values) url.Values {
	out := url.Values{}
	for k, v := range vals {
		if sensitive(k) {
			v = []string{redacted}
		}
		out[k] = v
	}
	return out
}

func (h *httpSender) Describe(msg Message) (string, error) {
	req, body, err := h.build(msg)
	if err != nil {
		return "", fmt.Errorf("http: %w", err)
	}
	if len(h.cfg.Form) > 0 {
		vals, _ := h.form(msg)
		body = redactValues(vals).Encode()
	}
	u := *req.URL
	if u.RawQuery != "" {
		u.RawQuery = redactValues(u.Query()).Encode()
	}
	names := make([]string, 0, len(req.Header))
	for k := range req.Header {
		names = append(names, k)
	}
	sort.Strings(names)
	hdrs := make([]string, len(names))
	for i, k := range names {
		v := req.Header.Get(k)
		if sensitive(k) {
			v = redacted
		}
		hdrs[i] = k + ": " + v
	}
	return fmt.Sprintf("%s %s\n  headers: %s\n  body: %s",
		req.Method, u.Redacted(), strings.Join(hdrs, "; "), truncate(body, 500)), nil
}

// client returns the client for one request: the configured base client
// (or a default one) with the same-host redirect policy, and certificate
// verification disabled for insecure_skip_verify when its transport is an
// *http.Transport.
func (h *httpSender) client() *http.Client {
	var c http.Client
	if h.base != nil {
		c = *h.base
	}
	tr := c.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	if t, ok := tr.(*http.Transport); ok && h.cfg.InsecureSkipVerify {
		t = t.Clone()
		if t.TLSClientConfig == nil {
			t.TLSClientConfig = &tls.Config{}
		}
		t.TLSClientConfig.InsecureSkipVerify = true
		tr = t
	}
	c.Transport = tr
	c.CheckRedirect = sameHostRedirect
	return &c
}

// sameHostRedirect follows redirects only within the original host and
// never from https to http: on 307/308 Go re-sends the body and headers,
// which may carry secrets.
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("refusing redirect to another host (%s)", req.URL.Host)
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect from https to %s", req.URL.Scheme)
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

func (h *httpSender) Send(ctx context.Context, msg Message) error {
	req, _, err := h.build(msg)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	req = req.WithContext(ctx)

	resp, err := h.client().Do(req)
	if err != nil {
		err = fmt.Errorf("http request: %w", err)
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return Temporary(err)
		}
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))

	ok := false
	if len(h.cfg.ExpectStatus) == 0 {
		ok = resp.StatusCode >= 200 && resp.StatusCode < 300
	} else {
		for _, s := range h.cfg.ExpectStatus {
			if resp.StatusCode == s {
				ok = true
				break
			}
		}
	}
	if !ok {
		err := fmt.Errorf("http: unexpected status %d: %s", resp.StatusCode, truncate(string(respBody), 300))
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return Temporary(err)
		}
		return err
	}
	return nil
}

func looksLikeJSON(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
}

// truncate shortens s to at most n bytes without splitting a UTF-8 sequence.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
