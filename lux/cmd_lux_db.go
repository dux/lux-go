package lux

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"strings"
)

func luxDBCommand() Command {
	return Command{Name: "db", Args: "[psql args...]", Summary: "opens psql on the app's database (db.url)",
		Opts: []Opt{{Name: "sql", Value: "QUERY", Summary: "runs one query and exits"}},
		Run: func(_ context.Context, app *App, a Args) error {
			dsn, err := psqlURL(app.Config.DB.URL)
			if err != nil {
				return err
			}
			argv := []string{dsn}
			if q := a.String("sql"); q != "" {
				argv = append(argv, "-c", q)
			}
			// no CommandContext: Ctrl-C belongs to psql (it cancels its query), not to this process
			cmd := exec.Command("psql", append(argv, a.Pos()...)...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		}}
}

// psqlURL is db.url without the pgx pool parameters libpq refuses.
func psqlURL(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for key := range q {
		if strings.HasPrefix(key, "pool_") {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
