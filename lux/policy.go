package lux

import "errors"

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
