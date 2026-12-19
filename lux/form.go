package lux

import (
	"encoding/json"
	"fmt"
	"html/template"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Forms: lux-fw's HtmlForm (`form`, `f.row`, `f.submit`) and HtmlInput (`as_*`) on api-form.
//
// A form is the api-form element written in the view plus a *Form from the `form` template func
// that renders what goes inside; the rows are the markup and Fez inputs HtmlInput renders (see
// README "Forms").

// NewForm is the `form` template func: the form of obj (a loaded record: update; a new one:
// create) or of no model when obj is nil. Options: "done" (a done handler of api-form, refresh by
// default, "follow" for the record's page), "action" (replaces the /api/<model>/<verb> derived
// from the record). A record the viewer may not save renders an error notice instead of rows.
func NewForm(c *Ctx, obj any, kv ...any) (*Form, error) {
	o, err := parseFormOpts("form", kv)
	if err != nil {
		return nil, err
	}
	f := &Form{c: c, reg: &c.App.forms, rendered: map[string]bool{}}
	if !formNil(obj) {
		f.obj = obj
		f.fields = ModelFields(reflect.TypeOf(obj))
		m, ok := obj.(Model)
		if !ok {
			return nil, fmt.Errorf("form: %T is not a model", obj)
		}
		name, err := formModelName(c.App, obj)
		if err != nil {
			return nil, err
		}
		verb, action := "create", Create
		if formRef(obj) != "" {
			verb, action = "update", Update
		}
		f.Action = "/api/" + name + "/" + verb
		if err := Authorize(c, m, action); err != nil {
			msg := err.Error()
			if e, ok := err.(*Error); ok {
				msg = e.Message
			}
			f.denied, _, _ = strings.Cut(msg, " - ")
		}
	}
	if a := o.str("action"); a != "" {
		f.Action = a
	}
	f.Done = o.str("done")
	if f.Done == "" {
		f.Done = "refresh"
	}
	if f.Done == "follow" && f.reg.recordPath != nil {
		if m, ok := obj.(Model); ok && !formNil(obj) {
			if p := f.reg.recordPath(m); p != "" {
				if formRef(obj) == "" {
					p = strings.TrimSuffix(p, "/") + "/REF"
				}
				f.Done = p
			}
		}
	}
	return f, nil
}

// FormField is the `field` template func: a row of a form without a record.
//
//	{{field $ "disposal_date" "as" "date" "label" "Datum" "value" (today $)}}
func FormField(c *Ctx, name string, kv ...any) (template.HTML, error) {
	f := &Form{c: c, reg: &c.App.forms, rendered: map[string]bool{}}
	return f.Row(name, kv...)
}

func formTemplateFuncs() template.FuncMap {
	return template.FuncMap{
		"form": func(data any, obj any, kv ...any) (*Form, error) {
			c, err := PageCtx(data, "form")
			if err != nil {
				return nil, err
			}
			return NewForm(c, obj, kv...)
		},
		"field": func(data any, name string, kv ...any) (template.HTML, error) {
			c, err := PageCtx(data, "field")
			if err != nil {
				return "", err
			}
			return FormField(c, name, kv...)
		},
	}
}

// --- model fields ---

// ModelField is what a model struct says about a column: its form tags and where the field lives.
type ModelField struct {
	Col, Label, Hint, As, Icon, Options, Default string
	Type                                         reflect.Type // without pointers
	Index                                        []int        // for reflect.Value.FieldByIndex
}

var modelFieldCache sync.Map // reflect.Type -> map[string]*ModelField

// ModelFields are the columns of a model struct by bun name, with the `label`, `hint`, `as`,
// `icon`, `options` and `default` tags.
func ModelFields(t reflect.Type) map[string]*ModelField {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if cached, ok := modelFieldCache.Load(t); ok {
		return cached.(map[string]*ModelField)
	}
	out := map[string]*ModelField{}
	var walk func(t reflect.Type, prefix []int)
	walk = func(t reflect.Type, prefix []int) {
		for i := range t.NumField() {
			sf := t.Field(i)
			idx := append(append([]int{}, prefix...), i)
			if sf.Anonymous {
				if sf.Type.Kind() == reflect.Struct && sf.Name != "BaseModel" {
					walk(sf.Type, idx)
				}
				continue
			}
			col, _, _ := strings.Cut(sf.Tag.Get("bun"), ",")
			if col == "" || col == "-" || !sf.IsExported() {
				continue
			}
			ft := sf.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			out[col] = &ModelField{
				Col: col, Label: sf.Tag.Get("label"), Hint: sf.Tag.Get("hint"), As: sf.Tag.Get("as"),
				Icon: sf.Tag.Get("icon"), Options: sf.Tag.Get("options"), Default: sf.Tag.Get("default"), Type: ft, Index: idx,
			}
		}
	}
	if t.Kind() == reflect.Struct {
		walk(t, nil)
	}
	modelFieldCache.Store(t, out)
	return out
}

// formFieldValue is the value of a column, nil for NULL or an unknown column.
func formFieldValue(obj any, info *ModelField) any {
	if formNil(obj) || info == nil {
		return nil
	}
	v := reflect.ValueOf(obj)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	f := v.FieldByIndex(info.Index)
	for f.Kind() == reflect.Pointer {
		if f.IsNil() {
			return nil
		}
		f = f.Elem()
	}
	// a new record's plain number column is NULL in Ruby (an empty input), not 0; money keeps 0,00
	if f.IsZero() && info.As != "currency" && info.Default == "" && v.Kind() == reflect.Struct {
		switch f.Kind() {
		case reflect.Int, reflect.Int32, reflect.Int64, reflect.Float64:
			if ref := v.FieldByName("Ref"); ref.IsValid() && ref.Kind() == reflect.String && ref.String() == "" {
				return nil
			}
		}
	}
	return f.Interface()
}

// formRef is the ref of a model, "" for a new one.
func formRef(m any) string {
	v := reflect.ValueOf(m)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return ""
	}
	f := v.FieldByName("Ref")
	if f.IsValid() && f.Kind() == reflect.String {
		return f.String()
	}
	return ""
}

// formHumanLabel is the label of a column without a tag: "operation_ref" -> "Operation",
// "unit_price" -> "Unit price" (HtmlForm#row_prepare).
func formHumanLabel(name string) string {
	s := strings.ReplaceAll(name, "_", " ")
	for _, suffix := range []string{" sid", " id", " ref"} {
		s = strings.TrimSuffix(s, suffix)
	}
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// --- the form ---

// Form is what the `form` func hands a view: the record, the API action and what a row and a
// submit button render.
type Form struct {
	// Action is the API path the api-form posts to, Done its done handler.
	Action, Done string

	c        *Ctx
	reg      *formRegistry
	obj      any
	fields   map[string]*ModelField
	rendered map[string]bool
	denied   string
	noticed  bool
}

// Ctx is the request the form renders for.
func (f *Form) Ctx() *Ctx { return f.c }

// Record is the record the form edits, nil without one.
func (f *Form) Record() any { return f.obj }

// Denied is true when the viewer may not save the record: a view then shows Notice instead of
// its fieldsets, as Ruby's `form` skips its block.
func (f *Form) Denied() bool { return f.denied != "" }

// Notice is the error that replaces a form the viewer may not save.
func (f *Form) Notice() template.HTML { return f.notice() }

// notice is the error that replaces a form the viewer may not save, once.
func (f *Form) notice() template.HTML {
	if f.noticed {
		return ""
	}
	f.noticed = true
	return template.HTML(`<ui-info type="error">` + template.HTMLEscapeString(f.denied) + `</ui-info>`)
}

func (f *Form) nextID() string {
	n, _ := f.c.Var["form_uid"].(int)
	n++
	f.c.Var["form_uid"] = n
	return "i_" + strconv.Itoa(n)
}

// Hidden renders what the record carries that no row sent: its ref (an update) and the text
// values a new record was created with (the owner's ref). Put it last in the form.
func (f *Form) Hidden() template.HTML {
	if f.denied != "" {
		return f.notice()
	}
	if formNil(f.obj) {
		return ""
	}
	var b strings.Builder
	if ref := formRef(f.obj); ref != "" {
		b.WriteString(f.hiddenInput("ref", ref, nil))
		return template.HTML(b.String())
	}
	cols := make([]string, 0, len(f.fields))
	for col, info := range f.fields {
		if info.Type.Kind() == reflect.String && info.Type != reflect.TypeFor[Date]() {
			cols = append(cols, col)
		}
	}
	sort.Strings(cols)
	for _, col := range cols {
		if f.rendered[col] || col == "ref" {
			continue
		}
		if s, ok := formFieldValue(f.obj, f.fields[col]).(string); ok && s != "" {
			b.WriteString(f.hiddenInput(col, s, nil))
		}
	}
	return template.HTML(b.String())
}

// HiddenField is a hidden input: $f.HiddenField "partner_ref" .Ref, optionally "type" "number".
func (f *Form) HiddenField(name string, value any, kv ...any) (template.HTML, error) {
	if f.denied != "" {
		return f.notice(), nil
	}
	o, err := parseFormOpts("hidden", kv)
	if err != nil {
		return "", err
	}
	f.rendered[name] = true
	return template.HTML(f.hiddenInput(name, value, o)), nil
}

func (f *Form) hiddenInput(name string, value any, extra formOpts) string {
	o := formOpts{{"value", value}, {"id", f.nextID()}, {"name", name}}
	if t := extra.str("type"); t != "" {
		o.set("data-type", t)
	}
	o.set("type", "hidden")
	return "<input" + o.attrs() + " />"
}

// Row renders `<div class="form-row as-<as>"><label>...</label>input hint</div>` for a column.
// Options are key, value pairs: "as", "label", "hint", "info", "flag", "value", "options", "null",
// "placeholder", ...; the rest are attributes (or props) of the input.
func (f *Form) Row(name string, kv ...any) (template.HTML, error) {
	o, err := parseFormOpts("row "+name, kv)
	if err != nil {
		return "", err
	}
	if f.denied != "" {
		return f.notice(), nil
	}
	f.rendered[name] = true
	info := f.fields[name]
	hasObj := !formNil(f.obj)

	as := o.takeStr("as")
	if as == "hidden" {
		return template.HTML(f.hiddenInput(name, o.get("value"), nil)), nil
	}
	if strings.Contains(name, "email") {
		o.setDefault("placeholder", "email...")
	}
	if strings.HasSuffix(name, "url") {
		o.setDefault("placeholder", "https://...")
	}

	// the order of the attributes follows HtmlInput#render: a form of a record gets the id first,
	// then the schema meta, then the value; a plain row its value, then the id
	if hasObj {
		o.setDefault("id", f.nextID())
		if info != nil {
			if info.Label != "" && !o.has("label") {
				o.set("label", info.Label)
			}
			if info.Hint != "" && !o.has("hint") {
				o.set("hint", info.Hint)
			}
			if info.Icon != "" && !o.has("icon") {
				o.set("icon", info.Icon)
			}
			if as == "" {
				as = info.As
			}
			if !o.has("options") && info.Options != "" {
				o.set("options", info.Options)
			}
		}
		if !o.has("value") || o.get("value") == nil {
			v := formFieldValue(f.obj, info)
			if formBlank(v) {
				v = o.get("default")
			}
			o.set("value", v)
		}
	} else {
		if o.get("value") == nil {
			if q := f.c.R.URL.Query().Get(name); q != "" {
				o.set("value", q)
			} else if !o.has("value") {
				o.set("value", nil)
			}
		}
		o.setDefault("id", f.nextID())
	}
	if as == "" {
		// HtmlInput guesses a type for a record's field only; a row without one is text
		as = "text"
		if hasObj {
			as = f.guessType(o, info)
		}
	}
	if !o.has("name") {
		o.set("name", name)
	}

	label := formHumanLabel(name)
	if l := o.get("label"); l != nil {
		label = formText(l)
	}
	id := o.str("id")
	hint, info2, flag := o.get("hint"), o.get("info"), o.get("flag")
	o = o.except("info", "flag", "narrow")

	node, err := f.input(as, o, name, info)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString(`<div class="form-row as-` + as + `"><label for="` + template.HTMLEscapeString(id) + `">` + formEsc(label) + `</label>`)
	if flag != nil && flag != false {
		b.WriteString(f.flagIcon(flag))
	}
	if info2 != nil && formText(info2) != "" {
		b.WriteString(`<div class="mb-2 small">` + formEsc(info2) + `</div>`)
	}
	b.WriteString(node)
	if hint != nil && formText(hint) != "" {
		b.WriteString(`<small class="gray" style="display:block;">` + formEsc(hint) + `</small>`)
	}
	b.WriteString(`</div>`)
	return template.HTML(b.String()), nil
}

// flagIcon is the ui-flag after a label (flag: true, a locale, or a style).
func (f *Form) flagIcon(flag any) string {
	locale, style := f.c.Locale(), ""
	switch x := flag.(type) {
	case string:
		if len(x) == 2 {
			locale = x
		} else {
			style = x
		}
	}
	return `<ui-flag class="input" locale="` + template.HTMLEscapeString(locale) + `" size="20" style="` + template.HTMLEscapeString(style) + `"></ui-flag>`
}

// guessType is HtmlInput#calculate_type: a list is a select, a boolean a checkbox, a date or time
// its picker, anything else text.
func (f *Form) guessType(o formOpts, info *ModelField) string {
	if o.get("options") != nil {
		return "select"
	}
	if info != nil {
		switch {
		case info.Type.Kind() == reflect.Bool:
			return "checkbox"
		case info.Type == reflect.TypeFor[Date]():
			return "date"
		case info.Type == reflect.TypeFor[time.Time]():
			return "datetime"
		}
	}
	if _, ok := o.get("value").(bool); ok {
		return "checkbox"
	}
	return "string"
}

// Submit is HtmlForm#submit: the button row. Options: "icon", "class", "style", "cancel" and
// "back" (a link after the button), "delete" (the list path to go to after deleting the
// record: adds a delete button), "narrow" (no spacer in the label), "after" (markup after the
// button); other options are attributes of the button.
func (f *Form) Submit(name string, kv ...any) (template.HTML, error) {
	o, err := parseFormOpts("submit", kv)
	if err != nil {
		return "", err
	}
	if f.denied != "" {
		return f.notice(), nil
	}
	persisted := !formNil(f.obj) && formRef(f.obj) != ""
	if name == "" {
		name = "Save"
	}
	cancel, back, del := o.take("cancel"), o.take("back"), o.take("delete")
	narrow, after := o.take("narrow"), o.take("after")
	o.take("data")
	o.setDefault("type", "submit")
	o.setDefault("class", "btn btn-primary")
	o.setDefault("style", "padding-left: 10px")
	o.setDefault("data-key", "ctrl+s")
	icon := o.str("icon")
	if icon == "" {
		icon = "plus"
		if persisted {
			icon = "floppy_disk"
		}
		o.set("icon", icon)
	}
	button := "<button" + o.attrs() + `><ui-icon name="` + template.HTMLEscapeString(icon) + `"></ui-icon> ` + formEsc(name) + "</button>"
	if after != nil {
		button += " " + formEsc(after)
	}
	if cancel != nil && formText(cancel) != "" {
		button += ` or <a class="btn btn-sm" href="` + template.HTMLEscapeString(formText(cancel)) + `">cancel</a>`
	}
	if back != nil && formText(back) != "" {
		button += ` or <a class="btn btn-sm" href="` + template.HTMLEscapeString(formText(back)) + `">go back</a>`
	}
	if persisted && del != nil && formText(del) != "" {
		button = f.deleteBlock(button, formText(del))
	}
	label := "&nbsp;"
	if formTruth(narrow) {
		label = ""
	}
	return template.HTML(`<div class="form-row form-submit"><label>` + label + `</label>` + button + "\n</div>"), nil
}

// deleteBlock puts the button beside the record's inline-confirmed delete button.
func (f *Form) deleteBlock(button, then string) string {
	typeName := strings.ToLower(reflect.Indirect(reflect.ValueOf(f.obj)).Type().Name())
	name, _ := formModelName(f.c.App, f.obj)
	api, _ := json.Marshal(name + "/delete")
	ref, _ := json.Marshal(map[string]string{"ref": formRef(f.obj)})
	dest, _ := json.Marshal(then)
	onclick := `Dialog.inlineConfirm(this, "Delete ` + typeName + ` ?", { yes: "Delete!", cancel: "cancel", callback: function() { Api(` + string(api) + `, ` + string(ref) + `).refresh(` + string(dest) + `) }})`
	return `<div class="flex">
  <div class="flex-1">` + button + `</div>
  <div class="flex-1 text-right">
    <span
      class="btn btn-danger btn-xs"
      onclick='` + strings.ReplaceAll(onclick, "'", "&#39;") + `'
    >delete</span>
  </div>
</div>`
}
