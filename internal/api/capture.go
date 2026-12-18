package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/store"
)

type captureResponse struct {
	TransactionID   uint64          `json:"transactionID"`
	RuleID          string          `json:"ruleID"`
	PeriodID        string          `json:"periodID"`
	EvaluationID    string          `json:"evaluationID"`
	TemplateKind    string          `json:"templateKind"`
	Verdict         string          `json:"verdict"`
	Trigger         string          `json:"trigger"`
	CapturedAt      time.Time       `json:"capturedAt"`
	Evidence        json.RawMessage `json:"evidence,omitempty"`
	RuleRevision    string          `json:"ruleRevision,omitempty"`
	PIT             *time.Time      `json:"pit,omitempty"`
	StartedAt       *time.Time      `json:"startedAt,omitempty"`
	TransitionCount int             `json:"transitionCount"`
	Notable         bool            `json:"notable"`
	// OccurrencesUnchanged and ResolutionsDeferred are absent when zero.
	OccurrencesUnchanged int    `json:"occurrencesUnchanged,omitempty"`
	ResolutionsDeferred  int    `json:"resolutionsDeferred,omitempty"`
	Error                string `json:"error,omitempty"`
	FailedStage          string `json:"failedStage,omitempty"`
}

func renderCapture(c *models.Capture) *captureResponse {
	response := &captureResponse{
		TransactionID: c.TransactionID,
		RuleID:        c.RuleID.String(),
		PeriodID:      c.PeriodID,
		EvaluationID:  c.EvaluationID.String(),
		TemplateKind:  c.TemplateKind,
		Verdict:       string(c.Verdict),
		Trigger:       c.Trigger,
		CapturedAt:    c.CapturedAt,
		Evidence:      c.Evidence,
	}
	response.RuleRevision = c.RuleRevision
	response.PIT = &c.PIT
	response.StartedAt = &c.StartedAt
	response.TransitionCount = c.TransitionCount
	response.Notable = c.Notable
	response.OccurrencesUnchanged = c.OccurrencesUnchanged
	response.ResolutionsDeferred = c.ResolutionsDeferred
	response.Error = c.Error
	response.FailedStage = c.FailedStage
	return response
}

// listRuleCapturesHandler returns a rule's evaluation history, the captures
// recorded per evaluation, newest first (or oldest first with `order=asc`)
// and cursor-paginated. `periodID` and `verdict` filter them, and
// `afterTransactionID` / `beforeTransactionID` bound them by control-ledger
// transaction, both exclusive.
func listRuleCapturesHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateQueryParams(r.URL.RawQuery, QueryKeyCursor, QueryKeyPageSize, QueryKeyPeriod, QueryKeyVerdict,
			QueryKeyAfterTx, QueryKeyBeforeTx, QueryKeyOrder); err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}

		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}

		q := store.GetCapturesQuery{}
		if r.URL.Query().Get(QueryKeyCursor) != "" {
			if err := bunpaginate.UnmarshalCursor(r.URL.Query().Get(QueryKeyCursor), &q); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param", QueryKeyCursor))
				return
			}
			if err := validateCursorPageSize(q.PageSize); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param: %w", QueryKeyCursor, err))
				return
			}
			if err := validateCapturesFilters(q.Options.Options); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param: %w", QueryKeyCursor, err))
				return
			}
		} else {
			options, err := getPaginatedQueryOptionsCaptures(r)
			if err != nil {
				api.BadRequest(w, ErrValidation, err)
				return
			}

			q = store.NewGetCapturesQuery(*options)
		}

		cursor, err := b.GetService().ListCaptures(r.Context(), id, q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}

		api.RenderCursor(w, *bunpaginate.MapCursor(cursor, func(c models.Capture) *captureResponse {
			return renderCapture(&c)
		}))
	}
}
