package service

import (
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/formancehq/reconciliation/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBroker records what the relay publishes, and can fail on demand.
type fakeBroker struct {
	mu   sync.Mutex
	msgs []*message.Message
	fail error
}

func (b *fakeBroker) Publish(topic string, msgs ...*message.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return b.fail
	}
	for _, m := range msgs {
		if topic != EventTopic {
			return errors.New("wrong topic " + topic)
		}
		b.msgs = append(b.msgs, m)
	}
	return nil
}

func (b *fakeBroker) Close() error { return nil }

type publishedEvent struct {
	ID      string
	Type    string
	Version string
	App     string
	Payload struct {
		Alert struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"alert"`
		AlertVersion uint64 `json:"alertVersion"`
		Event        struct {
			ID         string  `json:"id"`
			NewStatus  string  `json:"newStatus"`
			PrevStatus *string `json:"prevStatus"`
		} `json:"event"`
	}
}

func (b *fakeBroker) published(t *testing.T) []publishedEvent {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]publishedEvent, 0, len(b.msgs))
	for _, m := range b.msgs {
		var env struct {
			Type    string          `json:"type"`
			Version string          `json:"version"`
			App     string          `json:"app"`
			Payload json.RawMessage `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(m.Payload, &env))
		ev := publishedEvent{ID: m.UUID, Type: env.Type, Version: env.Version, App: env.App}
		require.NoError(t, json.Unmarshal(env.Payload, &ev.Payload))
		out = append(out, ev)
	}
	return out
}

// The relay publishes every alert event once its unit of work committed, in
// commit order, with the v2.5.0 types and the event ID stored with the
// transition as the message UUID; then nothing more.
func TestEventRelayPublishesEachAlertEventOnce(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID) // opens
	f.evaluate(r.ID) // occurs again
	a := f.onlyAlert(r.ID)
	_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{By: "ops"})
	require.NoError(t, err)
	f.l.balances["control"]["USD/2"] = big.NewInt(100)
	_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{By: "ops", Note: "booked"})
	require.NoError(t, err)

	broker := &fakeBroker{}
	relay := NewEventRelay(f.cs, broker, f.svc)
	n, err := relay.Drain(ctx)
	require.NoError(t, err)
	assert.Equal(t, 4, n)

	got := broker.published(t)
	require.Len(t, got, 4)
	types := []string{got[0].Type, got[1].Type, got[2].Type, got[3].Type}
	assert.Equal(t, []string{EventTypeAlertOpened, EventTypeAlertUpdated, EventTypeAlertAcknowledged, EventTypeAlertResolved}, types)
	for _, ev := range got {
		assert.Equal(t, EventApp, ev.App)
		assert.Equal(t, EventVersion, ev.Version)
		assert.Equal(t, ev.Payload.Event.ID, ev.ID, "the message UUID is the stored event ID")
		assert.Equal(t, a.ID.String(), ev.Payload.Alert.ID)
		assert.NotZero(t, ev.Payload.AlertVersion)
	}
	assert.Nil(t, got[0].Payload.Event.PrevStatus, "an open has no previous status")
	require.NotNil(t, got[1].Payload.Event.PrevStatus)
	assert.Equal(t, "OPEN", *got[1].Payload.Event.PrevStatus, "an occurrence keeps the status")

	events, err := f.svc.ListAlertEvents(ctx, a.ID, store.NewGetAlertEventsQuery(store.NewPaginatedQueryOptions(store.AlertEventsFilters{})))
	require.NoError(t, err)
	stored := map[string]bool{}
	for _, e := range events.Data {
		stored[e.ID.String()] = true
	}
	for _, ev := range got {
		assert.True(t, stored[ev.ID], "event %s is the one stored with its transition", ev.ID)
	}

	n, err = relay.Drain(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "the cursor moved past what was published")
	n, err = NewEventRelay(f.cs, broker, f.svc).Drain(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "the cursor lives in the control ledger, not in the relay")
	assert.Len(t, broker.published(t), 4)
}

// A broker failure leaves the cursor where it was: the next drain publishes
// the same events again, with the same IDs (at least once).
func TestEventRelayRepublishesAfterABrokerFailure(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)

	broker := &fakeBroker{fail: errors.New("broker down")}
	relay := NewEventRelay(f.cs, broker, f.svc)
	_, err := relay.Drain(ctx)
	require.Error(t, err)
	assert.Empty(t, broker.published(t))

	broker.fail = nil
	n, err := relay.Drain(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	got := broker.published(t)
	require.Len(t, got, 1)
	assert.Equal(t, EventTypeAlertOpened, got[0].Type)
}

// Deleting a rule closes its open alerts; each closure is published like any
// resolution, so a subscriber learns the alert is gone.
func TestEventRelayPublishesAlertsClosedByARuleDeletion(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID)
	a := f.onlyAlert(r.ID)
	broker := &fakeBroker{}
	relay := NewEventRelay(f.cs, broker, f.svc)
	_, err := relay.Drain(ctx)
	require.NoError(t, err)

	require.NoError(t, f.svc.DeleteRule(ctx, r.ID))
	n, err := relay.Drain(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	got := broker.published(t)
	require.Len(t, got, 2)
	last := got[1]
	assert.Equal(t, EventTypeAlertResolved, last.Type)
	assert.Equal(t, a.ID.String(), last.Payload.Alert.ID)
	assert.Equal(t, last.Payload.Event.ID, last.ID)
	require.NotNil(t, last.Payload.Event.PrevStatus)
	assert.Equal(t, "OPEN", *last.Payload.Event.PrevStatus)
}
