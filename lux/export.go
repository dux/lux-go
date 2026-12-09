package lux

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/dux/lux-go/lux/cache"
	"github.com/uptrace/bun"
)

// Cached returns what build makes, from the cache while the entry is fresh. The entry is name
// (unique per use, e.g. "space/members") on deps, the objects the value is built from: one entry
// per name and deps, so a value per user puts the user in deps. The value is stored as JSON, so V
// must round-trip through encoding/json (exported fields).
//
// The entry drops, in every process, whenever a dep is updated or deleted, and whenever an object
// whose Invalidates names a dep, directly or through the Invalidates of what it names, is written
// (a comment drops its task, the task its board, the board its space). A value built from a dep
// read before such a write is returned but never cached. Inside lux.Tx build always runs and
// nothing is cached.
//
// build gets a context that outlives the request, since concurrent callers share one build; its
// queries must run on that context. Outside production lux checks what they read: a model row
// that is no dep and whose writes would not drop the entry is an error in test and a warning in
// development (see deps.go).
//
// A value that should live for a fixed time whatever is written belongs in app.Cache() with
// cache.Fetch and a ttl, not here.
func Cached[V any](c *Ctx, name string, deps []Model, build func(ctx context.Context) (V, error)) (V, error) {
	if name == "" || len(deps) == 0 {
		panic("lux: Cached needs a name and at least one dep")
	}
	if c.tx != nil {
		return build(c.Context())
	}
	var v V
	key, tags, since := c.App.cachedEntry(name, deps)
	hit := true
	fill := func() ([]byte, error) {
		hit = false
		ctx, reads := c.App.recordReads(fillCtx(context.WithoutCancel(c.Context()), "export"))
		v, err := build(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.App.checkReads(name, tags, reads); err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}
	raw, err := c.App.rows.FetchSince(key, c.App.Config.Cache.TTL, since, fill, tags...)
	recordCache(c.Context(), "export", key, hit)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("lux: cached %s: %w", key, err)
	}
	return v, nil
}

// cachedEntry is the cache key of name on deps, the deps' tags (see objTag), each with the token
// its dep was read at, and the oldest of those tokens.
func (a *App) cachedEntry(name string, deps []Model) (key string, tags []cache.Tag, since uint64) {
	since = math.MaxUint64
	tags = make([]cache.Tag, len(deps))
	parts := make([]string, len(deps))
	for i, obj := range deps {
		rec := obj.record()
		s := a.schemaFor(obj)
		parts[i] = s.name + "/" + rec.Ref
		tags[i] = cache.Tag{Name: objTag(s.name, rec.Ref), Since: rec.epoch}
		since = min(since, rec.epoch)
	}
	return "export/" + name + "/" + strings.Join(parts, "+"), tags, since
}

// Invalidator is optional on a model whose rows other objects cache (lux.Cached). Invalidates
// names those objects; lux drops their entries whenever this object is created, updated or
// deleted, for both the stored row and the new values (a todo moved to another list drops both
// lists), in every process. The drop cascades: a named object whose model is an Invalidator
// drops what its own Invalidates names, so a model names only its direct parents.
type Invalidator interface {
	Invalidates() []Key
}

var invalidatorType = reflect.TypeFor[Invalidator]()

// isInvalidator: the model's objects name others in Invalidates.
func (s *schema) isInvalidator() bool { return reflect.PointerTo(s.typ).Implements(invalidatorType) }

// Announcer is optional on a model whose writes announce more than they drop: the "changed"
// frames of a write (ChangeNotifier) carry the keys Announces names, of the new object and the
// stored row and of each object the write drops on its way (Invalidates), without dropping
// their cache entries. A task names its space, whose pages list the task, though no cached
// space export holds task data.
type Announcer interface {
	Announces() []Key
}

var announcerType = reflect.TypeFor[Announcer]()

// isAnnouncer: the model's objects name others in Announces.
func (s *schema) isAnnouncer() bool { return reflect.PointerTo(s.typ).Implements(announcerType) }

// cascade adds to keys, transitively, what each named object's own Invalidates names, reading
// from db only the objects whose model is an Invalidator or an Announcer, and returns besides
// what the objects it read announce. Objects with no row add nothing.
func (a *App) cascade(ctx context.Context, db bun.IDB, keys []change) (dropped, announced []change, err error) {
	for i := 0; i < len(keys); i++ {
		s := a.byName[keys[i].name]
		if !s.isInvalidator() && !s.isAnnouncer() {
			continue
		}
		obj, err := loadOne(ctx, db, s, "ref = ?", keys[i].ref)
		if err != nil {
			return nil, nil, err
		}
		if obj != nil {
			keys = mergeKeys(keys, a.invalidatedBy(obj))
			announced = mergeKeys(announced, a.announcedBy(obj))
		}
	}
	return keys, announced, nil
}

// Key names one object of model T by ref, for Invalidates, Announces and Includes.
type Key struct {
	typ reflect.Type
	ref string
}

// KeyOf is the T with ref, for Invalidates, Announces and Includes.
func KeyOf[T any](ref string) Key { return Key{typ: reflect.TypeFor[T](), ref: ref} }

// invalidatedBy is what obj's Invalidates names, deduplicated; refs that cannot exist are skipped.
func (a *App) invalidatedBy(obj Model) []change {
	if inv, ok := obj.(Invalidator); ok {
		return a.changes(inv.Invalidates())
	}
	return nil
}

// announcedBy is what obj's Announces names (see invalidatedBy).
func (a *App) announcedBy(obj Model) []change {
	if ann, ok := obj.(Announcer); ok {
		return a.changes(ann.Announces())
	}
	return nil
}

// changes is keys as changes, deduplicated; refs that cannot exist are skipped.
func (a *App) changes(keys []Key) []change {
	var out []change
	for _, k := range keys {
		if !refPattern.MatchString(k.ref) {
			continue
		}
		s, ok := a.byType[k.typ]
		if !ok {
			panic("lux: KeyOf unregistered model " + k.typ.Name())
		}
		out = mergeKeys(out, []change{{name: s.name, ref: k.ref}})
	}
	return out
}

// mergeKeys is the union of a and b by name and ref, a's order first.
func mergeKeys(a, b []change) []change {
	for _, ch := range b {
		dup := false
		for _, have := range a {
			if have.name == ch.name && have.ref == ch.ref {
				dup = true
				break
			}
		}
		if !dup {
			a = append(a, ch)
		}
	}
	return a
}
