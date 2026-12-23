package scheduler

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/api/service"
)

// countingSchedule counts the Next calls a search makes.
type countingSchedule struct {
	cron.Schedule
	calls int
}

func (c *countingSchedule) Next(t time.Time) time.Time {
	c.calls++
	return c.Schedule.Next(t)
}

// walkLatest is the reference: every firing from last on, the latest kept.
func walkLatest(s cron.Schedule, last, now time.Time) (at time.Time) {
	for next := s.Next(last); !next.IsZero() && !next.After(now); next = s.Next(next) {
		at = next
	}
	return at
}

func parse(t *testing.T, expr, tz string) cron.Schedule {
	t.Helper()
	s, err := service.ParseCron(expr, tz)
	require.NoError(t, err)
	return s
}

// A rule turned back on after a long pause, or a scheduler back after a long
// outage, finds the latest firing in a few dozen Next calls, not one per
// missed firing: a year of a cron every minute was 525,600 calls (251 ms in
// UTC, 559 ms in Europe/Paris), and every rule paid it on the same tick.
func TestLatestFiringIsFoundWithoutWalkingEveryMissedFiring(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 30, 0, time.UTC)
	for _, tc := range []struct {
		expr, tz string
		last     time.Time
		want     time.Time
	}{
		{"* * * * *", "", now.AddDate(-1, 0, 0), time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)},
		{"* * * * *", "Europe/Paris", now.AddDate(-1, 0, 0), time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)},
		{"0 0 * * *", "Europe/Paris", now.AddDate(-1, 0, 0), time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)},
		// A creation time that could not be read is the zero time: the
		// search stays bounded all the same.
		{"*/5 * * * *", "", time.Time{}, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)},
	} {
		t.Run(fmt.Sprintf("%s %s from %s", tc.expr, tc.tz, tc.last.Format(time.DateOnly)), func(t *testing.T) {
			s := &countingSchedule{Schedule: parse(t, tc.expr, tc.tz)}
			require.Equal(t, tc.want, latestFiring(s, tc.last, now).UTC())
			require.LessOrEqual(t, s.calls, 100, "Next calls")
		})
	}
}

// The search answers what walking every firing answers, across schedules,
// time zones with clock changes, and gaps from a second to three days (the
// walk it is checked against is what makes longer gaps slow).
func TestLatestFiringMatchesTheWalk(t *testing.T) {
	t.Parallel()
	exprs := []string{"* * * * *", "*/7 * * * *", "30 2 * * *", "0 0 * * *", "15 9 * * 1-5", "0 */6 * * *",
		"* 0 * * *", "0 12 1 * *", "@hourly", "@daily", "0 0 30 2 *"}
	zones := []string{"", "Europe/Paris", "America/New_York", "Australia/Lord_Howe"}
	// Around the 2026 clock changes of the zones above, and a quiet date.
	anchors := []time.Time{
		time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC),
		time.Date(2026, 4, 4, 15, 0, 0, 0, time.UTC), time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC),
	}
	gaps := []time.Duration{time.Second, time.Minute, 90 * time.Minute, 26 * time.Hour, 3 * 24 * time.Hour}
	rng := rand.New(rand.NewPCG(1, 2))
	for _, expr := range exprs {
		for _, tz := range zones {
			s := parse(t, expr, tz)
			for _, anchor := range anchors {
				for _, gap := range gaps {
					now := anchor.Add(time.Duration(rng.Int64N(int64(3 * time.Hour))))
					last := now.Add(-gap)
					want, at := walkLatest(s, last, now), latestFiring(s, last, now)
					require.True(t, want.Equal(at), "%s %s (%s, %s]: %s, want %s", expr, tz, last, now, at, want)
				}
			}
		}
	}
}
