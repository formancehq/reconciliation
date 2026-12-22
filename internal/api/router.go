package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/go-chi/chi/v5"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	"github.com/formancehq/go-libs/v5/pkg/audit/httpaudit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/go-libs/v5/pkg/service/health"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"
	"github.com/formancehq/go-libs/v5/pkg/transport/httpserver"

	"github.com/formancehq/reconciliation/internal/api/backend"
	reconservice "github.com/formancehq/reconciliation/internal/api/service"
)

// mountRuleAndAlertRoutes mounts the rule and alert surface. Every POST and
// PATCH that writes takes an Idempotency-Key (RFC 0022); preview writes
// nothing and DELETE is idempotent by itself.
func mountRuleAndAlertRoutes(r chi.Router, svc backend.Service) {
	r.Post("/rules", idempotent(svc, "POST /rules", replayCreatedRule, createRuleHandler(svc)))
	r.Post("/rules/preview", previewRuleHandler(svc))
	r.Get("/rules", listRulesHandler(svc))
	r.Get("/rules/{ruleID}", getRuleHandler(svc))
	r.Patch("/rules/{ruleID}", idempotent(svc, "PATCH /rules/{ruleID}", replayRule, patchRuleHandler(svc)))
	r.Delete("/rules/{ruleID}", deleteRuleHandler(svc))
	r.Post("/rules/{ruleID}/evaluate", idempotent(svc, "POST /rules/{ruleID}/evaluate", replayEvaluation, evaluateRuleHandler(svc)))
	r.Get("/rules/{ruleID}/captures", listRuleCapturesHandler(svc))
	r.Get("/rules/{ruleID}/timeline", listRuleActivitiesHandler(svc))

	r.Get("/alerts", listAlertsHandler(svc))
	r.Get("/alerts/{alertID}", getAlertHandler(svc))
	// The alert event log is the alert's activity records on the control ledger
	// (PortService.ListAlertEvents); each event carries its transaction ID, so it
	// cross-references to the signed audit chain.
	r.Get("/alerts/{alertID}/events", listAlertEventsHandler(svc))
	r.Post("/alerts/{alertID}/ack", idempotent(svc, "POST /alerts/{alertID}/ack", replayAlert, ackAlertHandler(svc)))
	r.Post("/alerts/{alertID}/resolve", idempotent(svc, "POST /alerts/{alertID}/resolve", replayAlert, resolveAlertHandler(svc)))
	r.Post("/alerts/{alertID}/accept", idempotent(svc, "POST /alerts/{alertID}/accept", replayAlert, acceptAlertHandler(svc)))
	r.Post("/alerts/{alertID}/snooze", idempotent(svc, "POST /alerts/{alertID}/snooze", replayAlert, snoozeAlertHandler(svc)))
	r.Post("/alerts/{alertID}/unsnooze", idempotent(svc, "POST /alerts/{alertID}/unsnooze", replayAlert, unsnoozeAlertHandler(svc)))
}

func newRouter(
	svc backend.Service,
	serviceInfo api.ServiceInfo,
	moduleInfo ModuleInfo,
	authenticator auth.Authenticator,
	authConfig AuthConfig,
	healthController *health.HealthController,
	publisher message.Publisher,
	auditConfig audit.Config,
	logger v5log.Logger,
) *chi.Mux {
	r := chi.NewRouter()
	r.Use(httpaudit.Middleware(publisher, "audit-events", "reconciliation", nil, httpaudit.WithConfig(auditConfig)))
	r.Use(func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			handler.ServeHTTP(w, r)
		})
	})
	// The go-libs HTTP server sets no logger on the request context, so the
	// router puts the application logger there: the one service.New builds from
	// --debug, --json-formatting-logger and the traces exporter, as for the
	// rest of the process.
	r.Use(withLogger(logger))
	// If-Match reaches the service, which checks it inside the write on the
	// controlstate port (RFC 0022). The handlers do not check it first.
	r.Use(func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tag := r.Header.Get("If-Match"); tag != "" {
				r = r.WithContext(reconservice.WithIfMatch(r.Context(), tag))
			}
			handler.ServeHTTP(w, r)
		})
	})
	r.Get("/_healthcheck", healthController.Check)
	// Custom /_info: extends the standard go-libs ServiceInfo with the
	// UI-federation fields ({name,label,icon,uiUrl}) the console shell reads to
	// discover and embed this module's standalone business UI.
	r.Get("/_info", infoHandler(moduleInfo))

	r.Group(func(r chi.Router) {
		r.Use(auth.Middleware(authenticator))
		// After auth has verified the token, bind its subject onto the context so
		// lifecycle writes can attribute the action to the authenticated human
		// (EN-1930, P1.2). Must follow auth.Middleware, and binds only when auth
		// is actually enforced — see subjectMiddleware.
		r.Use(subjectMiddleware(authConfig.Enabled))
		r.Use(httpserver.OTLPMiddleware("reconciliation", serviceInfo.Debug))
		// Bound again under the request's span, so what the handlers log carries
		// its trace_id and span_id when traces are on.
		r.Use(withLogger(logger))

		// The rule/alert surface, unversioned: one contract, no prefix (RFC 0022
		// M2, decided 2026-12-03).
		mountRuleAndAlertRoutes(r, svc)
	})

	// chi answers these two in plain text and with an empty body; every
	// answer of the API is an ErrorResponse with a code of the contract
	// (api.md, "Error responses"). Neither goes through auth, as before.
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		api.WriteErrorResponse(w, http.StatusNotFound, api.ErrorCodeNotFound,
			fmt.Errorf("no route %s %s", req.Method, req.URL.Path))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		if allow := allowedMethods(r, req.URL.Path); allow != "" {
			w.Header().Set("Allow", allow)
		}
		api.WriteErrorResponse(w, http.StatusMethodNotAllowed, api.ErrorCodeValidation,
			fmt.Errorf("method %s is not allowed on %s", req.Method, req.URL.Path))
	})

	return r
}

// allowedMethods lists the methods a route of r takes on path, for the Allow
// header of a 405. chi v5.3.0 builds its own from the first route it walks,
// so it named POST alone on /rules, which also takes GET.
func allowedMethods(r chi.Routes, path string) string {
	var allow []string
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if r.Match(chi.NewRouteContext(), m, path) {
			allow = append(allow, m)
		}
	}
	return strings.Join(allow, ", ")
}

// withLogger binds logger to the request context, with that context, so the
// trace hook of the logger reads the span the context holds at this point.
func withLogger(logger v5log.Logger) func(http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(v5log.ContextWithLogger(r.Context(), logger)))
		})
	}
}
