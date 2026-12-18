package lux

import (
	"context"
	"os"
)

func profileCommand() Command {
	return Command{Name: "profile", Args: "[METHOD] PATH [JSON body]",
		Summary: "profiles a request in development: the SQL by shape, cache hits and misses, views",
		Opts: []Opt{
			{Name: "as", Value: "EMAIL", Summary: "runs the request signed in as this user"},
			{Name: "explain", Summary: "adds EXPLAIN ANALYZE of each query shape"},
			{Name: "json", Summary: "prints the report as JSON"},
		},
		Run: func(ctx context.Context, app *App, a Args) error { return runProfile(ctx, app, a, os.Stdout) }}
}
