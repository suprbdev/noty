// Package cli maps flags and stdin onto the notify package.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/suprbdev/noty/internal/config"
	"github.com/suprbdev/noty/internal/provider"
	"github.com/suprbdev/noty/notify"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// retryDelay is the backoff before retry number attempt (1-based):
// 1s, 2s, 4s, ... capped at 30s.
var retryDelay = notify.DefaultBackoff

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
	cfg, err := notify.Load(path)
	if err != nil {
		return err
	}
	if *verbose {
		fmt.Fprintf(stderr, "config: %s\n", cfg.Path())
	}

	if *list {
		for _, ch := range cfg.Channels() {
			def := ""
			if ch.Default {
				def = " (default)"
			}
			fmt.Fprintf(stdout, "%-20s type=%s%s\n", ch.Name, ch.Type, def)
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

	chNames := splitNonEmpty(*channels)
	if len(chNames) == 0 && cfg.DefaultChannel() == "" {
		return fmt.Errorf("no channel specified: pass --channel or set defaults.channel in %s", cfg.Path())
	}

	opts := []notify.Option{notify.WithTimeout(*timeout), notify.WithBackoff(retryDelay)}
	if set["retries"] {
		opts = append(opts, notify.WithRetries(*retries))
	}
	client, err := notify.New(cfg, opts...)
	if err != nil {
		return err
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

	res, err := client.Send(context.Background(), notify.Message{
		Channels: chNames,
		To:       toFlags,
		Subject:  *subject,
		Text:     msgText,
		Template: *tmplPath,
		Vars:     flagVars,
		DryRun:   *dryRun,
	})
	var sendErr *notify.SendError
	if err != nil && !errors.As(err, &sendErr) {
		if errors.Is(err, notify.ErrUnknownChannel) {
			return fmt.Errorf("%w (run --list to see channels)", err)
		}
		return err
	}

	for _, r := range res.Channels {
		switch {
		case r.Err != nil:
			fmt.Fprintf(stderr, "channel %q: %s\n", r.Channel, r.Err)
		case *dryRun:
			fmt.Fprintf(stdout, "[dry-run] channel %q:\n  %s\n", r.Channel, r.Description)
		case *verbose:
			fmt.Fprintf(stderr, "channel %q: sent\n", r.Channel)
		}
	}

	if failed := res.Failed(); len(failed) > 0 {
		return fmt.Errorf("failed channels: %v", failed)
	}
	return nil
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
