package lux

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/uptrace/bun"
)

// registerCRUD adds the generated actions of a model: show (and shorts, its batch of short
// exports), create, update, delete, and list when the model has a Scope method, limited by
// lux.Only.
func registerCRUD(app *App, s *schema, o registerOptions) {
	_, scoped := s.newObject().(Scoper)
	if o.only != nil && o.only["list"] && !scoped {
		panic(fmt.Sprintf("lux: %s/list needs a Scope method on %s", s.name, s.typ.Name()))
	}
	want := func(verb string) bool {
		if o.only != nil {
			return o.only[verb]
		}
		return verb != "list" || scoped
	}

	refParam := Param{Name: "ref", Type: "string", Desc: "the " + s.name + "'s ref", Required: true}
	versionParam := Param{Name: "updated_at", Type: "string", Desc: "the updated_at you last read (compared to the second); an older one fails with 409 conflict"}
	var createParams, updateParams []Param
	for _, f := range s.writable() {
		p := Param{Name: f.column, Type: crudParamType(f.goType), Desc: f.doc}
		// update: null on a pointer field sets NULL; create needs no null, absent is NULL already
		up := p
		up.Nullable = f.goType.Kind() == reflect.Pointer && !f.required
		if f.immutable {
			up.Desc = strings.TrimPrefix(up.Desc+"; set on create, any other value fails", "; ")
		}
		updateParams = append(updateParams, up)
		p.Required = f.required
		createParams = append(createParams, p)
	}

	if want("show") {
		app.addAction(&action{
			Spec:   Spec{Name: s.name + "/show", Summary: "Shows one " + s.name + " (full export)."},
			params: []Param{refParam},
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				obj, err := findChecked(c, s, fields)
				if err != nil {
					return nil, err
				}
				return Full(c, obj)
			},
		})
		app.addAction(&action{
			Spec: Spec{Name: s.name + "/shorts", Summary: "The short exports of the " + s.name + " objects with these refs that you may read, in their order; " +
				"missing, deleted and refused refs are left out."},
			params: []Param{{Name: "refs", Type: "string[]", Desc: fmt.Sprintf("at most %d refs", maxShortRefs), Required: true}},
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				var refs []string
				if err := json.Unmarshal(fields["refs"], &refs); err != nil {
					return nil, InvalidField("refs", "must be a list of refs")
				}
				if len(refs) > maxShortRefs {
					return nil, InvalidField("refs", fmt.Sprintf("at most %d refs", maxShortRefs))
				}
				return readableShorts(c, s, refs)
			},
		})
	}
	if want("create") {
		app.addAction(&action{
			Spec:   Spec{Name: s.name + "/create", Summary: "Creates a " + s.name + " and returns its full export."},
			params: createParams,
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				obj := s.newObject()
				if d, ok := obj.(Defaulter); ok {
					d.Defaults()
				}
				if err := assign(s, obj, fields); err != nil {
					return nil, err
				}
				if err := c.Create(obj); err != nil {
					return nil, err
				}
				return Full(c, obj)
			},
		})
	}
	if want("update") {
		app.addAction(&action{
			Spec:   Spec{Name: s.name + "/update", Summary: "Changes the given fields of a " + s.name + " and returns its full export."},
			params: append([]Param{refParam, versionParam}, updateParams...),
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				obj, err := findChecked(c, s, fields)
				if err != nil {
					return nil, err
				}
				if raw, ok := fields["updated_at"]; ok {
					var seen time.Time
					if json.Unmarshal(raw, &seen) != nil {
						return nil, InvalidField("updated_at", "must be an RFC 3339 time")
					}
					// seconds: clients usually keep Unix-second timestamps
					if !seen.Truncate(time.Second).Equal(obj.record().UpdatedAt.Truncate(time.Second)) {
						return nil, Conflict(s.name + " was changed by someone else; reload it and try again")
					}
				}
				if err := Authorize(c, obj, Update); err != nil {
					return nil, err
				}
				delete(fields, "ref")
				delete(fields, "updated_at")
				if err := assign(s, obj, fields); err != nil {
					return nil, err
				}
				if err := c.Update(obj); err != nil {
					return nil, err
				}
				return Full(c, obj)
			},
		})
	}
	if want("delete") {
		app.addAction(&action{
			Spec:   Spec{Name: s.name + "/delete", Summary: "Deletes a " + s.name + "."},
			params: []Param{refParam},
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				obj, err := findChecked(c, s, fields)
				if err != nil {
					return nil, err
				}
				return nil, c.Delete(obj)
			},
		})
	}
	if want("list") {
		app.addAction(&action{
			Spec:   Spec{Name: s.name + "/list", Summary: "Lists " + s.name + " objects, newest first (shorts), one page at a time."},
			params: pageParams,
			call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
				limit, cursor, err := readPageParams(fields)
				if err != nil {
					return nil, err
				}
				scope := s.newObject().(Scoper)
				refs, next, err := pageRefs(c, s, limit, cursor, func(q *bun.SelectQuery) *bun.SelectQuery { return scope.Scope(c, q) })
				if err != nil {
					return nil, err
				}
				objs, err := s.load(c, refs)
				if err != nil {
					return nil, err
				}
				items := make([]any, 0, len(refs))
				for _, ref := range refs {
					if obj := objs[ref]; obj != nil {
						v, err := shape(c, obj, false)
						if err != nil {
							return nil, err
						}
						items = append(items, v)
					}
				}
				return newListPage(items, next), c.embed(s, items)
			},
		})
	}
}

// listPage is one page of a generated list: shorts and the cursor of the next page, null
// on the last.
type listPage struct {
	Items []any   `json:"items"`
	Next  *string `json:"next"`
}

func newListPage(items []any, next string) listPage {
	p := listPage{Items: items}
	if next != "" {
		p.Next = &next
	}
	return p
}

// findChecked loads the object named by the ref param and checks the Read policy; a missing or
// soft-deleted row is a 404, as in LoadOne.
func findChecked(c *Ctx, s *schema, fields map[string]json.RawMessage) (Model, error) {
	var ref string
	_ = json.Unmarshal(fields["ref"], &ref)
	obj, err := loadOne(c.Context(), c.DB(), s, "ref = ?", ref)
	if err != nil {
		return nil, err
	}
	if d, ok := obj.(SoftDeleter); obj == nil || ok && d.Deleted() {
		return nil, NotFound(s.name + " not found")
	}
	if err := Authorize(c, obj, Read); err != nil {
		return nil, err
	}
	return obj, nil
}

// assign decodes each present param into its field; null sets a pointer field to nil.
func assign(s *schema, obj Model, fields map[string]json.RawMessage) error {
	v := reflect.ValueOf(obj).Elem()
	for col, raw := range fields {
		f := s.byColumn[col]
		target := v.FieldByIndex(f.index)
		if f.goType.Kind() == reflect.Pointer {
			if string(raw) == "null" {
				target.Set(reflect.Zero(f.goType))
				continue
			}
			target.Set(reflect.New(f.goType.Elem()))
			target = target.Elem()
		}
		if err := json.Unmarshal(raw, target.Addr().Interface()); err != nil {
			switch target.Type() {
			case reflect.TypeFor[time.Time]():
				return InvalidField(col, "must be an RFC 3339 time")
			case reflect.TypeFor[Date]():
				return InvalidField(col, "must be a date (YYYY-MM-DD)")
			}
			return InvalidField(col, "is invalid")
		}
	}
	return nil
}

func crudParamType(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[time.Time]() {
		return "string"
	}
	kind, _ := paramType(t)
	return kind
}
