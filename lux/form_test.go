package lux

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

type Receipt struct {
	bun.BaseModel `bun:"table:receipts"`
	Record
	OwnerRef string    `bun:"owner_ref"`
	Name     string    `bun:"name" label:"Naziv" hint:"Shown on the print"`
	Kind     string    `bun:"kind" label:"Vrsta" options:"receipt.kinds"`
	Status   string    `bun:"status"`
	Rate     int       `bun:"rate"`
	Weight   float64   `bun:"weight"`
	Paid     bool      `bun:"paid" label:"Placeno"`
	Day      Date      `bun:"day"`
	At       time.Time `bun:"at"`
}

func (r *Receipt) Short(*Ctx) (any, error)  { return map[string]any{"ref": r.Ref}, nil }
func (r *Receipt) Full(c *Ctx) (any, error) { return r.Short(c) }

func (r *Receipt) Can(c *Ctx, a Action) error {
	if a == Read || c.UserRef() != "" {
		return nil
	}
	return Forbidden("Only view rights - nothing else")
}

func (r *Receipt) Options(c *Ctx, name string) [][2]string {
	if name == "status" {
		return [][2]string{{"open", "Open"}, {"shut", "Shut"}}
	}
	return nil
}

type receiptRates []string

func (r receiptRates) Select() [][2]string { return [][2]string{{"5", "5%"}, {"25", "25%"}} }

func formApp(t *testing.T) *App {
	t.Helper()
	return newApp(t, nil, func(app *App) {
		Register[Receipt](app, "bill")
		app.FormTag("currency", "input-currency")
		app.FormInput("loud", func(in *FormInput) (string, error) {
			in.Set("title", strings.ToUpper(in.Str("value")))
			return in.Tag("input-loud", "id"), nil
		})
		app.FormOptions("receipt.kinds", func(*Ctx) [][2]string { return [][2]string{{"cash", "Cash"}, {"card", "Card"}} })
		app.FormRecordPath(func(m Model) string { return "/bills/" + m.(*Receipt).Ref })
		app.FormLocation(time.FixedZone("plus1", 3600))
	})
}

func formCtx(app *App, path string) *Ctx {
	c := app.NewCtx(context.Background())
	c.R = httptest.NewRequest("GET", path, nil)
	return c
}

func formRow(t *testing.T, app *App, name string, kv ...any) string {
	t.Helper()
	out, err := FormField(formCtx(app, "/x?note=iz+upita"), name, kv...)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(out)
}

// Every built-in input renders what lux-fw's HtmlInput renders for the same row; the registered
// kinds (currency, loud) go through the same row.
func TestFormFieldMarkup(t *testing.T) {
	app := formApp(t)
	day := NewDate(2026, 12, 17)
	cases := []struct {
		name string
		kv   []any
		want string
	}{
		{"s", []any{"as", "string", "label", "S", "value", `q"x`},
			"<div class=\"form-row as-string\"><label for=\"i_1\">S</label><input label=\"S\" value=\"q&#34;x\" id=\"i_1\" name=\"s\" type=\"text\" autocomplete=\"off\" style=\"width: 100%;\" /></div>"},
		{"d", []any{"as", "date", "label", "Datum", "value", day},
			"<div class=\"form-row as-date\"><label for=\"i_1\">Datum</label><input-date data-props='{\"label\":\"Datum\",\"value\":\"2026-12-17\",\"id\":\"i_1\",\"name\":\"d\"}'></input-date></div>"},
		{"price", []any{"as", "currency", "label", "Cijena", "value", int64(1250)},
			"<div class=\"form-row as-currency\"><label for=\"i_1\">Cijena</label><input-currency data-props='{\"label\":\"Cijena\",\"value\":1250,\"id\":\"i_1\",\"name\":\"price\"}'></input-currency></div>"},
		{"note", []any{"as", "textarea", "label", "Nota", "hint", "hh", "value", "abc"},
			"<div class=\"form-row as-textarea\"><label for=\"i_1\">Nota</label><input-textarea data-props='{\"name\":\"note\",\"id\":\"i_1\",\"value\":\"abc\",\"class\":null,\"style\":null,\"max\":null,\"wrap\":null,\"placeholder\":null}'></input-textarea><small class=\"gray\" style=\"display:block;\">hh</small></div>"},
		{"chk", []any{"as", "checkbox", "label", "C", "value", true},
			"<div class=\"form-row as-checkbox\"><label for=\"i_1\">C</label><input-checkbox data-props='{\"label\":\"C\",\"value\":true,\"id\":\"i_1\",\"name\":\"chk\"}'></input-checkbox></div>"},
		{"dt", []any{"as", "datetime", "label", "DT", "value", time.Date(2026, 12, 17, 15, 13, 0, 0, time.UTC)},
			"<div class=\"form-row as-datetime\"><label for=\"i_1\">DT</label><input-datetime data-props='{\"label\":\"DT\",\"value\":\"2026-12-17T16:13\",\"id\":\"i_1\",\"name\":\"dt\"}'></input-datetime></div>"},
		{"f", []any{"as", "file", "label", "F"},
			"<div class=\"form-row as-file\"><label for=\"i_1\">F</label><input label=\"F\" id=\"i_1\" name=\"f\" type=\"file\" /></div>"},
		{"hid", []any{"as", "hidden", "value", "zz"},
			"<input value=\"zz\" id=\"i_1\" name=\"hid\" type=\"hidden\" />"},
		{"sd", []any{"as", "select_dialog", "label", "SD", "options", [][2]string{{"1", "a"}}},
			"<div class=\"form-row as-select_dialog\"><label for=\"i_1\">SD</label><input-select-dialog id=\"i_1\" name=\"sd\" heading=\"SD\"><option value=\"1\">a</option></input-select-dialog></div>"},
		{"r", []any{"as", "range", "label", "R"},
			"<div class=\"form-row as-range\"><label for=\"i_1\">R</label><input label=\"R\" id=\"i_1\" name=\"r\" type=\"range\" /></div>"},
		{"ra", []any{"as", "raw", "label", "Raw"},
			"<div class=\"form-row as-raw\"><label for=\"i_1\">Raw</label><input-textarea data-props='{\"name\":\"ra\",\"id\":\"i_1\",\"value\":\"\",\"class\":null,\"style\":\"min-height: 300px; font-family: monospace; font-size: var(--text); background: #fdf2ff;\",\"max\":null,\"wrap\":null,\"placeholder\":null}'></input-textarea></div>"},
		{"st", []any{"as", "string", "label", "S", "prefix", "http://", "icon", "search", "placeholder", "x", "required", true},
			"<div class=\"form-row as-string\"><label for=\"i_1\">S</label><div style=\"position: relative; width: 100%;\"><table style=\"width: 100%;\"><tr>\n          <td style=\"background: #eee; color: #888; border: 1px solid #ddd; border-right: none; padding: 8px 10px 0 10px; width: 20px;\">http://</td>\n          <td><input label=\"S\" placeholder=\"x\" required=\"true\" id=\"i_1\" name=\"st\" type=\"text\" autocomplete=\"off\" style=\"width: 100%;\" /></td>\n        </tr></table><ui-icon name=\"search\" size=\"20\" color=\"#888\" style=\"position: absolute; right: 10px; top: 50%; transform: translateY(-50%); pointer-events: none;\"></ui-icon></div></div>"},
		{"pw", []any{"as", "password", "label", "P", "autocomplete", "new-password"},
			"<div class=\"form-row as-password\"><label for=\"i_1\">P</label><input label=\"P\" autocomplete=\"new-password\" id=\"i_1\" name=\"pw\" type=\"password\" /></div>"},
		{"em", []any{"as", "email", "label", "E"},
			"<div class=\"form-row as-email\"><label for=\"i_1\">E</label><input label=\"E\" id=\"i_1\" name=\"em\" type=\"email\" /></div>"},
		{"me", []any{"as", "memo", "label", "M", "value", "abc"},
			"<div class=\"form-row as-memo\"><label for=\"i_1\">M</label><input-textarea data-props='{\"name\":\"me\",\"id\":\"i_1\",\"value\":\"abc\",\"class\":null,\"style\":null,\"max\":null,\"wrap\":\"wrap\",\"placeholder\":null}'></input-textarea></div>"},
		{"ap", []any{"as", "checkboxes", "label", "A", "options", [][2]string{{"knj", "Knjige"}, {"ljd", "Ljudi"}}, "value", []string{"ljd"}},
			"<div class=\"form-row as-checkboxes\"><label for=\"i_1\">A</label><div class=\"form-checkboxes\"><input type=\"hidden\" name=\"ap[]\" value=\"\" />\n<label><input name=\"ap[]\" type=\"checkbox\" value=\"knj\" /> Knjige</label>\n<label><input name=\"ap[]\" type=\"checkbox\" value=\"ljd\" checked=\"true\" /> Ljudi</label></div></div>"},
		{"dl", []any{"as", "dialog", "class", "bill", "label", "D"},
			"<div class=\"form-row as-dialog\"><label for=\"i_1\">D</label><input-dialog data-props='{\"label\":\"D\",\"value\":null,\"id\":\"i_1\",\"name\":\"dl\",\"title\":\"- select\"}'></input-dialog></div>"},
		{"im", []any{"as", "image", "label", "I"},
			"<div class=\"form-row as-image\"><label for=\"i_1\">I</label><input-image data-props='{\"label\":\"I\",\"value\":null,\"id\":\"i_1\",\"name\":\"im\",\"is_image\":true}'></input-image></div>"},
		{"cf", []any{"as", "cdn_file", "label", "I"},
			"<div class=\"form-row as-cdn_file\"><label for=\"i_1\">I</label><input-image data-props='{\"label\":\"I\",\"value\":null,\"id\":\"i_1\",\"name\":\"cf\"}'></input-image></div>"},
		{"s2", []any{"as", "select", "label", "Sel", "options", [][2]string{{"a", "A"}, {"b", "B"}}, "value", "b", "null", "-- x --", "hint", "h"},
			"<div class=\"form-row as-select\"><label for=\"i_1\">Sel</label><input-select value=\"b\" id=\"i_1\" name=\"s2\"><option value=\"\">-- x --</option>\n<option value=\"a\">A</option>\n<option value=\"b\">B</option></input-select><small class=\"gray\" style=\"display:block;\">h</small></div>"},
		{"email_x", []any{"label", "Mail", "info", "infotext"},
			"<div class=\"form-row as-text\"><label for=\"i_1\">Mail</label><div class=\"mb-2 small\">infotext</div><input label=\"Mail\" placeholder=\"email...\" id=\"i_1\" name=\"email_x\" type=\"text\" autocomplete=\"off\" style=\"width: 100%;\" /></div>"},
		{"n", []any{"as", "currency", "value", nil},
			"<div class=\"form-row as-currency\"><label for=\"i_1\">N</label><input-currency data-props='{\"value\":null,\"id\":\"i_1\",\"name\":\"n\"}'></input-currency></div>"},
		{"w", []any{"as", "loud", "value", "abc", "label", "W", "flag", "en"},
			"<div class=\"form-row as-loud\"><label for=\"i_1\">W</label><ui-flag class=\"input\" locale=\"en\" size=\"20\" style=\"\"></ui-flag><input-loud data-props='{\"value\":\"abc\",\"label\":\"W\",\"name\":\"w\",\"title\":\"ABC\"}'></input-loud></div>"},
		{"fl", []any{"as", "string", "value", 8.0},
			"<div class=\"form-row as-string\"><label for=\"i_1\">Fl</label><input value=\"8.0\" id=\"i_1\" name=\"fl\" type=\"text\" autocomplete=\"off\" style=\"width: 100%;\" /></div>"},
	}
	for _, tc := range cases {
		if got := formRow(t, app, tc.name, tc.kv...); got != tc.want {
			t.Errorf("%s:\n got  %s\n want %s", tc.name, got, tc.want)
		}
	}
}

// A float is Ruby's Float#to_s ("8.0"), a row without a record takes its value from the query.
func TestFormValues(t *testing.T) {
	app := formApp(t)
	if got := formRow(t, app, "fl", "as", "string", "value", 8.0); !strings.Contains(got, `value="8.0"`) {
		t.Errorf("float: %s", got)
	}
	if got := formRow(t, app, "note", "label", "Napomena"); !strings.Contains(got, `value="iz upita"`) {
		t.Errorf("query value: %s", got)
	}
	if got := formRow(t, app, "x", "options", receiptRates{}, "as", "select", "value", 25); !strings.Contains(got, `<option value="5">5%</option>`) || !strings.Contains(got, `value="25"`) {
		t.Errorf("FormSelect options: %s", got)
	}
	if got := formRow(t, app, "m", "as", "select", "options", map[string]string{"b": "B", "a": "A"}); !strings.Contains(got, `<option value="a">A</option>
<option value="b">B</option>`) {
		t.Errorf("map options: %s", got)
	}
}

func TestFormOfRecordReadsStructTags(t *testing.T) {
	app := formApp(t)
	sys := AsSystem(formCtx(app, "/x"))
	r := &Receipt{OwnerRef: "own1", Name: "Visa", Kind: "card", Status: "shut", Rate: 25}
	if err := sys.Create(r); err != nil {
		t.Fatal(err)
	}
	f, err := NewForm(sys, r)
	if err != nil {
		t.Fatal(err)
	}
	if f.Action != "/api/bill/update" || f.Done != "refresh" {
		t.Errorf("form: %+v", f)
	}
	row := func(f *Form, name string, kv ...any) string {
		out, err := f.Row(name, kv...)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	want := `<div class="form-row as-string"><label for="i_1">Naziv</label><input id="i_1" label="Naziv" hint="Shown on the print" value="Visa" name="name" type="text" autocomplete="off" style="width: 100%;" /><small class="gray" style="display:block;">Shown on the print</small></div>`
	if got := row(f, "name"); got != want {
		t.Errorf("name row:\n got  %s\n want %s", got, want)
	}
	// the select reads the registered option set named by its tag, or the record's Options
	for _, want := range []string{`class="form-row as-select"`, `<input-select`, `value="card"`, `<option value="cash">Cash</option>`, `>Vrsta</label>`} {
		if got := row(f, "kind"); !strings.Contains(got, want) {
			t.Errorf("kind row lacks %q: %s", want, got)
		}
	}
	if got := row(f, "status", "as", "select", "options", "status"); !strings.Contains(got, `<option value="open">Open</option>`) || !strings.Contains(got, `value="shut"`) {
		t.Errorf("record options: %s", got)
	}
	if got := row(f, "paid"); !strings.Contains(got, `as-checkbox`) || !strings.Contains(got, `"label":"Placeno"`) {
		t.Errorf("paid row: %s", got)
	}
	if got := row(f, "day"); !strings.Contains(got, `<input-date`) {
		t.Errorf("day row: %s", got)
	}
	if got := row(f, "at"); !strings.Contains(got, `<input-datetime`) {
		t.Errorf("at row: %s", got)
	}
	// an integer column posts a number: api-form reads data-type, a string select must not get it
	if got := row(f, "rate", "options", receiptRates{}); !strings.Contains(got, `data-type="number"`) {
		t.Errorf("rate select: %s", got)
	}
	if got := row(f, "status", "as", "select", "options", "status"); strings.Contains(got, "data-type") {
		t.Errorf("string select marked as number: %s", got)
	}
	if got := row(f, "weight", "options", receiptRates{}); !strings.Contains(got, `data-type="number"`) {
		t.Errorf("weight select: %s", got)
	}
	if got := string(f.Hidden()); !strings.Contains(got, `name="ref"`) || !strings.Contains(got, r.Ref) {
		t.Errorf("hidden: %s", got)
	}

	// a new record posts its text columns, once, unless a row sent them; follow goes to its page
	nf, err := NewForm(sys, &Receipt{OwnerRef: "own1", Kind: "cash"}, "done", "follow")
	if err != nil {
		t.Fatal(err)
	}
	row(nf, "kind")
	if nf.Action != "/api/bill/create" || nf.Done != "/bills/REF" {
		t.Errorf("new form: %+v", nf)
	}
	hid := string(nf.Hidden())
	if !strings.Contains(hid, `name="owner_ref"`) || strings.Contains(hid, `name="kind"`) {
		t.Errorf("new form hidden: %s", hid)
	}
	if f2, _ := NewForm(sys, r, "done", "follow"); f2.Done != "/bills/"+r.Ref {
		t.Errorf("follow of a saved record: %s", f2.Done)
	}
	if f3, _ := NewForm(sys, r, "action", "/api/other"); f3.Action != "/api/other" {
		t.Errorf("action: %s", f3.Action)
	}

	// submit: the button row, with the inline-confirmed delete of a saved record
	sub, err := f.Submit("Spremi", "delete", "/bills")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`class="form-row form-submit"`, `data-key="ctrl+s"`, `ui-icon name="floppy_disk"`, `Dialog.inlineConfirm`, `Api("bill/delete", {"ref":"` + r.Ref + `"}).refresh("/bills")`} {
		if !strings.Contains(string(sub), want) {
			t.Errorf("submit lacks %q: %s", want, sub)
		}
	}
	plain, _ := nf.Submit("Dodaj", "icon", "check", "cancel", "/bills")
	if !strings.Contains(string(plain), `ui-icon name="check"`) || strings.Contains(string(plain), "Dialog.inlineConfirm") || !strings.Contains(string(plain), `href="/bills">cancel</a>`) {
		t.Errorf("new submit: %s", plain)
	}
}

func TestFormDialogTitleIsTheRegisteredRecordName(t *testing.T) {
	app := formApp(t)
	sys := AsSystem(formCtx(app, "/x"))
	r := &Receipt{Name: "Visa"}
	if err := sys.Create(r); err != nil {
		t.Fatal(err)
	}
	if got := formRow(t, app, "dl", "as", "dialog", "class", "bill", "value", r.Ref); !strings.Contains(got, `"title":"Visa"`) {
		t.Errorf("dialog: %s", got)
	}
	if _, err := FormField(formCtx(app, "/x"), "dl", "as", "dialog"); err == nil {
		t.Error("a dialog without a class is an error")
	}
	if _, err := FormField(formCtx(app, "/x"), "z", "as", "nonesuch"); err == nil || !strings.Contains(err.Error(), "nonesuch") {
		t.Errorf("unknown kind: %v", err)
	}
}

func TestFormRefusesWhatTheViewerMayNotSave(t *testing.T) {
	app := formApp(t)
	r := &Receipt{Name: "Visa"}
	if err := AsSystem(formCtx(app, "/x")).Create(r); err != nil {
		t.Fatal(err)
	}
	f, err := NewForm(formCtx(app, "/x"), r)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Denied() {
		t.Fatal("a guest may not save")
	}
	row, _ := f.Row("name")
	if string(row) != `<ui-info type="error">Only view rights</ui-info>` {
		t.Errorf("denied row: %s", row)
	}
	if again, _ := f.Row("kind"); again != "" {
		t.Errorf("only the first output carries the notice: %s", again)
	}
}

func TestFormRegistrationPanics(t *testing.T) {
	app := formApp(t)
	for name, fn := range map[string]func(){
		"built in":   func() { app.FormInput("date", func(*FormInput) (string, error) { return "", nil }) },
		"twice":      func() { app.FormInput("loud", func(*FormInput) (string, error) { return "", nil }) },
		"nameless":   func() { app.FormInput("", func(*FormInput) (string, error) { return "", nil }) },
		"set twice":  func() { app.FormOptions("receipt.kinds", func(*Ctx) [][2]string { return nil }) },
		"path twice": func() { app.FormRecordPath(func(Model) string { return "" }) },
		"zone twice": func() { app.FormLocation(time.UTC) },
		"no tag":     func() { app.FormTag("x", "") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

// form and field are template funcs of every view.
func TestFormTemplateFuncs(t *testing.T) {
	views := writeViews(t, map[string]string{
		"main/new.html": `{{$f := form $ .Var.rec "done" "follow"}}<api-form action="{{$f.Action}}" done="{{$f.Done}}">{{$f.Row "name"}}{{field $ "day" "as" "date" "value" .Var.day}}{{$f.Submit "Go"}}{{$f.Hidden}}</api-form>`,
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		Register[Receipt](a, "bill")
		a.FormRecordPath(func(m Model) string { return "/bills/" + m.(*Receipt).Ref })
		a.Get("/new", func(c *Ctx) error {
			c.Var["rec"] = &Receipt{OwnerRef: "own1"}
			c.Var["day"] = NewDate(2026, 1, 2)
			return AsSystem(c).RenderIn("", "main/new")
		})
	})
	rec := get(app, "/new", "")
	body := rec.Body.String()
	for _, want := range []string{`action="/api/bill/create"`, `done="/bills/REF"`, `<label for="i_1">Naziv</label>`, `"value":"2026-01-02"`, `form-submit`, `name="owner_ref"`} {
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Errorf("page %d lacks %q: %s", rec.Code, want, body)
		}
	}
}
