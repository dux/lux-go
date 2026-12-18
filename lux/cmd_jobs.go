package lux

import (
	"context"
	"os"
)

func jobsCommand() Command {
	return Command{Name: "jobs", Summary: "lists the background jobs with their status, last and next run",
		Run: func(ctx context.Context, app *App, _ Args) error { return app.printJobs(ctx, os.Stdout) }}
}
