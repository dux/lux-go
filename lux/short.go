package lux

import (
	"fmt"
	"reflect"
)

// Includer is optional: the objects a client needs, as shorts, to show this one (a task its
// board, status and assignees). Short, Full and ShortList record them in the request; the API
// answer carries their shorts in "include", and c.Included returns them for a page.
type Includer interface {
	Includes() []Key
}

// Short is obj's short export, with what obj's Includes names recorded in c.
func Short(c *Ctx, obj Model) (any, error) {
	c.include(obj)
	return obj.Short(c)
}

// Full is obj's full export, with what obj's Includes names recorded in c.
func Full(c *Ctx, obj Model) (any, error) {
	c.include(obj)
	return obj.Full(c)
}

// ShortList is the shorts of items (see Short); it is never nil, so it encodes as [] when empty.
func ShortList[T any, PT interface {
	*T
	Model
}](c *Ctx, items []PT) ([]any, error) {
	out := make([]any, 0, len(items))
	for _, item := range items {
		v, err := Short(c, item)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// included is the include map of one request, shared by the copies of its Ctx: the keys
// recorded, those whose shorts are still to build, and the shorts built.
type included struct {
	seen    map[Key]bool
	pending []Key
	shorts  map[string]map[string]any
}

func (c *Ctx) include(obj Model) {
	if inc, ok := obj.(Includer); ok {
		c.Include(inc.Includes()...)
	}
}

// Include records keys in the request's include map, beside what Short, Full and ShortList
// record through Includes: for objects an export names that its row does not (a board's members,
// read from their permissions). Call it from the export that names them.
func (c *Ctx) Include(keys ...Key) {
	if c.incl == nil {
		return
	}
	in := c.incl
	for _, k := range keys {
		if in.seen[k] || !refPattern.MatchString(k.ref) {
			continue
		}
		if in.seen == nil {
			in.seen = map[Key]bool{}
		}
		in.seen[k] = true
		in.pending = append(in.pending, k)
	}
}

// Included is the shorts of the objects the request's exports named through Includes, and of
// what those name in turn, by model name and ref: {"board": {"<ref>": short}}; nil without any.
// Missing and soft-deleted objects are left out. No policy is checked: an included object is
// shown through the one that names it, as with Load.
func (c *Ctx) Included() (map[string]map[string]any, error) {
	in := c.incl
	if in == nil {
		return nil, nil
	}
	for len(in.pending) > 0 {
		keys := in.pending
		in.pending = nil
		var types []reflect.Type
		refs := map[reflect.Type][]string{}
		for _, k := range keys {
			if refs[k.typ] == nil {
				types = append(types, k.typ)
			}
			refs[k.typ] = append(refs[k.typ], k.ref)
		}
		for _, typ := range types {
			s, ok := c.App.byType[typ]
			if !ok {
				return nil, fmt.Errorf("lux: Includes names %s, which is not a registered model", typ.Name())
			}
			objs, err := s.load(c, refs[typ])
			if err != nil {
				return nil, err
			}
			for _, ref := range refs[typ] {
				obj := objs[ref]
				if d, soft := obj.(SoftDeleter); obj == nil || soft && d.Deleted() {
					continue
				}
				v, err := Short(c, obj)
				if err != nil {
					return nil, err
				}
				if in.shorts == nil {
					in.shorts = map[string]map[string]any{}
				}
				if in.shorts[s.name] == nil {
					in.shorts[s.name] = map[string]any{}
				}
				in.shorts[s.name][ref] = v
			}
		}
	}
	return in.shorts, nil
}

// maxShortRefs is how many refs one generated <model>/shorts call takes.
const maxShortRefs = 100

// readableShorts is <model>/shorts: the shorts of the objects with refs the viewer may read, in
// the order of refs, through the row cache; missing, soft-deleted, refused and repeated refs are
// left out, so a client tells a gone object from a loaded one by its absence.
func readableShorts(c *Ctx, s *schema, refs []string) ([]any, error) {
	objs, err := s.load(c, refs)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(objs))
	for _, ref := range refs {
		obj := objs[ref]
		delete(objs, ref)
		if d, soft := obj.(SoftDeleter); obj == nil || soft && d.Deleted() || Authorize(c, obj, Read) != nil {
			continue
		}
		v, err := Short(c, obj)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
