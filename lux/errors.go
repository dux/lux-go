package lux

import "net/http"

// Error is an error the caller can see: the API writes it as {"ok":false,"error":{...}} with
// Status, other routes as an error page or plain text. Any other error is a 500 (see App.fail).
type Error struct {
	Status  int               `json:"-"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	ID      string            `json:"id,omitempty"` // 500s only: names the entry in the exceptions log
}

func (e *Error) Error() string { return e.Message }

func Invalid(msg string) *Error {
	return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: msg}
}

func InvalidField(field, msg string) *Error {
	return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: field + " " + msg, Fields: map[string]string{field: msg}}
}

func Unauthorized(msg string) *Error {
	return &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: msg}
}

func Forbidden(msg string) *Error {
	return &Error{Status: http.StatusForbidden, Code: "forbidden", Message: msg}
}

// forbiddenField is a 403 on one field: a column the caller may not set.
func forbiddenField(field, msg string) *Error {
	return &Error{Status: http.StatusForbidden, Code: "forbidden", Message: field + " " + msg, Fields: map[string]string{field: msg}}
}

func NotFound(msg string) *Error {
	return &Error{Status: http.StatusNotFound, Code: "not_found", Message: msg}
}

func Conflict(msg string) *Error {
	return &Error{Status: http.StatusConflict, Code: "conflict", Message: msg}
}

// errorCodes is every code the API answers with, for the docs.
var errorCodes = []struct {
	code   string
	status int
	desc   string
}{
	{"invalid_request", 400, "bad body or failed validation; `fields` maps each bad param to its problem"},
	{"unauthorized", 401, "not logged in"},
	{"forbidden", 403, "the policy refused the action, or a cross-origin request; `fields` names a column the caller may not set"},
	{"csrf", 403, "a request with the session cookie lacks the session's `X-CSRF-Token` header"},
	{"not_found", 404, "no such object"},
	{"unknown_action", 404, "no such action"},
	{"method_not_allowed", 405, "actions take POST only"},
	{"conflict", 409, "the object changed since it was read; reload it and try again"},
	{"internal", 500, "the server failed; `id` names the error in the server log, and outside production `message` says what broke"},
}
