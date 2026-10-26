package lux

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Scoper is optional on a model. Scope returns the SQL condition (placeholders from $1) that
// selects the rows c may list; it turns on the generated <name>/list. Scope is called on a zero
// value, so it must only use c.
//
//	func (*Todo) Scope(c *lux.Ctx) (string, []any) { return "creator_ref = $1", []any{c.UserRef()} }
type Scoper interface {
	Scope(c *Ctx) (where string, args []any)
}

const (
	defaultPageLimit = 50
	maxPageLimit     = 100
)

var pageParams = []Param{
	{Name: "limit", Type: "integer", Desc: fmt.Sprintf("page size, 1 to %d (default %d)", maxPageLimit, defaultPageLimit)},
	{Name: "cursor", Type: "string", Desc: "next from the previous page; omit for the first page"},
}

// Page returns one page of T matching where, newest first, and the cursor of the next page ("" on
// the last one). It checks no policy: where scopes the list. limit <= 0 means 50; more than 100
// means 100.
func Page[T any, PT interface {
	*T
	Model
}](c *Ctx, where string, args []any, limit int, cursor string) ([]PT, string, error) {
	objs, next, err := page(c, schemaOf[T](c.App), where, args, limit, cursor)
	if err != nil {
		return nil, "", err
	}
	return typed[T, PT](objs), next, nil
}

// page is keyset pagination on (created_at, ref) descending, so pages stay stable while rows are
// added.
func page(c *Ctx, s *schema, where string, args []any, limit int, cursor string) ([]Model, string, error) {
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)
	var conds []string
	if where != "" {
		conds = append(conds, "("+where+")")
	}
	if cursor != "" {
		at, ref, ok := decodeCursor(cursor)
		if !ok {
			return nil, "", InvalidField("cursor", "is invalid")
		}
		args = append(args[:len(args):len(args)], at, ref)
		conds = append(conds, fmt.Sprintf("(created_at, ref) < ($%d, $%d)", len(args)-1, len(args)))
	}
	sql := ""
	if len(conds) > 0 {
		sql = "WHERE " + strings.Join(conds, " AND ") + " "
	}
	sql += fmt.Sprintf("ORDER BY created_at DESC, ref DESC LIMIT %d", limit+1)
	objs, err := query(c.Context(), c.App, c.db(), s, sql, args...)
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
