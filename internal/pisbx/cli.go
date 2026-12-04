// Package pisbx implements the shared sandbox host CLI.
package pisbx

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const help = `{cli} — run {agent} inside Docker Sandboxes, talking only to host LM Studio.

  {cli} setup [--check] [--set-preset deny-all]
  {cli} build
  {cli} verify [--keep]
  {cli}                      fresh sandbox, then {agent}
  {cli} run [--name NAME]    fresh sandbox, then {agent}
  {cli} attach NAME
  {cli} ls
  {cli} collect NAME [--base REF] [--since SHA] [--patch]
  {cli} sync NAME --from HOST_BRANCH
  {cli} import NAME --sha SHA --into HOST_BRANCH
  {cli} stop NAME
  {cli} rm NAME [--preserve | --discard]
  {cli} update

Run setup before sandbox operations. The config.env file lives in
${home}, $XDG_CONFIG_HOME/{cli}, or ~/.config/{cli}, in that order.

{cli} run uses the Git checkout containing the working directory.
{cli} attach uses the checkout recorded when the sandbox was created.
`

type commandRunner func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error

type app struct {
	ctx        context.Context
	template   agentTemplate
	home       string
	in         io.Reader
	out, err   io.Writer
	terminal   bool
	runCommand commandRunner
}

// Run executes one invocation of pi-sbx.
func Run(ctx context.Context, args []string, in, out, stderr *os.File) error {
	return run(ctx, piTemplate, args, in, out, stderr)
}

// RunOpenCode executes one invocation of opencode-sbx.
func RunOpenCode(ctx context.Context, args []string, in, out, stderr *os.File) error {
	return run(ctx, openCodeTemplate, args, in, out, stderr)
}

func run(ctx context.Context, template agentTemplate, args []string, in, out, stderr *os.File) error {
	a := app{
		ctx: ctx, template: template, in: in, out: out, err: stderr,
		terminal: isTerminal(in) && isTerminal(out), runCommand: runCommand,
	}
	return a.execute(args)
}

func (a *app) execute(args []string) error {
	command := "run"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	if command == "help" || command == "-h" || command == "--help" {
		fmt.Fprint(a.out, strings.NewReplacer("{cli}", a.template.cli(), "{agent}", a.template.displayName,
			"{home}", a.template.homeEnv()).Replace(help))
		return nil
	}
	switch command {
	case "setup", "build", "verify", "run", "attach", "collect", "sync", "import", "ls", "stop", "rm", "update":
	default:
		return fmt.Errorf("unknown command: %s (try: %s help)", command, a.template.cli())
	}

	if a.home == "" {
		var err error
		a.home, err = a.template.stateHome()
		if err != nil {
			return err
		}
	}
	if command == "setup" {
		check, reset, err := setupOptions(args)
		if err != nil {
			return err
		}
		if check {
			return a.setup(true, reset)
		}
		if err := os.MkdirAll(a.home, 0700); err != nil {
			return err
		}
		return a.withLock(func() error { return a.setup(false, reset) })
	}
	if err := a.requireSetup(); err != nil {
		return err
	}

	switch command {
	case "run", "attach":
		var name string
		var record map[string]string
		var session *os.File
		err := a.withLock(func() error {
			var err error
			if command == "run" {
				name, err = a.run(args)
				if err == nil && a.terminal {
					record, err = a.sandboxRecord(name)
				}
			} else {
				name, err = a.oneName("attach", args)
				if err == nil {
					record, err = a.attach(name)
				}
			}
			if err == nil && a.terminal {
				session, err = a.lockSession(name)
			}
			return err
		})
		if err != nil {
			return err
		}
		if !a.terminal {
			return fmt.Errorf("refusing to start %s without a terminal", a.template.displayName)
		}
		defer session.Close()
		a.say("starting %s in %s", a.template.displayName, name)
		return a.sbx(append([]string{"exec", "-it", name, "--"}, sessionArgs(record["port"], record["repo"], a.template.launchArgs()...)...)...)
	case "collect", "sync", "import":
		return a.reviewCommand(command, args)
	case "stop":
		name, err := a.oneName(command, args)
		if err != nil {
			return err
		}
		return a.withLock(func() error {
			if err := a.sbx("stop", name); err != nil {
				return err
			}
			a.info("stopped %s. Commits stay in the sandbox until you remove it.", name)
			return nil
		})
	case "rm":
		name, mode, err := a.removeOptions(args)
		if err != nil {
			return err
		}
		return a.withLock(func() error { return a.remove(name, mode) })
	case "verify":
		if len(args) > 1 || len(args) == 1 && args[0] != "--keep" {
			return fmt.Errorf("usage: %s verify [--keep]", a.template.cli())
		}
		return a.withLock(func() error { return a.verify(len(args) == 1) })
	default:
		if len(args) != 0 {
			return fmt.Errorf("usage: %s %s", a.template.cli(), command)
		}
		switch command {
		case "build":
			return a.withLock(func() error {
				cfg, digest, err := a.loadKitConfig()
				if err != nil {
					return err
				}
				return a.build(cfg, digest)
			})
		case "ls":
			return a.list()
		case "update":
			return a.withLock(a.update)
		}
	}
	panic("unhandled sandbox command")
}

func (a *app) reviewCommand(command string, args []string) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var usage, from, into, sha string
	var review collectOptions
	var action func(string) error
	switch command {
	case "collect":
		usage = "[--base REF] [--since SHA] [--patch]"
		flags.StringVar(&review.base, "base", "HEAD", "")
		flags.StringVar(&review.since, "since", "", "")
		flags.BoolVar(&review.patch, "patch", false, "")
		action = func(name string) error { return a.collect(name, review) }
	case "sync":
		usage = "--from HOST_BRANCH"
		flags.StringVar(&from, "from", "", "")
		action = func(name string) error { return a.sync(name, from) }
	case "import":
		usage = "--sha SHA --into HOST_BRANCH"
		flags.StringVar(&sha, "sha", "", "")
		flags.StringVar(&into, "into", "", "")
		action = func(name string) error { return a.importCommit(name, sha, into) }
	}
	if len(args) == 0 || flags.Parse(args[1:]) != nil || flags.NArg() != 0 ||
		command == "sync" && from == "" || command == "import" && (sha == "" || into == "") {
		return fmt.Errorf("usage: %s %s NAME %s", a.template.cli(), command, usage)
	}
	name, err := a.oneName(command, args[:1])
	if err != nil {
		return err
	}
	return a.withLock(func() error { return action(name) })
}

func (t agentTemplate) stateHome() (string, error) {
	if home := os.Getenv(t.homeEnv()); home != "" {
		return filepath.Abs(home)
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		// Retain the Bash CLI's ~/.config location on macOS as well.
		dir = filepath.Join(home, ".config")
	}
	return filepath.Abs(filepath.Join(dir, t.cli()))
}

func runCommand(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

func (a app) withContext(ctx context.Context) *app {
	a.ctx = ctx
	return &a
}

func (a *app) output(name string, args ...string) ([]byte, error) {
	var out, stderr bytes.Buffer
	err := a.runCommand(a.ctx, nil, &out, &stderr, name, args...)
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return out.Bytes(), fmt.Errorf("%s: %w: %s", name, err, detail)
		}
		return out.Bytes(), fmt.Errorf("%s: %w", name, err)
	}
	return out.Bytes(), nil
}

func (a *app) command(name string, args ...string) error {
	if err := a.runCommand(a.ctx, a.in, a.out, a.err, name, args...); err != nil {
		return fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return nil
}

func (a *app) sbx(args ...string) error {
	return a.command("sbx", append([]string{"--no-input"}, args...)...)
}

func (a *app) sbxOutput(args ...string) ([]byte, error) {
	return a.output("sbx", append([]string{"--no-input"}, args...)...)
}

func guestCommand(name string, args ...string) []string {
	return append([]string{"exec", name, "--"}, args...)
}

func (a *app) git(repo string, args ...string) error {
	return a.command("git", append([]string{"-C", repo}, args...)...)
}

func (a *app) gitOutput(repo string, args ...string) ([]byte, error) {
	return a.output("git", append([]string{"-C", repo}, args...)...)
}

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.out, "\n== "+format+"\n", args...)
}

func (a *app) info(format string, args ...any) {
	fmt.Fprintf(a.out, "   "+format+"\n", args...)
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.err, "WARN: "+format+"\n", args...)
}

func (a *app) show(output []byte) {
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line != "" {
			a.info("%s", line)
		}
	}
}
