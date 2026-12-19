package lux

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"reflect"
	"strconv"
	"strings"
)

// formOpt is one option of a row; options keep their order, as the markup attributes do.
type formOpt struct {
	k string
	v any
}

type formOpts []formOpt

func parseFormOpts(what string, kv []any) (formOpts, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("%s: odd number of options", what)
	}
	o := make(formOpts, 0, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("%s: option name %v is not a string", what, kv[i])
		}
		// Ruby's collection: is the options: here
		if k == "collection" {
			k = "options"
		}
		o.set(k, kv[i+1])
	}
	return o, nil
}

func (o formOpts) index(k string) int {
	for i := range o {
		if o[i].k == k {
			return i
		}
	}
	return -1
}

func (o formOpts) has(k string) bool { return o.index(k) >= 0 }

func (o formOpts) get(k string) any {
	if i := o.index(k); i >= 0 {
		return o[i].v
	}
	return nil
}

func (o *formOpts) set(k string, v any) {
	if i := o.index(k); i >= 0 {
		(*o)[i].v = v
		return
	}
	*o = append(*o, formOpt{k, v})
}

// setDefault is Ruby's `opts[k] ||= v`.
func (o *formOpts) setDefault(k string, v any) {
	if i := o.index(k); i < 0 || (*o)[i].v == nil {
		o.set(k, v)
	}
}

func (o *formOpts) take(k string) any {
	i := o.index(k)
	if i < 0 {
		return nil
	}
	v := (*o)[i].v
	*o = append((*o)[:i:i], (*o)[i+1:]...)
	return v
}

func (o *formOpts) takeStr(k string) string { return formText(o.take(k)) }

func (o formOpts) str(k string) string { return formText(o.get(k)) }

func (o formOpts) except(keys ...string) formOpts {
	out := make(formOpts, 0, len(o))
	for _, p := range o {
		skip := false
		for _, k := range keys {
			skip = skip || p.k == k
		}
		if !skip {
			out = append(out, p)
		}
	}
	return out
}

// formNil is true for nil and for a nil pointer, map, slice or interface inside an interface.
func formNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// formText is an option as text; a float prints as Ruby's Float#to_s does (8 is "8.0").
func formText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case template.HTML:
		return string(x)
	case Date:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case int, int32, int64:
		return fmt.Sprint(x)
	case float64:
		out := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.ContainsAny(out, ".NI") {
			out += ".0"
		}
		return out
	}
	if formNil(v) {
		return ""
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		return formText(rv.Elem().Interface())
	}
	return fmt.Sprint(v)
}

// formAttr is one HTML attribute, nothing for a nil or false value.
func formAttr(k string, v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if !x {
			return ""
		}
		return ` ` + k + `="true"`
	}
	if formNil(v) {
		return ""
	}
	return ` ` + k + `="` + template.HTMLEscapeString(formText(v)) + `"`
}

// attrs renders the options as attributes.
func (o formOpts) attrs() string {
	var b strings.Builder
	for _, p := range o {
		b.WriteString(formAttr(p.k, p.v))
	}
	return b.String()
}

// formJSON is a prop value as JSON: pointers dereferenced, dates ISO, a zero date null.
func formJSON(v any) any {
	switch x := v.(type) {
	case Date:
		if x.IsZero() {
			return nil
		}
		return x.String()
	case template.HTML:
		return string(x)
	}
	if formNil(v) {
		return nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		return formJSON(rv.Elem().Interface())
	}
	return v
}

// props is the options as the ordered JSON object of a data-props attribute.
func (o formOpts) props() string {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(p.k)
		b.Write(key)
		b.WriteByte(':')
		var val bytes.Buffer
		enc := json.NewEncoder(&val)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(formJSON(p.v)); err != nil {
			val.Reset()
			val.WriteString("null\n")
		}
		b.Write(bytes.TrimRight(val.Bytes(), "\n"))
	}
	b.WriteByte('}')
	return b.String()
}

// formPropsTag is `{ 'data-props': opts.to_json }.tag(name)`.
func formPropsTag(name string, o formOpts) string {
	esc := strings.NewReplacer("&", "&amp;", "'", "&#39;", "<", "&lt;", ">", "&gt;").Replace(o.props())
	return `<` + name + ` data-props='` + esc + `'></` + name + `>`
}

func formEsc(v any) string {
	if h, ok := v.(template.HTML); ok {
		return string(h)
	}
	return template.HTMLEscapeString(formText(v))
}

// formBlank is Ruby's blank?: nil, false, empty text or list.
func formBlank(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case string:
		return strings.TrimSpace(x) == ""
	case Date:
		return x.IsZero()
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map {
		return rv.Len() == 0
	}
	return false
}

// formTruth is Ruby truthiness for a template value.
func formTruth(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case template.HTML:
		return x != ""
	}
	if formNil(v) {
		return false
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map:
		return rv.Len() > 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	}
	return true
}
