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
)

type alertResponse struct {
	ID               string             `json:"id"`
	RuleID           string             `json:"ruleID"`
	PeriodID         string             `json:"periodID,omitempty"`
	Fingerprint      string             `json:"fingerprint"`
	Status           string             `json:"status"`
	Severity         string             `json:"severity"`
	FirstSeenAt      time.Time          `json:"firstSeenAt"`
	LastSeenAt       time.Time          `json:"lastSeenAt"`
	OccurrenceCount  int64              `json:"occurrenceCount"`
	LastEvaluationID string             `json:"lastEvaluationID"`
	Evidence         json.RawMessage    `json:"evidence,omitempty"`
	Error            string             `json:"error,omitempty"`
	Ack              *models.Ack        `json:"ack,omitempty"`
	Resolution       *models.Resolution `json:"resolution,omitempty"`
	Snooze           *models.Snooze     `json:"snooze,omitempty"`
	Labels           map[string]string  `json:"labels,omitempty"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
	// Version is the alert's version on the control ledger. Every change takes
	// a new one: a transition, a snooze, and an occurrence, whose evidence or
	// amount differs from the last one. A failure that reports the same gap
	// again keeps it. It is the alert's ETag; send it back quoted in If-Match.
	Version string `json:"version"`
}

// alertVersion is the alert's version on the control ledger (RFC 0022): the V
// balance of its account. Empty when the service read no version.
func alertVersion(a *models.Alert) string {
	if a.StateVersion == 0 {
		return ""
	}
	return strconv.FormatUint(a.StateVersion, 10)
}

func setAlertETag(w http.ResponseWriter, a *models.Alert) {
	if v := alertVersion(a); v != "" {
		w.Header().Set("ETag", `"`+v+`"`)
	}
}

// alertActionError answers a failed alert action. A lost If-Match, which the
// service checks inside the write, answers 409 CONFLICT with the alert's
// current ETag, so the caller can reload and retry.
func alertActionError(w http.ResponseWriter, r *http.Request, svc backend.Service, id uuid.UUID, err error) {
	if errors.Is(err, service.ErrConflict) {
		if current, gerr := svc.GetAlert(r.Context(), id); gerr == nil {
			setAlertETag(w, current)
		}
	}
	handleServiceErrors(w, r, err)
}

func renderAlert(a *models.Alert) *alertResponse {
	response := &alertResponse{
		ID:               a.ID.String(),
		RuleID:           a.RuleID.String(),
		Fingerprint:      a.Fingerprint,
		Status:           string(a.Status),
		Severity:         string(a.Severity),
		FirstSeenAt:      a.FirstSeenAt,
		LastSeenAt:       a.LastSeenAt,
		OccurrenceCount:  a.OccurrenceCount,
		LastEvaluationID: a.LastEvaluationID.String(),
		Evidence:         a.Evidence,
		Error:            a.Error,
		Ack:              a.Ack,
		Resolution:       a.Resolution,
		Snooze:           a.Snooze,
		Labels:           a.Labels,
		CreatedAt:        a.CreatedAt,
		UpdatedAt:        a.UpdatedAt,
		Version:          alertVersion(a),
	}
	response.PeriodID = a.PeriodID
	return response
}

type alertEventResponse struct {
	ID           string          `json:"id"`
	AlertID      string          `json:"alertID"`
	EvaluationID *string         `json:"evaluationID,omitempty"`
	Type         string          `json:"type"`
	PrevStatus   *string         `json:"prevStatus,omitempty"`
	NewStatus    string          `json:"newStatus"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	At           time.Time       `json:"at"`
	IsReopen     bool            `json:"isReopen"`
	Notify       bool            `json:"notify"`
	// TransactionID identifies the control-ledger write behind this event. That
	// write is covered by the signed audit chain; it is the transaction id, not
	// the bucket-wide audit sequence that indexes the Ledger audit API.
	TransactionID *uint64 `json:"transactionID,omitempty"`
}

func renderAlertEvent(e *models.AlertEvent) *alertEventResponse {
	var evalID *string
	if e.EvaluationID != nil {
		s := e.EvaluationID.String()
		evalID = &s
	}
	var prev *string
	if e.PrevStatus != nil {
		s := string(*e.PrevStatus)
		prev = &s
	}
	return &alertEventResponse{
		ID:            e.ID.String(),
		AlertID:       e.AlertID.String(),
		EvaluationID:  evalID,
		Type:          string(e.Type),
		PrevStatus:    prev,
		NewStatus:     string(e.NewStatus),
		Payload:       e.Payload,
		At:            e.At,
		IsReopen:      e.IsReopen(),
		Notify:        e.Notify,
		TransactionID: e.TransactionID,
	}
}

func getAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		alert, err := svc.GetAlert(r.Context(), id)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}

func listAlertsHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateQueryParams(r.URL.RawQuery, QueryKeyCursor, QueryKeyPageSize, QueryKeyQuery); err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}

		q, err := readPage(r, "alerts", readExpression, nil)
		if err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}
		cursor, err := svc.ListAlerts(r.Context(), q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.RenderCursor(w, *bunpaginate.MapCursor(cursor, func(alert models.Alert) *alertResponse {
			return renderAlert(&alert)
		}))
	}
}

// listAlertEventsHandler returns the append-only timeline for a single alert,
// cursor-paginated (most-recent-first). Pagination is required: a long-lived
// alert (rule with periodType continuous, evaluation.failed meta-alert) accumulates
// one occurrence per failing evaluation indefinitely, so an unbounded response
// could be enormous.
func listAlertEventsHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateQueryParams(r.URL.RawQuery, QueryKeyCursor, QueryKeyPageSize, QueryKeyView); err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}

		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		q, err := readPage(r, "events:"+id.String(), alertEventsFilters, nil)
		if err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}
		cursor, err := svc.ListAlertEvents(r.Context(), id, q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.RenderCursor(w, *bunpaginate.MapCursor(cursor, func(e models.AlertEvent) *alertEventResponse {
			return renderAlertEvent(&e)
		}))
	}
}

func ackAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		var req service.AckAlertRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := svc.AckAlert(r.Context(), id, &req)
		if err != nil {
			alertActionError(w, r, svc, id, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}

func resolveAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		var req service.ResolveAlertRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := svc.ResolveAlert(r.Context(), id, &req)
		if err != nil {
			alertActionError(w, r, svc, id, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}

func acceptAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		var req service.AcceptAlertRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := svc.AcceptAlert(r.Context(), id, &req)
		if err != nil {
			alertActionError(w, r, svc, id, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}

func snoozeAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		var req service.SnoozeAlertRequest
		if err := decodeStrict(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := svc.SnoozeAlert(r.Context(), id, &req)
		if err != nil {
			alertActionError(w, r, svc, id, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}

func unsnoozeAlertHandler(svc backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "alertID"))
		if err != nil {
			badPathID(w, "alertID", err)
			return
		}
		var req service.UnsnoozeAlertRequest
		if err := decodeOptionalBody(r, &req); err != nil {
			badBody(w, err)
			return
		}
		alert, err := svc.UnsnoozeAlert(r.Context(), id, &req)
		if err != nil {
			alertActionError(w, r, svc, id, err)
			return
		}
		setAlertETag(w, alert)
		api.Ok(w, renderAlert(alert))
	}
}
