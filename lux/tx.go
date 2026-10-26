package lux

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// dbConn is what lux queries run on: the pool, or the transaction of a lux.Tx.
type dbConn interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

type txState struct {
	tx      pgx.Tx
	changes *[]change // shared with nested transactions; the outermost one applies them
}

// change is one written object whose cache entries drop when the outermost transaction ends.
type change struct {
	name, ref string
	obj       Model // nil when the write had no object in memory
}

func (c *Ctx) db() dbConn {
	if c.tx != nil {
		return c.tx.tx
	}
	return c.App.pool
}

// Tx runs fn in one transaction: Find, Select, Create, Update and Delete on the c given to fn all
// use it. fn returning an error or panicking rolls it back. A Tx inside a Tx is a savepoint.
//
//	err := lux.Tx(c, func(c *lux.Ctx) error {
//		if err := c.Create(list); err != nil {
//			return err
//		}
//		return c.Create(&Todo{ListRef: list.Ref, Title: "First"})
//	})
func Tx(c *Ctx, fn func(c *Ctx) error) error {
	ctx := c.Context()
	tx, err := c.db().Begin(ctx)
	if err != nil {
		return err
	}
	outermost := c.tx == nil
	changes := &[]change{}
	if !outermost {
		changes = c.tx.changes
	}
	inner := *c
	inner.tx = &txState{tx: tx, changes: changes}

	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
		if !outermost {
			return
		}
		// Exports built inside the transaction may hold its uncommitted state, so the written
		// objects drop after a commit and after a rollback alike.
		for _, ch := range *changes {
			c.App.dropCached(ch.name, ch.ref)
		}
		if committed {
			epoch := c.App.cache.Epoch()
			for _, ch := range *changes {
				if ch.obj != nil {
					ch.obj.record().epoch = epoch
				}
			}
		}
	}()
	if err := fn(&inner); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	committed = true
	return nil
}

// changed drops the cache entries of a written object now, or at the end of the transaction.
// obj, when given, is the written state, so its token moves past the drop.
func (c *Ctx) changed(name, ref string, obj Model) {
	if c.tx != nil {
		*c.tx.changes = append(*c.tx.changes, change{name: name, ref: ref, obj: obj})
		return
	}
	c.App.dropCached(name, ref)
	if obj != nil {
		obj.record().epoch = c.App.cache.Epoch()
	}
}
