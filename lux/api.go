package lux

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
)

// Spec describes one API action, called as POST /api/<Name>.
type Spec struct {
	Name    string // "group/action"
	Summary string
	Public  bool // callable by guests
}

// Param is one body key of an action.
type Param struct {
	Name     string
	Type     string // string|integer|number|boolean|date|string[]|number[]|date[]|object|object[]|json
	Desc     string
	Required bool
	Nullable bool // null is a value that clears the field, not "absent"
}

type action struct {
	Spec
	params []Param
	call   func(c *Ctx, fields map[string]json.RawMessage) (any, error)
}

func (a *action) group() string {
	group, _, _ := strings.Cut(a.Name, "/")
	return group
}

var actionName = regexp.MustCompile(`^[a-z][a-z0-9_]*/[a-z][a-z0-9_]*$`)

const maxRequestBody = 1 << 20

// API registers a custom action. P is a struct whose fields are the body params: the json tag
// names them, lux:"required" requires them, doc:"..." describes them.
//
//	lux.API(app, lux.Spec{Name: "project/mine", Summary: "My projects."}, func(c *lux.Ctx, p struct{}) (any, error) { ... })
func API[P any](app *App, spec Spec, fn func(c *Ctx, p P) (any, error)) {
	app.mustNotStart()
	t := reflect.TypeFor[P]()
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("lux: action %s: params must be a struct, got %s", spec.Name, t))
	}
	var params []Param
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			panic(fmt.Sprintf("lux: action %s: %s.%s needs a json tag", spec.Name, t.Name(), f.Name))
		}
		kind, ok := paramType(f.Type)
		if !ok {
			panic(fmt.Sprintf("lux: action %s: %s.%s: unsupported type %s", spec.Name, t.Name(), f.Name, f.Type))
		}
		required := false
		if tag := f.Tag.Get("lux"); tag != "" {
			if tag != "required" {
				panic(fmt.Sprintf("lux: action %s: %s.%s: unknown lux tag %q", spec.Name, t.Name(), f.Name, tag))
			}
			required = true
		}
		params = append(params, Param{Name: name, Type: kind, Desc: f.Tag.Get("doc"), Required: required})
	}
	app.addAction(&action{Spec: spec, params: params, call: func(c *Ctx, fields map[string]json.RawMessage) (any, error) {
		var p P
		encoded, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(encoded, &p); err != nil {
			return nil, Invalid(err.Error())
		}
		return fn(c, p)
	}})
}

// APIParams is an API call's body by param name, as APIBefore hooks get it.
type APIParams map[string]json.RawMessage

// String is the string param name, "" when absent or not a string.
func (p APIParams) String(name string) string {
	var s string
	if json.Unmarshal(p[name], &s) != nil {
		return ""
	}
	return s
}

// APIBefore adds a hook that runs before every API action, custom and generated, once its params
// passed the action's checks: name is "group/action". An error refuses the call. It is the one
// place for a rule about a param every action shares, such as access to the object it names.
func (a *App) APIBefore(h func(c *Ctx, name string, params APIParams) error) {
	a.mustNotStart()
	a.apiBefore = append(a.apiBefore, h)
}

// paramType maps a Go field type to its API type.
func paramType(t reflect.Type) (string, bool) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case reflect.TypeFor[string]():
		return "string", true
	case reflect.TypeFor[bool]():
		return "boolean", true
	case reflect.TypeFor[int](), reflect.TypeFor[int32](), reflect.TypeFor[int64]():
		return "integer", true
	case reflect.TypeFor[float64]():
		return "number", true
	case reflect.TypeFor[[]string]():
		return "string[]", true
	case reflect.TypeFor[[]float64]():
		return "number[]", true
	case reflect.TypeFor[Date]():
		return "date", true
	case reflect.TypeFor[[]Date]():
		return "date[]", true
	case reflect.TypeFor[map[string]any]():
		return "object", true
	case reflect.TypeFor[[]map[string]any]():
		return "object[]", true
	case reflect.TypeFor[json.RawMessage]():
		return "json", true
	}
	return "", false
}

// addAction expects registration still open; the caller checks it.
func (a *App) addAction(act *action) {
	if !actionName.MatchString(act.Name) {
		panic(fmt.Sprintf("lux: action name %q must match %s", act.Name, actionName))
	}
	if _, dup := a.actions[act.Name]; dup {
		panic(fmt.Sprintf("lux: action %s already registered", act.Name))
	}
	seen := map[string]bool{}
	for _, p := range act.params {
		if seen[p.Name] {
			panic(fmt.Sprintf("lux: action %s: param %q twice", act.Name, p.Name))
		}
		seen[p.Name] = true
	}
	a.actions[act.Name] = act
}

func (a *App) serveAction(c *Ctx) error {
	r := c.R
	name := r.PathValue("model") + "/" + r.PathValue("action")
	act, ok := a.actions[name]
	if !ok {
		return &Error{Status: http.StatusNotFound, Code: "unknown_action", Message: "no action " + name + "; see GET /api"}
	}
	data, err := a.runAction(c, act)
	if err != nil {
		return err
	}
	return c.OK(data)
}

type envelope struct {
	OK      bool                      `json:"ok"`
	Data    any                       `json:"data"`
	Include map[string]map[string]any `json:"include,omitempty"`
}

// failure is the envelope with no data key.
type failure struct {
	OK    bool   `json:"ok"`
	Error *Error `json:"error"`
}

// runAction is POST /api/<name>: the HTTP half (Origin, body), then callAction.
func (a *App) runAction(c *Ctx, act *action) (any, error) {
	r := c.R
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
			return nil, Forbidden("cross-origin request")
		}
	}
	// Content-Type is checked once the body is read: an empty body needs none, since SameSite=Lax
	// cookies and the Origin check already keep cross-site form posts out.
	fields, err := readJSONBody(c.W, r)
	if err != nil {
		return nil, err
	}
	return a.callAction(c, act, fields)
}

// callAction runs act for c with fields after every check a call gets: the login, the params and
// the APIBefore hooks. POST /api and the api template func both go through it.
func (a *App) callAction(c *Ctx, act *action, fields map[string]json.RawMessage) (any, error) {
	if !act.Public && c.UserRef() == "" {
		return nil, Unauthorized("log in first")
	}
	if err := checkParams(act, fields); err != nil {
		return nil, err
	}
	for _, h := range a.apiBefore {
		if err := h(c, act.Name, APIParams(fields)); err != nil {
			return nil, err
		}
	}
	return act.call(c, fields)
}

// CallAPI runs the action name for c's user from Go, with every check of POST /api/<name>: the
// login (unless Public), the param types, unknown and required params, and the APIBefore hooks.
// params is anything that encodes to a JSON object (a map or a struct), nil for none; the result
// is the action's Go value, not its JSON. Seeds and tests drive an app through it; it never
// caches, so a write runs each time.
func (a *App) CallAPI(c *Ctx, name string, params any) (any, error) {
	act, ok := a.actions[name]
	if !ok {
		return nil, fmt.Errorf("lux: CallAPI: no action %s", name)
	}
	fields := map[string]json.RawMessage{}
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("lux: CallAPI %s: %w", name, err)
		}
		if err := json.Unmarshal(encoded, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("lux: CallAPI %s: params must encode to a JSON object", name)
		}
	}
	return a.callAction(c, act, fields)
}

// apiCall is the "api" template func: {{api $ "group/action" "key" value ...}} runs the action
// for the page's user with every check of POST /api/group/action and returns its result as Go
// data; a refusal fails the page with its status. The same call again in one request reuses the
// first result.
func (a *App) apiCall(data any, name string, pairs ...any) (any, error) {
	c, err := PageCtx(data, "api")
	if err != nil {
		return nil, err
	}
	act, ok := a.actions[name]
	if !ok {
		return nil, fmt.Errorf("lux: api: no action %s", name)
	}
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("lux: api %s: params come as key, value pairs", name)
	}
	fields := make(map[string]json.RawMessage, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("lux: api %s: param name %v is not a string", name, pairs[i])
		}
		if fields[key], err = json.Marshal(pairs[i+1]); err != nil {
			return nil, fmt.Errorf("lux: api %s: param %s: %w", name, key, err)
		}
	}
	sorted, _ := json.Marshal(fields) // map keys come out sorted
	memo := name + string(sorted)
	if v, ok := c.apiResults[memo]; ok {
		return v, nil
	}
	v, err := a.callAction(c, act, fields)
	if err != nil {
		return nil, err
	}
	if c.apiResults == nil {
		c.apiResults = map[string]any{}
	}
	c.apiResults[memo] = v
	return v, nil
}

// readJSONBody decodes the body as one JSON object, empty when there is no body.
func readJSONBody(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err != nil {
		return nil, Invalid("the body must be at most 1 MiB")
	}
	fields := map[string]json.RawMessage{}
	if body = bytes.TrimSpace(body); len(body) > 0 {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			return nil, Invalid("Content-Type must be application/json")
		}
		if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
			return nil, Invalid("the body must be one JSON object")
		}
	}
	return fields, nil
}

// checkParams checks fields against act's params: unknown keys are refused, null is absent
// (dropped) unless the param is Nullable, and type and required errors come back together.
func checkParams(act *action, fields map[string]json.RawMessage) error {
	params := map[string]Param{}
	for _, p := range act.params {
		params[p.Name] = p
	}
	for key, value := range fields {
		if _, ok := params[key]; !ok {
			return Invalid(fmt.Sprintf("%s takes no param %q; it takes: %s", act.Name, key, paramNames(act)))
		}
		if string(value) == "null" && !params[key].Nullable {
			delete(fields, key)
		}
	}
	bad := &Error{Status: http.StatusBadRequest, Code: "invalid_request", Fields: map[string]string{}}
	var msgs []string
	for _, p := range act.params {
		value, present := fields[p.Name]
		msg := ""
		switch {
		case present && string(value) != "null" && !typeOK(p.Type, value):
			msg = "must be " + typeNoun(p.Type)
		case p.Required && blank(value):
			msg = "is required"
		}
		if msg != "" {
			bad.Fields[p.Name] = msg
			msgs = append(msgs, p.Name+" "+msg)
		}
	}
	if len(msgs) > 0 {
		bad.Message = strings.Join(msgs, ", ")
		return bad
	}
	return nil
}

func typeOK(kind string, value json.RawMessage) bool {
	var err error
	switch kind {
	case "string":
		var v string
		err = json.Unmarshal(value, &v)
	case "integer":
		var v int64
		err = json.Unmarshal(value, &v)
	case "number":
		var v float64
		err = json.Unmarshal(value, &v)
	case "boolean":
		var v bool
		err = json.Unmarshal(value, &v)
	case "string[]":
		var v []string
		err = json.Unmarshal(value, &v)
	case "number[]":
		var v []float64
		err = json.Unmarshal(value, &v)
	case "date":
		var v Date
		err = json.Unmarshal(value, &v)
	case "date[]":
		var v []Date
		err = json.Unmarshal(value, &v)
	case "object":
		var v map[string]any
		err = json.Unmarshal(value, &v)
	case "object[]":
		var v []map[string]any
		err = json.Unmarshal(value, &v)
	default:
		return json.Valid(value)
	}
	return err == nil
}

func typeNoun(kind string) string {
	switch kind {
	case "string":
		return "a string"
	case "integer":
		return "an integer"
	case "number":
		return "a number"
	case "boolean":
		return "true or false"
	case "string[]":
		return "an array of strings"
	case "number[]":
		return "an array of numbers"
	case "date":
		return "a date (YYYY-MM-DD)"
	case "date[]":
		return "an array of dates (YYYY-MM-DD)"
	case "object":
		return "an object"
	case "object[]":
		return "an array of objects"
	}
	return "valid JSON"
}

// blank is a missing required value: absent, a whitespace-only string or an empty array.
func blank(value json.RawMessage) bool {
	if len(value) == 0 {
		return true
	}
	var text string
	if json.Unmarshal(value, &text) == nil {
		return strings.TrimSpace(text) == ""
	}
	var list []any
	if json.Unmarshal(value, &list) == nil {
		return len(list) == 0
	}
	return false
}

func paramNames(act *action) string {
	if len(act.params) == 0 {
		return "nothing"
	}
	names := make([]string, len(act.params))
	for i, p := range act.params {
		names[i] = p.Name
	}
	return strings.Join(names, ", ")
}

// serveAPINotFound answers every other /api/ path: 405 for a non-POST action path, else 404.
func (a *App) serveAPINotFound(c *Ctx) error {
	r := c.R
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" && r.Method != http.MethodPost {
		c.W.Header().Set("Allow", http.MethodPost)
		return &Error{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "actions take POST only; see GET /api"}
	}
	return &Error{Status: http.StatusNotFound, Code: "unknown_action", Message: fmt.Sprintf("%s %s is not an API route; see GET /api", r.Method, r.URL.Path)}
}
