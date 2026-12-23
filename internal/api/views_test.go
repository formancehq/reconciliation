package api

import (
	"encoding/json"
	"time"

	"github.com/formancehq/reconciliation/internal/models"
)

// The answers as a client decodes them: IDs and versions are strings.

type ruleResponse struct {
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	TemplateKind      string              `json:"templateKind"`
	TemplateSpec      json.RawMessage     `json:"templateSpec"`
	Enabled           bool                `json:"enabled"`
	Severity          string              `json:"severity"`
	PeriodType        string              `json:"periodType"`
	Schedule          *models.Schedule    `json:"schedule,omitempty"`
	Labels            map[string]string   `json:"labels,omitempty"`
	CreatedAt         time.Time           `json:"createdAt"`
	UpdatedAt         time.Time           `json:"updatedAt"`
	Revision          string              `json:"revision,omitempty"`
	Version           string              `json:"version,omitempty"`
	LastEvaluatedAt   *time.Time          `json:"lastEvaluatedAt,omitempty"`
	LastVerdict       string              `json:"lastVerdict,omitempty"`
	LastEvaluationID  string              `json:"lastEvaluationID,omitempty"`
	RunningEvaluation *runningEvaluation  `json:"runningEvaluation,omitempty"`
	Alerts            *models.AlertCounts `json:"alerts,omitempty"`
}

type runningEvaluation struct {
	EvaluationID string    `json:"evaluationID"`
	Since        time.Time `json:"since"`
	AlertCount   int       `json:"alertCount"`
	Interrupted  bool      `json:"interrupted"`
}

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
	Version          string             `json:"version"`
}

type alertEventResponse struct {
	ID            string          `json:"id"`
	AlertID       string          `json:"alertID"`
	EvaluationID  *string         `json:"evaluationID,omitempty"`
	Type          string          `json:"type"`
	PrevStatus    *string         `json:"prevStatus,omitempty"`
	NewStatus     string          `json:"newStatus"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	At            time.Time       `json:"at"`
	IsReopen      bool            `json:"isReopen"`
	Notify        bool            `json:"notify"`
	TransactionID *uint64         `json:"transactionID,omitempty"`
}

type captureResponse struct {
	TransactionID        uint64          `json:"transactionID"`
	RuleID               string          `json:"ruleID"`
	PeriodID             string          `json:"periodID"`
	EvaluationID         string          `json:"evaluationID"`
	TemplateKind         string          `json:"templateKind"`
	Verdict              string          `json:"verdict"`
	Trigger              string          `json:"trigger"`
	CapturedAt           time.Time       `json:"capturedAt"`
	Evidence             json.RawMessage `json:"evidence,omitempty"`
	RuleRevision         string          `json:"ruleRevision,omitempty"`
	PIT                  *time.Time      `json:"pit,omitempty"`
	StartedAt            *time.Time      `json:"startedAt,omitempty"`
	TransitionCount      int             `json:"transitionCount"`
	Notable              bool            `json:"notable"`
	Actor                *models.Actor   `json:"actor,omitempty"`
	OccurrencesUnchanged int             `json:"occurrencesUnchanged,omitempty"`
	Error                string          `json:"error,omitempty"`
	FailedStage          string          `json:"failedStage,omitempty"`
}

type rulePreviewResponse struct {
	Result    string          `json:"result"`
	Evidence  json.RawMessage `json:"evidence,omitempty"`
	Error     string          `json:"error,omitempty"`
	PIT       time.Time       `json:"pit"`
	StartedAt time.Time       `json:"startedAt"`
	EndedAt   time.Time       `json:"endedAt"`
}
