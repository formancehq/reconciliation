package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"go.uber.org/fx"

	"github.com/formancehq/go-libs/v5/pkg/fx/servicefx"
	"github.com/formancehq/go-libs/v5/pkg/fx/transportfx"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/go-libs/v5/pkg/service/health"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"
	"github.com/formancehq/go-libs/v5/pkg/transport/httpserver"

	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledgerresolver"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/formancehq/reconciliation/internal/templates"
)

const (
	// ErrValidation answers a request the service cannot take as sent: a
	// malformed path ID, a body that is missing, not JSON, names an unknown
	// field or is too large, or a value the rule or the action refuses.
	// details names what to fix when one field is at fault (RFC-0016).
	ErrValidation = "VALIDATION"
	// ErrConflict answers a write whose If-Match no longer matches the entity
	// (RFC 0022, optimistic concurrency; RFC-0016 maps conflict to 409).
	ErrConflict = "CONFLICT"
	// ErrInvalidTransition answers an action the entity's state forbids, such
	// as evaluating a rule that is turned off (RFC 0022: 409, never 422).
	ErrInvalidTransition = "INVALID_TRANSITION"
	// ErrUnavailable answers a request that needs the monitored ledgers when
	// they cannot be read, such as the check of a resolution.
	ErrUnavailable = "UNAVAILABLE"
	// ErrInternal is a fault of the service; its cause is in the logs only.
	ErrInternal = "INTERNAL"
	// ErrTransactionRefMismatch answers a resolution whose transaction
	// reference is well formed but does not back it: missing, reverted, on
	// another ledger, or older than the alert.
	ErrTransactionRefMismatch = "TRANSACTION_REF_MISMATCH"
	// ErrIdempotencyKeyReused means the Idempotency-Key was used for
	// another request by the same caller on the same operation.
	ErrIdempotencyKeyReused = "IDEMPOTENCY_KEY_REUSED"
)

func healthCheckModule() fx.Option {
	return fx.Options(
		servicefx.HealthModule(),
		servicefx.ProvideHealthCheck(func() health.NamedCheck {
			return health.NewNamedCheck("default", health.CheckFn(func(ctx context.Context) error {
				return nil
			}))
		}),
	)
}

func HTTPModule(serviceInfo api.ServiceInfo, moduleInfo ModuleInfo, bind string) fx.Option {
	return fx.Options(
		healthCheckModule(),
		fx.Invoke(func(m *chi.Mux, lc fx.Lifecycle) {
			lc.Append(transportfx.FXHook(httpserver.NewHook(m, httpserver.WithAddress(bind))))
		}),
		// The service on the controlstate port and the alert event relay are
		// provided by ledgerClientModule (cmd).
		fx.Supply(serviceInfo),
		// moduleInfo is served at /_info and advertises this module's standalone
		// UI for the console shell to discover and embed (UI federation).
		fx.Supply(moduleInfo),

		// V1 engine + templates wiring. Reconciliation is strictly ledger↔ledger:
		// balances are read from the data ledgers live through the gRPC
		// control-plane client (ADR-003).
		fx.Provide(provideResolvers),
		fx.Provide(provideEngine),
		fx.Provide(templates.DefaultRegistry),

		// The router's backend.Service comes from the storage wiring (cmd): the
		// service on the controlstate port.
		fx.Provide(newRouter),
	)
}

// provideResolvers builds the engine.Resolvers fan-out. The ledger resolver
// reads data ledgers live via the gRPC control-plane client (ADR-003). Kept
// here (not in the engine package) because assembling the concrete transport is
// an api-layer wiring concern.
func provideResolvers(ledgerClient *ledger.Client) engine.Resolvers {
	return engine.Resolvers{
		Ledger: ledgerresolver.New(ledger.NewReader(ledgerClient)),
	}
}

func provideEngine(resolvers engine.Resolvers) (*engine.Engine, error) {
	return engine.New(resolvers, engine.DefaultLimits)
}

// badPathID answers a path parameter that is not a UUID: 400 VALIDATION,
// with the parameter's name as details.
func badPathID(w http.ResponseWriter, param string, err error) {
	api.BadRequestWithDetails(w, ErrValidation, err, param)
}

// badBody answers a request body that is missing, is not valid JSON, names an
// unknown field or is above the size limit: 400 VALIDATION, details "body".
func badBody(w http.ResponseWriter, err error) {
	api.BadRequestWithDetails(w, ErrValidation, err, "body")
}

func handleServiceErrors(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, controlstate.ErrInvalid):
		// A unit of work the control ledger refuses as it stands, past one
		// of its limits: the cause names transactions and keys, so it goes to
		// the logs. The service bounds what people type, so this is a bug.
		v5log.FromContext(r.Context()).Errorf("invalid unit of work: %v", err)
		api.BadRequest(w, ErrValidation, errors.New("the control ledger cannot store this request as it stands; the cause is in the service logs"))
	case errors.Is(err, controlstate.ErrInvalidCursor):
		// The cause is the Ledger's own text: the caller only needs to know
		// which parameter is wrong.
		api.BadRequest(w, ErrValidation, errors.New("invalid cursor: use the 'next' of the previous page, as it was returned"))
	case errors.Is(err, service.ErrValidation):
		api.BadRequest(w, ErrValidation, err)
	case errors.Is(err, store.ErrInvalidQuery):
		api.BadRequest(w, ErrValidation, err)
	case errors.Is(err, store.ErrNotFound):
		api.NotFound(w, err)
	case errors.Is(err, service.ErrConflict):
		// The cause names control-ledger keys, versions and, on a race lost
		// on the Ledger, its refusal: it goes to the logs. The ETag header,
		// where the handler sets one, gives the current version.
		v5log.FromContext(r.Context()).Infof("conflict: %v", err)
		api.WriteErrorResponse(w, http.StatusConflict, ErrConflict, conflictMessage(r, err))
	case errors.Is(err, controlstate.ErrClaimed):
		// The idempotency middleware answers instead, as a replay; this only
		// shows if a request without it hits a held marker.
		api.WriteErrorResponse(w, http.StatusConflict, ErrConflict, errors.New("a request with the same Idempotency-Key ran first"))
	case errors.Is(err, service.ErrTransactionRefMismatch):
		api.WriteErrorResponse(w, http.StatusConflict, ErrTransactionRefMismatch, err)
	case errors.Is(err, service.ErrRuleDisabled), errors.Is(err, service.ErrAlertStillFailing), errors.Is(err, service.ErrInvalidTransition):
		api.WriteErrorResponse(w, http.StatusConflict, ErrInvalidTransition, err)
	case errors.Is(err, service.ErrResolutionNotChecked), errors.Is(err, service.ErrUnavailable),
		errors.Is(err, controlstate.ErrUnavailable): // a read that portErr did not wrap
		// The cause names the Ledger's internals: it goes to the logs, and the
		// caller gets what it can act on.
		v5log.FromContext(r.Context()).Errorf("unavailable: %v", err)
		api.WriteErrorResponse(w, http.StatusServiceUnavailable, ErrUnavailable, unavailableMessage(err))
	// V1 error classes
	case errors.Is(err, templates.ErrInvalidSpec):
		api.BadRequest(w, ErrValidation, err)
	case errors.Is(err, templates.ErrUnknownTemplate):
		api.BadRequest(w, ErrValidation, err)
	default:
		v5log.FromContext(r.Context()).Errorf("internal error: %v", err)
		api.WriteErrorResponse(w, http.StatusInternalServerError, ErrInternal, errors.New("internal error"))
	}
}

// conflictMessage is what a 409 CONFLICT tells the caller: which entity moved,
// named by the path, and what to do.
func conflictMessage(r *http.Request, err error) error {
	if errors.Is(err, service.ErrSuperseded) {
		return errors.New("another evaluation of this rule started before this one was complete, and replaces it: read the rule's last evaluation")
	}
	entity := "entity"
	switch first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); first {
	case "rules":
		entity = "rule"
	case "alerts":
		entity = "alert"
	}
	if r.Header.Get("If-Match") != "" {
		return fmt.Errorf("the %s changed since it was read: read it again, then retry with its current ETag", entity)
	}
	return fmt.Errorf("the %s changed since it was read: read it again, then retry", entity)
}

// unavailableMessage is what a 503 tells the caller: that the request can be
// retried, and whether a write it made is already recorded.
func unavailableMessage(err error) error {
	switch {
	case errors.Is(err, service.ErrRecordedReadFailed):
		return errors.New("the action was recorded, but reading the alert back failed; reload the alert instead of retrying the action")
	case errors.Is(err, service.ErrSweepPending):
		return errors.New("the rule is deleted, but resolving its alerts did not finish; send the DELETE again to finish it")
	case errors.Is(err, service.ErrResolutionNotChecked):
		return errors.New("the resolution could not be checked against the ledgers; retry it")
	}
	return errors.New("the control ledger or a data ledger is unavailable; retry the request")
}
