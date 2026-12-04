// Package pisbx implements the pi-sbx host CLI.
package pisbx

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const help = `pi-sbx — run pi inside Docker Sandboxes, talking only to host LM Studio.

  pi-sbx setup [--check] [--set-preset deny-all]
  pi-sbx build
  pi-sbx verify [--keep]
  pi-sbx                      fresh sandbox, then pi
  pi-sbx run [--name NAME]    fresh sandbox, then pi
  pi-sbx attach NAME
  pi-sbx ls
  pi-sbx collect NAME [--base REF] [--since SHA] [--patch]
  pi-sbx sync NAME --from HOST_BRANCH
  pi-sbx import NAME --sha SHA --into HOST_BRANCH
  pi-sbx stop NAME
  pi-sbx rm NAME [--preserve | --discard]
  pi-sbx update

Run setup before sandbox operations. The config.env file lives in
$PI_SBX_HOME, $XDG_CONFIG_HOME/pi-sbx, or ~/.config/pi-sbx, in that order.

pi-sbx run uses the Git checkout containing the working directory.
pi-sbx attach uses the checkout recorded when the sandbox was created.
`

type commandRunner func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error

type app struct {
	ctx        context.Context
	home       string
	in         io.Reader
	out, err   io.Writer
	terminal   bool
	runCommand commandRunner
}

// Run executes one invocation of pi-sbx.
func Run(ctx context.Context, args []string, in, out, stderr *os.File) error {
	a := app{
		ctx: ctx, in: in, out: out, err: stderr,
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
		fmt.Fprint(a.out, help)
		return nil
	}
	switch command {
	case "setup", "build", "verify", "run", "attach", "collect", "sync", "import", "ls", "stop", "rm", "update":
	default:
		return fmt.Errorf("unknown command: %s (try: pi-sbx help)", command)
	}

	if a.home == "" {
		var err error
		a.home, err = stateHome()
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
				name, err = oneName("attach", args)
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
			return errors.New("refusing to start pi without a terminal")
		}
		defer session.Close()
		a.say("starting pi in %s", name)
		return a.sbx(append([]string{"exec", "-it", name, "--"}, sessionArgs(record["port"], record["repo"], "pi")...)...)
	case "collect", "sync", "import":
		return a.reviewCommand(command, args)
	case "stop":
		name, err := oneName(command, args)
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
		name, mode, err := removeOptions(args)
		if err != nil {
			return err
		}
		return a.withLock(func() error { return a.remove(name, mode) })
	case "verify":
		if len(args) > 1 || len(args) == 1 && args[0] != "--keep" {
			return errors.New("usage: pi-sbx verify [--keep]")
		}
		return a.withLock(func() error { return a.verify(len(args) == 1) })
	default:
		if len(args) != 0 {
			return fmt.Errorf("usage: pi-sbx %s", command)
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
	panic("unhandled pi-sbx command")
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
		return fmt.Errorf("usage: pi-sbx %s NAME %s", command, usage)
	}
	name, err := oneName(command, args[:1])
	if err != nil {
		return err
	}
	return a.withLock(func() error { return action(name) })
}

func stateHome() (string, error) {
	if home := os.Getenv("PI_SBX_HOME"); home != "" {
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
	return filepath.Abs(filepath.Join(dir, "pi-sbx"))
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
