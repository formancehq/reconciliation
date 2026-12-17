package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

// validatingLedger is a resolver that carries the optional ValidateQuery
// capability (the production resolver's create-time guard), so CreateRule /
// PatchRule exercise the query-validation branch. ValidateQuery returns err.
type validatingLedger struct {
	err error
}

func (validatingLedger) AggregateBalance(context.Context, string, json.RawMessage) (map[string]*big.Int, error) {
	return map[string]*big.Int{}, nil
}

func (validatingLedger) ListAccounts(context.Context, string, json.RawMessage, int) ([]engine.Account, error) {
	return nil, nil
}

func (validatingLedger) ListHoldings(context.Context, string, json.RawMessage, string, int) (engine.Holdings, error) {
	return engine.Holdings{}, nil
}

func (l validatingLedger) ValidateHoldingsQuery(context.Context, string, json.RawMessage, string) error {
	return l.err
}

func (l validatingLedger) ValidateQuery(context.Context, string, json.RawMessage) error {
	return l.err
}

func newValidatingService(t *testing.T, l validatingLedger) (*PortService, *memstate.Store) {
	t.Helper()
	return newPortOn(t, l)
}

func createParityRule(svc *PortService, spec json.RawMessage) (*models.Rule, error) {
	return svc.CreateRule(context.Background(), &CreateRuleRequest{
		Name:         "r",
		TemplateKind: models.TemplateBalanceEquation,
		TemplateSpec: spec,
	})
}

// persisted counts the rules the control state holds.
func persisted(t *testing.T, cs *memstate.Store) int {
	t.Helper()
	rules, err := cs.List(context.Background(), rulelife.KindRule, nil)
	if err != nil {
		t.Fatalf("list rules: %v", err)
	}
	return len(rules)
}

// TestCreateRule_RejectsUnindexedQuery — a metadata query the target ledger can't
// plan (ValidateQuery → ledger.ErrQueryIndex) is rejected at create as a 400-class
// ErrInvalidSpec, and nothing is persisted (the reported eval-time ERROR is caught
// at create instead).
func TestCreateRule_RejectsUnindexedQuery(t *testing.T) {
	t.Parallel()

	svc, cs := newValidatingService(t, validatingLedger{err: ledger.ErrQueryIndex})
	spec := paritySpec(t, "l", "r", `{"$match":{"metadata[tier]":"gold"}}`, nil)

	_, err := createParityRule(svc, spec)
	if !errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}
}

// TestCreateRule_RejectsAnEmptyQuery — a source query with no predicate
// would read the whole ledger, which the Ledger accepts: the template refuses
// it as a missing query, before any read, and nothing is persisted.
func TestCreateRule_RejectsAnEmptyQuery(t *testing.T) {
	t.Parallel()

	svc, cs := newValidatingService(t, validatingLedger{})
	_, err := createParityRule(svc, paritySpec(t, "l", "r", `{}`, nil))
	if !errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}
}

// TestCreateRule_RejectsUntranslatableQuery — an unsupported operator
// (ledger.ErrQueryUnsupported) is likewise a 400.
func TestCreateRule_RejectsUntranslatableQuery(t *testing.T) {
	t.Parallel()

	svc, cs := newValidatingService(t, validatingLedger{err: ledger.ErrQueryUnsupported})
	spec := paritySpec(t, "l", "r", `{"$like":{"metadata[type]":"pay*"}}`, nil)

	_, err := createParityRule(svc, spec)
	if !errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}
}

// TestCreateRule_TransientValidationError — a non-sentinel error (e.g. the ledger
// is unreachable) is surfaced as-is, NOT masqueraded as a 400 validation failure,
// so the API renders it 500.
func TestCreateRule_TransientValidationError(t *testing.T) {
	t.Parallel()

	boom := errors.New("ledger unavailable")
	svc, cs := newValidatingService(t, validatingLedger{err: boom})
	spec := paritySpec(t, "l", "r", `{"$match":{"address":"x"}}`, nil)

	_, err := createParityRule(svc, spec)
	if !errors.Is(err, boom) {
		t.Fatalf("want the transient error, got %v", err)
	}
	if errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatal("transient error must not be wrapped as ErrInvalidSpec (would 400 a healthy rule)")
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}
}

// TestCreateRule_ValidQueryPersists — when ValidateQuery passes, the rule is
// created normally.
func TestCreateRule_ValidQueryPersists(t *testing.T) {
	t.Parallel()

	svc, cs := newValidatingService(t, validatingLedger{err: nil})
	spec := paritySpec(t, "l", "r", `{"$match":{"metadata[tier]":"gold"}}`, nil)

	rule, err := createParityRule(svc, spec)
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if n := persisted(t, cs); rule == nil || n != 1 {
		t.Fatalf("rule must be persisted, got %d", n)
	}
}

// A rule on a data ledger that does not exist is the caller's mistake: 400,
// nothing persisted. A Ledger that is unavailable is not: 503, retry.
func TestCreateRule_OnAMissingOrUnavailableLedger(t *testing.T) {
	t.Parallel()

	spec := paritySpec(t, "l", "r", `{"$match":{"address":"treasury:*"}}`, nil)

	svc, cs := newValidatingService(t, validatingLedger{err: fmt.Errorf("%w: %q", ledger.ErrLedgerNotFound, "l")})
	_, err := createParityRule(svc, spec)
	if !errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatalf("missing ledger: want ErrInvalidSpec, got %v", err)
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}

	svc, cs = newValidatingService(t, validatingLedger{err: fmt.Errorf("%w: %q", ledger.ErrLedgerUnavailable, "l")})
	_, err = createParityRule(svc, spec)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable ledger: want ErrUnavailable, got %v", err)
	}
	if n := persisted(t, cs); n != 0 {
		t.Fatalf("rule must not be persisted, got %d", n)
	}
}

// The preview validates the sources as create does, so it answers the same.
func TestPreviewRule_OnAMissingOrUnavailableLedger(t *testing.T) {
	t.Parallel()

	spec := paritySpec(t, "l", "r", `{"$match":{"address":"treasury:*"}}`, nil)
	preview := func(err error) error {
		svc, _ := newValidatingService(t, validatingLedger{err: err})
		_, perr := svc.PreviewRule(context.Background(), &PreviewRuleRequest{TemplateKind: models.TemplateBalanceEquation, TemplateSpec: spec})
		return perr
	}
	if err := preview(fmt.Errorf("%w: %q", ledger.ErrLedgerNotFound, "l")); !errors.Is(err, templates.ErrInvalidSpec) {
		t.Fatalf("missing ledger: want ErrInvalidSpec, got %v", err)
	}
	if err := preview(fmt.Errorf("%w: %q", ledger.ErrLedgerUnavailable, "l")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable ledger: want ErrUnavailable, got %v", err)
	}
}

// TestValidateSchedule_RefusesACronThatNeverFires — a cron that parses but
// has no firing, such as February 30th, is refused at create and at patch:
// the rule would never run, and nothing would say why. A rare one, such as
// February 29th, is accepted.
func TestValidateSchedule_RefusesACronThatNeverFires(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{"0 0 30 2 *", "0 0 31 4 *", "0 0 31 11 *"} {
		err := validateSchedule(&models.Schedule{Kind: models.ScheduleCron, Expr: expr})
		if err == nil || !strings.Contains(err.Error(), "never fires") {
			t.Errorf("%q: want a never-fires error, got %v", expr, err)
		}
	}
	for _, expr := range []string{"0 0 29 2 *", "0 9 * * 1-5", "@hourly", "@daily", "@weekly", "@monthly", "@yearly"} {
		if err := validateSchedule(&models.Schedule{Kind: models.ScheduleCron, Expr: expr, TZ: "Europe/Paris"}); err != nil {
			t.Errorf("%q: %v", expr, err)
		}
	}
}

// TestValidateSchedule_RefusesEvery — @every is a fixed delay with no floor
// but the second: @every 1s woke the scheduler and wrote a capture every
// second. Only five-field crons and the calendar descriptors are accepted.
func TestValidateSchedule_RefusesEvery(t *testing.T) {
	t.Parallel()

	for _, expr := range []string{"@every 1s", "@every 1h", " @every 30m"} {
		err := validateSchedule(&models.Schedule{Kind: models.ScheduleCron, Expr: expr})
		if err == nil || !strings.Contains(err.Error(), "@every") {
			t.Errorf("%q: want an @every error, got %v", expr, err)
		}
	}
}
