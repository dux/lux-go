package lux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"text/tabwriter"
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

// Command is an app command Main runs as `bin/app <name> [args]`.
type Command struct {
	Name    string
	Summary string // one line for help
	Run     func(ctx context.Context, app *App, args []string) error
}

var builtinCommands = []Command{
	{Name: "serve", Summary: "serves until SIGINT or SIGTERM (the default command)",
		Run: func(_ context.Context, app *App, _ []string) error { return app.Run() }},
	{Name: "migrate", Summary: "migrates the schema, then runs the OnMigrate steps",
		Run: func(ctx context.Context, app *App, _ []string) error { return app.Migrate(ctx) }},
	{Name: "seed", Summary: "migrates, then seeds development data (refused in production)",
		Run: func(ctx context.Context, app *App, _ []string) error {
			if err := app.Migrate(ctx); err != nil {
				return err
			}
			return app.Seed(ctx)
		}},
}

// Main is an app's main: it runs the command named by the first argument (serve when none) on
// the app boot builds, then exits 1 on an error. The commands are serve, migrate, seed, help and
// cmds. It loads .env first and refuses to start without LUX_ENV, because LoadConfig falls back
// to development (dev sign-in, open trust) and a server whose .env lost it must not start so.
func Main(boot func() (*App, error), cmds ...Command) {
	name, args := "serve", os.Args[1:]
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	if err := runCommand(name, args, boot, cmds, os.Stdout); err != nil {
		slog.Error("lux: "+name, "err", err)
		os.Exit(1)
	}
}

func runCommand(name string, args []string, boot func() (*App, error), cmds []Command, out io.Writer) error {
	all := append(slices.Clone(builtinCommands), cmds...)
	for i, c := range all {
		if c.Name == "help" || slices.ContainsFunc(all[:i], func(o Command) bool { return o.Name == c.Name }) {
			return fmt.Errorf("command %q is defined twice", c.Name)
		}
	}
	if name == "help" {
		return printCommands(out, all)
	}
	i := slices.IndexFunc(all, func(c Command) bool { return c.Name == name })
	if i < 0 {
		return fmt.Errorf("unknown command %q, see bin/app help", name)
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
	return all[i].Run(ctx, app, args)
}

// printCommands lists each command as it is run, through bin/app.
func printCommands(out io.Writer, cmds []Command) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "commands:")
	for _, c := range cmds {
		name := c.Name
		if name == "serve" {
			name = "[serve]"
		}
		fmt.Fprintf(w, "  bin/app %s\t%s\n", name, c.Summary)
	}
	fmt.Fprintf(w, "  bin/app help\tlists the commands\n")
	return w.Flush()
}
