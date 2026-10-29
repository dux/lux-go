package lux

import "github.com/uptrace/bun"

// TablePageSize is the row count of one ScanTable page.
const TablePageSize = 50

// TablePage is the answer of a numbered-page table API (the ui-table fez component): one page
// of rows and whether another follows.
type TablePage struct {
	Rows any  `json:"rows"`
	Page int  `json:"page"`
	More bool `json:"more"`
}

// ScanTable scans page (1-based, below 1 reads as 1) of the T rows T's Scope lets c read,
// narrowed by narrow (the table's filters, nil for none) and in order, and reports whether more
// rows follow. Scope is the access check: the table API adds none of its own. Page, unlike it,
// is cursor-based for the generated list actions.
func ScanTable[T any, PT interface {
	*T
	Scoper
}](c *Ctx, page int, narrow func(*bun.SelectQuery) *bun.SelectQuery, order ...string) ([]PT, bool, error) {
	var list []PT
	sel := PT(new(T)).Scope(c, c.DB().NewSelect().Model(&list))
	if narrow != nil {
		sel = narrow(sel)
	}
	if err := sel.Order(order...).Limit(TablePageSize + 1).Offset(int64((max(page, 1) - 1) * TablePageSize)).Scan(c.Context()); err != nil {
		return nil, false, err
	}
	more := len(list) > TablePageSize
	if more {
		list = list[:TablePageSize]
	}
	return list, more, nil
}
