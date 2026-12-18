package lux

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
		head, err := scriptHead(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, Command{Name: e.Name(), Summary: head.summary})
	}
	return out, nil
}

// scriptUsage matches a "# usage: ..." line of a script's head.
var scriptUsage = regexp.MustCompile(`^(?:#|//)\s*[Uu]sage:\s*(.*)$`)

type scriptHeader struct {
	summary string   // line 2 without its comment marker
	usage   []string // the "# usage:" lines among lines 3 to 20
}

// scriptHead reads the head of bin/app.d/<name>.
func scriptHead(name string) (scriptHeader, error) {
	var h scriptHeader
	f, err := os.Open(filepath.Join(scriptDir, name))
	if err != nil {
		return h, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; n <= 20 && sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		switch {
		case n == 2:
			for _, marker := range []string{"#", "//"} {
				line = strings.TrimSpace(strings.TrimPrefix(line, marker))
			}
			h.summary = line
		case n > 2:
			if m := scriptUsage.FindStringSubmatch(line); m != nil {
				h.usage = append(h.usage, "usage: "+m[1])
			}
		}
	}
	return h, sc.Err()
}

// printScriptHelp is bin/app <script> --help (and bin/app help <script>): its summary and usage
// lines. The bin/app shell script answers the same before Go starts; this is the binary's answer.
func printScriptHelp(out io.Writer, s Command) error {
	h, err := scriptHead(s.Name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, strings.Join(append([]string{h.summary}, h.usage...), "\n")+"\n")
	return err
}

// helpRow is one line of help: a label and its summary, aligned; no summary is a heading.
type helpRow struct{ label, summary string }

// helpLabelMax is the widest label kept on the summary's line; a longer one puts its summary on
// the next line, so one long command does not push every summary to the right.
const helpLabelMax = 44

func writeRows(out io.Writer, rows []helpRow) error {
	width := 0
	for _, r := range rows {
		if r.summary != "" && len(r.label) <= helpLabelMax {
			width = max(width, len(r.label))
		}
	}
	var b strings.Builder
	for _, r := range rows {
		switch {
		case r.summary == "":
			b.WriteString(r.label + "\n")
		case len(r.label) > width:
			b.WriteString(r.label + "\n" + strings.Repeat(" ", width+2) + r.summary + "\n")
		default:
			fmt.Fprintf(&b, "%-*s  %s\n", width, r.label, r.summary)
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// printHelp is bin/app help: every command with its arguments and required options (the rest
// is [options], see --help), groups with their subcommands indented under them, then the scripts.
func printHelp(out io.Writer, cmds, scripts []Command) error {
	rows := []helpRow{{label: "commands:"}}
	for _, c := range cmds {
		rows = appendCommand(rows, c, "bin/app "+c.Name, "  ")
	}
	rows = append(rows, helpRow{"  bin/app help [command]", "lists the commands, or shows one (bin/app alone lists them too)"})
	if len(scripts) > 0 {
		rows = append(rows, helpRow{label: "scripts (" + scriptDir + "):"})
		for _, s := range scripts {
			rows = append(rows, helpRow{"  bin/app " + s.Name, s.Summary})
		}
	}
	rows = append(rows, helpRow{label: "bin/app <command> --help shows a command's options and usage"})
	return writeRows(out, rows)
}

// appendCommand adds c as label and its brief usage; a group adds its subcommands indented.
func appendCommand(rows []helpRow, c Command, label, indent string) []helpRow {
	if c.Sub == nil {
		return append(rows, helpRow{indent + strings.TrimSpace(label+" "+briefTail(c)), c.Summary})
	}
	rows = append(rows, helpRow{indent + label, c.Summary})
	for _, s := range c.Sub {
		rows = appendCommand(rows, s, s.Name, indent+"  ")
	}
	return rows
}

// briefTail is the arguments and required options of a command, with [options] for the others.
func briefTail(c Command) string {
	parts := []string{}
	if c.Args != "" {
		parts = append(parts, c.Args)
	}
	optional := false
	for _, o := range c.Opts {
		if o.Required {
			parts = append(parts, "--"+o.Name+" "+o.Value)
		} else {
			optional = true
		}
	}
	if optional {
		parts = append(parts, "[options]")
	}
	return strings.Join(parts, " ")
}

// printCommandHelp is bin/app <command> --help: its usage, summary and options, or for a group
// its subcommands.
func printCommandHelp(out io.Writer, c Command, path string) error {
	rows := []helpRow{{label: "usage: " + usageLine(c, path)}}
	if c.Summary != "" {
		rows = append(rows, helpRow{label: c.Summary})
	}
	if c.Sub != nil {
		rows = append(rows, helpRow{label: "\ncommands:"})
		for _, s := range c.Sub {
			rows = appendCommand(rows, s, s.Name, "  ")
		}
	}
	if len(c.Opts) > 0 {
		rows = append(rows, helpRow{label: "\noptions:"})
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
			rows = append(rows, helpRow{"  " + name, strings.TrimSpace(line)})
		}
	}
	return writeRows(out, rows)
}
