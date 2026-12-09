package lux

import (
	"context"
	"fmt"
	"reflect"
)

// Shaper is a model that builds its short and full exports on every call.
type Shaper interface {
	// Short is the object as a list item, JSON-encodable Go data: plain values and the refs of
	// what it points to, the same for every viewer. Lists and the include map carry it.
	Short(c *Ctx) (any, error)
	// Full is the object on its own (show, create, update): the short plus its long fields and
	// the shorts of the children it lists. Wrap costly parts in lux.Cached.
	Full(c *Ctx) (any, error)
}

// Exporter is a model whose full export lux caches per object: Export builds it once, as the
// entry "<model>/export" on the object (see Cached: the object's writes drop it, and so do those
// of every object whose Invalidates reaches it). The short export is the ShortKeys of it (all
// of it when ShortKeys is nil), and the inline export, what other exports embed (Embedder), its
// InlineKeys when the model is an Inliner, else the short. Export runs as system on a context
// that outlives the request, holds nothing that depends on the viewer, and names related
// objects by ref: through Includes and Embeds, never c.Include, whose keys a cache hit would
// lose.
type Exporter interface {
	Export(c *Ctx) (map[string]any, error)
	ShortKeys() []string
}

// Inliner is optional on an Exporter: the keys of its inline export, the smallest shape (a
// user's name and avatar), which other exports embed.
type Inliner interface {
	InlineKeys() []string
}

// Embedder is optional: the refs its exports carry whose objects they hold inline. Each Embed
// replaces a key holding a ref, or a list of refs, with the inline exports of those objects
// under another key: EmbedOf[User]("user_refs", "users") turns "user_refs": ["a", "b"] into
// "users": [{...a}, {...b}], and EmbedOf[User]("creator_ref", "creator") "creator_ref": "a"
// into "creator": {...a}, null when the object is missing. Short, Full and ShortList fill them
// on every call, never in the cache, so a renamed user shows at once without dropping what
// embeds it; a list loads the objects of all its items at once. Missing and soft-deleted
// objects are left out, and no policy is checked, as with Includes.
type Embedder interface {
	Embeds() []Embed
}

// Embed is one embedded key of an Embedder (EmbedOf, EmbedWhere).
type Embed struct {
	from, as string
	typ      reflect.Type
	keep     func(Model) bool
}

// EmbedOf embeds the T objects whose refs an export holds under from, as their inline exports
// under as.
func EmbedOf[T any](from, as string) Embed {
	return Embed{from: from, as: as, typ: reflect.TypeFor[T]()}
}

// EmbedWhere is EmbedOf keeping only the objects keep accepts, the others left out as missing
// ones are: a member list without its locked users.
func EmbedWhere[T any, PT interface {
	*T
	Model
}](from, as string, keep func(PT) bool) Embed {
	return Embed{from: from, as: as, typ: reflect.TypeFor[T](), keep: func(obj Model) bool { return keep(obj.(PT)) }}
}

// inlineObj is one embedded object of a request and its inline export; v is nil when the object
// is missing.
type inlineObj struct {
	obj Model
	v   any
}

// get is the inline export of the object ref names, nil when it is missing or e leaves it out.
func (e Embed) get(memo map[Key]inlineObj, ref string) any {
	in := memo[Key{typ: e.typ, ref: ref}]
	if in.v == nil || e.keep != nil && !e.keep(in.obj) {
		return nil
	}
	return in.v
}

// Includer is optional: the objects a client needs, as shorts, to show this one (a task its
// board, status and assignees). Short, Full and ShortList record them in the request; the API
// answer carries their shorts in "include", and c.Included returns them for a page.
type Includer interface {
	Includes() []Key
}

// Short is obj's short export, with what obj's Includes names recorded in c.
func Short(c *Ctx, obj Model) (any, error) {
	v, err := shape(c, obj, false)
	if err != nil {
		return nil, err
	}
	return v, c.embed(c.App.schemaFor(obj), []any{v})
}

// Full is obj's full export, with what obj's Includes names recorded in c.
func Full(c *Ctx, obj Model) (any, error) {
	v, err := shape(c, obj, true)
	if err != nil {
		return nil, err
	}
	return v, c.embed(c.App.schemaFor(obj), []any{v})
}

// ShortList is the shorts of items (see Short); it is never nil, so it encodes as [] when empty.
func ShortList[T any, PT interface {
	*T
	Model
}](c *Ctx, items []PT) ([]any, error) {
	out := make([]any, 0, len(items))
	for _, item := range items {
		v, err := shape(c, item, false)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, c.embed(schemaOf[T](c.App), out)
}

// ShortsOf is the shorts of the T objects with refs, in the order of refs, loaded through the
// row cache (Load): a list whose query selects only refs gets its rows and exports from the
// caches, and only the misses from the database. Missing, soft-deleted and repeated refs are
// left out. No policy is checked: the query that found the refs applies the viewer's Scope.
func ShortsOf[T any, PT interface {
	*T
	Model
}](c *Ctx, refs []string) ([]any, error) {
	objs, err := Load[T, PT](c, refs)
	if err != nil {
		return nil, err
	}
	items := make([]PT, 0, len(objs))
	for _, ref := range refs {
		obj := objs[ref]
		delete(objs, ref)
		if d, soft := any(obj).(SoftDeleter); obj == nil || soft && d.Deleted() {
			continue
		}
		items = append(items, obj)
	}
	return ShortList(c, items)
}

// shape is obj's short or full export, without its embeds, with its Includes recorded.
func shape(c *Ctx, obj Model, full bool) (any, error) {
	c.include(obj)
	e, ok := obj.(Exporter)
	if !ok {
		if full {
			return obj.(Shaper).Full(c)
		}
		return obj.(Shaper).Short(c)
	}
	data, err := cachedExport(c, obj, e)
	if err != nil || full {
		return data, err
	}
	return pick(data, e.ShortKeys()), nil
}

// inline is obj's inline export: its InlineKeys, else its short; no includes, no embeds.
func inline(c *Ctx, obj Model) (any, error) {
	e, ok := obj.(Exporter)
	if !ok {
		return obj.(Shaper).Short(c)
	}
	data, err := cachedExport(c, obj, e)
	if err != nil {
		return nil, err
	}
	keys := e.ShortKeys()
	if in, ok := obj.(Inliner); ok {
		keys = in.InlineKeys()
	}
	return pick(data, keys), nil
}

// cachedExport is the Export of obj through its cache entry; inside lux.Tx it is built in the
// transaction and not cached.
func cachedExport(c *Ctx, obj Model, e Exporter) (map[string]any, error) {
	if c.tx != nil {
		return e.Export(AsSystem(c))
	}
	name := c.App.schemaFor(obj).name + "/export"
	return Cached(c, name, []Model{obj}, func(ctx context.Context) (map[string]any, error) {
		return e.Export(AsSystem(c.App.NewCtx(ctx)))
	})
}

// pick is the keys of data that it has, in a new map; nil keys is all of data.
func pick(data map[string]any, keys []string) map[string]any {
	if keys == nil {
		return data
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := data[k]; ok {
			out[k] = v
		}
	}
	return out
}

// embed puts into outs, exports of objects of s, the inline exports their Embeds name, loading
// every object they name once per request.
func (c *Ctx) embed(s *schema, outs []any) error {
	emb, ok := s.newObject().(Embedder)
	if !ok {
		return nil
	}
	embeds := emb.Embeds()
	var types []reflect.Type
	want := map[reflect.Type][]string{}
	for _, out := range outs {
		m, ok := out.(map[string]any)
		if !ok {
			continue
		}
		for _, e := range embeds {
			for _, ref := range refsIn(m[e.from]) {
				if c.inlined(Key{typ: e.typ, ref: ref}) {
					continue
				}
				if want[e.typ] == nil {
					types = append(types, e.typ)
				}
				want[e.typ] = append(want[e.typ], ref)
			}
		}
	}
	memo := c.inlines()
	for _, typ := range types {
		es, ok := c.App.byType[typ]
		if !ok {
			return fmt.Errorf("lux: Embeds names %s, which is not a registered model", typ.Name())
		}
		objs, err := es.load(c, want[typ])
		if err != nil {
			return err
		}
		for _, ref := range want[typ] {
			obj := objs[ref]
			in := inlineObj{}
			if d, soft := obj.(SoftDeleter); obj != nil && !(soft && d.Deleted()) {
				in.obj = obj
				if in.v, err = inline(c, obj); err != nil {
					return err
				}
			}
			memo[Key{typ: typ, ref: ref}] = in
		}
	}
	for _, out := range outs {
		m, ok := out.(map[string]any)
		if !ok {
			continue
		}
		for _, e := range embeds {
			v, present := m[e.from]
			if !present {
				continue
			}
			delete(m, e.from)
			switch v.(type) {
			case []string, []any:
				list := []any{}
				for _, ref := range refsIn(v) {
					if in := e.get(memo, ref); in != nil {
						list = append(list, in)
					}
				}
				m[e.as] = list
			default:
				m[e.as] = nil
				if refs := refsIn(v); len(refs) > 0 {
					m[e.as] = e.get(memo, refs[0])
				}
			}
		}
	}
	return nil
}

// refsIn is the refs v holds: one ref, a list of them (as built or decoded from JSON), or none.
func refsIn(v any) []string {
	switch x := v.(type) {
	case string:
		if refPattern.MatchString(x) {
			return []string{x}
		}
	case *string:
		if x != nil && refPattern.MatchString(*x) {
			return []string{*x}
		}
	case []string:
		out := make([]string, 0, len(x))
		for _, ref := range x {
			if refPattern.MatchString(ref) {
				out = append(out, ref)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, r := range x {
			if ref, ok := r.(string); ok && refPattern.MatchString(ref) {
				out = append(out, ref)
			}
		}
		return out
	}
	return nil
}

// inlines is the request's embedded objects by key, shared by the copies of its Ctx; a context
// without an include map gets a fresh one per call.
func (c *Ctx) inlines() map[Key]inlineObj {
	if c.incl == nil {
		return map[Key]inlineObj{}
	}
	if c.incl.inline == nil {
		c.incl.inline = map[Key]inlineObj{}
	}
	return c.incl.inline
}

// inlined: the inline export of k is already in the request's memo.
func (c *Ctx) inlined(k Key) bool {
	if c.incl == nil {
		return false
	}
	_, ok := c.incl.inline[k]
	return ok
}

// included is the include map of one request, shared by the copies of its Ctx: the keys
// recorded, those whose shorts are still to build, the shorts built, and the inline exports
// embedded so far.
type included struct {
	seen    map[Key]bool
	pending []Key
	shorts  map[string]map[string]any
	inline  map[Key]inlineObj
}

func (c *Ctx) include(obj Model) {
	if inc, ok := obj.(Includer); ok {
		c.Include(inc.Includes()...)
	}
}

// Include records keys in the request's include map, beside what Short, Full and ShortList
// record through Includes: for objects an export names that its row does not. Call it from a
// Shaper's export that names them; an Exporter names them through Embeds.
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
			var built []any
			var builtRefs []string
			for _, ref := range refs[typ] {
				obj := objs[ref]
				if d, soft := obj.(SoftDeleter); obj == nil || soft && d.Deleted() {
					continue
				}
				v, err := shape(c, obj, false)
				if err != nil {
					return nil, err
				}
				built = append(built, v)
				builtRefs = append(builtRefs, ref)
			}
			if err := c.embed(s, built); err != nil {
				return nil, err
			}
			for i, v := range built {
				if in.shorts == nil {
					in.shorts = map[string]map[string]any{}
				}
				if in.shorts[s.name] == nil {
					in.shorts[s.name] = map[string]any{}
				}
				in.shorts[s.name][builtRefs[i]] = v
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
		v, err := shape(c, obj, false)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, c.embed(s, out)
}
