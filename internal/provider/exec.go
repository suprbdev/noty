package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/suprbdev/noty/internal/render"
	"go.yaml.in/yaml/v3"
)

// execConfig runs a local command — the escape hatch for connection types
// without native support: vendor CLIs (aws sns publish, gcloud), signal-cli,
// ntfy binaries, custom scripts, netcat to a socket, anything.
// The rendered body is piped to stdin, and args are themselves templates.
type execConfig struct {
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
	// Env sets extra environment variables (values are templates).
	Env map[string]string `yaml:"env"`
	// StdinBody controls whether the body is written to stdin (default true).
	StdinBody *bool `yaml:"stdin_body"`
}

// execWaitDelay bounds how long Send waits for output pipes after the
// command exits or is killed; background grandchildren can hold them open.
const execWaitDelay = time.Second

type execSender struct {
	cfg execConfig
	r   *render.Renderer
}

func init() {
	Register("exec", func(node *yaml.Node, r *render.Renderer) (Sender, error) {
		var cfg execConfig
		if err := Decode(node, "exec", &cfg); err != nil {
			return nil, err
		}
		if cfg.Command == "" {
			return nil, fmt.Errorf("exec: 'command' is required")
		}
		return &execSender{cfg: cfg, r: r}, nil
	})
}

func (e *execSender) renderArgs(msg Message) ([]string, error) {
	out := make([]string, len(e.cfg.Args))
	for i, a := range e.cfg.Args {
		v, err := e.r.RenderString(fmt.Sprintf("arg[%d]", i), a, msg.Data)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (e *execSender) Describe(msg Message) string {
	args, err := e.renderArgs(msg)
	if err != nil {
		return fmt.Sprintf("exec (error rendering args: %v)", err)
	}
	return fmt.Sprintf("exec %s %s (stdin: %d bytes)", e.cfg.Command, strings.Join(args, " "), len(msg.Body))
}

func (e *execSender) Send(ctx context.Context, msg Message) error {
	args, err := e.renderArgs(msg)
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	cmd := exec.CommandContext(ctx, e.cfg.Command, args...)
	cmd.WaitDelay = execWaitDelay
	cmd.Env = os.Environ()
	for k, v := range e.cfg.Env {
		rv, err := e.r.RenderString("env."+k, v, msg.Data)
		if err != nil {
			return fmt.Errorf("exec: %w", err)
		}
		cmd.Env = append(cmd.Env, k+"="+rv)
	}
	if e.cfg.StdinBody == nil || *e.cfg.StdinBody {
		cmd.Stdin = strings.NewReader(msg.Body)
	}
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("exec %s: %w: %s", e.cfg.Command, err, truncate(string(out), 300))
	}
	return nil
}
