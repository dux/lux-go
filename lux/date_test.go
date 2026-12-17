package lux

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

func TestDateMonthMath(t *testing.T) {
	for _, tc := range []struct {
		from   Date
		months int
		want   string
	}{
		{NewDate(2026, 1, 31), 1, "2026-02-28"},
		{NewDate(2028, 1, 31), 1, "2028-02-29"},
		{NewDate(2026, 3, 31), -1, "2026-02-28"},
		{NewDate(2026, 12, 15), 1, "2027-01-15"},
		{NewDate(2026, 1, 15), -13, "2024-12-15"},
		{NewDate(2028, 2, 29), 12, "2029-02-28"},
	} {
		if got := tc.from.AddMonths(tc.months).String(); got != tc.want {
			t.Errorf("%s + %d months = %s, want %s", tc.from, tc.months, got, tc.want)
		}
	}
	if got := NewDate(2026, 12, 31).AddDays(1); got != NewDate(2027, 1, 1) {
		t.Errorf("AddDays = %s", got)
	}
	if n := NewDate(2026, 3, 1).Sub(NewDate(2026, 2, 1)); n != 28 {
		t.Errorf("Sub = %d", n)
	}
}

// DateOf takes the day in t's own zone: 23:30 UTC on Mar 31 is already Apr 1 in Zagreb.
func TestDateOfZone(t *testing.T) {
	zagreb, err := time.LoadLocation("Europe/Zagreb")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	at := time.Date(2026, 3, 31, 23, 30, 0, 0, time.UTC)
	if got := DateOf(at.In(zagreb)); got != NewDate(2026, 4, 1) {
		t.Errorf("DateOf(Zagreb) = %s", got)
	}
	if got := DateOf(at); got != NewDate(2026, 3, 31) {
		t.Errorf("DateOf(UTC) = %s", got)
	}
	if got := NewDate(2026, 4, 1).In(zagreb); !got.Equal(time.Date(2026, 3, 31, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("In(Zagreb) = %s", got.UTC())
	}
}

func TestDateJSON(t *testing.T) {
	var v struct {
		On    Date   `json:"on"`
		Maybe *Date  `json:"maybe"`
		Days  []Date `json:"days"`
	}
	if err := json.Unmarshal([]byte(`{"on":"2026-02-28","maybe":null,"days":["2026-01-01","2026-01-02"]}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.On != NewDate(2026, 2, 28) || v.Maybe != nil || len(v.Days) != 2 || v.Days[1] != NewDate(2026, 1, 2) {
		t.Errorf("decoded = %+v", v)
	}
	out, _ := json.Marshal(struct {
		On   Date `json:"on"`
		Zero Date `json:"zero"`
	}{On: NewDate(2026, 2, 28)})
	if string(out) != `{"on":"2026-02-28","zero":null}` {
		t.Errorf("encoded = %s", out)
	}
	for _, bad := range []string{`"2026-02-30"`, `"28.02.2026"`, `20260228`} {
		var d Date
		if err := json.Unmarshal([]byte(bad), &d); err == nil {
			t.Errorf("%s decoded to %s", bad, d)
		}
	}
	if d, err := ParseDate(""); err != nil || !d.IsZero() || d.String() != "" {
		t.Errorf(`ParseDate("") = %v, %v`, d, err)
	}
}

type dated struct {
	bun.BaseModel `bun:"table:dated"`
	Record
	On     Date     `bun:"on"`
	Due    *Date    `bun:"due"`
	Days   []Date   `bun:"days,array"`
	Rate   float64  `bun:"rate,type:numeric"`
	Amount *float64 `bun:"amount,type:numeric(12,4)"`
	Code   string   `bun:"code,type:varchar(3)"`
}

func (*dated) Short(*Ctx) (any, error) { return nil, nil }
func (d *dated) Full(*Ctx) (any, error) {
	return map[string]any{"ref": d.Ref, "on": d.On, "due": d.Due, "days": d.Days, "rate": d.Rate}, nil
}
func (*dated) Can(*Ctx, Action) error { return nil }

type datedDays struct {
	On   Date   `json:"on" lux:"required"`
	Days []Date `json:"days"`
}

func datedApp(t *testing.T) *App {
	return newApp(t, nil, func(a *App) {
		Register[dated](a, "dated")
		API(a, Spec{Name: "dated/next", Summary: "The next month's day."}, func(c *Ctx, p datedDays) (any, error) {
			return map[string]any{"next": p.On.AddMonths(1), "days": len(p.Days)}, nil
		})
	})
}

// A Date column is `date` and comes back as the same day; explicit bun types make the column
// and keep the Go type.
func TestDateColumns(t *testing.T) {
	app := datedApp(t)
	ctx := context.Background()
	cols := map[string]string{}
	rows, err := app.pool.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod) || ' ' || CASE WHEN a.attnotnull THEN 'NO' ELSE 'YES' END
		FROM pg_attribute a WHERE a.attrelid = 'dated'::regclass AND a.attnum > 0 AND NOT a.attisdropped`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, desc string
		if err := rows.Scan(&name, &desc); err != nil {
			t.Fatal(err)
		}
		cols[name] = desc
	}
	for col, want := range map[string]string{
		"on": "date NO", "due": "date YES", "days": "date[] NO",
		"rate": "numeric NO", "amount": "numeric(12,4) YES", "code": "character varying(3) NO",
	} {
		if cols[col] != want {
			t.Errorf("column %s = %q, want %q", col, cols[col], want)
		}
	}

	due := NewDate(2026, 12, 31)
	amount := 1.2345
	row := &dated{On: NewDate(2026, 1, 31), Due: &due, Days: []Date{NewDate(2026, 3, 29), NewDate(2026, 10, 25)}, Rate: 7.53450, Amount: &amount, Code: "EUR"}
	if err := system(app).Create(row); err != nil {
		t.Fatal(err)
	}
	got, err := LoadOne[dated](system(app), row.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.On != row.On || *got.Due != due || len(got.Days) != 2 || got.Days[1] != NewDate(2026, 10, 25) || got.Rate != 7.5345 || *got.Amount != amount {
		t.Errorf("loaded = %+v", got)
	}
	n, err := system(app).DB().NewSelect().Model((*dated)(nil)).Where("? = ANY(days)", NewDate(2026, 3, 29)).Count(ctx)
	if err != nil || n != 1 {
		t.Errorf("query by date = %d, %v", n, err)
	}

	// an update with the same day changes nothing, so an immutable or audited field stays quiet
	got.On = NewDate(2026, 1, 31)
	if err := system(app).Update(got); err != nil {
		t.Fatal(err)
	}
}

func TestDateAPI(t *testing.T) {
	app := datedApp(t)
	createUser(t, app, "ann@example.com", "Ann")

	status, body := call(t, app, "ann@example.com", "dated/create", `{"on":"2026-01-31","due":null,"days":["2026-02-01"]}`)
	if status != 200 || !strings.Contains(body, `"on":"2026-01-31"`) || !strings.Contains(body, `"days":["2026-02-01"]`) {
		t.Fatalf("create = %d %s", status, body)
	}
	status, body = call(t, app, "ann@example.com", "dated/create", `{"on":"31.01.2026."}`)
	if status != 400 || errorOf(t, body)["fields"].(map[string]any)["on"] != "must be a date (YYYY-MM-DD)" {
		t.Errorf("bad create = %d %s", status, body)
	}
	status, body = call(t, app, "ann@example.com", "dated/next", `{"on":"2026-01-31","days":["2026-02-01","2026-02-02"]}`)
	if status != 200 || !strings.Contains(body, `"next":"2026-02-28"`) || !strings.Contains(body, `"days":2`) {
		t.Errorf("next = %d %s", status, body)
	}
	status, body = call(t, app, "ann@example.com", "dated/next", `{"on":"2026-02-30"}`)
	if status != 400 || errorOf(t, body)["fields"].(map[string]any)["on"] != "must be a date (YYYY-MM-DD)" {
		t.Errorf("bad next = %d %s", status, body)
	}
	if doc, _ := json.Marshal(app.openAPI("http://lvh.me")); !strings.Contains(string(doc), `"format":"date"`) {
		t.Error("openapi has no date format")
	}
}

// CallAPI runs an action from Go with the checks of POST /api.
func TestCallAPI(t *testing.T) {
	app := datedApp(t)
	ann := createUser(t, app, "ann@example.com", "Ann")
	c := AsUser(app.NewCtx(context.Background()), ann)

	out, err := app.CallAPI(c, "dated/next", map[string]any{"on": NewDate(2026, 1, 31)})
	if err != nil || out.(map[string]any)["next"] != NewDate(2026, 2, 28) {
		t.Errorf("CallAPI = %v, %v", out, err)
	}
	out, err = app.CallAPI(c, "dated/create", datedDays{On: NewDate(2026, 5, 1)})
	if err != nil {
		t.Fatal(err)
	}
	created := out.(map[string]any)
	if created["on"] != NewDate(2026, 5, 1) {
		t.Errorf("created = %v", created)
	}

	var e *Error
	if _, err := app.CallAPI(c, "dated/next", nil); !errors.As(err, &e) || e.Status != 400 {
		t.Errorf("missing param err = %v", err)
	}
	if _, err := app.CallAPI(app.NewCtx(context.Background()), "dated/next", map[string]any{"on": "2026-01-01"}); !errors.As(err, &e) || e.Status != 401 {
		t.Errorf("guest err = %v", err)
	}
	if _, err := app.CallAPI(c, "dated/missing", nil); err == nil {
		t.Error("unknown action ran")
	}
	if _, err := app.CallAPI(c, "dated/next", []string{"x"}); err == nil {
		t.Error("array params accepted")
	}
}

func TestCanonicalType(t *testing.T) {
	for in, want := range map[string]string{
		"numeric":                  "numeric",
		"decimal(8, 2)":            "numeric(8,2)",
		"varchar(3)":               "character varying(3)",
		"VARCHAR":                  "character varying",
		"timestamp":                "timestamp without time zone",
		"int":                      "integer",
		"double precision":         "double precision",
		"varchar[]":                "character varying[]",
		"varchar(40)[]":            "character varying(40)[]",
		"timestamp with time zone": "timestamp with time zone",
	} {
		if got := canonicalType(in); got != want {
			t.Errorf("canonicalType(%q) = %q, want %q", in, got, want)
		}
	}
}
