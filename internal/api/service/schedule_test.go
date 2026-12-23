package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// firings lists the firings of expr in tz in (from, to).
func firings(t *testing.T, expr, tz string, from, to time.Time) []string {
	t.Helper()
	s, err := ParseCron(expr, tz)
	require.NoError(t, err)
	var out []string
	for n := s.Next(from); !n.IsZero() && n.Before(to); n = s.Next(n) {
		out = append(out, n.UTC().Format(time.RFC3339))
	}
	return out
}

func utc(month time.Month, day, hour int) time.Time {
	return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
}

// TestParseCron_FixedTimesFollowTheWallClock: a cron at a fixed hour fires
// once a day across a clock change, as Vixie cron does. A local time the
// clock skips fires at the first instant after the jump; a local time the
// clock repeats fires once, at its first occurrence. A cron whose hour is a
// wildcard keeps firing on every real instant.
func TestParseCron_FixedTimesFollowTheWallClock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, expr, tz string
		from, to       time.Time
		want           []string
	}{
		{
			name: "Paris, spring forward: 02:30 does not exist on 29 March, it fires at 03:00 CEST",
			expr: "30 2 * * *", tz: "Europe/Paris", from: utc(3, 27, 0), to: utc(3, 31, 0),
			want: []string{"2026-03-27T01:30:00Z", "2026-03-28T01:30:00Z", "2026-03-29T01:00:00Z", "2026-03-30T00:30:00Z"},
		},
		{
			name: "Paris, fall back: 02:30 happens twice on 25 October, it fires once, at 02:30 CEST",
			expr: "30 2 * * *", tz: "Europe/Paris", from: utc(10, 23, 0), to: utc(10, 27, 0),
			want: []string{"2026-10-23T00:30:00Z", "2026-10-24T00:30:00Z", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
		},
		{
			name: "New York, spring forward: 02:30 does not exist on 8 March, it fires at 03:00 EDT",
			expr: "30 2 * * *", tz: "America/New_York", from: utc(3, 7, 0), to: utc(3, 10, 0),
			want: []string{"2026-03-07T07:30:00Z", "2026-03-08T07:00:00Z", "2026-03-09T06:30:00Z"},
		},
		{
			name: "New York, fall back: 01:30 happens twice on 1 November, it fires once, at 01:30 EDT",
			expr: "30 1 * * *", tz: "America/New_York", from: utc(10, 31, 0), to: utc(11, 3, 0),
			want: []string{"2026-10-31T05:30:00Z", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		},
		{
			name: "Paris: two times of the skipped hour fire once, at 03:00 CEST",
			expr: "15,45 2 * * *", tz: "Europe/Paris", from: utc(3, 29, 0), to: utc(3, 30, 1),
			want: []string{"2026-03-29T01:00:00Z", "2026-03-30T00:15:00Z", "2026-03-30T00:45:00Z"},
		},
		{
			name: "Santiago: midnight does not exist on 6 September, it fires at 01:00 -03",
			expr: "0 0 * * *", tz: "America/Santiago", from: utc(9, 4, 0), to: utc(9, 9, 0),
			want: []string{"2026-09-04T04:00:00Z", "2026-09-05T04:00:00Z", "2026-09-06T04:00:00Z", "2026-09-07T03:00:00Z", "2026-09-08T03:00:00Z"},
		},
		{
			name: "@daily follows the wall clock too",
			expr: "@daily", tz: "America/Santiago", from: utc(9, 5, 12), to: utc(9, 7, 12),
			want: []string{"2026-09-06T04:00:00Z", "2026-09-07T03:00:00Z"},
		},
		{
			name: "a wildcard hour keeps every real hour through the repeated one",
			expr: "0 * * * *", tz: "Europe/Paris", from: utc(10, 24, 23), to: utc(10, 25, 3),
			want: []string{"2026-10-25T00:00:00Z", "2026-10-25T01:00:00Z", "2026-10-25T02:00:00Z"},
		},
		{
			name: "a step on the hour keeps every real instant",
			expr: "0 */1 * * *", tz: "Europe/Paris", from: utc(3, 29, 0), to: utc(3, 29, 3),
			want: []string{"2026-03-29T01:00:00Z", "2026-03-29T02:00:00Z"},
		},
		{
			name: "UTC has no clock change",
			expr: "30 2 * * *", tz: "", from: utc(3, 28, 0), to: utc(3, 30, 0),
			want: []string{"2026-03-28T02:30:00Z", "2026-03-29T02:30:00Z"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, firings(t, tc.expr, tc.tz, tc.from, tc.to))
		})
	}
}

// A time zone is a zone, read apart from the expression: it cannot bring a
// cron field, and Local, which is the host's, is refused. A rule fires at the
// same instants whatever the host.
func TestParseCron_TheTimeZoneIsOnlyAZone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ expr, tz string }{
		{"* * * *", "UTC 30"}, // the tz would bring the minute field
		{"0 9 * *", "Europe/Paris 15"},
		{"0 9 * * *", "Local"},
		{"CRON_TZ=Asia/Tokyo 0 9 * * *", ""}, // nor can the expression bring a zone
		{"TZ=Asia/Tokyo 0 9 * * *", "Europe/Paris"},
		{"0 9 * * *", "Mars/Olympus"},
	} {
		_, err := ParseCron(tc.expr, tc.tz)
		require.Error(t, err, "%q in %q", tc.expr, tc.tz)
	}

	from := time.Date(2026, 12, 9, 10, 7, 0, 0, time.UTC)
	to := from.Add(26 * time.Hour)
	require.Equal(t, []string{"2026-12-10T08:00:00Z"}, firings(t, "0 9 * * *", "Europe/Paris", from, to))
	require.Equal(t, []string{"2026-12-09T14:00:00Z", "2026-12-10T09:00:00Z"}, firings(t, "0 9,14 * * *", "", from, to))
	require.Equal(t, []string{"2026-12-09T15:00:00Z"}, firings(t, "@daily", "Asia/Tokyo", from, to))
	// A cron whose hour is a wildcard runs in its zone too: on the half hour
	// of Kolkata, which is UTC+05:30.
	require.Equal(t, []string{"2026-12-09T10:30:00Z", "2026-12-09T11:30:00Z"}, firings(t, "0 * * * *", "Asia/Kolkata", from, from.Add(2*time.Hour)))
}
