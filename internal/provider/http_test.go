package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suprbdev/noty/internal/render"
)

func testMsg(body string) Message {
	return Message{
		Subject: "subj",
		Body:    body,
		To:      []string{"+15550000000"},
		Data: render.Data{
			Message: "hello",
			Subject: "subj",
			To:      []string{"+15550000000"},
			Vars:    map[string]string{"topic": "alerts", "token": "s3cret"},
		},
	}
}

type capture struct {
	method, path, body string
	header             http.Header
	user, pass         string
	hasAuth            bool
}

func serve(t *testing.T, status int, cap *capture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.method, cap.path, cap.body, cap.header = r.Method, r.URL.Path, string(b), r.Header.Clone()
		cap.user, cap.pass, cap.hasAuth = r.BasicAuth()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPFactoryValidation(t *testing.T) {
	if _, err := New("http", chanNode(t, "type: http"), &render.Renderer{}); err == nil {
		t.Error("expected error when url missing")
	}
}

func TestHTTPSendJSON(t *testing.T) {
	var cap capture
	srv := serve(t, 200, &cap)
	s, err := New("http", chanNode(t, "type: http\nurl: "+srv.URL+"/hook\n"), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg(`{"text": "hello"}`)); err != nil {
		t.Fatal(err)
	}
	if cap.method != "POST" {
		t.Errorf("method = %q, want POST (default)", cap.method)
	}
	if cap.body != `{"text": "hello"}` {
		t.Errorf("body = %q", cap.body)
	}
	if ct := cap.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("JSON body should auto-set Content-Type, got %q", ct)
	}
}

func TestHTTPSendPlainBodyNoJSONHeader(t *testing.T) {
	var cap capture
	srv := serve(t, 200, &cap)
	s, err := New("http", chanNode(t, "type: http\nurl: "+srv.URL), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("plain text")); err != nil {
		t.Fatal(err)
	}
	if ct := cap.header.Get("Content-Type"); strings.Contains(ct, "json") {
		t.Errorf("plain body must not get JSON Content-Type, got %q", ct)
	}
}

func TestHTTPTemplatedURLAndHeaders(t *testing.T) {
	var cap capture
	srv := serve(t, 200, &cap)
	cfg := `
type: http
url: ` + srv.URL + `/{{ .Vars.topic }}
method: put
headers:
  X-Title: "{{ .Subject }}"
  Authorization: "Bearer {{ .Vars.token }}"
`
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("body")); err != nil {
		t.Fatal(err)
	}
	if cap.path != "/alerts" {
		t.Errorf("templated URL path = %q, want /alerts", cap.path)
	}
	if cap.method != "PUT" {
		t.Errorf("method = %q, want PUT (upcased)", cap.method)
	}
	if got := cap.header.Get("X-Title"); got != "subj" {
		t.Errorf("templated header = %q", got)
	}
	if got := cap.header.Get("Authorization"); got != "Bearer s3cret" {
		t.Errorf("auth header = %q", got)
	}
}

func TestHTTPFormEncoding(t *testing.T) {
	var cap capture
	srv := serve(t, 200, &cap)
	cfg := `
type: http
url: ` + srv.URL + `
form:
  To: "{{ index .To 0 }}"
  Body: "{{ .Message }} & more"
`
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("ignored")); err != nil {
		t.Fatal(err)
	}
	// Keys are sorted, values rendered and url-encoded.
	want := "Body=hello+%26+more&To=%2B15550000000"
	if cap.body != want {
		t.Errorf("form body = %q, want %q", cap.body, want)
	}
	if ct := cap.header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestHTTPBasicAuth(t *testing.T) {
	var cap capture
	srv := serve(t, 200, &cap)
	cfg := `
type: http
url: ` + srv.URL + `
basic_auth:
  username: sid
  password: tok
`
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), testMsg("x")); err != nil {
		t.Fatal(err)
	}
	if !cap.hasAuth || cap.user != "sid" || cap.pass != "tok" {
		t.Errorf("basic auth = %q/%q (present=%v)", cap.user, cap.pass, cap.hasAuth)
	}
}

func TestHTTPStatusHandling(t *testing.T) {
	t.Run("non-2xx fails by default", func(t *testing.T) {
		var cap capture
		srv := serve(t, 404, &cap)
		s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL), &render.Renderer{})
		if err := s.Send(context.Background(), testMsg("x")); err == nil {
			t.Error("expected error on 404")
		} else if !strings.Contains(err.Error(), "404") {
			t.Errorf("error should mention status: %v", err)
		}
	})
	t.Run("expect_status accepts listed code", func(t *testing.T) {
		var cap capture
		srv := serve(t, 204, &cap)
		s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL+"\nexpect_status: [200, 204]"), &render.Renderer{})
		if err := s.Send(context.Background(), testMsg("x")); err != nil {
			t.Errorf("204 should be accepted: %v", err)
		}
	})
	t.Run("expect_status rejects unlisted 2xx", func(t *testing.T) {
		var cap capture
		srv := serve(t, 202, &cap)
		s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL+"\nexpect_status: [200]"), &render.Renderer{})
		if err := s.Send(context.Background(), testMsg("x")); err == nil {
			t.Error("202 should be rejected when expect_status is [200]")
		}
	})
}

func TestHTTPDescribeRedactsSecrets(t *testing.T) {
	cfg := `
type: http
url: https://example.com/hook
headers:
  Authorization: "Bearer supersecret"
  X-Api-Key: "alsosecret"
  X-Plain: "visible"
`
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	out := describe(t, s, testMsg("body"))
	if strings.Contains(out, "supersecret") || strings.Contains(out, "alsosecret") {
		t.Errorf("secrets leaked in dry-run output:\n%s", out)
	}
	if !strings.Contains(out, "visible") {
		t.Errorf("non-secret header missing from output:\n%s", out)
	}
	if !strings.Contains(out, "POST https://example.com/hook") {
		t.Errorf("method/url missing:\n%s", out)
	}
}

func TestHTTPDescribeRedactsFormAndQuery(t *testing.T) {
	cfg := `
type: http
url: https://example.com/hook?api_key=qsecret&channel=ops
form:
  token: formsecret
  message: "{{ .Message }}"
`
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	out := describe(t, s, testMsg("body"))
	if strings.Contains(out, "qsecret") || strings.Contains(out, "formsecret") {
		t.Errorf("secrets leaked in dry-run output:\n%s", out)
	}
	for _, want := range []string{"channel=ops", "message=hello", "token=REDACTED"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}
}

func TestHTTPDescribeHeaderOrder(t *testing.T) {
	cfg := "type: http\nurl: https://example.com\nheaders:\n  X-C: c\n  X-A: a\n  X-B: b\n"
	s, err := New("http", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if out := describe(t, s, testMsg("plain")); !strings.Contains(out, "headers: X-A: a; X-B: b; X-C: c") {
		t.Errorf("headers not sorted:\n%s", out)
	}
}

func TestHTTPInsecureKeepsProxy(t *testing.T) {
	s, err := New("http", chanNode(t, "type: http\nurl: https://example.com\ninsecure_skip_verify: true"), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := s.(*httpSender).client().Transport.(*http.Transport)
	if !ok || tr.Proxy == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("insecure transport must keep proxy support and skip verification: %+v", tr)
	}
}

func TestTruncateRuneSafe(t *testing.T) {
	if got := truncate("héllo", 2); got != "h…" {
		t.Errorf("truncate split a rune: %q", got)
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate changed a short string: %q", got)
	}
}

func TestLooksLikeJSON(t *testing.T) {
	for s, want := range map[string]bool{
		`{"a":1}`: true,
		"  [1,2]": true,
		"plain":   false,
		"":        false,
		"<html>":  false,
	} {
		if got := looksLikeJSON(s); got != want {
			t.Errorf("looksLikeJSON(%q) = %v", s, got)
		}
	}
}

func TestHTTPTemporaryErrors(t *testing.T) {
	for status, want := range map[int]bool{429: true, 502: true, 503: true, 504: true, 500: false, 404: false, 400: false} {
		var cap capture
		srv := serve(t, status, &cap)
		s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL), &render.Renderer{})
		if got := IsTemporary(s.Send(context.Background(), testMsg("x"))); got != want {
			t.Errorf("status %d: IsTemporary = %v, want %v", status, got, want)
		}
	}
	var cap capture
	srv := serve(t, 200, &cap)
	srv.Close()
	s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL), &render.Renderer{})
	if err := s.Send(context.Background(), testMsg("x")); !IsTemporary(err) {
		t.Errorf("connection failure should be temporary: %v", err)
	}
}

func TestHTTPTimeoutIsNotTemporary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	s, _ := New("http", chanNode(t, "type: http\nurl: "+srv.URL), &render.Renderer{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := s.Send(ctx, testMsg("x"))
	if err == nil || IsTemporary(err) {
		t.Errorf("a timeout after the request was sent must not be retried (may duplicate): %v", err)
	}
}

func TestHTTPRedirects(t *testing.T) {
	var other capture
	otherSrv := serve(t, 200, &other)
	var hops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, otherSrv.URL+"/stolen", http.StatusTemporaryRedirect)
		case "/move":
			http.Redirect(w, r, "/here", http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(200)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := "type: http\nurl: %s\nheaders:\n  X-Api-Key: secret\n"
	s, _ := New("http", chanNode(t, fmt.Sprintf(cfg, srv.URL+"/away")), &render.Renderer{})
	err := s.Send(context.Background(), testMsg("x"))
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Errorf("cross-host redirect should be refused, got %v", err)
	}
	if other.method != "" {
		t.Errorf("redirect target received the request (X-Api-Key=%q)", other.header.Get("X-Api-Key"))
	}

	hops.Store(0)
	s, _ = New("http", chanNode(t, fmt.Sprintf(cfg, srv.URL+"/move")), &render.Renderer{})
	if err := s.Send(context.Background(), testMsg("x")); err != nil || hops.Load() != 2 {
		t.Errorf("same-host redirect should be followed: err=%v hops=%d", err, hops.Load())
	}
}

func TestSameHostRedirectRefusesDowngrade(t *testing.T) {
	via := []*http.Request{httptest.NewRequest("POST", "https://h.example/a", nil)}
	if err := sameHostRedirect(httptest.NewRequest("POST", "http://h.example/b", nil), via); err == nil {
		t.Error("https to http redirect must be refused")
	}
	if err := sameHostRedirect(httptest.NewRequest("POST", "https://h.example/b", nil), via); err != nil {
		t.Errorf("same-host https redirect should be followed: %v", err)
	}
	via = []*http.Request{httptest.NewRequest("POST", "http://h.example/a", nil)}
	if err := sameHostRedirect(httptest.NewRequest("POST", "https://h.example/b", nil), via); err != nil {
		t.Errorf("http to https upgrade should be followed: %v", err)
	}
}

func TestSensitiveNames(t *testing.T) {
	for _, name := range []string{"Authorization", "X-Api-Key", "token", "client_secret", "passwd", "Cookie", "session_id", "X-Signature", "credentials"} {
		if !sensitive(name) {
			t.Errorf("%q should be treated as sensitive", name)
		}
	}
	for _, name := range []string{"Content-Type", "message", "title", "To"} {
		if sensitive(name) {
			t.Errorf("%q should not be treated as sensitive", name)
		}
	}
}
