package code

// The app's background tasks, all of them in this file. Admins (admin_emails) see them, run them
// and read their output at /lux/tasks; each run's output also goes to log/tasks/<name>.log.

import (
	"time"

	"github.com/dux/lux-go/lux"
)

const purgeDoneAfter = 30 * 24 * time.Hour

type listSummaryParams struct {
	ListRef string `json:"list_ref"`
}

func registerTasks(app *lux.App) {
	lux.Task(app, lux.TaskSpec{Name: "purge-done", Summary: "deletes todos checked off more than 30 days ago", Schedule: "0 4 * * *"},
		func(c *lux.Ctx, _ struct{}) error {
			var lists []string
			_, err := c.DB().NewDelete().Model((*Todo)(nil)).
				Where("done").Where("updated_at < ?", time.Now().Add(-purgeDoneAfter)).
				Returning("list_ref").Exec(c.Context(), &lists)
			if err != nil {
				return err
			}
			// a bulk Bun delete skips lux: drop the cached todos of every list it touched
			seen := map[string]bool{}
			for _, ref := range lists {
				if seen[ref] {
					continue
				}
				seen[ref] = true
				if err := lux.Invalidate[List](c.App, ref); err != nil {
					return err
				}
			}
			c.Logf("deleted %d todos from %d lists", len(lists), len(seen))
			return nil
		})

	lux.Task(app, lux.TaskSpec{Name: "list-summary", Summary: "logs a list's open and done todos (run it from the viewer with a list_ref)"},
		func(c *lux.Ctx, p listSummaryParams) error {
			list, err := lux.Find[List](c, p.ListRef)
			if err != nil {
				return err
			}
			var todos []*Todo
			if err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", list.Ref).Order("created_at").Scan(c.Context()); err != nil {
				return err
			}
			open := 0
			for _, t := range todos {
				mark := "x"
				if !t.Done {
					mark, open = " ", open+1
				}
				c.Logf("[%s] %s", mark, t.Title)
			}
			c.Logf("%s: %d open, %d done", list.Name, open, len(todos)-open)
			return nil
		})
}
