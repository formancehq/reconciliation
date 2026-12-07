package api

import (
	reconservice "github.com/formancehq/reconciliation/internal/api/service"
	"net/http"
	"os"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/go-chi/chi/v5"

	"github.com/formancehq/go-libs/service"
	"github.com/formancehq/go-libs/v5/pkg/audit"
	"github.com/formancehq/go-libs/v5/pkg/audit/httpaudit"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/go-libs/api"
	"github.com/formancehq/go-libs/auth"
	"github.com/formancehq/go-libs/health"
	"github.com/formancehq/reconciliation/internal/api/backend"
)

// mountRuleAndAlertRoutes mounts the rule and alert surface. Every POST and
// PATCH that writes takes an Idempotency-Key (RFC 0022); preview writes
// nothing and DELETE is idempotent by itself.
func mountRuleAndAlertRoutes(r chi.Router, b backend.Backend) {
	r.Post("/rules", idempotent(b, "POST /rules", replayCreatedRule, createRuleHandler(b)))
	r.Post("/rules/preview", previewRuleHandler(b))
	r.Get("/rules", listRulesHandler(b))
	r.Get("/rules/{ruleID}", getRuleHandler(b))
	r.Patch("/rules/{ruleID}", idempotent(b, "PATCH /rules/{ruleID}", replayRule, patchRuleHandler(b)))
	r.Delete("/rules/{ruleID}", deleteRuleHandler(b))
	r.Post("/rules/{ruleID}/evaluate", idempotent(b, "POST /rules/{ruleID}/evaluate", replayEvaluation, evaluateRuleHandler(b)))
	r.Get("/rules/{ruleID}/captures", listRuleCapturesHandler(b))
	r.Get("/rules/{ruleID}/timeline", listRuleActivitiesHandler(b))

	r.Get("/alerts", listAlertsHandler(b))
	r.Get("/alerts/{alertID}", getAlertHandler(b))
	// The alert event log is the alert's activity records on the control ledger
	// (PortService.ListAlertEvents); each event carries its transaction ID, so it
	// cross-references to the signed audit chain.
	r.Get("/alerts/{alertID}/events", listAlertEventsHandler(b))
	r.Post("/alerts/{alertID}/ack", idempotent(b, "POST /alerts/{alertID}/ack", replayAlert, ackAlertHandler(b)))
	r.Post("/alerts/{alertID}/resolve", idempotent(b, "POST /alerts/{alertID}/resolve", replayAlert, resolveAlertHandler(b)))
	r.Post("/alerts/{alertID}/accept", idempotent(b, "POST /alerts/{alertID}/accept", replayAlert, acceptAlertHandler(b)))
	r.Post("/alerts/{alertID}/snooze", idempotent(b, "POST /alerts/{alertID}/snooze", replayAlert, snoozeAlertHandler(b)))
	r.Post("/alerts/{alertID}/unsnooze", idempotent(b, "POST /alerts/{alertID}/unsnooze", replayAlert, unsnoozeAlertHandler(b)))
}

func newRouter(
	b backend.Backend,
	serviceInfo api.ServiceInfo,
	moduleInfo ModuleInfo,
	authenticator auth.Authenticator,
	authConfig AuthConfig,
	healthController *health.HealthController,
	publisher message.Publisher,
	auditConfig audit.Config,
) *chi.Mux {
	r := chi.NewRouter()
	r.Use(httpaudit.Middleware(publisher, "audit-events", "reconciliation", nil, httpaudit.WithConfig(auditConfig)))
	r.Use(func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			handler.ServeHTTP(w, r)
		})
	})
	// Propagate a request-scoped logger so handlers can log via
	// log.FromContext — service.OTLPMiddleware only adds tracing, not a context
	// logger. Honors --debug (the introspection handlers debug-log the ledger
	// read errors they otherwise swallow into a best-effort empty response).
	reqLogger := v5log.NewDefaultLogger(os.Stdout, serviceInfo.Debug, false, false)
	r.Use(func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(v5log.ContextWithLogger(r.Context(), reqLogger)))
		})
	})
	// If-Match reaches the service, which checks it inside the write on the
	// controlstate port (RFC 0022). The handlers also check it first, against
	// the version they read.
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
		r.Use(service.OTLPMiddleware("reconciliation", serviceInfo.Debug))

		// The rule/alert surface, unversioned: one contract, no prefix (RFC 0022
		// M2, decided 2026-12-03).
		mountRuleAndAlertRoutes(r, b)
	})

	return r
}
