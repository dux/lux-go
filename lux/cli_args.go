package lux

import (
	"errors"
	"fmt"
	"strings"
)

// Args are a command's parsed arguments: the options it declares, with their defaults, and the
// positional rest. Options may come anywhere after the command; after "--" every argument is
// positional.
type Args struct {
	usage string
	pos   []string
	vals  map[string]string
	flags map[string]bool
}

// Pos is the positional arguments.
func (a Args) Pos() []string { return a.pos }

// Arg is the i-th positional argument, "" when there are fewer.
func (a Args) Arg(i int) string {
	if i < len(a.pos) {
		return a.pos[i]
	}
	return ""
}

// String is the value of a value option, its Default when not given.
func (a Args) String(name string) string {
	v, ok := a.vals[name]
	if !ok {
		panic(fmt.Sprintf("lux: command has no value option --%s", name))
	}
	return v
}

// Bool reports whether a flag was given.
func (a Args) Bool(name string) bool {
	v, ok := a.flags[name]
	if !ok {
		panic(fmt.Sprintf("lux: command has no flag --%s", name))
	}
	return v
}

// Usage is the error a command returns for wrong arguments: its usage line.
func (a Args) Usage() error { return errors.New("usage: " + a.usage) }

// parseArgs parses raw for cmd; help reports a --help (or -h) before "--".
func parseArgs(cmd Command, path string, raw []string) (a Args, help bool, err error) {
	a = Args{usage: usageLine(cmd, path), vals: map[string]string{}, flags: map[string]bool{}}
	opts := map[string]Opt{}
	for _, o := range cmd.Opts {
		opts[o.Name] = o
		if o.Value == "" {
			a.flags[o.Name] = false
		} else {
			a.vals[o.Name] = o.Default
		}
	}
	for i := 0; i < len(raw); i++ {
		arg := raw[i]
		switch {
		case arg == "--":
			a.pos = append(a.pos, raw[i+1:]...)
			return a, false, nil
		case arg == "-h" || arg == "--help":
			return a, true, nil
		case !strings.HasPrefix(arg, "--"):
			a.pos = append(a.pos, arg)
			continue
		}
		name, val, hasVal := strings.Cut(arg[2:], "=")
		o, ok := opts[name]
		switch {
		case !ok:
			return a, false, fmt.Errorf("unknown option --%s\n%w", name, a.Usage())
		case o.Value == "" && hasVal:
			return a, false, fmt.Errorf("--%s takes no value\n%w", name, a.Usage())
		case o.Value == "":
			a.flags[name] = true
		case !hasVal && i+1 == len(raw):
			return a, false, fmt.Errorf("--%s needs a value (%s)\n%w", name, o.Value, a.Usage())
		case !hasVal:
			i++
			a.vals[name] = raw[i]
		default:
			a.vals[name] = val
		}
	}
	for _, o := range cmd.Opts {
		if o.Required && a.vals[o.Name] == "" {
			return a, false, fmt.Errorf("--%s is required\n%w", o.Name, a.Usage())
		}
	}
	return a, false, nil
}

// usageLine is how a command is run: "bin/app lux profile [METHOD] PATH [--as EMAIL] [--json]".
func usageLine(cmd Command, path string) string {
	line := "bin/app " + path
	if cmd.Sub != nil {
		line += " <command>"
	}
	return strings.TrimSpace(line + " " + usageTail(cmd))
}

// usageTail is the arguments and options of a command as help shows them.
func usageTail(cmd Command) string {
	var parts []string
	if cmd.Args != "" {
		parts = append(parts, cmd.Args)
	}
	for _, o := range cmd.Opts {
		switch {
		case o.Value == "":
			parts = append(parts, "[--"+o.Name+"]")
		case o.Required:
			parts = append(parts, "--"+o.Name+" "+o.Value)
		default:
			parts = append(parts, "[--"+o.Name+" "+o.Value+"]")
		}
	}
	return strings.Join(parts, " ")
}
