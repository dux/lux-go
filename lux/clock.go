package lux

// The app's clock. Every time lux stamps or compares (record timestamps, sessions, sign-in
// challenges, KV expiry, job schedules) comes from App.Now, so a test moves time with SetClock
// instead of sleeping.

import "time"

// Now is the app's current time in UTC at microsecond precision, as Postgres stores it. Read it
// instead of time.Now where a test may want to move time.
func (a *App) Now() time.Time {
	t := time.Now()
	if f := a.clock.Load(); f != nil {
		t = (*f)()
	}
	return t.UTC().Truncate(time.Microsecond)
}

// SetClock makes now the app's clock (Now), for tests; nil goes back to the real time.
//
//	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
//	app.SetClock(func() time.Time { return at })
func (a *App) SetClock(now func() time.Time) {
	if now == nil {
		a.clock.Store(nil)
		return
	}
	a.clock.Store(&now)
}
