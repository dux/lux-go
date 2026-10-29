package lux

import (
	"errors"
	"reflect"
)

// Action is what a policy is asked about.
type Action string

const (
	Read   Action = "read"
	Create Action = "create"
	Update Action = "update"
	Delete Action = "delete"
)

// Authorize asks obj.Can unless c runs as system. A plain error from Can becomes a 403 with its
// message.
func Authorize(c *Ctx, obj Model, a Action) error {
	if c.system {
		return nil
	}
	err := obj.Can(c, a)
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Forbidden(err.Error())
}

// FieldPolicy is an optional per-column write rule of a model, asked after Can: by Create about
// each column it sets, by Update about each column that differs from the stored row. Only the
// columns the generated create and update take are asked (not Record, not lux:"readonly"), and
// never for a system context. A column CanSet does not refuse is allowed.
type FieldPolicy interface {
	CanSet(c *Ctx, column string) error
}

// authorizeFields asks obj's FieldPolicy about the columns a non-system c sets: on create (old
// nil) the ones with a value, on update the ones that differ from old. A plain error from CanSet
// becomes a 403 field error with its message.
func (s *schema) authorizeFields(c *Ctx, old, obj Model) error {
	fp, ok := obj.(FieldPolicy)
	if !ok || c.system {
		return nil
	}
	nv := reflect.ValueOf(obj).Elem()
	var ov reflect.Value
	if old != nil {
		ov = reflect.ValueOf(old).Elem()
	}
	for i := range s.fields {
		f := &s.fields[i]
		if f.record || f.readonly {
			continue
		}
		v := nv.FieldByIndex(f.index)
		if old == nil && isEmpty(v) || old != nil && sameValue(ov.FieldByIndex(f.index), v) {
			continue
		}
		err := fp.CanSet(c, f.column)
		if err == nil {
			continue
		}
		var e *Error
		if errors.As(err, &e) {
			return e
		}
		return forbiddenField(f.column, err.Error())
	}
	return nil
}

// isEmpty: the zero value, or an empty slice or map.
func isEmpty(v reflect.Value) bool {
	return v.IsZero() || (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.Len() == 0
}
