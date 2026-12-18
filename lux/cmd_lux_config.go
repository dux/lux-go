package lux

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

func luxConfigCommand() Command {
	return Command{Name: "config", Args: "[KEY]",
		Summary: "prints the app's config as loaded for LUX_ENV, secrets masked; KEY picks a part (db, db.url)",
		Run:     func(_ context.Context, app *App, a Args) error { return app.printConfig(os.Stdout, a) }}
}

// printConfig writes the whole config struct LoadConfig filled (the app's, lux.Config inline), with
// the env overrides applied and every secret, password, token or key, and URL password, masked.
func (a *App) printConfig(out io.Writer, args Args) error {
	if len(args.Pos()) > 1 {
		return args.Usage()
	}
	var target any = a.Config
	if a.Config.full != nil {
		target = a.Config.full
	}
	data, err := yaml.Marshal(target)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	node := doc.Content[0]
	maskSecrets(node)
	if key := args.Arg(0); key != "" {
		for _, part := range strings.Split(key, ".") {
			node = mappingValue(node, part)
			if node == nil {
				return fmt.Errorf("config: no key %q", key)
			}
		}
	}
	fmt.Fprintf(out, "# LUX_ENV=%s\n", a.Config.Env)
	enc := yaml.NewEncoder(out)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return err
	}
	return enc.Close()
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

var secretWords = []string{"secret", "password", "passwd", "token", "key"}

// maskSecrets replaces the scalar values of secret keys with *** and the password of URLs with xxxxx.
func maskSecrets(n *yaml.Node) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, val := strings.ToLower(n.Content[i].Value), n.Content[i+1]
			if val.Kind == yaml.ScalarNode && val.Value != "" && val.Tag == "!!str" {
				for _, w := range secretWords {
					if strings.Contains(key, w) {
						val.Value = "***"
						break
					}
				}
			}
			maskSecrets(val)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			maskSecrets(c)
		}
	case yaml.ScalarNode:
		if u, err := url.Parse(n.Value); err == nil && u.User != nil {
			n.Value = u.Redacted() // the password as xxxxx
		}
	}
}
