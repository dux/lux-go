package lux

import "reflect"

// SoftDeleter is optional on a model whose deleted rows stay in the table; LoadOne and FindFor
// treat a deleted row as missing.
type SoftDeleter interface{ Deleted() bool }

// LoadOne is the T with ref through the row cache (Load, no policy check), 404 when it is missing
// or soft-deleted. The caller checks access.
func LoadOne[T any, PT interface {
	*T
	Model
}](c *Ctx, ref string) (PT, error) {
	m, err := Load[T, PT](c, []string{ref})
	if err != nil {
		return nil, err
	}
	return live(m[ref])
}

// FindFor is the T with ref once its policy allows Read and a; 404 when it is missing or
// soft-deleted, before any policy is asked, so a deleted row never answers 403.
func FindFor[T any, PT interface {
	*T
	Model
}](c *Ctx, ref string, a Action) (PT, error) {
	m, err := loadOne(c.Context(), c.DB(), schemaOf[T](c.App), "ref = ?", ref)
	if err != nil {
		return nil, err
	}
	var obj PT
	if m != nil {
		obj = m.(PT)
	}
	if obj, err = live(obj); err != nil {
		return nil, err
	}
	if err := Authorize(c, obj, Read); err != nil {
		return nil, err
	}
	if a != Read {
		if err := Authorize(c, obj, a); err != nil {
			return nil, err
		}
	}
	return obj, nil
}

func live[T any, PT interface {
	*T
	Model
}](obj PT) (PT, error) {
	if d, ok := any(obj).(SoftDeleter); obj == nil || ok && d.Deleted() {
		return nil, NotFound(reflect.TypeFor[T]().Name() + " not found")
	}
	return obj, nil
}
