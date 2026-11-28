// Package notify sends notifications in-process using a noty
// configuration, with the same config format, templates, fan-out, retries,
// and secret masking as the noty CLI.
//
// Load or parse a config, build a [Client], and call [Client.Send]:
//
//	cfg, err := notify.Load("/etc/myapp/noty.yaml")
//	if err != nil {
//		return err
//	}
//	client, err := notify.New(cfg)
//	if err != nil {
//		return err
//	}
//	res, err := client.Send(ctx, notify.Message{
//		Channels: []string{"slack", "email"},
//		Text:     "deploy finished",
//		Vars:     map[string]string{"environment": "prod"},
//	})
//
// Channels are sent concurrently and a failure on one does not stop the
// others. Send returns a [*SendError] when any channel fails, and the
// [Result] reports each channel's outcome in request order.
//
// See the noty README for the configuration reference.
package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/suprbdev/noty/internal/config"
	"github.com/suprbdev/noty/internal/provider"
	"github.com/suprbdev/noty/internal/render"
)

// DefaultTimeout is the per-attempt send timeout used when neither
// [WithTimeout] nor defaults.timeout sets one.
const DefaultTimeout = 30 * time.Second

// DefaultBackoff is the default delay before retry number attempt
// (1-based): 1s, 2s, 4s, ... capped at 30s.
func DefaultBackoff(attempt int) time.Duration {
	return min(time.Second<<min(attempt-1, 5), 30*time.Second)
}

// Client sends messages through the channels of a [Config]. It is safe for
// concurrent use.
type Client struct {
	cfg      *config.Config
	renderer *render.Renderer
	deps     provider.Deps
	timeout  time.Duration
	retries  *int
	backoff  func(attempt int) time.Duration
	now      func() time.Time
	hostname string
	mask     func(string) string
}

// Option customizes a [Client].
type Option func(*options)

type options struct {
	httpClient *http.Client
	runner     ExecRunner
	timeout    time.Duration
	retries    *int
	backoff    func(int) time.Duration
	now        func() time.Time
}

// WithHTTPClient makes http channels send requests with c's transport,
// cookie jar, and timeout. Redirects always follow noty's policy, which
// refuses redirects to another host or from https to http. A channel's
// insecure_skip_verify takes effect only when c's transport is an
// [*http.Transport] (or nil).
func WithHTTPClient(c *http.Client) Option {
	return func(o *options) { o.httpClient = c }
}

// ExecCommand is a command an exec channel asks to run.
type ExecCommand struct {
	// Path is the configured command name or path.
	Path string
	// Args are the rendered arguments, not including the command itself.
	Args []string
	// Env is the full environment, as KEY=value: the process environment
	// plus the channel's rendered env entries.
	Env []string
	// Stdin is the rendered body, or nil when the channel sets
	// stdin_body: false.
	Stdin io.Reader
}

// ExecRunner runs cmd and returns its combined stdout and stderr. It should
// stop the command when ctx is done. A non-nil error fails the send, with
// the output included in the error message.
type ExecRunner func(ctx context.Context, cmd ExecCommand) ([]byte, error)

// WithExecRunner makes exec channels run commands through run instead of
// [os/exec]. Use it to fake commands in tests or to restrict what a config
// may execute.
func WithExecRunner(run ExecRunner) Option {
	return func(o *options) { o.runner = run }
}

// WithTimeout sets the timeout for each send attempt, overriding
// defaults.timeout. Zero keeps the config's value; d must not be negative.
func WithTimeout(d time.Duration) Option {
	return func(o *options) { o.timeout = d }
}

// WithRetries sets how many times a temporary failure is retried on every
// channel, overriding defaults.retries and per-channel retries. Sending
// through any channel fails if n is negative.
func WithRetries(n int) Option {
	return func(o *options) { o.retries = &n }
}

// WithBackoff sets the delay before each retry; attempt is 1 for the first
// retry. The default is [DefaultBackoff].
func WithBackoff(delay func(attempt int) time.Duration) Option {
	return func(o *options) { o.backoff = delay }
}

// WithClock sets the function that supplies {{ .Now }} and the email Date
// header. The default is [time.Now].
func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

// New returns a client for cfg. It fails if the configured
// defaults.timeout does not parse or the resulting timeout is not positive.
// Channel settings are validated when a message is sent through them.
func New(cfg *Config, opts ...Option) (*Client, error) {
	if cfg == nil || cfg.c == nil {
		return nil, errors.New("notify: nil config")
	}
	o := options{backoff: DefaultBackoff, now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	timeout := o.timeout
	if timeout == 0 {
		timeout = DefaultTimeout
		if cfg.c.Defaults.Timeout != "" {
			d, err := time.ParseDuration(cfg.c.Defaults.Timeout)
			if err != nil {
				return nil, fmt.Errorf("defaults.timeout: %w", err)
			}
			timeout = d
		}
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("timeout must be positive, got %v", timeout)
	}
	renderer := &render.Renderer{TemplateDir: cfg.c.TemplateDir}
	deps := provider.Deps{Renderer: renderer, HTTPClient: o.httpClient}
	if run := o.runner; run != nil {
		deps.Runner = func(ctx context.Context, c provider.Command) ([]byte, error) {
			return run(ctx, ExecCommand(c))
		}
	}
	hostname, _ := os.Hostname()
	return &Client{
		cfg:      cfg.c,
		renderer: renderer,
		deps:     deps,
		timeout:  timeout,
		retries:  o.retries,
		backoff:  o.backoff,
		now:      o.now,
		hostname: hostname,
		mask:     secretMasker(cfg.c.EnvValues),
	}, nil
}

// Message is a notification to send.
type Message struct {
	// Channels names the channels to send through. Empty means the config's
	// defaults.channel.
	Channels []string
	// To overrides the channels' configured recipients ({{ .To }}).
	To []string
	// Subject overrides defaults.subject as the base subject; a channel
	// subject template sees it as {{ .Subject }}.
	Subject string
	// Text is the message text ({{ .Message }}). It is the body for
	// channels without a body template.
	Text string
	// Template, if set, is a body template file used instead of each
	// channel's body_template and body. Relative paths resolve against the
	// config's template_dir.
	Template string
	// Vars are template variables ({{ .Vars.key }}). They override global
	// and channel vars.
	Vars map[string]string
	// DryRun renders and validates everything without sending; each
	// channel's [ChannelResult.Description] says what would be sent.
	DryRun bool
}

// Result reports the outcome of [Client.Send].
type Result struct {
	// Channels holds one result per channel, in request order.
	Channels []ChannelResult
}

// Failed returns the names of the channels that failed, in request order.
func (r Result) Failed() []string {
	var out []string
	for _, c := range r.Channels {
		if c.Err != nil {
			out = append(out, c.Channel)
		}
	}
	return out
}

// ChannelResult is the outcome for one channel.
type ChannelResult struct {
	// Channel is the channel name.
	Channel string
	// Description summarizes what would be sent, for a dry run that
	// succeeded. Credentials are redacted and environment-sourced values are
	// shown as ${VAR}.
	Description string
	// Attempts is how many times sending was attempted; 0 for a dry run or
	// when the message failed to render.
	Attempts int
	// Err is nil on success. Its message shows environment-sourced values as
	// ${VAR}; the original error is available through [errors.Unwrap].
	Err error
}

// Send renders msg and sends it through each requested channel
// concurrently. It returns an error without sending anything if no channel
// is named and there is no default ([ErrNoChannel]) or a named channel does
// not exist ([ErrUnknownChannel]). Otherwise every channel is attempted and,
// if any fails, the error is a [*SendError].
//
// Each attempt is bounded by the client's timeout and by ctx. Temporary
// failures (connection failures, HTTP 429/502/503/504, SMTP 4xx) are
// retried as configured; failures that may have delivered the notification
// are not.
func (c *Client) Send(ctx context.Context, msg Message) (Result, error) {
	names := msg.Channels
	if len(names) == 0 {
		if c.cfg.Defaults.Channel == "" {
			return Result{}, fmt.Errorf("%w: set Message.Channels or defaults.channel", ErrNoChannel)
		}
		names = []string{c.cfg.Defaults.Channel}
	}
	for _, name := range names {
		if _, ok := c.cfg.Channels[name]; !ok {
			return Result{}, fmt.Errorf("%w %q", ErrUnknownChannel, name)
		}
	}

	now := c.now()
	res := Result{Channels: make([]ChannelResult, len(names))}
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := c.send(ctx, name, msg, now)
			r.Description = c.mask(r.Description)
			if r.Err != nil {
				if m := c.mask(r.Err.Error()); m != r.Err.Error() {
					r.Err = maskedError{r.Err, m}
				}
			}
			res.Channels[i] = r
		}()
	}
	wg.Wait()

	var failed []ChannelResult
	for _, r := range res.Channels {
		if r.Err != nil {
			failed = append(failed, r)
		}
	}
	if len(failed) > 0 {
		return res, &SendError{Failed: failed}
	}
	return res, nil
}

func (c *Client) send(ctx context.Context, name string, msg Message, now time.Time) ChannelResult {
	res := ChannelResult{Channel: name}
	done := func(err error) ChannelResult {
		res.Err = err
		return res
	}
	ch := c.cfg.Channels[name]

	vars := map[string]string{}
	maps.Copy(vars, c.cfg.Vars)
	maps.Copy(vars, ch.Common.Vars)
	maps.Copy(vars, msg.Vars)

	data := render.Data{
		Message:  msg.Text,
		To:       msg.To,
		Channel:  name,
		Vars:     vars,
		Now:      now,
		Hostname: c.hostname,
	}

	base := msg.Subject
	if base == "" {
		var err error
		if base, err = c.renderer.Resolve("", c.cfg.Defaults.Subject, "", data); err != nil {
			return done(fmt.Errorf("defaults.subject: %w", err))
		}
	}
	data.Subject = base
	subj, err := c.renderer.Resolve(ch.Common.SubjectTemplate, ch.Common.Subject, base, data)
	if err != nil {
		return done(fmt.Errorf("subject: %w", err))
	}
	data.Subject = subj

	bodyTmpl := msg.Template
	if bodyTmpl == "" {
		bodyTmpl = ch.Common.BodyTemplate
	}
	body, err := c.renderer.Resolve(bodyTmpl, ch.Common.Body, msg.Text, data)
	if err != nil {
		return done(fmt.Errorf("body: %w", err))
	}

	sender, err := provider.NewWithDeps(ch.Type, ch.Raw, c.deps)
	if err != nil {
		return done(err)
	}
	pm := provider.Message{Subject: subj, Body: body, To: msg.To, Data: data}

	maxRetries := c.cfg.Defaults.Retries
	if ch.Common.Retries != nil {
		maxRetries = *ch.Common.Retries
	}
	if c.retries != nil {
		maxRetries = *c.retries
	}
	if maxRetries < 0 {
		return done(fmt.Errorf("retries must be >= 0, got %d", maxRetries))
	}

	if msg.DryRun {
		res.Description, err = sender.Describe(pm)
		return done(err)
	}

	for {
		res.Attempts++
		actx, cancel := context.WithTimeout(ctx, c.timeout)
		err = sender.Send(actx, pm)
		cancel()
		if err == nil || res.Attempts > maxRetries || !provider.IsTemporary(err) {
			if err != nil && res.Attempts > 1 {
				err = fmt.Errorf("%w (after %d attempts)", err, res.Attempts)
			}
			return done(err)
		}
		t := time.NewTimer(c.backoff(res.Attempts))
		select {
		case <-ctx.Done():
			t.Stop()
			return done(fmt.Errorf("%w (retry abandoned: %w)", err, ctx.Err()))
		case <-t.C:
		}
	}
}
