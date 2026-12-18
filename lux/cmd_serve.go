package lux

import "context"

func serveCommand() Command {
	return Command{Name: "serve", Summary: "serves until SIGINT or SIGTERM",
		Run: func(_ context.Context, app *App, _ Args) error { return app.Run() }}
}
