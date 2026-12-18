package lux

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
)

// scriptDir holds the app's script commands: bin/app <name> runs bin/app.d/<name> (the bin/app
// shell script does, before Go starts), so a build runs before the binary exists.
const scriptDir = "bin/app.d"

// scriptCommands lists the executables of scriptDir as commands, the second line of each file
// (its "# description") as the summary. No folder, no scripts.
func scriptCommands() ([]Command, error) {
	entries, err := os.ReadDir(scriptDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Command
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		summary, err := scriptSummary(filepath.Join(scriptDir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, Command{Name: e.Name(), Summary: summary})
	}
	return out, nil
}

// scriptSummary is the second line of a script without its comment marker.
func scriptSummary(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		if n == 2 {
			line := strings.TrimSpace(sc.Text())
			for _, marker := range []string{"#", "//"} {
				line = strings.TrimSpace(strings.TrimPrefix(line, marker))
			}
			return line, nil
		}
	}
	return "", sc.Err()
}

// printHelp is bin/app help: every command as it is run, subcommands included, then the scripts.
func printHelp(out io.Writer, cmds, scripts []Command) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "commands:")
	for _, c := range cmds {
		listCommand(w, c, "bin/app "+c.Name, "  ")
	}
	fmt.Fprintf(w, "  bin/app help\tlists the commands (bin/app alone does too)\n")
	if len(scripts) > 0 {
		fmt.Fprintf(w, "scripts (%s):\n", scriptDir)
		for _, s := range scripts {
			fmt.Fprintf(w, "  bin/app %s\t%s\n", s.Name, s.Summary)
		}
	}
	fmt.Fprintf(w, "bin/app <command> --help shows a command's options\n")
	return w.Flush()
}

// listCommand writes c as label, its arguments and its summary; a group's subcommands follow on
// their own lines, indented under it.
func listCommand(w io.Writer, c Command, label, indent string) {
	if c.Sub == nil {
		fmt.Fprintf(w, "%s%s\t%s\n", indent, strings.TrimSpace(label+" "+usageTail(c)), c.Summary)
		return
	}
	fmt.Fprintf(w, "%s%s\t%s\n", indent, label, c.Summary)
	for _, s := range c.Sub {
		listCommand(w, s, s.Name, indent+"  ")
	}
}

// printCommandHelp is bin/app <command> --help: its usage, summary and options, or for a group
// its subcommands.
func printCommandHelp(out io.Writer, c Command, path string) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "usage: %s\n", usageLine(c, path))
	if c.Summary != "" {
		fmt.Fprintln(w, c.Summary)
	}
	if c.Sub != nil {
		fmt.Fprintln(w, "\ncommands:")
		for _, s := range c.Sub {
			listCommand(w, s, s.Name, "  ")
		}
	}
	if len(c.Opts) > 0 {
		fmt.Fprintln(w, "\noptions:")
		for _, o := range c.Opts {
			name := "--" + o.Name
			if o.Value != "" {
				name += " " + o.Value
			}
			line := o.Summary
			if o.Default != "" {
				line += " (default " + o.Default + ")"
			}
			if o.Required {
				line += " (required)"
			}
			fmt.Fprintf(w, "  %s\t%s\n", name, line)
		}
	}
	return w.Flush()
}
