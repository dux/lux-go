package lux

import "context"

func migrateCommand() Command {
	return Command{Name: "migrate", Summary: "migrates the schema, then runs the OnMigrate steps",
		Run: func(ctx context.Context, app *App, _ Args) error { return app.Migrate(ctx) }}
}
