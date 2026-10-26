package lux

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// Scoper is optional on a model. Scope narrows the query to the rows c may list; it turns on the
// generated <name>/list. Scope is called on a zero value, so it must only use c.
//
//	func (*Todo) Scope(c *lux.Ctx, q *bun.SelectQuery) *bun.SelectQuery {
//		return q.Where("creator_ref = ?", c.UserRef())
//	}
type Scoper interface {
	Scope(c *Ctx, q *bun.SelectQuery) *bun.SelectQuery
}

const (
	defaultPageLimit = 50
	maxPageLimit     = 100
)

var pageParams = []Param{
	{Name: "limit", Type: "integer", Desc: fmt.Sprintf("page size, 1 to %d (default %d)", maxPageLimit, defaultPageLimit)},
	{Name: "cursor", Type: "string", Desc: "next from the previous page; omit for the first page"},
}

// Page returns one page of T, newest first, and the cursor of the next page ("" on the last
// one). filter (nil = every row) adds conditions with Bun; it checks no policy, so filter scopes
// the list. limit <= 0 means 50; more than 100 means 100.
//
//	todos, next, err := lux.Page[Todo](c, 50, cursor, func(q *bun.SelectQuery) *bun.SelectQuery {
//		return q.Where("list_ref = ?", ref)
//	})
func Page[T any, PT interface {
	*T
	Model
}](c *Ctx, limit int, cursor string, filter func(*bun.SelectQuery) *bun.SelectQuery) ([]PT, string, error) {
	objs, next, err := page(c, schemaOf[T](c.App), limit, cursor, filter)
	if err != nil {
		return nil, "", err
	}
	return typed[T, PT](objs), next, nil
}

// page is keyset pagination on (created_at, ref) descending, so pages stay stable while rows are
// added.
func page(c *Ctx, s *schema, limit int, cursor string, filter func(*bun.SelectQuery) *bun.SelectQuery) ([]Model, string, error) {
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)
	var at time.Time
	var after string
	if cursor != "" {
		var ok bool
		if at, after, ok = decodeCursor(cursor); !ok {
			return nil, "", InvalidField("cursor", "is invalid")
		}
	}
	objs, err := selectModels(c.Context(), c.DB(), s, func(q *bun.SelectQuery) *bun.SelectQuery {
		if filter != nil {
			q = filter(q)
		}
		if after != "" {
			q = q.Where("(?TableAlias.created_at, ?TableAlias.ref) < (?, ?)", at, after)
		}
		return q.OrderExpr("?TableAlias.created_at DESC, ?TableAlias.ref DESC").Limit(int64(limit + 1))
	})
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(objs) > limit {
		objs = objs[:limit]
		last := objs[limit-1].record()
		next = encodeCursor(last.CreatedAt, last.Ref)
	}
	return objs, next, nil
}

func encodeCursor(at time.Time, ref string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at.UnixMicro(), 10) + "." + ref))
}

func decodeCursor(cursor string) (time.Time, string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", false
	}
	micros, ref, ok := strings.Cut(string(raw), ".")
	n, err := strconv.ParseInt(micros, 10, 64)
	if !ok || err != nil || !refPattern.MatchString(ref) {
		return time.Time{}, "", false
	}
	return time.UnixMicro(n).UTC(), ref, true
}

// readPageParams reads the limit and cursor params of a list action.
func readPageParams(fields map[string]json.RawMessage) (int, string, error) {
	limit := 0
	if raw, ok := fields["limit"]; ok {
		if json.Unmarshal(raw, &limit) != nil || limit < 1 || limit > maxPageLimit {
			return 0, "", InvalidField("limit", fmt.Sprintf("must be between 1 and %d", maxPageLimit))
		}
	}
	var cursor string
	if raw, ok := fields["cursor"]; ok {
		_ = json.Unmarshal(raw, &cursor)
	}
	return limit, cursor, nil
}
