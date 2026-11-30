package lux

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
)

// Cached returns what build makes for obj, from the cache while the entry is fresh. The value is
// stored as JSON, so V must round-trip through encoding/json (exported fields). The entry drops
// whenever obj is updated or deleted, and whenever a model whose Invalidates names obj is created,
// updated or deleted, in every process. A value built from an obj read before such a write is
// returned but never cached. Inside lux.Tx build always runs and nothing is cached. build gets a
// context that outlives the request, since concurrent callers share one build.
func Cached[V any](c *Ctx, obj Model, build func(ctx context.Context) (V, error)) (V, error) {
	if c.tx != nil {
		return build(c.Context())
	}
	var v V
	s := c.App.schemaFor(obj)
	rec := obj.record()
	key, hit := exportKey(s.name, rec.Ref), true
	raw, err := c.App.rows.FetchSince(key, c.App.Config.Cache.TTL, rec.epoch, func() ([]byte, error) {
		hit = false
		v, err := build(fillCtx(context.WithoutCancel(c.Context()), "export"))
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	})
	recordCache(c.Context(), "export", key, hit)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("lux: cached %s %s: %w", s.name, rec.Ref, err)
	}
	return v, nil
}

// Invalidator is optional on a model whose rows other objects cache (lux.Cached). Invalidates
// names those objects; lux drops their entries whenever this object is created, updated or
// deleted, for both the stored row and the new values (a todo moved to another list drops both
// lists), in every process.
type Invalidator interface {
	Invalidates() []Key
}

// Key names one object of model T by ref, for Invalidates.
type Key struct {
	typ reflect.Type
	ref string
}

// KeyOf is the T with ref, for Invalidates.
func KeyOf[T any](ref string) Key { return Key{typ: reflect.TypeFor[T](), ref: ref} }

// ExportList exports items, small or full; it is never nil, so it encodes as [] when empty.
func ExportList[T any, PT interface {
	*T
	Model
}](c *Ctx, items []PT, full bool) ([]any, error) {
	objs := make([]Model, len(items))
	for i, item := range items {
		objs[i] = item
	}
	return exportMany(c, objs, full)
}

func exportMany(c *Ctx, objs []Model, full bool) ([]any, error) {
	out := make([]any, 0, len(objs))
	for _, obj := range objs {
		v, err := obj.Export(c, full)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// invalidatedBy is what obj's Invalidates names, deduplicated; refs that cannot exist are skipped.
func (a *App) invalidatedBy(obj Model) []change {
	inv, ok := obj.(Invalidator)
	if !ok {
		return nil
	}
	var out []change
	for _, k := range inv.Invalidates() {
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
