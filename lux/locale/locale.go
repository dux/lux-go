// Package locale reads translation files grouped by topic, <dir>/<topic>/<lang>.txt or
// <dir>/<topic>/<lang>.yaml, and looks "<topic>.<key>" up with a fallback to the default
// language. It needs no lux App: a CLI or another Go app can use it as is.
//
//	cat := locale.New("config/locales", "en", false)
//	cat.T("hr", "promo.hero", "name", "Ana")
package locale

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// exts are the file formats, by extension; the index is the slot of its mtime in a stamp.
var exts = []string{".txt", ".yaml"}

// Catalog is one locale dir. Without reload it reads every file once (Load) and never again, so
// files replaced under a running process are not mixed in; with reload it re-reads a file when its
// mtime changes.
type Catalog struct {
	dir, def string
	reload   bool

	once    sync.Once
	loadErr error
	boot    map[string]map[string]string // "<topic>/<lang>" -> keys, without reload

	mu    sync.Mutex
	files map[string]file // "<topic>/<lang>", with reload
}

type file struct {
	stamp [2]time.Time      // mtimes of the .txt and the .yaml, zero when missing
	keys  map[string]string // nil when missing or broken
}

// New is the catalog of dir with def as the default language; reload is for development.
func New(dir, def string, reload bool) *Catalog {
	return &Catalog{dir: dir, def: def, reload: reload}
}

// Load reads and checks every file, once, and returns the first error: a file that does not parse,
// or a topic with both <lang>.txt and <lang>.yaml. A missing dir has no translations.
func (l *Catalog) Load() error {
	l.once.Do(func() { l.boot, l.loadErr = l.readAll() })
	return l.loadErr
}

func (l *Catalog) readAll() (map[string]map[string]string, error) {
	topics, err := os.ReadDir(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, topic := range topics {
		if !topic.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(l.dir, topic.Name()))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			ext := filepath.Ext(f.Name())
			lang := strings.TrimSuffix(f.Name(), ext)
			id := topic.Name() + "/" + lang
			if _, seen := out[id]; seen || f.IsDir() || !slices.Contains(exts, ext) {
				continue
			}
			paths, _ := l.source(topic.Name(), lang)
			if out[id], err = parse(paths); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// source is the files of topic in lang that exist, and their mtimes.
func (l *Catalog) source(topic, lang string) (paths []string, stamp [2]time.Time) {
	for i, ext := range exts {
		path := filepath.Join(l.dir, topic, lang+ext)
		if info, err := os.Stat(path); err == nil {
			paths, stamp[i] = append(paths, path), info.ModTime()
		}
	}
	return paths, stamp
}

// parse reads the one file of a topic in a language: nil keys when there is none, an error when
// both formats exist.
func parse(paths []string) (map[string]string, error) {
	switch len(paths) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("locale: %s and %s both exist, keep one", paths[0], paths[1])
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		return nil, err
	}
	parser := parseYAML
	if filepath.Ext(paths[0]) == ".txt" {
		parser = func(data []byte) (map[string]string, error) { return parseText(string(data)) }
	}
	keys, err := parser(data)
	if err != nil {
		return nil, fmt.Errorf("locale: %s: %w", paths[0], err)
	}
	return keys, nil
}

// keys is the table of topic in lang, nil when it has none. With reload a broken file is logged
// once per change and has no keys, so its lookups show the [key] marker. A topic or language that
// is not a plain name (empty, or with a dot or a slash) has none: it may come from a request path.
func (l *Catalog) keys(topic, lang string) map[string]string {
	if !plainName(topic) || !plainName(lang) {
		return nil
	}
	id := topic + "/" + lang
	if !l.reload {
		if l.Load() != nil {
			return nil
		}
		return l.boot[id]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	paths, stamp := l.source(topic, lang)
	f, ok := l.files[id]
	if !ok || f.stamp != stamp {
		f = file{stamp: stamp}
		var err error
		if f.keys, err = parse(paths); err != nil {
			slog.Error(err.Error())
		}
		if l.files == nil {
			l.files = map[string]file{}
		}
		l.files[id] = f
	}
	return f.keys
}

// T translates "<topic>.<key>" from <topic>/<lang>, then from the default language's file, then
// the "fallback" arg, else returns "[key]". args are name, value pairs: each %{name} is replaced
// by the value, the fallback included, in one pass, so a value is never filled in again.
func (l *Catalog) T(lang, key string, args ...any) string {
	val, found := "", false
	if topic, sub, ok := strings.Cut(key, "."); ok && topic != "" && sub != "" {
		val, found = l.keys(topic, lang)[sub]
		if !found && lang != l.def {
			val, found = l.keys(topic, l.def)[sub]
		}
	}
	for i := 0; !found && i+1 < len(args); i += 2 {
		if args[i] == "fallback" {
			val, found = fmt.Sprint(args[i+1]), true
		}
	}
	if !found {
		return "[" + key + "]"
	}
	if len(args) < 2 || !strings.Contains(val, "%{") {
		return val
	}
	return placeholder.ReplaceAllStringFunc(val, func(m string) string {
		name := m[2 : len(m)-1]
		for i := 0; i+1 < len(args); i += 2 {
			if name != "fallback" && fmt.Sprint(args[i]) == name {
				return fmt.Sprint(args[i+1])
			}
		}
		return m
	})
}

// placeholder is a %{name} in a value.
var placeholder = regexp.MustCompile(`%\{[^}]+\}`)

// Check reads every file of dir once and returns one error listing each problem: a file that does
// not parse, a topic without a file for a language other topics have or for one of langs (an
// app's locale.available, so a language with no file anywhere is caught too), and the keys one
// language of a topic lacks while another has them. A dir with no translations is an error too.
func Check(dir string, langs ...string) error {
	l := New(dir, "", false)
	if err := l.Load(); err != nil {
		return err
	}
	if len(l.boot) == 0 {
		return fmt.Errorf("locale: %s has no translations", dir)
	}
	topics, seen := map[string]bool{}, map[string]bool{}
	for _, lang := range langs {
		seen[lang] = true
	}
	for id := range l.boot {
		topic, lang, _ := strings.Cut(id, "/")
		topics[topic], seen[lang] = true, true
	}
	var problems []string
	for _, topic := range slices.Sorted(maps.Keys(topics)) {
		all := map[string]bool{}
		for lang := range seen {
			for key := range l.boot[topic+"/"+lang] {
				all[key] = true
			}
		}
		for _, lang := range slices.Sorted(maps.Keys(seen)) {
			keys, ok := l.boot[topic+"/"+lang]
			if !ok {
				problems = append(problems, topic+"/"+lang+": no file")
				continue
			}
			var missing []string
			for _, key := range slices.Sorted(maps.Keys(all)) {
				if _, has := keys[key]; !has {
					missing = append(missing, key)
				}
			}
			if len(missing) > 0 {
				problems = append(problems, topic+"/"+lang+" lacks "+strings.Join(missing, ", "))
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("locale: %s:\n  %s", dir, strings.Join(problems, "\n  "))
	}
	return nil
}

// Topic is every key T finds in topic for lang: the default language's keys overlaid by lang's
// own, in a new map, nil when there are none. It is the table a client translates from.
func (l *Catalog) Topic(topic, lang string) map[string]string {
	out := map[string]string{}
	if lang != l.def {
		maps.Copy(out, l.keys(topic, l.def))
	}
	maps.Copy(out, l.keys(topic, lang))
	if len(out) == 0 {
		return nil
	}
	return out
}

func plainName(name string) bool {
	return name != "" && !strings.ContainsAny(name, `./\`)
}

// Keys is the sorted keys of topic in lang from its own file, without the default language's,
// nil when it has none: for a check that every language ships the same keys.
func (l *Catalog) Keys(topic, lang string) []string {
	return slices.Sorted(maps.Keys(l.keys(topic, lang)))
}

// parseText reads the lux-fw format: one "key value" per line, split at the first space or tab
// (that one separator dropped, the rest of the value kept as is); a line with only a key has the
// value "". Blank lines and lines starting with # are skipped. A key ending in ":" is the old
// "key: value" form and an error, so a file left unmigrated does not silently lose its keys.
func parseText(text string) (map[string]string, error) {
	out := map[string]string{}
	n := 0
	for line := range strings.Lines(text) {
		n++
		line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), " \t")
		if line == "" || line[0] == '#' {
			continue
		}
		key, value := line, ""
		if i := strings.IndexAny(line, " \t"); i >= 0 {
			key, value = line[:i], line[i+1:]
		}
		if strings.HasSuffix(key, ":") {
			return nil, fmt.Errorf("line %d: key %q ends with \":\", write \"key value\"", n, key)
		}
		out[key] = value
	}
	return out, nil
}

// parseYAML reads a map of keys, nested maps flattened to dotted keys. Values are the text as
// written (1.0 stays "1.0", yes stays "yes"), null and empty values are "".
func parseYAML(data []byte) (map[string]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	out := map[string]string{}
	if len(doc.Content) == 0 {
		return out, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the file must be a map of keys", root.Line)
	}
	return out, flatten(out, "", root)
}

func flatten(out map[string]string, key string, n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag == "!!merge" {
				return fmt.Errorf("line %d: a key must be plain text, merge keys are not supported", k.Line)
			}
			sub := k.Value
			if key != "" {
				sub = key + "." + sub
			}
			if err := flatten(out, sub, n.Content[i+1]); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if _, dup := out[key]; dup {
			return fmt.Errorf("line %d: %s is defined twice", n.Line, key)
		}
		if n.Tag == "!!null" {
			out[key] = ""
		} else {
			out[key] = n.Value
		}
	default:
		return fmt.Errorf("line %d: %s must be text or a map, not a list", n.Line, key)
	}
	return nil
}
