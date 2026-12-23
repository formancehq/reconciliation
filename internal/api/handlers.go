package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

// The handlers of the rule and alert surface. Each one parses the request,
// calls the service, and answers what it returned: the models carry the
// contract's JSON. A write answers the entity as written, never read again.

// withID parses the path's ID before h runs, and answers 400 when it is none.
func withID(param string, h func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, param))
		if err != nil {
			badPathID(w, param, err)
			return
		}
		h(w, r, id)
	}
}

// setETag gives the version of the rule or alert answered: send it back in
// If-Match to write only on what was read.
func setETag(w http.ResponseWriter, version uint64) {
	if version > 0 {
		w.Header().Set("ETag", `"`+strconv.FormatUint(version, 10)+`"`)
	}
}

// respond answers with the operation's success status (api.Ok or api.Created).
type respond func(http.ResponseWriter, any)

func answerRule(w http.ResponseWriter, r *http.Request, ok respond, rule *models.Rule, err error) {
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	setETag(w, rule.StateVersion)
	ok(w, rule)
}

func answerAlert(w http.ResponseWriter, r *http.Request, alert *models.Alert, err error) {
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	setETag(w, alert.StateVersion)
	api.Ok(w, alert)
}

// currentRuleETag and currentAlertETag set, on a lost If-Match, the ETag of
// the entity as it stands, so the caller can read it again and retry.
func currentRuleETag(w http.ResponseWriter, r *http.Request, svc backend.Service, id uuid.UUID, err error) {
	if errors.Is(err, service.ErrConflict) {
		if current, gerr := svc.GetRule(r.Context(), id); gerr == nil {
			setETag(w, current.StateVersion)
		}
	}
}

func currentAlertETag(w http.ResponseWriter, r *http.Request, svc backend.Service, id uuid.UUID, err error) {
	if errors.Is(err, service.ErrConflict) {
		if current, gerr := svc.GetAlert(r.Context(), id); gerr == nil {
			setETag(w, current.StateVersion)
		}
	}
}

func createRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req service.CreateRuleRequest
		if err := decodeBody(r, &req); err != nil {
			badBody(w, err)
			return
		}
		rule, err := svc.CreateRule(r.Context(), &req)
		answerRule(w, r, api.Created, rule, err)
	}
}

func getRuleHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		rule, err := svc.GetRule(r.Context(), id)
		answerRule(w, r, api.Ok, rule, err)
	})
}

func patchRuleHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		var patch store.RulePatch
		if err := decodeBody(r, &patch); err != nil {
			badBody(w, err)
			return
		}
		rule, err := svc.PatchRule(r.Context(), id, patch)
		currentRuleETag(w, r, svc, id, err)
		answerRule(w, r, api.Ok, rule, err)
	})
}

func deleteRuleHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		if err := svc.DeleteRule(r.Context(), id); err != nil {
			currentRuleETag(w, r, svc, id, err)
			handleServiceErrors(w, r, err)
			return
		}
		api.NoContent(w)
	})
}

// evaluateRuleHandler serves POST /rules/{ruleID}/evaluate. Its body has no
// field: an evaluation reads its sources live and belongs to the period of its
// own run time (RFC 0022: "No `at` parameter").
func evaluateRuleHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		if err := decodeBody(r, &struct{}{}); err != nil {
			badBody(w, err)
			return
		}
		answer(w, r, func() (*models.Capture, error) { return svc.EvaluateRule(r.Context(), id) })
	})
}

// previewRuleHandler serves POST /rules/preview: a dry run of a rule
// configuration on the current balances, before it is saved. It writes
// nothing, so it answers 200, not 201.
func previewRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req service.PreviewRuleRequest
		if err := decodeBody(r, &req); err != nil {
			badBody(w, err)
			return
		}
		answer(w, r, func() (*service.RulePreview, error) { return svc.PreviewRule(r.Context(), &req) })
	}
}

func getAlertHandler(svc backend.Service) http.HandlerFunc {
	return withID("alertID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		alert, err := svc.GetAlert(r.Context(), id)
		answerAlert(w, r, alert, err)
	})
}

// alertAction serves a person's action on one alert.
func alertAction[Req any](svc backend.Service, act func(context.Context, uuid.UUID, *Req) (*models.Alert, error)) http.HandlerFunc {
	return withID("alertID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		var req Req
		if err := decodeBody(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := act(r.Context(), id, &req)
		currentAlertETag(w, r, svc, id, err)
		answerAlert(w, r, alert, err)
	})
}

// answer answers what read returns, with 200.
func answer[T any](w http.ResponseWriter, r *http.Request, read func() (*T, error)) {
	v, err := read()
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	api.Ok(w, v)
}

func listRulesHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveList(w, r, []string{QueryKeyEnabled, QueryKeyTemplateKind}, rulesFilters, nil,
			func(q store.Page[store.RulesFilters]) (*bunpaginate.Cursor[models.Rule], error) {
				return svc.ListRules(r.Context(), q)
			})
	}
}

func listAlertsHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveList(w, r, []string{QueryKeyStatus, QueryKeyAccepted, QueryKeyRule, QueryKeyPeriod, QueryKeyFingerprint, QueryKeySeverity}, alertsFilters, nil,
			func(q store.Page[store.AlertsFilters]) (*bunpaginate.Cursor[models.Alert], error) {
				return svc.ListAlerts(r.Context(), q)
			})
	}
}

// listRuleCapturesHandler returns a rule's evaluation history, newest first,
// or oldest first with `order=asc`.
func listRuleCapturesHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		serveList(w, r, []string{QueryKeyPeriod, QueryKeyVerdict, QueryKeyAfterTx, QueryKeyBeforeTx, QueryKeyOrder}, capturesFilters, validateCapturesFilters,
			func(q store.Page[store.CapturesFilters]) (*bunpaginate.Cursor[models.Capture], error) {
				return svc.ListCaptures(r.Context(), id, q)
			})
	})
}

func listRuleActivitiesHandler(svc backend.Service) http.HandlerFunc {
	return withID("ruleID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		serveList(w, r, []string{QueryKeyView, QueryKeyCategory, QueryKeyPeriod, QueryKeyVerdict, QueryKeyStartTime, QueryKeyEndTime}, ruleActivitiesFilters, validateRuleActivitiesFilters,
			func(q store.Page[store.RuleActivitiesFilters]) (*bunpaginate.Cursor[models.RuleActivity], error) {
				return svc.ListRuleActivities(r.Context(), id, q)
			})
	})
}

func listAlertEventsHandler(svc backend.Service) http.HandlerFunc {
	return withID("alertID", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		serveList(w, r, []string{QueryKeyView}, alertEventsFilters, nil,
			func(q store.Page[store.AlertEventsFilters]) (*bunpaginate.Cursor[models.AlertEvent], error) {
				return svc.ListAlertEvents(r.Context(), id, q)
			})
	})
}

// serveList serves one page of a list: filters reads its parameters, named by
// params, check validates them, and read asks the service, which checks the
// filters it takes when check is nil.
func serveList[F, T any](w http.ResponseWriter, r *http.Request, params []string,
	filters func(*http.Request) (F, error), check func(F) error,
	read func(store.Page[F]) (*bunpaginate.Cursor[T], error),
) {
	if err := validateQueryParams(r.URL.RawQuery, append(params, QueryKeyCursor, QueryKeyPageSize)...); err != nil {
		api.BadRequest(w, ErrValidation, err)
		return
	}
	q, err := readPage(r, filters, check)
	if err != nil {
		api.BadRequest(w, ErrValidation, err)
		return
	}
	cursor, err := read(q)
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	api.RenderCursor(w, *cursor)
}
