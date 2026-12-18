package lux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
)

// Hook is an app step lux runs on a ready app: OnMigrate, OnSeed, OnServe.
type Hook func(ctx context.Context, app *App) error

// OnMigrate adds a step Migrate runs after the schema, in the order added: rows the app needs
// and data fixes. It runs on every migrate, so it must be idempotent.
func (a *App) OnMigrate(fn Hook) { a.onMigrate = append(a.onMigrate, fn) }

// OnSeed adds a step Seed runs: development demo data.
func (a *App) OnSeed(fn Hook) { a.onSeed = append(a.onSeed, fn) }

// OnServe adds a step Run runs after migrating, before it listens: background loops start
// here. ctx ends when the server shuts down.
func (a *App) OnServe(fn Hook) { a.onServe = append(a.onServe, fn) }

// Seed runs the OnSeed steps; refused in production.
func (a *App) Seed(ctx context.Context) error {
	if !a.Config.Dev() {
		return fmt.Errorf("seed: refused in %s, it is for development and test only", a.Config.Env)
	}
	return a.runHooks(ctx, a.onSeed)
}

func (a *App) runHooks(ctx context.Context, hooks []Hook) error {
	for _, fn := range hooks {
		if err := fn(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// Command is an app command Main runs as `bin/app <name> [args]`, each in its own cmd_<name>.go.
// A command with Sub is a group: `bin/app <name> <sub> [args]` runs a subcommand, and the group
// has no Run. Options are parsed and checked, and --help answered, before the app boots.
type Command struct {
	Name    string
	Summary string    // one line for help
	Args    string    // the positional arguments as help shows them: "<name> [json opts]"
	Opts    []Opt     // the --options it takes
	Sub     []Command // the subcommands of a group
	Run     func(ctx context.Context, app *App, args Args) error
}

// Opt is one --name option of a command: a flag when Value is empty, else it takes a value
// (--name v or --name=v) that help shows as Value.
type Opt struct {
	Name     string
	Value    string // the placeholder of the value in help ("EMAIL"); empty for a flag
	Default  string // the value when the option is not given
	Required bool   // a value option the command refuses to run without (no Default)
	Summary  string
}

func builtinCommands() []Command {
	return []Command{serveCommand(), migrateCommand(), seedCommand(), luxCommand()}
}

// Main is an app's main: it runs the command named by the first argument (help when none) on
// the app boot builds. A wrong invocation prints its error and usage and exits 2, any other
// error prints and exits 1. The commands are the built-in ones, help and cmds. It loads .env
// first and refuses to start without LUX_ENV, because LoadConfig falls back to development (dev
// sign-in, open trust) and a server whose .env lost it must not start so.
func Main(boot func() (*App, error), cmds ...Command) {
	name, args := "help", os.Args[1:]
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	if err := runCommand(name, args, boot, cmds, os.Stdout); err != nil {
		var usage *usageError
		if errors.As(err, &usage) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// usageError is a wrong invocation (unknown command or option, missing argument): Main prints
// it as is and exits 2.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

func runCommand(name string, args []string, boot func() (*App, error), cmds []Command, out io.Writer) error {
	all := append(builtinCommands(), cmds...)
	scripts, err := scriptCommands()
	if err != nil {
		return err
	}
	if err := checkCommands(all, scripts); err != nil {
		return err
	}
	if name == "-h" || name == "--help" || name == "help" && len(args) == 0 {
		return printHelp(out, all, scripts)
	}
	if name == "help" { // bin/app help <command> is bin/app <command> --help
		name, args = args[0], append(args[1:], "--help")
	}
	if i := slices.IndexFunc(scripts, func(s Command) bool { return s.Name == name }); i >= 0 {
		if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
			return printScriptHelp(out, scripts[i])
		}
		return usagef("%s is the script %s/%s, run it as bin/app %s", name, scriptDir, name, name)
	}
	cmd, path, parsed, help, err := prepareCommand(all, name, args)
	if err != nil || help {
		if help {
			return printCommandHelp(out, cmd, path)
		}
		return err
	}
	if err := LoadDotEnv(); err != nil {
		return err
	}
	if os.Getenv("LUX_ENV") == "" {
		return errors.New("LUX_ENV is not set: LUX_ENV=production on a server, development locally")
	}
	app, err := boot()
	if err != nil {
		return err
	}
	// Run closes the app on shutdown
	if name != "serve" {
		defer app.Close()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmd.Run(ctx, app, parsed)
}

// prepareCommand resolves name and args to a command and parses its arguments; help is true for
// a --help and for a group given no subcommand, whose help is the answer.
func prepareCommand(cmds []Command, name string, args []string) (cmd Command, path string, parsed Args, help bool, err error) {
	cmd, path, rest, err := findCommand(cmds, name, args)
	if err != nil {
		return cmd, path, parsed, false, err
	}
	if cmd.Sub != nil {
		return cmd, path, parsed, true, nil
	}
	parsed, help, err = parseArgs(cmd, path, rest)
	return cmd, path, parsed, help, err
}

// ParseArgs parses args for cmd as bin/app does (options, their checks, the positional count),
// for a test of a command's Run; --help is an error here.
func ParseArgs(cmd Command, args ...string) (Args, error) {
	a, help, err := parseArgs(cmd, cmd.Name, args)
	if err == nil && help {
		err = errors.New("--help is not a run")
	}
	return a, err
}

// RunCommand runs cmd on app with args as bin/app does once the app is booted, a group walking
// to its subcommand: for a test of an app's command.
func RunCommand(ctx context.Context, app *App, cmd Command, args ...string) error {
	if err := checkCommand(cmd, cmd.Name); err != nil {
		return err
	}
	c, path, parsed, help, err := prepareCommand([]Command{cmd}, cmd.Name, args)
	if err != nil {
		return err
	}
	if help {
		return &usageError{"usage: " + usageLine(c, path)}
	}
	return c.Run(ctx, app, parsed)
}

// findCommand walks name and the leading args down the groups to a command: the command, its
// path ("rule lint") and the args left for it. A group without a known subcommand is returned
// as is, for its help.
func findCommand(cmds []Command, name string, args []string) (Command, string, []string, error) {
	i := slices.IndexFunc(cmds, func(c Command) bool { return c.Name == name })
	if i < 0 {
		return Command{}, "", nil, usagef("unknown command %q, see bin/app help", name)
	}
	cmd, path := cmds[i], name
	for cmd.Sub != nil && len(args) > 0 {
		j := slices.IndexFunc(cmd.Sub, func(c Command) bool { return c.Name == args[0] })
		if j < 0 {
			if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
				break
			}
			return Command{}, "", nil, usagef("unknown command %q, see bin/app %s --help", path+" "+args[0], path)
		}
		cmd, path, args = cmd.Sub[j], path+" "+args[0], args[1:]
	}
	return cmd, path, args, nil
}

// checkCommands refuses a name defined twice (scripts included), help, and a command that is
// both a group and runnable, or neither.
func checkCommands(cmds, scripts []Command) error {
	names := map[string]bool{"help": true}
	for _, s := range scripts {
		names[s.Name] = true
	}
	for _, c := range cmds {
		if names[c.Name] {
			return fmt.Errorf("command %q is defined twice", c.Name)
		}
		names[c.Name] = true
		if err := checkCommand(c, c.Name); err != nil {
			return err
		}
	}
	return nil
}

func checkCommand(c Command, path string) error {
	if (c.Sub == nil) == (c.Run == nil) {
		return fmt.Errorf("command %q needs either Run or Sub", path)
	}
	seen := map[string]bool{}
	for _, o := range c.Opts {
		if o.Name == "help" || seen[o.Name] {
			return fmt.Errorf("command %q: option --%s is defined twice", path, o.Name)
		}
		if o.Required && (o.Value == "" || o.Default != "") {
			return fmt.Errorf("command %q: option --%s is required, so it needs a Value and no Default", path, o.Name)
		}
		seen[o.Name] = true
	}
	if _, err := parseArgSpec(c.Args); err != nil {
		return fmt.Errorf("command %q: Args %q: %w", path, c.Args, err)
	}
	subs := map[string]bool{"help": true}
	for _, s := range c.Sub {
		if subs[s.Name] {
			return fmt.Errorf("command %q is defined twice", path+" "+s.Name)
		}
		subs[s.Name] = true
		if err := checkCommand(s, path+" "+s.Name); err != nil {
			return err
		}
	}
	return nil
}
