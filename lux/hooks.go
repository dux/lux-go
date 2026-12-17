package lux

import "reflect"

// BeforeSaver is optional; Create and Update run it after the policy, before validation, inside
// the write's transaction: the place to normalize fields and fill defaults. op is Create or
// Update; an error aborts the write.
type BeforeSaver interface {
	BeforeSave(c *Ctx, op Action) error
}

// Defaulter is optional; the generated create calls Defaults on the new record before it decodes
// the params, so a sent zero value (0, false, "") overrides a default instead of reading as
// "not sent". Code that builds records itself sets its fields.
type Defaulter interface {
	Defaults()
}

// AfterSaver is optional; Create and Update run it once the row is written, inside the write's
// transaction: writes done with c join it, and an error rolls everything back. op is Create or
// Update.
type AfterSaver interface {
	AfterSave(c *Ctx, op Action) error
}

// BeforeDeleter is optional; Delete runs it after the policy, before the row is deleted, inside
// the write's transaction: an error keeps the row.
type BeforeDeleter interface {
	BeforeDelete(c *Ctx) error
}

// AfterDeleter is optional; Delete runs it once the row is deleted, inside the write's
// transaction, like AfterSaver.
type AfterDeleter interface {
	AfterDelete(c *Ctx) error
}

// saving is the Create or Update a Record is in, for Changed.
type saving struct {
	s   *schema
	old Model // the stored row an update read FOR UPDATE; nil on create
}

// Changed is the field monitor of the save hooks (BeforeSave, Validate, AfterSave): whether
// this write changes the column field of obj that field points at, and its stored value. An
// update compares with the stored row as Postgres stores values (sameValue); on create every
// column with a value is changed and old is the zero value. Outside a Create or Update of obj,
// and in the delete hooks, nothing is changed. A field that is not a column of obj panics.
//
//	func (t *Task) AfterSave(c *lux.Ctx, op lux.Action) error {
//		if old, ok := lux.Changed(t, &t.StatusRef); ok {
//			return c.Create(&Log{TaskRef: t.Ref, Text: "status " + old + " -> " + t.StatusRef})
//		}
//		return nil
//	}
func Changed[V any](obj Model, field *V) (old V, changed bool) {
	w := obj.record().saving
	if w == nil {
		return old, false
	}
	nv := reflect.ValueOf(obj).Elem()
	f := w.s.fieldAt(nv, reflect.ValueOf(field))
	var ov reflect.Value
	if w.old != nil {
		ov = reflect.ValueOf(w.old).Elem()
		old = ov.FieldByIndex(f.index).Interface().(V)
	}
	return old, f.differs(ov, nv)
}

// fieldAt is the column whose field of the object v the pointer p addresses.
func (s *schema) fieldAt(v, p reflect.Value) *field {
	for i := range s.fields {
		f := &s.fields[i]
		if fv := v.FieldByIndex(f.index); fv.Addr().Pointer() == p.Pointer() && fv.Type() == p.Type().Elem() {
			return f
		}
	}
	panic("lux: Changed: not a column of " + s.name)
}
