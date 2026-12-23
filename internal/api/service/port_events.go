package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"

	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/models"
)

// Alert events on the Stack broker (RFC 0022, Events). The types are the
// v2.5.0 ones, so existing webhook subscriptions keep matching; the payload is
// new, so its version is v3.
const (
	EventApp     = "reconciliation"
	EventVersion = "v3"
	EventTopic   = "reconciliation"

	EventTypeAlertOpened       = "OPENED_ALERT"
	EventTypeAlertUpdated      = "UPDATED_ALERT"
	EventTypeAlertAcknowledged = "ACKNOWLEDGED_ALERT"
	EventTypeAlertResolved     = "RESOLVED_ALERT"
	EventTypeAlertAccepted     = "ACCEPTED_ALERT"
	EventTypeAlertReopened     = "REOPENED_ALERT"
	EventTypeAlertSnoozed      = "SNOOZED_ALERT"
	EventTypeAlertUnsnoozed    = "UNSNOOZED_ALERT"
)

// eventTypes maps a transition's action to its event type.
var eventTypes = map[string]string{
	"alert.opened":       EventTypeAlertOpened,
	"alert.occurred":     EventTypeAlertUpdated,
	"alert.acknowledged": EventTypeAlertAcknowledged,
	"alert.resolved":     EventTypeAlertResolved,
	"alert.accepted":     EventTypeAlertAccepted,
	"alert.reopened":     EventTypeAlertReopened,
	"alert.snoozed":      EventTypeAlertSnoozed,
	"alert.unsnoozed":    EventTypeAlertUnsnoozed,
}

// AlertEventPayload is the v3 payload: the transition, and the alert as it
// stands when the event is published, with its version. A consumer orders
// the events by event.transactionID; the event ID is for identity only.
type AlertEventPayload struct {
	Alert        *models.Alert  `json:"alert"`
	AlertVersion uint64         `json:"alertVersion"`
	Event        PublishedEvent `json:"event"`
}

// PublishedEvent is the event as the API answers it. CreatedAt repeats At.
type PublishedEvent struct {
	models.AlertEvent
	CreatedAt time.Time `json:"createdAt"`
}

// relayCursor is where the relay keeps the sequence of the last record it
// published, in the control ledger: a restore rewinds it with the records,
// so the relay never republishes what the restore removed.
var relayCursor = controlstate.Key{Kind: "relay", ID: "events"}

const fieldAfter = "after"

// EventRelay publishes the alert events of committed units of work. It reads
// the control ledger's activities after its cursor, publishes each alert
// transition under the event ID stored with it, then moves the cursor. An
// evaluation that moves no alert records a capture and no activity, so it
// costs the relay no write. A
// crash or a broker failure between the two republishes the same events
// with the same IDs: delivery is at least once, and Webhooks deduplicates on
// the message UUID.
type EventRelay struct {
	cs       controlstate.Store
	pub      message.Publisher
	nudge    chan struct{}
	batch    int
	interval time.Duration
}

// NewEventRelay builds a relay over the store. svc, when set, nudges the
// relay after each of its commits, so an event goes out at once instead of
// at the next poll.
func NewEventRelay(cs controlstate.Store, pub message.Publisher, svc *PortService) *EventRelay {
	r := &EventRelay{cs: cs, pub: pub, nudge: make(chan struct{}, 1), batch: 100, interval: 2 * time.Second}
	if svc != nil {
		svc.onCommit = r.Nudge
	}
	return r
}

// Nudge asks the relay to drain now. It never blocks.
func (r *EventRelay) Nudge() {
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// Run drains on every nudge and at least every interval, until ctx ends.
// A failed drain is retried at the next nudge or interval; report, when
// set, receives its error.
func (r *EventRelay) Run(ctx context.Context, report func(error)) {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		if _, err := r.Drain(ctx); err != nil && report != nil && ctx.Err() == nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.nudge:
		}
	}
}

// Drain publishes every event after the cursor and returns how many it
// published. It stops at the first broker failure, with the cursor where
// the last fully published page left it. An event whose alert cannot be
// read into the API's model is skipped, not retried for ever: one bad record
// must not stop every later event. The skips are returned once the feed is
// drained, so Run reports them, or with the error of a later page: the
// cursor is past them, so the error is their only trace.
func (r *EventRelay) Drain(ctx context.Context) (int, error) {
	total := 0
	var skipped []error
	fail := func(err error) (int, error) {
		return total, errors.Join(append(skipped, err)...)
	}
	for {
		snap, err := r.cs.Load(ctx, relayCursor)
		if err != nil {
			return fail(err)
		}
		cur := snap.Get(relayCursor)
		after, err := cursorOf(cur)
		if err != nil {
			return fail(err)
		}
		page, err := r.cs.Feed(ctx, "activity", after, r.batch)
		if err != nil {
			return fail(err)
		}
		if len(page) == 0 {
			return total, errors.Join(skipped...)
		}
		n, skips, err := r.publish(ctx, page)
		if err != nil {
			return fail(err)
		}
		last := page[len(page)-1].Seq
		_, err = r.cs.Commit(ctx, controlstate.UnitOfWork{Put: []controlstate.Write{cur.Write(map[string]string{fieldAfter: strconv.FormatUint(last, 10)})}})
		switch {
		case errors.Is(err, controlstate.ErrConflict):
			// Another relay moved the cursor: it published this page too.
			// Read the cursor again and go on from there.
			continue
		case err != nil:
			return fail(err)
		}
		total += n
		skipped = append(skipped, skips...)
	}
}

func cursorOf(e controlstate.Entry) (uint64, error) {
	if !e.Exists() || e.Fields[fieldAfter] == "" {
		return 0, nil
	}
	after, err := strconv.ParseUint(e.Fields[fieldAfter], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("event relay cursor %q: %w", e.Fields[fieldAfter], err)
	}
	return after, nil
}

// publish sends the alert events of one page of records, in order.
func (r *EventRelay) publish(ctx context.Context, page []controlstate.Recorded) (int, []error, error) {
	var events []controlstate.Recorded
	var keys []controlstate.Key
	seen := map[controlstate.Key]bool{}
	for _, rec := range page {
		if eventTypes[rec.Fields["action"]] == "" || rec.Fields["event"] == "" {
			continue
		}
		events = append(events, rec)
		if !seen[rec.Subject] {
			seen[rec.Subject] = true
			keys = append(keys, rec.Subject)
		}
	}
	if len(events) == 0 {
		return 0, nil, nil
	}
	snap, err := r.cs.Load(ctx, keys...)
	if err != nil {
		return 0, nil, err
	}
	published := 0
	var skips []error
	for _, rec := range events {
		e := snap.Get(rec.Subject)
		alert, err := alertOf(e)
		if err != nil {
			skips = append(skips, fmt.Errorf("event %s skipped: alert %s: %w", rec.Fields["event"], rec.Subject, err))
			continue
		}
		ev, err := alertEventOf(alert.ID, rec)
		if err != nil {
			skips = append(skips, fmt.Errorf("event %s skipped: %w", rec.Fields["event"], err))
			continue
		}
		id := rec.Fields["event"]
		msg := publish.NewMessage(ctx, publish.EventMessage{
			IdempotencyKey: id,
			Date:           ev.At,
			App:            EventApp,
			Version:        EventVersion,
			Type:           eventTypes[rec.Fields["action"]],
			Payload:        AlertEventPayload{Alert: alert, AlertVersion: uint64(e.Version), Event: PublishedEvent{AlertEvent: ev, CreatedAt: ev.At}},
		})
		msg.UUID = id
		if err := r.pub.Publish(EventTopic, msg); err != nil {
			return 0, nil, fmt.Errorf("publish %s %s: %w", strings.ToLower(eventTypes[rec.Fields["action"]]), id, err)
		}
		published++
	}
	return published, skips, nil
}
