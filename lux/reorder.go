package lux

import (
	"fmt"
	"reflect"
)

// Reorder writes each ref's index in refs to the int column of its T, in one transaction: every
// row must pass FindFor(Update), and a row already in place is not written.
func Reorder[T any, PT interface {
	*T
	Model
}](c *Ctx, refs []string, column string) error {
	f, ok := schemaOf[T](c.App).byColumn[column]
	if !ok || !reflect.Zero(f.goType).CanInt() {
		panic(fmt.Sprintf("lux: Reorder: %s has no int column %q", reflect.TypeFor[T]().Name(), column))
	}
	return Tx(c, func(c *Ctx) error {
		for i, ref := range refs {
			obj, err := FindFor[T, PT](c, ref, Update)
			if err != nil {
				return err
			}
			v := reflect.ValueOf(obj).Elem().FieldByIndex(f.index)
			if v.Int() == int64(i) {
				continue
			}
			v.SetInt(int64(i))
			if err := c.Update(obj); err != nil {
				return err
			}
		}
		return nil
	})
}
