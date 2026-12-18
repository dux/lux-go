package lux

import "context"

func seedCommand() Command {
	return Command{Name: "seed", Summary: "migrates, then seeds development data (refused in production)",
		Run: func(ctx context.Context, app *App, _ Args) error {
			if err := app.Migrate(ctx); err != nil {
				return err
			}
			return app.Seed(ctx)
		}}
}
