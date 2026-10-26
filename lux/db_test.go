package lux

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A plain Bun query on c.DB() inside lux.Tx sees the transaction's writes; outside it does not,
// and a rollback leaves nothing.
func TestBunQueryUsesLuxTx(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	ctx := context.Background()
	boom := errors.New("boom")
	err := Tx(as(app, ann), func(c *Ctx) error {
		if err := c.Create(&Project{Name: "Draft", OwnerRef: ann.Ref}); err != nil {
			return err
		}
		inside, err := c.DB().NewSelect().Model((*Project)(nil)).Where("name = ?", "Draft").Count(ctx)
		if err != nil || inside != 1 {
			t.Errorf("inside the tx: %d rows, %v", inside, err)
		}
		outside, err := app.DB().NewSelect().Model((*Project)(nil)).Where("name = ?", "Draft").Count(ctx)
		if err != nil || outside != 0 {
			t.Errorf("outside the tx: %d rows, %v", outside, err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx err = %v", err)
	}
	if n, err := app.DB().NewSelect().Model((*Project)(nil)).Count(ctx); err != nil || n != 0 {
		t.Errorf("after rollback: %d rows, %v", n, err)
	}
}

// Every scan is UTC, whatever the process time zone, so times compare and encode the same.
func TestScansReturnUTC(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("UTC+3", 3*3600)
	t.Cleanup(func() { time.Local = local })

	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	var got User
	if err := app.DB().NewSelect().Model(&got).Where("ref = ?", ann.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt.Location() != time.UTC || !got.CreatedAt.Equal(ann.CreatedAt) {
		t.Errorf("created_at = %v, want %v in UTC", got.CreatedAt, ann.CreatedAt)
	}
}
