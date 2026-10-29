// Package ptr converts between values and the pointers nullable model columns use.
package ptr

import "time"

// Val is *p, the zero value for nil.
func Val[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// NonZero is a pointer to v, nil for the zero value: a blank form field writes NULL.
func NonZero[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// Unix is *t as Unix seconds, nil for nil.
func Unix(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	v := t.Unix()
	return &v
}
