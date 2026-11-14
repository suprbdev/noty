// Package cli wires flags, stdin, config, templates, and providers together.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/suprbdev/noty/internal/config"
	"github.com/suprbdev/noty/internal/provider"
	"github.com/suprbdev/noty/internal/render"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// retryDelay is the backoff before retry number attempt (1-based):
// 1s, 2s, 4s, ... capped at 30s.
var retryDelay = func(attempt int) time.Duration {
	return min(time.Second<<min(attempt-1, 5), 30*time.Second)
}

// Version is printed by --version. main sets it from the build-time stamp.
var Version = "dev"

// Run executes the CLI with the given arguments. Message text is read from
// stdin when it is piped; listings, dry-run output, and --version go to
// stdout; diagnostics and usage go to stderr.
func Run(args []string, stdin *os.File, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("noty", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { usage(fs) }

	var (
		cfgPath  = fs.String("config", "", "config file path (env: NOTY_CONFIG; default: ~/.config/noty/config.yaml, then /etc/noty/config.yaml)")
		channels = fs.String("channel", "", "channel name(s) to send through, comma-separated (default: defaults.channel from config)")
		message  = fs.String("message", "", "message text (default: read from stdin when piped)")
		subject  = fs.String("subject", "", "subject override")
		tmplPath = fs.String("template", "", "body template file override (relative to template_dir or absolute)")
		timeout  = fs.Duration("timeout", 0, "send timeout per attempt (default: defaults.timeout from config, else 30s)")
		retries  = fs.Int("retries", 0, "retry temporary failures (connection failures, HTTP 429/502/503/504, SMTP 4xx) up to N times (default: channel or defaults.retries)")
		dryRun   = fs.Bool("dry-run", false, "render everything and print what would be sent, without sending")
		list     = fs.Bool("list", false, "list configured channels and exit")
		verbose  = fs.Bool("verbose", false, "verbose output")
		version  = fs.Bool("version", false, "print version and exit")
		toFlags  multiFlag
		varFlags multiFlag
	)
	fs.Var(&toFlags, "to", "recipient override (repeatable)")
	fs.Var(&varFlags, "var", "template variable as key=value (repeatable)")

	// Short aliases.
	fs.StringVar(cfgPath, "c", *cfgPath, "alias for -config")
	fs.StringVar(message, "m", *message, "alias for -message")
	fs.StringVar(subject, "s", *subject, "alias for -subject")
	fs.StringVar(tmplPath, "t", *tmplPath, "alias for -template")
	fs.Var(&varFlags, "v", "alias for -var")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *version {
		fmt.Fprintf(stdout, "noty %s\n", Version)
		return nil
	}

	// --- Config ---
	path := *cfgPath
	if path == "" {
		var err error
		if path, err = config.Discover(); err != nil {
			return err
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if *verbose {
		fmt.Fprintf(stderr, "config: %s\n", cfg.Path)
	}

	if *list {
		names := make([]string, 0, len(cfg.Channels))
		for name := range cfg.Channels {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			def := ""
			if name == cfg.Defaults.Channel {
				def = " (default)"
			}
			fmt.Fprintf(stdout, "%-20s type=%s%s\n", name, cfg.Channels[name].Type, def)
		}
		return nil
	}

	// --- Message input: flag > piped stdin ---
	msgText := *message
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["message"] && !set["m"] {
		if msgText, err = readStdin(stdin); err != nil {
			return err
		}
	}

	// --- Channels ---
	chNames := splitNonEmpty(*channels)
	if len(chNames) == 0 {
		if cfg.Defaults.Channel == "" {
			return fmt.Errorf("no channel specified: pass --channel or set defaults.channel in %s", cfg.Path)
		}
		chNames = []string{cfg.Defaults.Channel}
	}

	// --- Timeout ---
	to := *timeout
	if to == 0 {
		to = 30 * time.Second
		if cfg.Defaults.Timeout != "" {
			d, err := time.ParseDuration(cfg.Defaults.Timeout)
			if err != nil {
				return fmt.Errorf("defaults.timeout: %w", err)
			}
			to = d
		}
	}
	if to <= 0 {
		return fmt.Errorf("timeout must be positive, got %v", to)
	}

	// --- Flag vars ---
	flagVars := map[string]string{}
	for _, kv := range varFlags {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("invalid --var %q: expected key=value", kv)
		}
		flagVars[k] = v
	}

	for _, name := range chNames {
		if _, ok := cfg.Channels[name]; !ok {
			return fmt.Errorf("unknown channel %q (run --list to see channels)", name)
		}
	}

	hostname, _ := os.Hostname()
	renderer := &render.Renderer{TemplateDir: cfg.TemplateDir}
	mask := secretMasker(cfg.EnvValues)

	send := func(name string) (string, error) {
		ch := cfg.Channels[name]

		// Merge vars: global < channel < flags.
		vars := map[string]string{}
		maps.Copy(vars, cfg.Vars)
		maps.Copy(vars, ch.Common.Vars)
		maps.Copy(vars, flagVars)

		data := render.Data{
			Message:  msgText,
			To:       toFlags,
			Channel:  name,
			Vars:     vars,
			Now:      time.Now(),
			Hostname: hostname,
		}

		// Subject: base (flag > defaults.subject), wrapped by the channel template/inline.
		base := *subject
		if base == "" {
			var err error
			if base, err = renderer.Resolve("", cfg.Defaults.Subject, "", data); err != nil {
				return "", fmt.Errorf("defaults.subject: %w", err)
			}
		}
		data.Subject = base
		subj, err := renderer.Resolve(ch.Common.SubjectTemplate, ch.Common.Subject, base, data)
		if err != nil {
			return "", fmt.Errorf("subject: %w", err)
		}
		data.Subject = subj

		// Body: --template flag > channel body_template > channel inline body > raw message.
		bodyTmpl := *tmplPath
		if bodyTmpl == "" {
			bodyTmpl = ch.Common.BodyTemplate
		}
		body, err := renderer.Resolve(bodyTmpl, ch.Common.Body, msgText, data)
		if err != nil {
			return "", fmt.Errorf("body: %w", err)
		}

		sender, err := provider.New(ch.Type, ch.Raw, renderer)
		if err != nil {
			return "", err
		}

		msg := provider.Message{Subject: subj, Body: body, To: toFlags, Data: data}

		maxRetries := cfg.Defaults.Retries
		if ch.Common.Retries != nil {
			maxRetries = *ch.Common.Retries
		}
		if set["retries"] {
			maxRetries = *retries
		}
		if maxRetries < 0 {
			return "", fmt.Errorf("retries must be >= 0, got %d", maxRetries)
		}

		if *dryRun {
			return sender.Describe(msg)
		}

		for attempt := 1; ; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), to)
			err = sender.Send(ctx, msg)
			cancel()
			if err == nil || attempt > maxRetries || !provider.IsTemporary(err) {
				if err != nil && attempt > 1 {
					err = fmt.Errorf("%w (after %d attempts)", err, attempt)
				}
				return "", err
			}
			time.Sleep(retryDelay(attempt))
		}
	}

	type result struct {
		desc string
		err  error
	}
	results := make([]result, len(chNames))
	var wg sync.WaitGroup
	for i, name := range chNames {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i].desc, results[i].err = send(name)
		}()
	}
	wg.Wait()

	var failed []string
	for i, name := range chNames {
		switch r := results[i]; {
		case r.err != nil:
			fmt.Fprintf(stderr, "channel %q: %s\n", name, mask(r.err.Error()))
			failed = append(failed, name)
		case *dryRun:
			fmt.Fprintf(stdout, "[dry-run] channel %q:\n  %s\n", name, mask(r.desc))
		case *verbose:
			fmt.Fprintf(stderr, "channel %q: sent\n", name)
		}
	}

	if len(failed) > 0 {
		return fmt.Errorf("failed channels: %v", failed)
	}
	return nil
}

// secretMasker returns a function that replaces every value substituted
// from the environment, raw or URL query/path-escaped, with its ${NAME}
// reference. Values shorter than four bytes are left alone so common
// substrings aren't masked.
func secretMasker(env map[string]string) func(string) string {
	type pair struct{ old, ref string }
	var pairs []pair
	for name, v := range env {
		if len(v) < 4 {
			continue
		}
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
			pairs = append(pairs, pair{form, "${" + name + "}"})
		}
	}
	if len(pairs) == 0 {
		return func(s string) string { return s }
	}
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].old) != len(pairs[j].old) {
			return len(pairs[i].old) > len(pairs[j].old)
		}
		return pairs[i].old < pairs[j].old || pairs[i].old == pairs[j].old && pairs[i].ref < pairs[j].ref
	})
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.old, p.ref)
	}
	return strings.NewReplacer(args...).Replace
}

// readStdin returns piped stdin text with trailing newlines removed. A nil or
// unreadable stdin and the null device yield an empty message; an interactive
// terminal is an error so a forgotten -m doesn't send a blank notification.
func readStdin(stdin *os.File) (string, error) {
	st, err := stdin.Stat()
	if err != nil {
		return "", nil
	}
	if st.Mode()&os.ModeCharDevice != 0 {
		if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(st, null) {
			return "", nil
		}
		return "", errors.New("no message: pass -m or pipe text on stdin (-m '' sends an empty message)")
	}
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("read stdin: %w", err)
	}
	return strings.TrimRight(string(raw), "\n"), nil
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func usage(fs *flag.FlagSet) {
	fmt.Fprintf(fs.Output(), `noty — config-driven notification sender

Usage:
  noty [flags]
  echo "message" | noty --channel slack
  noty -m "disk full" --channel email,slack --var severity=high

Message input priority: --message flag, then piped stdin.
Body priority: --template flag, then channel body_template, then inline body, then raw message.

Flags:
`)
	fs.PrintDefaults()
	fmt.Fprintf(fs.Output(), "\nProvider types available: %v\n", provider.Types())
}
