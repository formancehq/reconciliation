package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// queryValidator is the optional capability the production ledger resolver
// (internal/ledgerresolver) carries to validate a data-ledger query against its
// target ledger before a rule is persisted. It is deliberately not on
// engine.LedgerResolver (the kernel's read contract) and is detected by type
// assertion, so in-memory test resolvers can omit it — validation is then skipped,
// not failed.
type queryValidator interface {
	ValidateQuery(ctx context.Context, ledger string, query json.RawMessage) error
	// ValidateHoldingsQuery validates a source read account by account, which
	// also needs the ledger's account-asset index.
	ValidateHoldingsQuery(ctx context.Context, ledger string, query json.RawMessage, asset string) error
}

// validateQueries probes every (ledger, query) source the template reads from so a
// query that is untranslatable or references an unindexed / type-incompatible
// metadata key is rejected at create time (400 VALIDATION) rather than left to
// ERROR at evaluation. A data ledger that does not exist is rejected the same
// way (400 VALIDATION); a Ledger that is unavailable is ErrUnavailable (503,
// retry). It is a no-op when the resolver cannot validate (tests) or is unset.
// Any other error is returned unwrapped (500). Call after Validate — the spec is
// well-formed by then.
func (s *Service) validateQueries(ctx context.Context, ev templates.Evaluator, spec json.RawMessage) error {
	v, ok := s.resolvers.Ledger.(queryValidator)
	if !ok {
		return nil
	}

	sources, err := ev.Queries(spec)
	if err != nil {
		return err
	}

	for _, src := range sources {
		if err := probeSource(ctx, v, src); err != nil {
			switch {
			case errors.Is(err, ledger.ErrQueryUnsupported), errors.Is(err, ledger.ErrQueryIndex),
				errors.Is(err, ledger.ErrLedgerNotFound):
				return fmt.Errorf("%w: %v", templates.ErrInvalidSpec, err)
			case errors.Is(err, ledger.ErrLedgerUnavailable):
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}

			return err
		}
	}

	return nil
}

func probeSource(ctx context.Context, v queryValidator, src templates.SourceSpec) error {
	if src.Holdings {
		return v.ValidateHoldingsQuery(ctx, src.Ledger, src.Query, src.Asset)
	}
	return v.ValidateQuery(ctx, src.Ledger, src.Query)
}

// CreateRuleRequest is what the API hands to the service. The service validates,
// and persists. A spec the template accepts is never rejected by a second
// parser (ADR-006).
type CreateRuleRequest struct {
	Name         string              `json:"name"`
	TemplateKind models.TemplateKind `json:"templateKind"`
	TemplateSpec json.RawMessage     `json:"templateSpec"`
	Schedule     *models.Schedule    `json:"schedule,omitempty"`
	Severity     models.Severity     `json:"severity,omitempty"`
	// PeriodType sets how long a reconciliation period is — continuous
	// (default), daily, weekly or monthly. It scopes alerts into periods so each
	// period is an independently-closable, immutable case. This is not how often
	// the rule runs; that is Schedule. See models.PeriodType.
	PeriodType models.PeriodType `json:"periodType,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Enabled    *bool             `json:"enabled,omitempty"`
}

// Validate is invoked at the API boundary; surface the result as 400 VALIDATION.
func (r *CreateRuleRequest) Validate() error {
	if r.Name == "" {
		return errors.New("name is required")
	}
	if r.TemplateKind == "" {
		return errors.New("templateKind is required")
	}
	if len(r.TemplateSpec) == 0 {
		return errors.New("templateSpec is required")
	}
	if r.PeriodType != "" && !r.PeriodType.Valid() {
		return fmt.Errorf("periodType must be one of continuous, daily, weekly, monthly (got %q)", r.PeriodType)
	}
	if r.Severity != "" && !validSeverity(r.Severity) {
		return fmt.Errorf("severity must be one of info, low, medium, high, critical (got %q)", r.Severity)
	}
	if err := checkLabels(r.Labels); err != nil {
		return err
	}
	return validateSchedule(r.Schedule)
}

func validSeverity(s models.Severity) bool {
	switch s {
	case models.SeverityInfo, models.SeverityLow, models.SeverityMedium, models.SeverityHigh, models.SeverityCritical:
		return true
	}
	return false
}

// validateSchedule fails fast on a bad schedule, at create and at patch,
// rather than letting the scheduler discover it (and skip the rule) at run
// time.
func validateSchedule(s *models.Schedule) error {
	if s == nil {
		return nil
	}
	switch s.Kind {
	case models.ScheduleOnDemand:
		return nil
	case models.ScheduleCron:
	default:
		return fmt.Errorf("schedule.kind must be one of on_demand, cron (got %q)", s.Kind)
	}
	if s.Expr == "" {
		return errors.New("schedule.expr is required for a cron schedule")
	}
	schedule, err := ParseCron(s.Expr, s.TZ)
	if err != nil {
		return fmt.Errorf("schedule.expr %q in schedule.tz %q is not a valid schedule: %v", s.Expr, s.TZ, err)
	}
	// A cron that parses can still have no firing, such as February 30th:
	// robfig/cron searches five years ahead and answers the zero time.
	if schedule.Next(time.Now()).IsZero() {
		return fmt.Errorf("schedule.expr %q never fires", s.Expr)
	}
	return nil
}

// ParseCron reads a cron schedule in its time zone, UTC when tz is empty:
// five fields, or a calendar descriptor (@yearly, @monthly, @weekly, @daily,
// @hourly). The validation and the scheduler both read it here, so a rule is
// scheduled exactly as it was accepted. @every is refused: it is a fixed
// delay with no floor but the second, and @every 1s woke the scheduler and
// wrote a capture every second.
//
// A cron at a fixed hour follows the wall clock of its time zone, as Vixie
// cron does: a local time the clock skips fires at the first instant after
// the jump, and a local time the clock repeats fires once, at its first
// occurrence. robfig/cron alone skipped a daily rule on the day the clock
// jumps forward and ran it twice on the day it falls back. A cron whose hour
// is a wildcard (*, */n, @hourly) keeps firing on every real instant.
func ParseCron(expr, tz string) (cron.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@every") {
		return nil, errors.New("@every is not supported: use a five-field cron or @hourly, @daily, @weekly, @monthly, @yearly")
	}
	// The zone is read apart from the expression, never joined to it: a tz
	// such as "UTC 30" brought the minute field of a four-field cron, and an
	// expression may not name a zone of its own.
	if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		return nil, errors.New("the time zone goes in schedule.tz, not in the expression")
	}
	loc, err := loadZone(tz)
	if err != nil {
		return nil, err
	}
	parsed, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, err
	}
	spec, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("unsupported schedule %q", expr)
	}
	if !fixedHour(expr) {
		spec.Location = loc
		return spec, nil
	}
	// The same expression in UTC, which has no clock change, reads wall
	// times.
	spec.Location = time.UTC
	return wallClock{wall: spec, loc: loc}, nil
}

// loadZone reads a schedule's time zone, UTC when empty. Local is refused: it
// is the host's zone, so the rule would fire at other instants on another
// host. The zones come from the host's database, else from the copy embedded
// in the binary (time/tzdata, imported by main), so an image without one
// still knows them.
func loadZone(tz string) (*time.Location, error) {
	switch tz {
	case "":
		return time.UTC, nil
	case "Local":
		return nil, errors.New("schedule.tz Local is the host's time zone: name an IANA time zone, such as Europe/Paris")
	}
	return time.LoadLocation(tz)
}

// fixedHour reports whether a cron fires at fixed hours: its hour field is
// neither * nor */n, or it is a calendar descriptor other than @hourly.
func fixedHour(expr string) bool {
	if strings.HasPrefix(expr, "@") {
		return expr != "@hourly"
	}
	fields := strings.Fields(expr)
	if len(fields) < 2 {
		return false
	}
	return fields[1] != "*" && !strings.HasPrefix(fields[1], "*/")
}

// wallClock fires at the wall times of a cron in loc. wall reads the cron on
// wall times written as UTC instants.
type wallClock struct {
	wall cron.Schedule
	loc  *time.Location
}

// maxWallSteps bounds the walk over wall times that map to an instant not
// after t: the minutes of a skipped or repeated hour.
const maxWallSteps = 4 * 60

// Next returns the first firing after t, or the zero time when there is none.
func (w wallClock) Next(t time.Time) time.Time {
	local := t.In(w.loc)
	next := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), time.UTC)
	for range maxWallSteps {
		next = w.wall.Next(next)
		if next.IsZero() {
			return next
		}
		// A wall time the clock skipped, or one already fired at its first
		// occurrence, maps to an instant not after t: go on to the next.
		if at := w.instant(next); at.After(t) {
			return at
		}
	}
	return time.Time{}
}

// instant returns the first instant whose wall clock in loc reads wall, or,
// when the clock skips wall, the first instant after the jump.
func (w wallClock) instant(wall time.Time) time.Time {
	guess := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), 0, w.loc)
	var first, after time.Time
	// The offsets in force around the guess: a clock change moves it by
	// hours, never by half a day.
	for _, near := range []time.Time{guess.Add(-12 * time.Hour), guess, guess.Add(12 * time.Hour)} {
		_, offset := near.Zone()
		at := wall.Add(-time.Duration(offset) * time.Second)
		switch reads := at.In(w.loc); {
		case sameWall(reads, wall):
			if first.IsZero() || at.Before(first) {
				first = at
			}
		case wallAfter(reads, wall):
			after = at
		}
	}
	if !first.IsZero() {
		return first
	}
	if after.IsZero() {
		return guess
	}
	// The clock skipped wall: the zone in force at after began at the jump.
	start, _ := after.In(w.loc).ZoneBounds()
	return start.UTC()
}

func sameWall(local, wall time.Time) bool {
	return wallOf(local).Equal(wall)
}

func wallAfter(local, wall time.Time) bool {
	return wallOf(local).After(wall)
}

// wallOf writes the wall clock of a local time as a UTC instant.
func wallOf(local time.Time) time.Time {
	return time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), time.UTC)
}

// validatePatch checks the fields a patch changes, as create checks them.
func validatePatch(next *models.Rule) error {
	if next.Name == "" {
		return errors.New("name cannot be empty")
	}
	if !validSeverity(next.Severity) {
		return fmt.Errorf("severity must be one of info, low, medium, high, critical (got %q)", next.Severity)
	}
	if err := checkLabels(next.Labels); err != nil {
		return err
	}
	return validateSchedule(next.Schedule)
}
