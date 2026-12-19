package lux

import (
	"fmt"
	"html/template"
	"reflect"
	"slices"
	"strings"
	"time"
)

// formCoreInput renders one built-in input kind (HtmlInput#as_*).
type formCoreInput func(f *Form, o formOpts, name string, info *ModelField) (string, error)

// formCoreInputs are the kinds every app has; "hidden" is a row of its own (Form.Row).
var formCoreInputs map[string]formCoreInput

func init() {
	plain := func(typ string) formCoreInput {
		return func(f *Form, o formOpts, name string, info *ModelField) (string, error) {
			o.set("type", typ)
			return "<input" + o.except("options").attrs() + " />", nil
		}
	}
	formCoreInputs = map[string]formCoreInput{
		"string":   func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) { return formString(o), nil },
		"text":     func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) { return formString(o), nil },
		"password": plain("password"),
		"email":    plain("email"),
		"range":    plain("range"),
		"file":     plain("file"),
		"raw": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
			o.set("style", "min-height: 300px; font-family: monospace; font-size: var(--text); background: #fdf2ff;")
			return formTextarea(o), nil
		},
		"memo": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
			o.set("wrap", "wrap")
			return formTextarea(o), nil
		},
		"textarea": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) { return formTextarea(o), nil },
		"date": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
			o.set("value", formDateProp(o.get("value"), f.reg.location()))
			return formPropsTag("input-date", o.except("options")), nil
		},
		"datetime": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
			o.set("value", formDatetimeProp(o.get("value"), f.reg.location()))
			return formPropsTag("input-datetime", o.except("options")), nil
		},
		"dialog": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) { return f.asDialog(o) },
		"checkbox": func(f *Form, o formOpts, name string, _ *ModelField) (string, error) {
			if o.get("label") == nil {
				o.set("label", formHumanLabel(name))
			}
			return formPropsTag("input-checkbox", o.except("hint", "options")), nil
		},
		"checkboxes": func(f *Form, o formOpts, name string, _ *ModelField) (string, error) {
			return f.asCheckboxes(o, name), nil
		},
		"select": func(f *Form, o formOpts, name string, info *ModelField) (string, error) {
			// the API takes a number column as a number (blank is null): api-form reads this
			if info != nil && slices.Contains([]reflect.Kind{reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64}, info.Type.Kind()) {
				o.setDefault("data-type", "number")
			}
			return f.asSelect(o, name, "input-select"), nil
		},
		"select_dialog": func(f *Form, o formOpts, name string, _ *ModelField) (string, error) {
			o.setDefault("heading", o.get("label"))
			return f.asSelect(o, name, "input-select-dialog"), nil
		},
		"cdn_file": func(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
			return formPropsTag("input-image", o.except("options")), nil
		},
		"cdn_image": formImage,
		"image":     formImage,
	}
}

func formImage(f *Form, o formOpts, _ string, _ *ModelField) (string, error) {
	o.set("is_image", true)
	return formPropsTag("input-image", o.except("options")), nil
}

// input renders the control of an `as` type: a built-in kind, else the app's registered one.
func (f *Form) input(as string, o formOpts, name string, info *ModelField) (string, error) {
	if fn := formCoreInputs[as]; fn != nil {
		return fn(f, o, name, info)
	}
	if fn := f.reg.inputs[as]; fn != nil {
		return fn(&FormInput{Form: f, Ctx: f.c, Name: name, Record: f.obj, opts: o})
	}
	return "", fmt.Errorf("row %s: unknown input type %q", name, as)
}

// formString is HtmlInput#as_string: a text input, with an optional prefix cell and icon.
func formString(o formOpts) string {
	icon, prefix := o.take("icon"), o.take("prefix")
	o.set("type", "text")
	o.setDefault("autocomplete", "off")
	o.setDefault("style", "width: 100%;")
	out := "<input" + o.except("options").attrs() + " />"
	if prefix != nil {
		out = `<table style="width: 100%;"><tr>
          <td style="background: #eee; color: #888; border: 1px solid #ddd; border-right: none; padding: 8px 10px 0 10px; width: 20px;">` + formEsc(prefix) + `</td>
          <td>` + out + `</td>
        </tr></table>`
	}
	if icon != nil {
		ic := formOpts{{"name", icon}, {"size", 20}, {"color", "#888"}, {"style", "position: absolute; right: 10px; top: 50%; transform: translateY(-50%); pointer-events: none;"}}
		out = `<div style="position: relative; width: 100%;">` + out + "<ui-icon" + ic.attrs() + "></ui-icon></div>"
	}
	return out
}

// formTextarea is HtmlInput#as_textarea: only these props reach input-textarea.
func formTextarea(o formOpts) string {
	val := o.get("value")
	if val == nil {
		val = ""
	}
	if list, ok := val.([]string); ok {
		val = strings.Join(list, "\n")
	}
	p := formOpts{{"name", o.get("name")}, {"id", o.get("id")}, {"value", val}, {"class", o.get("class")},
		{"style", o.get("style")}, {"max", o.get("max")}, {"wrap", o.get("wrap")}, {"placeholder", o.get("placeholder")}}
	return formPropsTag("input-textarea", p)
}

// formDateProp is the ISO text of a date value for input-date; a time is the day in loc.
func formDateProp(v any, loc *time.Location) any {
	switch x := v.(type) {
	case Date:
		if x.IsZero() {
			return nil
		}
		return x.String()
	case time.Time:
		if x.IsZero() {
			return nil
		}
		return DateOf(x.In(loc)).String()
	}
	if formNil(v) {
		return nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		return formDateProp(rv.Elem().Interface(), loc)
	}
	if s := formText(v); s != "" {
		return s
	}
	return nil
}

// formDatetimeProp is YYYY-MM-DDTHH:MM in loc, for input-datetime.
func formDatetimeProp(v any, loc *time.Location) any {
	switch x := v.(type) {
	case time.Time:
		if x.IsZero() {
			return nil
		}
		return x.In(loc).Format("2006-01-02T15:04")
	case Date:
		if x.IsZero() {
			return nil
		}
		return x.String() + "T00:00"
	}
	if formNil(v) {
		return nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		return formDatetimeProp(rv.Elem().Interface(), loc)
	}
	if s := formText(v); s != "" {
		return s
	}
	return nil
}

// asDialog is HtmlInput#as_dialog: a picker that opens a dialog; "class" names the registered
// model ("org") whose record gives the title (its DisplayName, else its Name column).
func (f *Form) asDialog(o formOpts) (string, error) {
	key := o.takeStr("class")
	if key == "" {
		return "", fmt.Errorf("row %s: the dialog input needs a \"class\" (model name)", o.str("name"))
	}
	title := "- select"
	if ref := o.str("value"); ref != "" {
		if s := f.c.App.byName[key]; s != nil {
			if m, err := loadOne(f.c.Context(), f.c.DB(), s, "ref = ?", ref); err == nil && m != nil {
				if d, ok := m.(SoftDeleter); !ok || !d.Deleted() {
					title = formTruncate(formRecordName(m), 50)
				}
			}
		}
	}
	o.set("title", title)
	return formPropsTag("input-dialog", o.except("options")), nil
}

// formRecordName is the name a record shows: DisplayName(), else its Name field.
func formRecordName(m any) string {
	if d, ok := m.(interface{ DisplayName() string }); ok {
		return d.DisplayName()
	}
	v := reflect.ValueOf(m)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct {
		f := v.FieldByName("Name")
		switch {
		case f.IsValid() && f.Kind() == reflect.String:
			return f.String()
		case f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() && f.Elem().Kind() == reflect.String:
			return f.Elem().String()
		}
	}
	return ""
}

func formTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// formSelectOptions renders the <option> tags, led by the "null" option when given.
func formSelectOptions(opts [][2]string, null any) string {
	var parts []string
	if null != nil && formText(null) != "" {
		parts = append(parts, `<option value="">`+formEsc(null)+`</option>`)
	}
	for _, p := range opts {
		parts = append(parts, `<option value="`+template.HTMLEscapeString(p[0])+`">`+template.HTMLEscapeString(p[1])+`</option>`)
	}
	return strings.Join(parts, "\n")
}

// asSelect is HtmlInput#as_select and #as_select_dialog: the Fez select with its options inside.
func (f *Form) asSelect(o formOpts, name, tag string) string {
	opts := f.optionList(o, name)
	null := o.take("null")
	body := formSelectOptions(opts, null)
	rest := o.except("label", "hint", "was", "options")
	if v := rest.get("value"); v != nil {
		rest.set("value", formText(v))
	}
	return "<" + tag + rest.attrs() + ">" + body + "</" + tag + ">"
}

// asCheckboxes is HtmlInput#as_checkboxes: one checkbox per option, posted as name[].
func (f *Form) asCheckboxes(o formOpts, name string) string {
	opts := f.optionList(o, name)
	null := o.take("null")
	var values []string
	switch x := o.take("value").(type) {
	case []string:
		values = x
	case string:
		if x != "" {
			values = []string{x}
		}
	}
	htmlName := o.str("name")
	if !strings.HasSuffix(htmlName, "[]") {
		htmlName += "[]"
	}
	o.set("name", htmlName)
	o.set("type", "checkbox")
	attrs := o.except("id", "label", "hint", "was", "options")

	var body []string
	body = append(body, `<input type="hidden" name="`+template.HTMLEscapeString(htmlName)+`" value="" />`)
	box := func(value string, checked bool, text any) string {
		a := attrs.except("value")
		a.set("value", value)
		if checked {
			a.set("checked", true)
		}
		return "<label><input" + a.attrs() + " /> " + formEsc(text) + "</label>"
	}
	if null != nil && formText(null) != "" {
		body = append(body, box("", false, null))
	}
	for _, p := range opts {
		checked := false
		for _, v := range values {
			checked = checked || v == p[0]
		}
		body = append(body, box(p[0], checked, p[1]))
	}
	return `<div class="form-checkboxes">` + strings.Join(body, "\n") + `</div>`
}
