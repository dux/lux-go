package lux

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"

	"github.com/dux/lux-go/lux/cache"
)

// The dependency check of lux.Cached: outside production a build records the model rows it reads
// (scanned through Bun, or taken from the row cache by Load and Find), and every row must be one
// whose writes drop the entry: a dep, or a row whose Invalidates reaches a dep. Reads that scan
// no model (Table(...).Column(...) into plain values) cannot be checked.

// readsKey holds the reads of one lux.Cached build in its context.
type readsKey struct{}

// reads are the model rows one build read.
type reads struct {
	mu   sync.Mutex
	objs []Model
}

// recordReads is ctx recording the rows read with it, outside production; reads is nil in
// production.
func (a *App) recordReads(ctx context.Context) (context.Context, *reads) {
	if a.Config.Env == "production" {
		return ctx, nil
	}
	r := &reads{}
	return context.WithValue(ctx, readsKey{}, r), r
}

// recordRead adds obj to the reads of the build ctx belongs to, if any.
func recordRead(ctx context.Context, obj Model) {
	if r, ok := ctx.Value(readsKey{}).(*reads); ok {
		r.mu.Lock()
		r.objs = append(r.objs, obj)
		r.mu.Unlock()
	}
}

// recordRows records the models a query scanned into dest: a model, or a slice of models.
func recordRows(ctx context.Context, dest any) {
	if _, ok := ctx.Value(readsKey{}).(*reads); !ok {
		return
	}
	v := reflect.ValueOf(dest)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Slice:
		for i := range v.Len() {
			recordValue(ctx, v.Index(i))
		}
	case reflect.Struct:
		recordValue(ctx, v)
	}
}

func recordValue(ctx context.Context, v reflect.Value) {
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
	case v.Kind() == reflect.Struct && v.CanAddr():
		v = v.Addr()
	default:
		return
	}
	if obj, ok := v.Interface().(Model); ok {
		recordRead(ctx, obj)
	}
}

// checkReads is the dependency check of the entry name on the deps tags, for the rows r holds:
// an error in test, a warning (once per entry name) in development.
func (a *App) checkReads(name string, tags []cache.Tag, r *reads) error {
	if r == nil {
		return nil
	}
	deps := make(map[string]bool, len(tags))
	for _, tag := range tags {
		deps[tag.Name] = true
	}
	r.mu.Lock()
	objs := r.objs
	r.mu.Unlock()
	seen := map[string]bool{}
	staleModels := map[string]bool{}
	var stale []string
	for _, obj := range objs {
		s, ok := a.byType[reflect.TypeOf(obj).Elem()]
		if !ok {
			continue
		}
		ref := obj.record().Ref
		tag := objTag(s.name, ref)
		if deps[tag] || staleModels[s.name] || ref != "" && seen[tag] {
			continue
		}
		seen[tag] = true
		ok, err := a.reaches(obj, deps)
		if err != nil {
			return err
		}
		if !ok {
			staleModels[s.name] = true
			if ref == "" {
				// a partial select: Invalidates may lack the columns it names parents by
				stale = append(stale, s.name+" (scanned without ref: select the columns its Invalidates reads)")
			} else {
				stale = append(stale, s.name+"/"+ref)
			}
		}
	}
	if len(stale) == 0 {
		return nil
	}
	err := fmt.Errorf("lux: Cached %q read %s, whose writes do not drop it: add the object to the deps, "+
		"have its model's Invalidates name a dep, or cache refs and load the rows with lux.Load outside the build",
		name, strings.Join(stale, ", "))
	if a.Config.Env == "test" {
		return err
	}
	if _, warned := a.warnedReads.LoadOrStore(name, true); !warned {
		slog.Warn(err.Error())
	}
	return nil
}

// reaches: a write of obj drops a dep, through its Invalidates and theirs (parents read through
// the row cache).
func (a *App) reaches(obj Model, deps map[string]bool) (bool, error) {
	keys := a.invalidatedBy(obj)
	for i := 0; i < len(keys); i++ {
		if deps[objTag(keys[i].name, keys[i].ref)] {
			return true, nil
		}
		s := a.byName[keys[i].name]
		if !s.isInvalidator() {
			continue
		}
		parent, err := a.cachedRow(context.Background(), s, keys[i].ref)
		if err != nil {
			return false, err
		}
		if parent != nil {
			keys = mergeKeys(keys, a.invalidatedBy(parent))
		}
	}
	return false, nil
}
