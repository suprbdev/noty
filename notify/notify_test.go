package notify_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/suprbdev/noty/notify"
)

func env(m map[string]string) notify.ConfigOption {
	return notify.WithLookupEnv(func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	})
}

func mustParse(t *testing.T, src string, opts ...notify.ConfigOption) *notify.Config {
	t.Helper()
	cfg, err := notify.Parse([]byte(src), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func mustClient(t *testing.T, cfg *notify.Config, opts ...notify.Option) *notify.Client {
	t.Helper()
	c, err := notify.New(cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type hook struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []string
	hits   atomic.Int32
}

func newHook(t *testing.T, statuses ...int) *hook {
	t.Helper()
	h := &hook{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(b))
		h.mu.Unlock()
		n := int(h.hits.Add(1))
		status := http.StatusOK
		if len(statuses) > 0 {
			status = statuses[min(n, len(statuses))-1]
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

type fakeExec struct {
	mu   sync.Mutex
	cmds []notify.ExecCommand
	in   []string
	err  error
}

func (f *fakeExec) run(_ context.Context, cmd notify.ExecCommand) ([]byte, error) {
	var in []byte
	if cmd.Stdin != nil {
		in, _ = io.ReadAll(cmd.Stdin)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, cmd)
	f.in = append(f.in, string(in))
	if f.err != nil {
		return []byte("fake output"), f.err
	}
	return nil, nil
}

const fanOutConfig = `
defaults:
  channel: hook
  subject: "default subject"
vars:
  environment: prod
  team: ops
channels:
  hook:
    type: http
    url: ${HOOK_URL}/notify
    body: '{"text": {{ json .Message }}, "subject": {{ json .Subject }}, "env": {{ json .Vars.environment }}}'
  cmd:
    type: exec
    command: notify-cli
    args: ["--to", "{{ index .To 0 }}", "--team", "{{ .Vars.team }}"]
    subject: "[{{ .Vars.environment }}] {{ .Subject }}"
    body: "{{ .Subject }}: {{ .Message }}"
    vars:
      team: platform
`

func TestParse(t *testing.T) {
	cfg := mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": "http://example.invalid"}))
	if cfg.Path() != "" {
		t.Errorf("Path = %q, want empty for parsed data", cfg.Path())
	}
	if cfg.DefaultChannel() != "hook" {
		t.Errorf("DefaultChannel = %q", cfg.DefaultChannel())
	}
	want := []notify.Channel{{Name: "cmd", Type: "exec"}, {Name: "hook", Type: "http", Default: true}}
	if got := cfg.Channels(); !reflect.DeepEqual(got, want) {
		t.Errorf("Channels = %+v, want %+v", got, want)
	}
}

func TestParseLookupEnv(t *testing.T) {
	t.Setenv("NOTY_PKG_TEST_URL", "http://from-process-env")
	src := "channels:\n  c:\n    type: http\n    url: ${NOTY_PKG_TEST_URL}\n"
	_, err := notify.Parse([]byte(src), env(nil))
	if !errors.Is(err, notify.ErrInvalidConfig) || !strings.Contains(err.Error(), "NOTY_PKG_TEST_URL") {
		t.Fatalf("injected lookup must replace the process environment, got %v", err)
	}
	if _, err := notify.Parse([]byte(src)); err != nil {
		t.Errorf("default lookup must read the process environment: %v", err)
	}
	cfg := mustParse(t, "channels:\n  c:\n    type: http\n    url: ${MISSING:-http://fallback}\n", env(nil))
	if len(cfg.Channels()) != 1 {
		t.Errorf("fallback not applied")
	}
}

func TestParseInvalid(t *testing.T) {
	cases := map[string]string{
		"yaml":          "channels: [::",
		"unknown key":   "chanels:\n  c:\n    type: http\n",
		"missing type":  "channels:\n  c:\n    url: x\n",
		"no channels":   "defaults:\n  channel: x\n",
		"empty":         "",
		"missing env":   "channels:\n  c:\n    type: http\n    url: ${UNSET}\n",
		"defaults typo": "defaults:\n  chanel: c\nchannels:\n  c:\n    type: http\n",
	}
	for name, src := range cases {
		_, err := notify.Parse([]byte(src), env(nil))
		if !errors.Is(err, notify.ErrInvalidConfig) {
			t.Errorf("%s: error %v does not wrap ErrInvalidConfig", name, err)
		} else if !strings.HasPrefix(err.Error(), "config: ") {
			t.Errorf("%s: error %q not prefixed with config", name, err)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tpl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tpl", "body.tmpl"), []byte("templated {{ .Message }}"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "noty.yaml")
	src := "template_dir: tpl\nchannels:\n  c:\n    type: exec\n    command: x\n    body_template: body.tmpl\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := notify.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Path() != path {
		t.Errorf("Path = %q, want %q", cfg.Path(), path)
	}
	var fake fakeExec
	if _, err := mustClient(t, cfg, notify.WithExecRunner(fake.run)).Send(context.Background(), notify.Message{Channels: []string{"c"}, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if fake.in[0] != "templated hi" {
		t.Errorf("body = %q, want template resolved relative to the config file", fake.in[0])
	}

	_, err = notify.Load(filepath.Join(dir, "absent.yaml"))
	if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, notify.ErrInvalidConfig) {
		t.Errorf("missing file: got %v, want fs.ErrNotExist only", err)
	}
}

func TestSendFanOut(t *testing.T) {
	h := newHook(t)
	cfg := mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": h.srv.URL}))
	var fake fakeExec
	client := mustClient(t, cfg, notify.WithExecRunner(fake.run))

	res, err := client.Send(context.Background(), notify.Message{
		Channels: []string{"cmd", "hook"},
		To:       []string{"+15550001111"},
		Subject:  "disk full",
		Text:     "db-1 at 92%",
		Vars:     map[string]string{"environment": "staging"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{res.Channels[0].Channel, res.Channels[1].Channel}; !reflect.DeepEqual(got, []string{"cmd", "hook"}) {
		t.Errorf("result order = %v, want request order", got)
	}
	for _, r := range res.Channels {
		if r.Err != nil || r.Attempts != 1 || r.Description != "" {
			t.Errorf("%s: unexpected result %+v", r.Channel, r)
		}
	}
	if want := `{"text": "db-1 at 92%", "subject": "disk full", "env": "staging"}`; len(h.bodies) != 1 || h.bodies[0] != want {
		t.Errorf("http bodies = %q, want [%q]", h.bodies, want)
	}
	if len(fake.cmds) != 1 {
		t.Fatalf("exec runs = %d, want 1", len(fake.cmds))
	}
	cmd := fake.cmds[0]
	if cmd.Path != "notify-cli" || !reflect.DeepEqual(cmd.Args, []string{"--to", "+15550001111", "--team", "platform"}) {
		t.Errorf("command = %s %q", cmd.Path, cmd.Args)
	}
	if len(cmd.Env) == 0 {
		t.Error("command env should include the process environment")
	}
	if want := "[staging] disk full: db-1 at 92%"; fake.in[0] != want {
		t.Errorf("stdin = %q, want %q", fake.in[0], want)
	}
}

func TestSendDefaultChannelAndSubject(t *testing.T) {
	h := newHook(t)
	client := mustClient(t, mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": h.srv.URL})))
	res, err := client.Send(context.Background(), notify.Message{Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Channels) != 1 || res.Channels[0].Channel != "hook" {
		t.Errorf("default channel not used: %+v", res.Channels)
	}
	if want := `{"text": "hi", "subject": "default subject", "env": "prod"}`; h.bodies[0] != want {
		t.Errorf("body = %q, want %q", h.bodies[0], want)
	}
}

func TestSendFailureContinues(t *testing.T) {
	h := newHook(t, http.StatusInternalServerError)
	cfg := mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": h.srv.URL}))
	fake := fakeExec{err: errors.New("exit status 3")}
	client := mustClient(t, cfg, notify.WithExecRunner(fake.run), notify.WithRetries(3), notify.WithBackoff(func(int) time.Duration { return 0 }))

	res, err := client.Send(context.Background(), notify.Message{Channels: []string{"hook", "cmd"}, To: []string{"x"}})
	var sendErr *notify.SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("error %v is not a *SendError", err)
	}
	if got := res.Failed(); !reflect.DeepEqual(got, []string{"hook", "cmd"}) {
		t.Errorf("Failed = %v", got)
	}
	if len(sendErr.Failed) != 2 || !strings.Contains(err.Error(), `channel "hook": http: unexpected status 500`) || !strings.Contains(err.Error(), "fake output") {
		t.Errorf("error does not describe both failures: %v", err)
	}
	if h.hits.Load() != 1 || res.Channels[0].Attempts != 1 {
		t.Errorf("HTTP 500 must not be retried: hits=%d attempts=%d", h.hits.Load(), res.Channels[0].Attempts)
	}
	if len(fake.cmds) != 1 {
		t.Errorf("exec must still run after another channel fails")
	}

	ok := newHook(t)
	cfg = mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": ok.srv.URL}))
	res, err = mustClient(t, cfg).Send(context.Background(), notify.Message{Channels: []string{"cmd", "hook"}})
	if err == nil || res.Channels[0].Err == nil || res.Channels[1].Err != nil || ok.hits.Load() != 1 {
		t.Errorf("render error on one channel must not stop the other: err=%v results=%+v", err, res.Channels)
	}
}

func TestSendRetries(t *testing.T) {
	h := newHook(t, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusOK)
	cfg := mustParse(t, "defaults:\n  retries: 2\nchannels:\n  hook:\n    type: http\n    url: ${HOOK_URL}\n", env(map[string]string{"HOOK_URL": h.srv.URL}))
	var delays []int
	client := mustClient(t, cfg, notify.WithBackoff(func(a int) time.Duration { delays = append(delays, a); return 0 }))
	res, err := client.Send(context.Background(), notify.Message{Channels: []string{"hook"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Channels[0].Attempts != 3 || !reflect.DeepEqual(delays, []int{1, 2}) {
		t.Errorf("attempts = %d, backoff calls = %v", res.Channels[0].Attempts, delays)
	}
}

func TestSendRetryStopsWhenContextDone(t *testing.T) {
	h := newHook(t, http.StatusServiceUnavailable)
	cfg := mustParse(t, "channels:\n  hook:\n    type: http\n    url: ${HOOK_URL}\n", env(map[string]string{"HOOK_URL": h.srv.URL}))
	ctx, cancel := context.WithCancel(context.Background())
	client := mustClient(t, cfg, notify.WithRetries(5), notify.WithBackoff(func(int) time.Duration { cancel(); return time.Hour }))
	_, err := client.Send(ctx, notify.Message{Channels: []string{"hook"}})
	if !errors.Is(err, context.Canceled) || h.hits.Load() != 1 {
		t.Errorf("err = %v, hits = %d; want cancellation after one attempt", err, h.hits.Load())
	}
}

func TestSendDryRun(t *testing.T) {
	h := newHook(t)
	secretURL := h.srv.URL + "/s3cr3t-path"
	cfg := mustParse(t, fanOutConfig, env(map[string]string{"HOOK_URL": secretURL}))
	var fake fakeExec
	client := mustClient(t, cfg, notify.WithExecRunner(fake.run))
	res, err := client.Send(context.Background(), notify.Message{Channels: []string{"hook", "cmd"}, To: []string{"+1555"}, Text: "hi", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if h.hits.Load() != 0 || len(fake.cmds) != 0 {
		t.Fatalf("dry run sent: http hits=%d exec runs=%d", h.hits.Load(), len(fake.cmds))
	}
	hook, cmd := res.Channels[0].Description, res.Channels[1].Description
	if !strings.HasPrefix(hook, "POST ${HOOK_URL}/notify") || strings.Contains(hook, "s3cr3t") {
		t.Errorf("hook description not masked: %q", hook)
	}
	if !strings.HasPrefix(cmd, "exec notify-cli --to +1555 --team platform") {
		t.Errorf("cmd description = %q", cmd)
	}

	_, err = mustClient(t, mustParse(t, "channels:\n  c:\n    type: smtp\n    host: h\n    from: a@b.c\n")).Send(context.Background(), notify.Message{Channels: []string{"c"}, DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "no recipients") {
		t.Errorf("dry run must validate like a send, got %v", err)
	}
}

func TestSendMasksErrors(t *testing.T) {
	cfg := mustParse(t, "channels:\n  c:\n    type: exec\n    command: x\n    args: [\"${TOKEN}\"]\n", env(map[string]string{"TOKEN": "tok-123456"}))
	cause := errors.New("boom tok-123456")
	fake := fakeExec{err: cause}
	_, err := mustClient(t, cfg, notify.WithExecRunner(fake.run)).Send(context.Background(), notify.Message{Channels: []string{"c"}})
	if err == nil || strings.Contains(err.Error(), "tok-123456") || !strings.Contains(err.Error(), "${TOKEN}") {
		t.Errorf("secret not masked: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("masked error must still unwrap to the cause")
	}
}

func TestSendChannelErrors(t *testing.T) {
	var fake fakeExec
	cfg := mustParse(t, "channels:\n  c:\n    type: exec\n    command: x\n")
	client := mustClient(t, cfg, notify.WithExecRunner(fake.run))

	_, err := client.Send(context.Background(), notify.Message{Channels: []string{"c", "nope"}})
	if !errors.Is(err, notify.ErrUnknownChannel) || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("got %v, want ErrUnknownChannel naming the channel", err)
	}
	if len(fake.cmds) != 0 {
		t.Error("no channel may send when any requested channel is unknown")
	}

	_, err = client.Send(context.Background(), notify.Message{})
	if !errors.Is(err, notify.ErrNoChannel) {
		t.Errorf("got %v, want ErrNoChannel", err)
	}
}

func TestNewTimeout(t *testing.T) {
	cases := map[string]struct {
		src  string
		opts []notify.Option
		want string
	}{
		"bad defaults.timeout":  {src: "defaults:\n  timeout: soon\n", want: "defaults.timeout"},
		"zero defaults.timeout": {src: "defaults:\n  timeout: 0s\n", want: "timeout must be positive"},
		"negative option":       {opts: []notify.Option{notify.WithTimeout(-time.Second)}, want: "timeout must be positive"},
		"option wins":           {src: "defaults:\n  timeout: soon\n", opts: []notify.Option{notify.WithTimeout(time.Second)}},
	}
	for name, tc := range cases {
		cfg := mustParse(t, tc.src+"channels:\n  c:\n    type: exec\n    command: x\n")
		_, err := notify.New(cfg, tc.opts...)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	if _, err := notify.New(nil); err == nil {
		t.Error("nil config must be rejected")
	}
}

func TestSendTimeoutPerAttempt(t *testing.T) {
	cfg := mustParse(t, "channels:\n  c:\n    type: exec\n    command: x\n")
	var deadline time.Duration
	run := func(ctx context.Context, _ notify.ExecCommand) ([]byte, error) {
		d, _ := ctx.Deadline()
		deadline = time.Until(d)
		return nil, nil
	}
	if _, err := mustClient(t, cfg, notify.WithExecRunner(run), notify.WithTimeout(time.Minute)).Send(context.Background(), notify.Message{Channels: []string{"c"}}); err != nil {
		t.Fatal(err)
	}
	if deadline <= 50*time.Second || deadline > time.Minute {
		t.Errorf("attempt deadline in %v, want about 1m", deadline)
	}
}

func TestWithClockAndTemplate(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "override.tmpl")
	if err := os.WriteFile(tmpl, []byte(`{{ timefmt "2006-01-02 15:04" .Now }} {{ .Message }}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := mustParse(t, "channels:\n  c:\n    type: exec\n    command: x\n    body: ignored\n")
	var fake fakeExec
	fixed := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	client := mustClient(t, cfg, notify.WithExecRunner(fake.run), notify.WithClock(func() time.Time { return fixed }))
	if _, err := client.Send(context.Background(), notify.Message{Channels: []string{"c"}, Text: "hi", Template: tmpl}); err != nil {
		t.Fatal(err)
	}
	if want := "2026-01-02 03:04 hi"; fake.in[0] != want {
		t.Errorf("body = %q, want %q", fake.in[0], want)
	}
}

type countingTransport struct{ n atomic.Int32 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

func TestWithHTTPClient(t *testing.T) {
	h := newHook(t)
	cfg := mustParse(t, "channels:\n  hook:\n    type: http\n    url: ${HOOK_URL}\n", env(map[string]string{"HOOK_URL": h.srv.URL}))
	tr := &countingTransport{}
	if _, err := mustClient(t, cfg, notify.WithHTTPClient(&http.Client{Transport: tr})).Send(context.Background(), notify.Message{Channels: []string{"hook"}}); err != nil {
		t.Fatal(err)
	}
	if tr.n.Load() != 1 || h.hits.Load() != 1 {
		t.Errorf("custom transport not used: transport=%d server=%d", tr.n.Load(), h.hits.Load())
	}
}
