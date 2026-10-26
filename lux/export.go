package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
)

// maxExportDepth is how deep nested objects compose; deeper ones (cycles) become {"ref":...}.
const maxExportDepth = 3

// Export builds one object's JSON. It always starts with "ref". Full is false for the small
// export (nested objects, lists) and true for the full one.
//
// Nested objects are written as placeholders and composed from their own cache entries at output
// time, so a changed child never leaves a cached parent stale.
type Export struct {
	Full bool
	app  *App
	buf  bytes.Buffer
	err  error
}

// Set writes key with value encoded as JSON. The first encoding error fails the export.
func (e *Export) Set(key string, value any) {
	if e.err != nil {
		return
	}
	b, err := marshal(value)
	if err != nil {
		e.err = fmt.Errorf("lux: export %q: %w", key, err)
		return
	}
	e.key(key)
	e.buf.Write(b)
}

func (e *Export) key(key string) {
	k, _ := marshal(key)
	e.buf.WriteByte(',')
	e.buf.Write(k)
	e.buf.WriteByte(':')
}

// Ref writes key as the small export of T ref, or null when ref is empty or the object is gone.
func Ref[T any, PT interface {
	*T
	Model
}](e *Export, key, ref string) {
	s := refSchema[T](e.app)
	if e.err != nil {
		return
	}
	e.key(key)
	writeMarker(&e.buf, s.name, ref)
}

// Refs writes key as an array of small exports of T.
func Refs[T any, PT interface {
	*T
	Model
}](e *Export, key string, refs []string) {
	s := refSchema[T](e.app)
	if e.err != nil {
		return
	}
	e.key(key)
	e.buf.WriteByte('[')
	for i, ref := range refs {
		if i > 0 {
			e.buf.WriteByte(',')
		}
		writeMarker(&e.buf, s.name, ref)
	}
	e.buf.WriteByte(']')
}

func refSchema[T any](app *App) *schema {
	typ := reflect.TypeFor[T]()
	s, ok := app.byType[typ]
	if !ok {
		panic("lux: Ref to unregistered model " + typ.Name())
	}
	return s
}

// writeMarker writes \x00<model>\x01<ref>\x00. encoding/json never emits a raw NUL, so the
// marker cannot clash with exported data.
func writeMarker(buf *bytes.Buffer, model, ref string) {
	if !refPattern.MatchString(ref) {
		buf.WriteString("null")
		return
	}
	buf.WriteByte(0)
	buf.WriteString(model)
	buf.WriteByte(1)
	buf.WriteString(ref)
	buf.WriteByte(0)
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Exported is export output ready for JSON encoding: MarshalJSON composes the nested objects.
type Exported struct {
	c    *Ctx
	raw  [][]byte
	list bool
	err  error
}

// Export is the small export of obj.
func (c *Ctx) Export(obj Model) Exported { return c.exportOne(obj, false) }

// ExportFull is the full export of obj.
func (c *Ctx) ExportFull(obj Model) Exported { return c.exportOne(obj, true) }

func (c *Ctx) exportOne(obj Model, full bool) Exported {
	raw, err := c.App.rawExport(obj, full)
	return Exported{c: c, raw: [][]byte{raw}, err: err}
}

// ExportList is a JSON array of the exports of items; nil items give [].
func ExportList[T any, PT interface {
	*T
	Model
}](c *Ctx, items []PT, full bool) Exported {
	objs := make([]Model, len(items))
	for i, item := range items {
		objs[i] = item
	}
	return c.exportMany(objs, full)
}

func (c *Ctx) exportMany(objs []Model, full bool) Exported {
	x := Exported{c: c, list: true, raw: make([][]byte, 0, len(objs))}
	for _, obj := range objs {
		raw, err := c.App.rawExport(obj, full)
		if err != nil {
			x.err = err
			break
		}
		x.raw = append(x.raw, raw)
	}
	return x
}

// PageExport is one page of a list: small or full exports and the cursor of the next page, null
// on the last one.
type PageExport struct {
	Items Exported `json:"items"`
	Next  *string  `json:"next"`
}

// ExportPage exports a page returned by Page.
func ExportPage[T any, PT interface {
	*T
	Model
}](c *Ctx, items []PT, next string, full bool) PageExport {
	return pageExport(ExportList(c, items, full), next)
}

func pageExport(items Exported, next string) PageExport {
	p := PageExport{Items: items}
	if next != "" {
		p.Next = &next
	}
	return p
}

// rawExport is obj's export with unresolved markers, from the cache or built and cached. It is
// cached only when obj's row has not changed since obj was read.
func (a *App) rawExport(obj Model, full bool) ([]byte, error) {
	s := a.schemaFor(obj)
	return a.cache.FetchSince(exportKey(s.name, obj.record().Ref, full), a.Config.Cache.TTL, obj.record().epoch, func() ([]byte, error) {
		return a.build(obj, full)
	})
}

func (a *App) build(obj Model, full bool) ([]byte, error) {
	e := &Export{Full: full, app: a}
	ref, _ := marshal(obj.record().Ref)
	e.buf.WriteString(`{"ref":`)
	e.buf.Write(ref)
	obj.Export(e)
	if e.err != nil {
		return nil, e.err
	}
	e.buf.WriteByte('}')
	return e.buf.Bytes(), nil
}

func (x Exported) MarshalJSON() ([]byte, error) {
	if x.err != nil {
		return nil, x.err
	}
	docs, err := x.c.App.resolve(x.c.Context(), x.raw, 0)
	if err != nil {
		return nil, err
	}
	if !x.list {
		return docs[0], nil
	}
	var out bytes.Buffer
	out.WriteByte('[')
	for i, doc := range docs {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(doc)
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

type markerKey struct{ model, ref string }

type marker struct {
	start, end int // byte range of the marker in its doc
	key        markerKey
}

func findMarkers(doc []byte) []marker {
	var out []marker
	for i := 0; i < len(doc); {
		start := bytes.IndexByte(doc[i:], 0)
		if start < 0 {
			break
		}
		start += i
		sep := bytes.IndexByte(doc[start+1:], 1) + start + 1
		end := bytes.IndexByte(doc[sep+1:], 0) + sep + 1
		out = append(out, marker{start: start, end: end + 1, key: markerKey{string(doc[start+1 : sep]), string(doc[sep+1 : end])}})
		i = end + 1
	}
	return out
}

// resolve replaces the markers of docs with the small exports they name, loading every missing
// one with one query per model, then resolving those children one level deeper.
func (a *App) resolve(ctx context.Context, docs [][]byte, depth int) ([][]byte, error) {
	found := make([][]marker, len(docs))
	var keys []markerKey
	seen := map[markerKey]bool{}
	for i, doc := range docs {
		found[i] = findMarkers(doc)
		for _, m := range found[i] {
			if !seen[m.key] {
				seen[m.key] = true
				keys = append(keys, m.key)
			}
		}
	}
	if len(keys) == 0 {
		return docs, nil
	}

	children := map[markerKey][]byte{}
	if depth+1 > maxExportDepth {
		for _, k := range keys {
			children[k] = []byte(`{"ref":"` + k.ref + `"}`)
		}
	} else {
		raws, err := a.childExports(ctx, keys)
		if err != nil {
			return nil, err
		}
		var present []markerKey
		var rawDocs [][]byte
		for _, k := range keys {
			if raw, ok := raws[k]; ok {
				present = append(present, k)
				rawDocs = append(rawDocs, raw)
			}
		}
		resolved, err := a.resolve(ctx, rawDocs, depth+1)
		if err != nil {
			return nil, err
		}
		for i, k := range present {
			children[k] = resolved[i]
		}
	}

	out := make([][]byte, len(docs))
	for i, doc := range docs {
		if len(found[i]) == 0 {
			out[i] = doc
			continue
		}
		var buf bytes.Buffer
		last := 0
		for _, m := range found[i] {
			buf.Write(doc[last:m.start])
			if child, ok := children[m.key]; ok {
				buf.Write(child)
			} else {
				buf.WriteString("null")
			}
			last = m.end
		}
		buf.Write(doc[last:])
		out[i] = buf.Bytes()
	}
	return out, nil
}

// childExports returns the raw small exports of keys from the cache, loading the misses with one
// query per model. Missing objects are absent from the result and not cached.
func (a *App) childExports(ctx context.Context, keys []markerKey) (map[markerKey][]byte, error) {
	out := map[markerKey][]byte{}
	misses := map[string][]string{}
	var order []string
	for _, k := range keys {
		if raw, ok := a.cache.Get(exportKey(k.model, k.ref, false)); ok {
			out[k] = raw
			continue
		}
		if _, ok := misses[k.model]; !ok {
			order = append(order, k.model)
		}
		misses[k.model] = append(misses[k.model], k.ref)
	}
	for _, model := range order {
		s, ok := a.byName[model]
		if !ok {
			return nil, fmt.Errorf("lux: export refers to unknown model %q", model)
		}
		objs, err := query(ctx, a, a.pool, s, "WHERE ref = ANY($1)", misses[model])
		if err != nil {
			return nil, err
		}
		for _, obj := range objs {
			raw, err := a.build(obj, false)
			if err != nil {
				return nil, err
			}
			a.cache.SetSince(exportKey(model, obj.record().Ref, false), raw, a.Config.Cache.TTL, obj.record().epoch)
			out[markerKey{model, obj.record().Ref}] = raw
		}
	}
	return out, nil
}

var _ json.Marshaler = Exported{}
