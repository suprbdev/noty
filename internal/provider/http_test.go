package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	out := s.Describe(testMsg("body"))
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

func TestURLEncode(t *testing.T) {
	cases := map[string]string{
		"abc-XYZ_0.~": "abc-XYZ_0.~",
		"a b":         "a+b",
		"+1555":       "%2B1555",
		"a&b=c":       "a%26b%3Dc",
		"héllo":       "h%C3%A9llo",
	}
	for in, want := range cases {
		if got := urlEncode(in); got != want {
			t.Errorf("urlEncode(%q) = %q, want %q", in, got, want)
		}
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
