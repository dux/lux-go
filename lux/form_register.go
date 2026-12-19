package lux

import (
	"fmt"
	"reflect"
	"sort"
	"time"
)

// FormOptioner is a model that knows the options of its select columns (Ruby `collection:`
// lambdas): Options returns [value, label] pairs for a column or option set name, nil for one it
// has none for. The receiver is the form's record, so the options may depend on its owner.
type FormOptioner interface {
	Options(c *Ctx, name string) [][2]string
}

// FormSelect is a literal option list that is a type of its own (an enum table): `"options"` takes
// its Select pairs.
type FormSelect interface {
	Select() [][2]string
}

// FormInputFunc renders the control of an app-registered input kind (`"as" "partner"`): the markup
// inside the row, after the label.
type FormInputFunc func(in *FormInput) (string, error)

// FormInput is what a registered input kind reads: the form, the request, the column and its
// options. Options keep their order, as the rendered attributes do, and Tag writes them all.
type FormInput struct {
	Form   *Form
	Ctx    *Ctx
	Name   string // the column or field name
	Record any    // the form's record, nil without one

	opts formOpts
}

// Get is an option, nil when absent.
func (in *FormInput) Get(k string) any { return in.opts.get(k) }

// Str is an option as text, "" when absent.
func (in *FormInput) Str(k string) string { return in.opts.str(k) }

// Has tells whether the option was given or filled in.
func (in *FormInput) Has(k string) bool { return in.opts.has(k) }

// Set sets an option, appended when new.
func (in *FormInput) Set(k string, v any) { in.opts.set(k, v) }

// SetDefault sets an option that is absent or nil.
func (in *FormInput) SetDefault(k string, v any) { in.opts.setDefault(k, v) }

// Take removes an option and returns it.
func (in *FormInput) Take(k string) any { return in.opts.take(k) }

// Options is the row's option list: a literal "options", a set name, or the record's Options.
func (in *FormInput) Options() [][2]string { return in.Form.optionList(in.opts, in.Name) }

// Tag is `<tag data-props='{...}'></tag>` with every option as a prop but "options" and drop.
func (in *FormInput) Tag(tag string, drop ...string) string {
	return formPropsTag(tag, in.opts.except(append([]string{"options"}, drop...)...))
}

type formRegistry struct {
	inputs     map[string]FormInputFunc
	sets       map[string]func(c *Ctx) [][2]string
	recordPath func(obj Model) string
	loc        *time.Location
}

func (a *App) formsForRegistering() *formRegistry {
	a.mustNotStart()
	return &a.forms
}

// FormInput registers an input kind for `"as" "<as>"` of a form row (and the `as:"<as>"` struct
// tag), for an app's own widgets. Call it before Run; it panics on a built-in kind or a kind
// registered twice.
//
//	app.FormInput("employee", func(in *lux.FormInput) (string, error) {
//		in.Set("path", "/employees/select_dialog")
//		return in.Tag("input-employee"), nil
//	})
func (a *App) FormInput(as string, fn FormInputFunc) {
	r := a.formsForRegistering()
	if as == "" || fn == nil {
		panic("lux: FormInput needs a name and a func")
	}
	if _, ok := formCoreInputs[as]; ok {
		panic(fmt.Sprintf("lux: form input %q is built in", as))
	}
	if _, dup := r.inputs[as]; dup {
		panic(fmt.Sprintf("lux: form input %q registered twice", as))
	}
	if r.inputs == nil {
		r.inputs = map[string]FormInputFunc{}
	}
	r.inputs[as] = fn
}

// FormTag registers an input kind that is a Fez element taking the row's options as its
// data-props: app.FormTag("currency", "input-currency"). Same rules as FormInput.
func (a *App) FormTag(as, tag string) {
	if tag == "" {
		panic("lux: FormTag needs an element name")
	}
	a.FormInput(as, func(in *FormInput) (string, error) { return in.Tag(tag), nil })
}

// FormOptions names an option list that is not tied to one record, for `"options" "name"` in a
// row and the `options:"name"` struct tag. Call it before Run; it panics on a name registered
// twice. A name no set has is asked of the record's FormOptioner.
func (a *App) FormOptions(name string, fn func(c *Ctx) [][2]string) {
	r := a.formsForRegistering()
	if name == "" || fn == nil {
		panic("lux: FormOptions needs a name and a func")
	}
	if _, dup := r.sets[name]; dup {
		panic(fmt.Sprintf("lux: form option set %q registered twice", name))
	}
	if r.sets == nil {
		r.sets = map[string]func(c *Ctx) [][2]string{}
	}
	r.sets[name] = fn
}

// FormRecordPath sets how `form $ obj "done" "follow"` finds the page of a record: fn returns its
// path ("" when it has none, the done handler is then left as "follow"). A form of a new record
// gets that path with REF in the place of its ref, for the API's reply to fill in; fn is asked
// for it with an empty ref. Call it before Run; it panics when set twice.
func (a *App) FormRecordPath(fn func(obj Model) string) {
	r := a.formsForRegistering()
	if fn == nil {
		panic("lux: FormRecordPath needs a func")
	}
	if r.recordPath != nil {
		panic("lux: FormRecordPath set twice")
	}
	r.recordPath = fn
}

// FormLocation is the zone datetime inputs show times in (UTC by default). Call it before Run; it
// panics when set twice.
func (a *App) FormLocation(loc *time.Location) {
	r := a.formsForRegistering()
	if loc == nil {
		panic("lux: FormLocation needs a location")
	}
	if r.loc != nil {
		panic("lux: FormLocation set twice")
	}
	r.loc = loc
}

func (r *formRegistry) location() *time.Location {
	if r.loc != nil {
		return r.loc
	}
	return time.UTC
}

// namedOptions resolves a set name: the registered set, else the record's Options(name).
func (f *Form) namedOptions(name string) [][2]string {
	if fn := f.reg.sets[name]; fn != nil {
		return fn(f.c)
	}
	if o, ok := f.obj.(FormOptioner); ok && !formNil(f.obj) {
		return o.Options(f.c, name)
	}
	return nil
}

// optionList resolves a select's options: a literal list, a set name (registered or the
// record's Options), else the record's Options for the column.
func (f *Form) optionList(o formOpts, name string) [][2]string {
	switch x := o.get("options").(type) {
	case nil:
		return f.namedOptions(name)
	case string:
		return f.namedOptions(x)
	default:
		return formOptionPairs(x)
	}
}

// formOptionPairs reads a literal option list: [][2]string, []string (value is label), [][]string,
// a map by key, or a FormSelect.
func formOptionPairs(v any) [][2]string {
	switch x := v.(type) {
	case nil:
		return nil
	case [][2]string:
		return x
	case FormSelect:
		return x.Select()
	case []string:
		out := make([][2]string, len(x))
		for i, s := range x {
			out[i] = [2]string{s, s}
		}
		return out
	case [][]string:
		out := make([][2]string, 0, len(x))
		for _, p := range x {
			if len(p) == 2 {
				out = append(out, [2]string{p[0], p[1]})
			}
		}
		return out
	case map[string]string:
		out := make([][2]string, 0, len(x))
		for k, l := range x {
			out = append(out, [2]string{k, l})
		}
		sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
		return out
	}
	return nil
}

// formModelName is the API name a model is registered under.
func formModelName(a *App, obj any) (string, error) {
	t := reflect.TypeOf(obj)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := a.byType[t]; ok && t != nil {
		return s.name, nil
	}
	return "", fmt.Errorf("form: %T is not a registered model", obj)
}
