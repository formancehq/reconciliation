package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/models"
)

// decoder reads an entity's or a record's stored fields. A field that is
// absent reads as its zero; one that is present but does not read back is an
// error, never a zero or a dropped value (AGENTS.md, invariant 2): a date read
// as year 1 skips a check or a sweep without a word. The first error is kept.
type decoder struct {
	f   map[string]string
	err error
}

func (d *decoder) fail(key string, err error) {
	if d.err == nil {
		d.err = fmt.Errorf("field %s: %w", key, err)
	}
}

func (d *decoder) json(key, raw string, dst any) {
	if raw == "" {
		return
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		d.fail(key, err)
	}
}

func (d *decoder) raw(key, raw string) json.RawMessage {
	if raw == "" {
		return nil
	}
	if !json.Valid([]byte(raw)) {
		d.fail(key, errors.New("not JSON"))
		return nil
	}
	return json.RawMessage(raw)
}

func (d *decoder) actor(key string) *models.Actor {
	a, err := actorOf(d.f[key])
	if err != nil {
		d.fail(key, err)
	}
	return a
}

// apiStatuses gives each stored status of an alert in the API's words.
var apiStatuses = map[string]models.AlertStatus{
	alertlife.StatusOpen:     models.AlertOpen,
	alertlife.StatusAck:      models.AlertAcknowledged,
	alertlife.StatusAccepted: models.AlertAccepted,
	alertlife.StatusResolved: models.AlertResolved,
}

func (d *decoder) status(key string) models.AlertStatus {
	status, known := apiStatuses[d.f[key]]
	if !known && d.f[key] != "" {
		d.fail(key, errors.New("not the status of an alert"))
	}
	return status
}

func (d *decoder) int(key string) int64 { return d.number(key, d.f[key]) }

func (d *decoder) number(key, raw string) int64 {
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		d.fail(key, err)
	}
	return n
}

// stamp reads a time written by stamp, or by tick in RFC 3339.
func (d *decoder) stamp(key, raw string) time.Time {
	t, err := readStamp(raw)
	if err != nil {
		d.fail(key, err)
	}
	return t
}

// stampOf reads the first of keys that is set.
func (d *decoder) stampOf(keys ...string) time.Time {
	for _, k := range keys {
		if raw := d.f[k]; raw != "" {
			return d.stamp(k, raw)
		}
	}
	return time.Time{}
}

func (d *decoder) uuid(key, raw string) uuid.UUID {
	if raw == "" {
		return uuid.Nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		d.fail(key, err)
	}
	return id
}
