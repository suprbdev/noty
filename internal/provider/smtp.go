package provider

import (
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/suprbdev/noty/internal/render"
	"gopkg.in/yaml.v3"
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
	// InsecureSkipVerify disables certificate verification. Testing only.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
}

type smtpSender struct {
	cfg smtpConfig
}

func init() {
	Register("smtp", func(node *yaml.Node, _ *render.Renderer) (Sender, error) {
		var cfg smtpConfig
		if err := node.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("smtp config: %w", err)
		}
		if cfg.Host == "" {
			return nil, fmt.Errorf("smtp: 'host' is required")
		}
		if cfg.From == "" {
			return nil, fmt.Errorf("smtp: 'from' is required")
		}
		if cfg.Port == 0 {
			cfg.Port = 587
		}
		if cfg.TLS == "" {
			cfg.TLS = "starttls"
		}
		return &smtpSender{cfg: cfg}, nil
	})
}

func (s *smtpSender) recipients(msg Message) []string {
	to := msg.To
	if len(to) == 0 {
		to = s.cfg.To
	}
	return to
}

func (s *smtpSender) Describe(msg Message) string {
	return fmt.Sprintf("smtp %s:%d (%s) from=%s to=%v subject=%q body=%d bytes",
		s.cfg.Host, s.cfg.Port, s.cfg.TLS, s.cfg.From, s.recipients(msg), msg.Subject, len(msg.Body))
}

func (s *smtpSender) Send(ctx context.Context, msg Message) error {
	to := s.recipients(msg)
	if len(to) == 0 {
		return fmt.Errorf("smtp: no recipients (set 'to' in config or pass --to)")
	}
	all := append(append(append([]string{}, to...), s.cfg.CC...), s.cfg.BCC...)

	contentType := "text/plain; charset=UTF-8"
	if s.cfg.HTML {
		contentType = "text/html; charset=UTF-8"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", s.cfg.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	if len(s.cfg.CC) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", strings.Join(s.cfg.CC, ", "))
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", msg.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n", contentType)
	b.WriteString(msg.Body)

	addr := fmt.Sprintf("%s:%d", s.cfg.Host, s.cfg.Port)
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, InsecureSkipVerify: s.cfg.InsecureSkipVerify}

	dialer := &net.Dialer{}
	var conn net.Conn
	var err error
	if s.cfg.TLS == "tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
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
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.Mail(s.cfg.From); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	for _, rcpt := range all {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp RCPT TO %s: %w", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write([]byte(b.String())); err != nil {
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close data: %w", err)
	}
	return c.Quit()
}
