package provider

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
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
	out := describe(t, s, mailMsg())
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
	if out := describe(t, s, msg); !strings.Contains(out, "flag@example.com") {
		t.Errorf("flag recipients should override config: %q", out)
	}

	// Config to used when no flag.
	msg.To = nil
	if out := describe(t, s, msg); !strings.Contains(out, "config@example.com") {
		t.Errorf("config recipients expected: %q", out)
	}
}

func TestSMTPTLSValidation(t *testing.T) {
	for _, mode := range []string{"ssl", "true", "starttls-please"} {
		if _, err := New("smtp", chanNode(t, "type: smtp\nhost: h\nfrom: a@b.c\ntls: "+mode), &render.Renderer{}); err == nil {
			t.Errorf("tls %q: expected error", mode)
		}
	}
	s, err := New("smtp", chanNode(t, "type: smtp\nhost: h\nfrom: a@b.c\ntls: TLS"), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	if out := describe(t, s, mailMsg()); !strings.Contains(out, "h:465 (tls)") {
		t.Errorf("implicit TLS should default to port 465: %q", out)
	}
}

func TestSMTPAddressValidation(t *testing.T) {
	for _, cfg := range []string{
		"type: smtp\nhost: h\nfrom: not-an-address",
		"type: smtp\nhost: h\nfrom: a@b.c\ncc: [nope]",
	} {
		if _, err := New("smtp", chanNode(t, cfg), &render.Renderer{}); err == nil {
			t.Errorf("expected error for %q", cfg)
		}
	}
}

type smtpSession struct {
	cmds []string
	data string
	auth []string
}

// fakeSMTP accepts one plaintext SMTP session on a loopback port and reports
// the commands and DATA payload it received.
func fakeSMTP(t *testing.T, dropAfterData bool) (int, <-chan smtpSession) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	done := make(chan smtpSession, 1)
	go func() {
		var sess smtpSession
		defer func() { done <- sess }()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tp := textproto.NewConn(conn)
		_ = tp.PrintfLine("220 fake ESMTP")
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			sess.cmds = append(sess.cmds, line)
			verb, _, _ := strings.Cut(line, " ")
			switch strings.ToUpper(verb) {
			case "EHLO", "HELO":
				_ = tp.PrintfLine("250 fake")
			case "DATA":
				_ = tp.PrintfLine("354 go ahead")
				b, _ := tp.ReadDotBytes()
				sess.data = string(b)
				_ = tp.PrintfLine("250 queued")
				if dropAfterData {
					return
				}
			case "AUTH":
				for _, prompt := range []string{"VXNlcm5hbWU6", "UGFzc3dvcmQ6"} {
					_ = tp.PrintfLine("334 %s", prompt)
					resp, err := tp.ReadLine()
					if err != nil {
						return
					}
					dec, _ := base64.StdEncoding.DecodeString(resp)
					sess.auth = append(sess.auth, string(dec))
				}
				_ = tp.PrintfLine("235 authenticated")
			case "QUIT":
				_ = tp.PrintfLine("221 bye")
				return
			default:
				_ = tp.PrintfLine("250 ok")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, done
}

func TestSMTPSend(t *testing.T) {
	port, done := fakeSMTP(t, false)
	cfg := fmt.Sprintf(`type: smtp
host: 127.0.0.1
port: %d
tls: none
from: "Alerts Bot <alerts@example.com>"
to: ["Ops <ops@example.com>"]
bcc: [audit@example.com]
`, port)
	s, err := New("smtp", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", 120) + "\nnaïve café"
	msg := testMsg(body)
	msg.To = nil
	msg.Subject = "Ünïcode subject"
	if err := s.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	sess := <-done

	for _, want := range []string{"MAIL FROM:<alerts@example.com>", "RCPT TO:<ops@example.com>", "RCPT TO:<audit@example.com>"} {
		found := false
		for _, c := range sess.cmds {
			found = found || strings.HasPrefix(c, want)
		}
		if !found {
			t.Errorf("missing envelope command %q in %q", want, sess.cmds)
		}
	}

	head, encoded, ok := strings.Cut(strings.TrimSuffix(sess.data, "\n"), "\n\n")
	if !ok {
		t.Fatalf("no header/body separator in %q", sess.data)
	}
	for _, want := range []string{
		"From: \"Alerts Bot\" <alerts@example.com>",
		"To: \"Ops\" <ops@example.com>",
		"Subject: =?utf-8?q?",
		"Content-Transfer-Encoding: quoted-printable",
		"Message-ID: <",
	} {
		if !strings.Contains(head, want) {
			t.Errorf("headers missing %q:\n%s", want, head)
		}
	}
	if strings.Contains(head, "audit@example.com") {
		t.Error("bcc recipient leaked into headers")
	}
	for _, line := range strings.Split(encoded, "\n") {
		if len(line) > 76 {
			t.Errorf("encoded line exceeds 76 chars: %q", line)
		}
	}
	decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(decoded), "\r\n", "\n") != body {
		t.Errorf("decoded body = %q, want %q", decoded, body)
	}
}

func TestSMTPAuthLogin(t *testing.T) {
	port, done := fakeSMTP(t, false)
	cfg := fmt.Sprintf("type: smtp\nhost: 127.0.0.1\nport: %d\ntls: none\nauth: LOGIN\nusername: user@example.com\npassword: hunter2\nfrom: a@example.com\nto: [b@example.com]\n", port)
	s, err := New("smtp", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	msg := testMsg("x")
	msg.To = nil
	if err := s.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	sess := <-done
	if len(sess.cmds) < 2 || sess.cmds[1] != "AUTH LOGIN" {
		t.Errorf("expected AUTH LOGIN after EHLO, got %q", sess.cmds)
	}
	if want := []string{"user@example.com", "hunter2"}; fmt.Sprint(sess.auth) != fmt.Sprint(want) {
		t.Errorf("credentials = %q, want %q", sess.auth, want)
	}
}

func TestSMTPAuthValidation(t *testing.T) {
	if _, err := New("smtp", chanNode(t, "type: smtp\nhost: h\nfrom: a@b.c\nauth: cram-md5"), &render.Renderer{}); err == nil {
		t.Error("expected error for unsupported auth mechanism")
	}
}

func TestLoginAuthRefusesPlaintext(t *testing.T) {
	a := &loginAuth{username: "u", password: "p", host: "mail.example.com"}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "mail.example.com"}); err == nil {
		t.Error("LOGIN must not send credentials over plaintext to a remote host")
	}
	if _, _, err := a.Start(&smtp.ServerInfo{Name: "mail.example.com", TLS: true}); err != nil {
		t.Errorf("LOGIN over TLS should start: %v", err)
	}
}

func TestSMTPTemporary(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		if !IsTemporary(smtpTemporary(fmt.Errorf("rcpt: %w", &textproto.Error{Code: 451, Msg: "try later"}), ambiguous)) {
			t.Error("4xx reply should be temporary")
		}
	}
	if IsTemporary(smtpTemporary(&textproto.Error{Code: 550, Msg: "no such user"}, false)) {
		t.Error("5xx reply should be permanent")
	}
	if IsTemporary(smtpTemporary(errors.New("smtp: no recipients"), false)) {
		t.Error("config errors should be permanent")
	}
	if smtpTemporary(nil, false) != nil {
		t.Error("nil must stay nil")
	}
	_, err := net.Dial("tcp", "127.0.0.1:1")
	if err != nil && !IsTemporary(smtpTemporary(err, false)) {
		t.Errorf("network error should be temporary: %v", err)
	}
	if err != nil && IsTemporary(smtpTemporary(err, true)) {
		t.Errorf("network error while DATA is acknowledged must not be retried: %v", err)
	}
}

func TestSMTPQuitErrorAfterAcceptedData(t *testing.T) {
	port, done := fakeSMTP(t, true)
	cfg := fmt.Sprintf("type: smtp\nhost: 127.0.0.1\nport: %d\ntls: none\nfrom: a@example.com\nto: [b@example.com]\n", port)
	s, err := New("smtp", chanNode(t, cfg), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	msg := testMsg("x")
	msg.To = nil
	if err := s.Send(context.Background(), msg); err != nil {
		t.Errorf("message was accepted; a failed QUIT must not fail (and retry) the send: %v", err)
	}
	<-done
}

func mailMsg() Message {
	msg := testMsg("body")
	msg.To = []string{"rcpt@example.com"}
	return msg
}

func TestSMTPDescribeValidatesRecipients(t *testing.T) {
	s, err := New("smtp", chanNode(t, "type: smtp\nhost: h\nfrom: a@b.c"), &render.Renderer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range [][]string{nil, {"not an address"}} {
		msg := testMsg("x")
		msg.To = to
		if _, err := s.Describe(msg); err == nil {
			t.Errorf("to=%q: dry-run must report what Send would reject", to)
		}
	}
}
