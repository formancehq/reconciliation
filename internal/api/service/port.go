package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/controlstate/tick"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

// PortService serves the API on the controlstate port (RFC 0022): rules,
// evaluations and alerts live on the control ledger in the layout of one
// account per entity, and every write is one unit of work.
//
// It answers the same HTTP contract as Service, which runs on the prototype
// store. The differences are in what the port makes atomic: an If-Match is
// checked inside the write, an evaluation commits its capture and every alert
// transition in one batch, and a resolution on a continuous rule lands with
// the capture of the evaluation that checked it.
type PortService struct {
	cs        controlstate.Store
	base      *Service // the template, engine and preview helpers
	engine    *engine.Engine
	templates *templates.Registry
	resolvers engine.Resolvers

	maxTransitions int
	attempts       int
	instance       string
	now            func() time.Time
	refs           TransactionChecker
	// onCommit, when set, is told that alert events may wait in the feed:
	// the event relay drains at once instead of at its next poll.
	onCommit func()
}

// committed tells the event relay, if any, that a unit of work landed.
func (s *PortService) committed() {
	if s.onCommit != nil {
		s.onCommit()
	}
}

// PortOption customises a PortService.
type PortOption func(*PortService)

// WithPortMaxTransitions bounds the alert transitions of one evaluation
// (alertlife.DefaultMaxTransitions by default).
func WithPortMaxTransitions(n int) PortOption { return func(s *PortService) { s.maxTransitions = n } }

// WithPortInstance names this replica in the scheduler's idempotency keys.
func WithPortInstance(name string) PortOption { return func(s *PortService) { s.instance = name } }

// WithPortClock replaces time.Now, for tests.
func WithPortClock(now func() time.Time) PortOption { return func(s *PortService) { s.now = now } }

// WithTransactionChecker checks the transaction references of a resolution.
func WithTransactionChecker(c TransactionChecker) PortOption {
	return func(s *PortService) { s.refs = c }
}

// NewPortService returns the service on the given adapter.
func NewPortService(cs controlstate.Store, eng *engine.Engine, reg *templates.Registry, res engine.Resolvers, opts ...PortOption) *PortService {
	s := &PortService{
		cs:             cs,
		base:           NewService(nil, eng, reg, res),
		engine:         eng,
		templates:      reg,
		resolvers:      res,
		maxTransitions: alertlife.DefaultMaxTransitions,
		attempts:       5,
		instance:       "recon",
		now:            func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ErrConflict means the entity changed since the caller read it: its If-Match
// no longer holds. The API answers 409 CONFLICT.
var ErrConflict = errors.New("the entity changed since it was read")

// ErrUnavailable means the control ledger could not be reached or refused
// for a transient cause; the request can be retried. The API answers 503.
var ErrUnavailable = errors.New("the control ledger is unavailable")

// ErrInvalidTransition means the entity's state forbids the action, such as
// acknowledging a resolved alert. The API answers 409 INVALID_TRANSITION.
var ErrInvalidTransition = errors.New("the entity's state forbids this action")

type ifMatchKey struct{}

// WithIfMatch carries the request's If-Match into the service, which checks
// it inside the write on the port.
func WithIfMatch(ctx context.Context, tag string) context.Context {
	return context.WithValue(ctx, ifMatchKey{}, tag)
}

// ifMatch returns the version the request read, or Absent when it sent none.
// A tag that is not a version, such as a prototype revision, can never match:
// it reads as a version no entity has.
// neverMatches is the version no entity has: a tag that is not a version
// reads as it, so the write fails its version check.
const neverMatches = controlstate.Version(^uint64(0))

func ifMatch(ctx context.Context) controlstate.Version {
	tag, _ := ctx.Value(ifMatchKey{}).(string)
	tag = strings.Trim(strings.TrimPrefix(tag, "W/"), `"`)
	if tag == "" || tag == "*" {
		return controlstate.Absent
	}
	n, err := strconv.ParseUint(tag, 10, 64)
	if err != nil || n == 0 {
		return neverMatches
	}
	return controlstate.Version(n)
}

// portErr maps the port's errors to the service's, which the API maps to
// status codes.
func portErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, controlstate.ErrConflict),
		// A key another writer took, or state that kept moving through every
		// attempt: the caller lost a race and may retry, like a conflict.
		errors.Is(err, controlstate.ErrKeyReused),
		errors.Is(err, alertlife.ErrExhausted), errors.Is(err, rulelife.ErrExhausted), errors.Is(err, tick.ErrExhausted):
		return fmt.Errorf("%w: %w", ErrConflict, err)
	case errors.Is(err, rulelife.ErrNotFound), errors.Is(err, alertlife.ErrNotFound):
		return fmt.Errorf("%w: %w", store.ErrNotFound, err)
	case errors.Is(err, rulelife.ErrDisabled):
		return fmt.Errorf("%w: %w", ErrRuleDisabled, err)
	case errors.Is(err, alertlife.ErrInvalidTransition):
		return fmt.Errorf("%w: %w", ErrInvalidTransition, err)
	case errors.Is(err, alertlife.ErrStillFailing):
		return fmt.Errorf("%w: %w", ErrAlertStillFailing, err)
	case errors.Is(err, alertlife.ErrNotChecked):
		return fmt.Errorf("%w: %w", ErrResolutionNotChecked, err)
	case errors.Is(err, controlstate.ErrInvalid):
		return fmt.Errorf("%w: %w", ErrValidation, err)
	case errors.Is(err, controlstate.ErrUnavailable):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseStamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func encodeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// ruleRevision is the content hash of a rule's configuration, as the
// prototype store computes it: a capture names the revision it evaluated.
func ruleRevision(r *models.Rule) string {
	spec := r.TemplateSpec
	if len(spec) == 0 {
		spec = json.RawMessage(`null`)
	}
	b, _ := json.Marshal(struct {
		Name          string              `json:"name"`
		TemplateKind  models.TemplateKind `json:"templateKind"`
		TemplateSpec  json.RawMessage     `json:"templateSpec"`
		Enabled       bool                `json:"enabled"`
		Severity      models.Severity     `json:"severity"`
		PeriodType    models.PeriodType   `json:"periodType"`
		Schedule      *models.Schedule    `json:"schedule,omitempty"`
		Notifications []string            `json:"notifications,omitempty"`
		Labels        map[string]string   `json:"labels,omitempty"`
	}{r.Name, r.TemplateKind, spec, r.Enabled, r.Severity, r.PeriodType, r.Schedule, r.Notifications, r.Labels})
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
