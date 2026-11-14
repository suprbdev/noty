package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/suprbdev/noty/internal/render"
	"go.yaml.in/yaml/v3"
)

// smtpConfig covers plain SMTP servers and every email provider that exposes
// an SMTP endpoint (SES, SendGrid, Mailgun, Postmark, ...).
type smtpConfig struct {
	Host     string   `yaml:"host"`
	Port     int      `yaml:"port"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
	From     string   `yaml:"from"`
	To       []string `yaml:"to"`
	CC       []string `yaml:"cc"`
	BCC      []string `yaml:"bcc"`
	// TLS mode: "starttls" (default), "tls" (implicit TLS, e.g. port 465),
	// or "none" (plaintext, local relays only).
	TLS  string `yaml:"tls"`
	HTML bool   `yaml:"html"`
	// Auth mechanism used when username is set: "plain" (default) or
	// "login" (for servers such as Office 365 that don't offer PLAIN).
	Auth string `yaml:"auth"`
	// InsecureSkipVerify disables certificate verification. Testing only.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
}

type smtpSender struct {
	cfg     smtpConfig
	from    *mail.Address
	cc, bcc []*mail.Address
}

func init() {
	Register("smtp", func(node *yaml.Node, _ *render.Renderer) (Sender, error) {
		var cfg smtpConfig
		if err := Decode(node, "smtp", &cfg); err != nil {
			return nil, err
		}
		if cfg.Host == "" {
			return nil, fmt.Errorf("smtp: 'host' is required")
		}
		if cfg.From == "" {
			return nil, fmt.Errorf("smtp: 'from' is required")
		}
		cfg.TLS = strings.ToLower(cfg.TLS)
		switch cfg.TLS {
		case "":
			cfg.TLS = "starttls"
		case "starttls", "tls", "none":
		default:
			return nil, fmt.Errorf("smtp: invalid tls %q (want starttls, tls, or none)", cfg.TLS)
		}
		cfg.Auth = strings.ToLower(cfg.Auth)
		switch cfg.Auth {
		case "":
			cfg.Auth = "plain"
		case "plain", "login":
		default:
			return nil, fmt.Errorf("smtp: invalid auth %q (want plain or login)", cfg.Auth)
		}
		if cfg.Port == 0 {
			cfg.Port = 587
			if cfg.TLS == "tls" {
				cfg.Port = 465
			}
		}
		from, err := mail.ParseAddress(cfg.From)
		if err != nil {
			return nil, fmt.Errorf("smtp: invalid from %q: %w", cfg.From, err)
		}
		cc, err := parseAddrs(cfg.CC)
		if err != nil {
			return nil, fmt.Errorf("smtp: cc: %w", err)
		}
		bcc, err := parseAddrs(cfg.BCC)
		if err != nil {
			return nil, fmt.Errorf("smtp: bcc: %w", err)
		}
		return &smtpSender{cfg: cfg, from: from, cc: cc, bcc: bcc}, nil
	})
}

// parseAddrs parses RFC 5322 addresses; each entry may itself be a
// comma-separated list.
func parseAddrs(list []string) ([]*mail.Address, error) {
	var out []*mail.Address
	for _, s := range list {
		addrs, err := mail.ParseAddressList(s)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", s, err)
		}
		out = append(out, addrs...)
	}
	return out, nil
}

func joinAddrs(addrs []*mail.Address) string {
	parts := make([]string, len(addrs))
	for i, a := range addrs {
		parts[i] = a.String()
	}
	return strings.Join(parts, ", ")
}

// recipients returns the parsed --to addresses, else the configured ones.
func (s *smtpSender) recipients(msg Message) ([]*mail.Address, error) {
	list := msg.To
	if len(list) == 0 {
		list = s.cfg.To
	}
	to, err := parseAddrs(list)
	if err != nil {
		return nil, fmt.Errorf("smtp: to: %w", err)
	}
	if len(to) == 0 {
		return nil, fmt.Errorf("smtp: no recipients (set 'to' in config or pass --to)")
	}
	return to, nil
}

func (s *smtpSender) Describe(msg Message) (string, error) {
	to, err := s.recipients(msg)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("smtp %s (%s) from=%s to=%s subject=%q body=%d bytes",
		net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port)), s.cfg.TLS, s.from, joinAddrs(to), msg.Subject, len(msg.Body)), nil
}

// message renders the RFC 5322 message: headers plus a quoted-printable body,
// which keeps lines within SMTP limits and makes 8-bit content 7-bit safe.
func (s *smtpSender) message(msg Message, to []*mail.Address) []byte {
	contentType := "text/plain; charset=UTF-8"
	if s.cfg.HTML {
		contentType = "text/html; charset=UTF-8"
	}
	date := msg.Data.Now
	if date.IsZero() {
		date = time.Now()
	}
	domain := s.from.Address[strings.LastIndex(s.from.Address, "@")+1:]

	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", s.from)
	fmt.Fprintf(&b, "To: %s\r\n", joinAddrs(to))
	if len(s.cc) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", joinAddrs(s.cc))
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", msg.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", date.Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", randomID(), domain)
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\nContent-Type: %s\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", contentType)
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(msg.Body))
	_ = qp.Close()
	return b.Bytes()
}

func randomID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// smtpTemporary marks transient (4xx) SMTP replies as retryable, and network
// errors too unless they happened while the end of DATA was being
// acknowledged, when the server may already have accepted the message.
func smtpTemporary(err error, ambiguous bool) error {
	var te *textproto.Error
	var ne net.Error
	if errors.As(err, &te) && te.Code >= 400 && te.Code < 500 || !ambiguous && errors.As(err, &ne) {
		return Temporary(err)
	}
	return err
}

func (s *smtpSender) Send(ctx context.Context, msg Message) (err error) {
	ambiguous := false
	defer func() { err = smtpTemporary(err, ambiguous) }()
	to, err := s.recipients(msg)
	if err != nil {
		return err
	}
	all := append(append(append([]*mail.Address{}, to...), s.cc...), s.bcc...)

	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, InsecureSkipVerify: s.cfg.InsecureSkipVerify}

	var conn net.Conn
	if s.cfg.TLS == "tls" {
		conn, err = (&tls.Dialer{Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	// Honor context cancellation via connection deadline.
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp handshake: %w", err)
	}
	defer c.Close()

	if s.cfg.TLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("smtp: server does not support STARTTLS (set tls: none only for trusted local relays)")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("smtp starttls: %w", err)
		}
	}
	if s.cfg.Username != "" {
		auth := smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)
		if s.cfg.Auth == "login" {
			auth = &loginAuth{username: s.cfg.Username, password: s.cfg.Password, host: s.cfg.Host}
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.Mail(s.from.Address); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	for _, rcpt := range all {
		if err := c.Rcpt(rcpt.Address); err != nil {
			return fmt.Errorf("smtp RCPT TO %s: %w", rcpt.Address, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(s.message(msg, to)); err != nil {
		return fmt.Errorf("smtp write: %w", err)
	}
	ambiguous = true
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close data: %w", err)
	}
	_ = c.Quit()
	return nil
}

// loginAuth implements the SMTP LOGIN mechanism. Like smtp.PlainAuth it
// refuses to send credentials over an unencrypted connection unless the
// server is localhost.
type loginAuth struct {
	username, password, host string
	step                     int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	local := server.Name == "localhost" || server.Name == "127.0.0.1" || server.Name == "::1"
	if !server.TLS && !local {
		return "", nil, errors.New("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	a.step = 0
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch a.step {
	case 1:
		return []byte(a.username), nil
	case 2:
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected LOGIN challenge")
}
