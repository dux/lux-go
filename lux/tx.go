package lux

import (
	"github.com/uptrace/bun"
)

type txState struct {
	tx      bun.Tx
	changes *[]change // shared with nested transactions; the outermost one applies them
}

// change is one written object whose cache entries drop when the outermost transaction ends;
// a touched one (Touch) drops only its cached row.
type change struct {
	name, ref string
	obj       Model // nil when the write had no object in memory
	touch     bool
}

// DB is what queries on c run on: the transaction inside lux.Tx, else the app's database.
//
//	var todos []*Todo
//	err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", ref).Scan(c.Context())
func (c *Ctx) DB() bun.IDB {
	if c.tx != nil {
		return c.tx.tx
	}
	return c.App.db
}

// Tx runs fn in one transaction: c.DB(), Find, Create, Update and Delete on the c given to fn all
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
	tx, err := c.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	outermost := c.tx == nil
	changes := &[]change{}
	if !outermost {
		changes = c.tx.changes
	}
	mark := len(*changes)
	inner := *c
	inner.tx = &txState{tx: tx, changes: changes}

	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
			// the objects written here hold state that was never saved: they still drop, but
			// get no fresh token when an outer transaction commits
			for i := mark; i < len(*changes); i++ {
				(*changes)[i].obj = nil
			}
		}
		if !outermost {
			return
		}
		// Exports built inside the transaction may hold its uncommitted state, so the written
		// objects drop after a commit and after a rollback alike.
		for _, ch := range *changes {
			if ch.touch {
				c.App.rows.Delete(rowKey(ch.name, ch.ref))
			} else {
				c.App.dropCached(ch.name, ch.ref)
			}
		}
		if committed {
			epoch := c.App.rows.Epoch()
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
	if err := tx.Commit(); err != nil {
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
		obj.record().epoch = c.App.rows.Epoch()
	}
}
