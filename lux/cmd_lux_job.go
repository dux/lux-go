package lux

import (
	"context"
	"encoding/json"
	"os"
)

func jobCommand() Command {
	return Command{Name: "job", Summary: "runs a job now, in the foreground", Args: "<name> [json opts]",
		Run: func(ctx context.Context, app *App, a Args) error {
			var opts any
			if a.Arg(1) != "" {
				opts = json.RawMessage(a.Arg(1))
			}
			_, err := app.runJobNow(ctx, a.Arg(0), opts, os.Stdout)
			return err
		}}
}
