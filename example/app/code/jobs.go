package code

// The app's background jobs, all of them in this file. Admins (admin_emails) see them, add them
// and read the job log at /lux/jobs; the log is log/lux_job.log.

import (
	"fmt"
	"time"

	"github.com/dux/lux-go/lux"
)

const purgeDoneAfter = 30 * 24 * time.Hour

type listSummaryOpts struct {
	ListRef string `json:"list_ref"`
}

func registerJobs(app *lux.App) {
	lux.Job(app, "purge_done", lux.JobOpts{Every: 24 * time.Hour},
		func(c *lux.Ctx, _ struct{}) (string, error) {
			var lists []string
			_, err := c.DB().NewDelete().Model((*Todo)(nil)).
				Where("done").Where("updated_at < ?", time.Now().Add(-purgeDoneAfter)).
				Returning("list_ref").Exec(c.Context(), &lists)
			if err != nil {
				return "", err
			}
			// a bulk Bun delete skips lux: drop the cached todos of every list it touched
			seen := map[string]bool{}
			for _, ref := range lists {
				if seen[ref] {
					continue
				}
				seen[ref] = true
				if err := lux.Invalidate[List](c.App, ref); err != nil {
					return "", err
				}
			}
			return fmt.Sprintf("deleted %d todos from %d lists", len(lists), len(seen)), nil
		})

	lux.Job(app, "list_summary", lux.JobOpts{},
		func(c *lux.Ctx, o listSummaryOpts) (string, error) {
			list, err := lux.Find[List](c, o.ListRef)
			if err != nil {
				return "", err
			}
			var todos []*Todo
			if err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", list.Ref).Order("created_at").Scan(c.Context()); err != nil {
				return "", err
			}
			open := 0
			for _, t := range todos {
				mark := "x"
				if !t.Done {
					mark, open = " ", open+1
				}
				c.Logf("[%s] %s", mark, t.Title)
			}
			return fmt.Sprintf("%s: %d open, %d done", list.Name, open, len(todos)-open), nil
		})
}
