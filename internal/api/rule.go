package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

type ruleResponse struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	TemplateKind string            `json:"templateKind"`
	TemplateSpec json.RawMessage   `json:"templateSpec"`
	Enabled      bool              `json:"enabled"`
	Severity     string            `json:"severity"`
	PeriodType   string            `json:"periodType"`
	Schedule     *models.Schedule  `json:"schedule,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
	Revision     string            `json:"revision,omitempty"`
	// Version is the rule's version on the control ledger, its ETag; send it
	// back quoted in If-Match.
	Version string `json:"version,omitempty"`
	// Read-only liveness fields, stamped by each evaluation. Both absent means
	// the rule has never run — which a caller must read as "unknown", not "green".
	LastEvaluatedAt *time.Time `json:"lastEvaluatedAt,omitempty"`
	LastVerdict     string     `json:"lastVerdict,omitempty"`
	// LastEvaluationID names the last evaluation: its capture, and the alerts
	// it opened, reopened or recorded an occurrence on, carry the same ID.
	LastEvaluationID string `json:"lastEvaluationID,omitempty"`
	// RunningEvaluation is set while an evaluation writes more alerts than one
	// batch holds, and after one that was cut short.
	RunningEvaluation *runningEvaluation `json:"runningEvaluation,omitempty"`
	// Alerts is the rule's live tally, served on the list endpoint. Absent on the
	// single-rule reads, where it would cost a second round trip for a number the
	// caller can get from /alerts; absent is "not asked for", never "zero".
	Alerts *models.AlertCounts `json:"alerts,omitempty"`
}

type runningEvaluation struct {
	EvaluationID string    `json:"evaluationID"`
	Since        time.Time `json:"since"`
	AlertCount   int       `json:"alertCount"`
	// Interrupted is true past models.RunningTimeout: nothing writes any more.
	Interrupted bool `json:"interrupted"`
}

func renderRule(r *models.Rule) *ruleResponse {
	response := &ruleResponse{
		ID:              r.ID.String(),
		Name:            r.Name,
		TemplateKind:    string(r.TemplateKind),
		TemplateSpec:    r.TemplateSpec,
		Enabled:         r.Enabled,
		Severity:        string(r.Severity),
		PeriodType:      string(r.PeriodType),
		Schedule:        r.Schedule,
		Labels:          r.Labels,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
		LastEvaluatedAt: r.LastEvaluatedAt,
		LastVerdict:     string(r.LastVerdict),
	}
	if r.LastEvaluationID != uuid.Nil {
		response.LastEvaluationID = r.LastEvaluationID.String()
	}
	if e := r.Running; e != nil {
		response.RunningEvaluation = &runningEvaluation{
			EvaluationID: e.EvaluationID.String(), Since: e.Since, AlertCount: e.AlertCount,
			Interrupted: time.Since(e.Since) > models.RunningTimeout,
		}
	}
	response.Revision = r.Revision
	if r.StateVersion > 0 {
		response.Version = strconv.FormatUint(r.StateVersion, 10)
	}
	return response
}

func createRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req service.CreateRuleRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		rule, err := svc.CreateRule(r.Context(), &req)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		setRuleETag(w, rule)
		api.Created(w, renderRule(rule))
	}
}

// ruleETag is the rule's entity tag: its version on the control ledger (RFC
// 0022). Empty when the service read no version.
func ruleETag(rule *models.Rule) string {
	if rule.StateVersion == 0 {
		return ""
	}
	return `"` + strconv.FormatUint(rule.StateVersion, 10) + `"`
}

// ruleWriteError answers a failed rule write; a lost If-Match answers 409
// CONFLICT with the rule's current ETag.
func ruleWriteError(w http.ResponseWriter, r *http.Request, svc backend.Service, id uuid.UUID, err error) {
	if errors.Is(err, service.ErrConflict) {
		if current, gerr := svc.GetRule(r.Context(), id); gerr == nil {
			setRuleETag(w, current)
		}
	}
	handleServiceErrors(w, r, err)
}

func setRuleETag(w http.ResponseWriter, rule *models.Rule) {
	if tag := ruleETag(rule); tag != "" {
		w.Header().Set("ETag", tag)
	}
}

func getRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}
		rule, err := svc.GetRule(r.Context(), id)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		setRuleETag(w, rule)
		api.Ok(w, renderRule(rule))
	}
}

func deleteRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}
		if err := svc.DeleteRule(r.Context(), id); err != nil {
			ruleWriteError(w, r, svc, id, err)
			return
		}
		api.NoContent(w)
	}
}

// patchRuleRequest mirrors store.RulePatch but uses JSON-friendly types so
// the on-wire shape matches the rest of the API. Missing fields are left
// unchanged; an explicit `null` is treated as "unset" only for pointers.
type patchRuleRequest struct {
	Name         *string              `json:"name,omitempty"`
	TemplateKind *models.TemplateKind `json:"templateKind,omitempty"`
	TemplateSpec json.RawMessage      `json:"templateSpec,omitempty"`
	Enabled      *bool                `json:"enabled,omitempty"`
	Severity     *models.Severity     `json:"severity,omitempty"`
	Schedule     *models.Schedule     `json:"schedule,omitempty"`
	Labels       *map[string]string   `json:"labels,omitempty"`
}

func patchRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}
		var req patchRuleRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		patch := store.RulePatch{
			Name:         req.Name,
			TemplateKind: req.TemplateKind,
			TemplateSpec: req.TemplateSpec,
			Enabled:      req.Enabled,
			Severity:     req.Severity,
			Schedule:     req.Schedule,
			Labels:       req.Labels,
		}
		// If-Match is checked by the service inside the write (reference
		// v{n+1}); a lost race answers 409 with the rule's current ETag.
		// The service returns the rule as written, at its new version: no read
		// after the write.
		rule, err := svc.PatchRule(r.Context(), id, patch)
		if err != nil {
			ruleWriteError(w, r, svc, id, err)
			return
		}
		setRuleETag(w, rule)
		api.Ok(w, renderRule(rule))
	}
}

func listRulesHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateQueryParams(r.URL.RawQuery, QueryKeyCursor, QueryKeyPageSize, QueryKeyQuery); err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}

		q, err := readPage(r, "rules", readExpression, nil)
		if err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}
		cursor, err := svc.ListRules(r.Context(), q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		// One aggregate for the whole page, not one query per rule. A failure here
		// fails the list: the tally is read from the same control ledger as the
		// rules, so a count that cannot be read means the page cannot be trusted
		// either — quietly dropping it would hide that.
		ids := make([]uuid.UUID, 0, len(cursor.Data))
		for i := range cursor.Data {
			ids = append(ids, cursor.Data[i].ID)
		}
		counts, err := svc.AlertCountsByRule(r.Context(), ids)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.RenderCursor(w, *bunpaginate.MapCursor(cursor, func(rule models.Rule) *ruleResponse {
			rendered := renderRule(&rule)
			if tally, ok := counts[rule.ID]; ok {
				rendered.Alerts = &tally
			}
			return rendered
		}))
	}
}

// evaluateRuleRequest is the body of POST /rules/{id}/evaluate: it has no
// field. An evaluation reads its sources live and belongs to the period of its
// own run time (RFC 0022: "No `at` parameter"), so a body naming a field, such
// as the former `at`, is refused.
type evaluateRuleRequest struct{}

func evaluateRuleHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}
		var req evaluateRuleRequest
		if err := decodeOptionalBody(r, &req); err != nil {
			badBody(w, err)
			return
		}
		ev, err := svc.EvaluateRule(r.Context(), id, service.EvaluateRuleRequest{})
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.Ok(w, renderCapture(ev))
	}
}
