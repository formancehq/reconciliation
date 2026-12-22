package service

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
	"github.com/formancehq/reconciliation/internal/store"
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
	f.evaluate(r.ID)      // opens
	f.evaluateMoved(r.ID) // occurs again
	a := f.onlyAlert(r.ID)
	_, err := f.svc.AckAlert(ctx, a.ID, &AckAlertRequest{})
	require.NoError(t, err)
	f.l.balances["control"]["USD/2"] = new(big.Int).Set(f.l.balances["sub"]["USD/2"])
	_, err = f.svc.ResolveAlert(ctx, a.ID, &ResolveAlertRequest{Note: "booked"})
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

// An evaluation that moves no alert has nothing to publish: the relay does not
// read its capture and does not write its cursor. The next event still goes
// out.
func TestEventRelayWritesNothingForAnEvaluationWithoutEvents(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)
	f.evaluate(r.ID) // opens
	broker := &fakeBroker{}
	relay := NewEventRelay(f.cs, broker, f.svc)
	cursor := func() controlstate.Version {
		snap, err := f.cs.Load(ctx, relayCursor)
		require.NoError(t, err)
		return snap.Get(relayCursor).Version
	}
	_, err := relay.Drain(ctx)
	require.NoError(t, err)
	read := cursor()

	for range 3 {
		f.evaluate(r.ID) // the same gap
		n, err := relay.Drain(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
	}
	assert.Equal(t, read, cursor(), "no event, no write")

	f.evaluateMoved(r.ID)
	n, err := relay.Drain(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, read+1, cursor())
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

// One record whose alert cannot be read into the API's model is skipped and
// reported; it does not hold back every later event.
func TestEventRelaySkipsAMalformedAlertRecord(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)

	// An alert written without its API id, with an event on it.
	bad := alertlife.AlertKey(r.ID.String(), "continuous", "broken")
	_, err := f.cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: "malformed-alert",
		Expect:         []controlstate.Precondition{{Key: bad, Version: controlstate.Absent}},
		Put:            []controlstate.Write{{Key: bad, Fields: map[string]string{alertlife.FieldStatus: alertlife.StatusOpen}}},
		Records: []controlstate.Record{{Kind: "activity", Subject: bad, Fields: map[string]string{
			"action": "alert.opened", "event": uuid.Must(uuid.NewV7()).String(), "toStatus": alertlife.StatusOpen,
		}}},
	})
	require.NoError(t, err)
	f.evaluate(r.ID) // a well-formed alert opens after it

	broker := &fakeBroker{}
	relay := NewEventRelay(f.cs, broker, f.svc)
	n, err := relay.Drain(ctx)
	require.Error(t, err, "the skip is reported")
	assert.Contains(t, err.Error(), "skipped")
	assert.Equal(t, 1, n, "the later event is published")
	require.Len(t, broker.published(t), 1)

	n, err = relay.Drain(ctx)
	require.NoError(t, err, "the cursor moved past the bad record")
	assert.Zero(t, n)
}

// A skip whose page the cursor has moved past is reported even when a later
// page fails: the cursor never comes back to it, so the error is its only
// trace.
func TestEventRelayReportsASkipWhenALaterPageFails(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	r := f.rule(true)

	bad := alertlife.AlertKey(r.ID.String(), "continuous", "broken")
	badEvent := uuid.Must(uuid.NewV7()).String()
	_, err := f.cs.Commit(ctx, controlstate.UnitOfWork{
		IdempotencyKey: "malformed-alert",
		Expect:         []controlstate.Precondition{{Key: bad, Version: controlstate.Absent}},
		Put:            []controlstate.Write{{Key: bad, Fields: map[string]string{alertlife.FieldStatus: alertlife.StatusOpen}}},
		Records: []controlstate.Record{{Kind: "activity", Subject: bad, Fields: map[string]string{
			"action": "alert.opened", "event": badEvent, "toStatus": alertlife.StatusOpen,
		}}},
	})
	require.NoError(t, err)
	f.evaluate(r.ID) // a well-formed alert opens after it

	// One record a page: the bad record's page commits its cursor, then the
	// broker fails on the next event.
	broker := &fakeBroker{fail: errors.New("broker down")}
	relay := NewEventRelay(f.cs, broker, f.svc)
	relay.batch = 1
	_, err = relay.Drain(ctx)
	require.ErrorContains(t, err, "broker down")
	require.ErrorContains(t, err, "event "+badEvent+" skipped", "the skip the cursor moved past is reported")

	broker.fail = nil
	n, err := relay.Drain(ctx)
	require.NoError(t, err, "the skip is reported once")
	assert.Equal(t, 1, n)
}

// Run publishes a commit at once, on the service's nudge, without waiting for
// its poll; a broker failure goes to report, and the next nudge recovers.
func TestEventRelayRunDrainsOnNudge(t *testing.T) {
	f := newPortFixture(t)
	broker := &fakeBroker{fail: errors.New("broker down")}
	relay := NewEventRelay(f.cs, broker, f.svc)
	relay.interval = time.Hour // only a nudge can wake it

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reports := make(chan error, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.Run(ctx, func(err error) { reports <- err })
	}()

	r := f.rule(true)
	f.evaluate(r.ID) // the commit nudges the relay; the broker refuses
	select {
	case err := <-reports:
		require.ErrorContains(t, err, "broker down")
	case <-time.After(5 * time.Second):
		t.Fatal("the nudge did not wake the relay")
	}

	broker.mu.Lock()
	broker.fail = nil
	broker.mu.Unlock()
	f.evaluateMoved(r.ID) // an occurrence: nudges again
	require.Eventually(t, func() bool { return len(broker.published(t)) == 2 }, 5*time.Second, 10*time.Millisecond,
		"the open (republished) and the occurrence")
	cancel()
	<-done
}

// restorableStore stands for a control ledger that can be restored from a
// backup. It keeps every committed unit of work; restoring to a mark replays
// the units before it into a fresh store, as a Ledger restore brings back the
// whole state of its checkpoint: records with their event IDs, the relay's
// cursor and the idempotency keys alike (Ledger main f75d690cf,
// internal/infra/attributes/prepare.go:33-165 keeps every zone but the
// cluster-local ones and the cache).
type restorableStore struct {
	controlstate.Store
	t   *testing.T
	log []controlstate.UnitOfWork
}

func (s *restorableStore) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Versions, error) {
	v, err := s.Store.Commit(ctx, uow)
	if err == nil {
		s.log = append(s.log, uow)
	}
	return v, err
}

// backup marks the state a restore returns to.
func (s *restorableStore) backup() int { return len(s.log) }

func (s *restorableStore) restore(mark int) {
	s.t.Helper()
	fresh := memstate.New()
	for _, uow := range s.log[:mark] {
		_, err := fresh.Commit(s.t.Context(), uow)
		require.NoError(s.t, err)
	}
	s.Store, s.log = fresh, s.log[:mark]
}

// A restore of the control ledger rewinds the records and the relay's cursor
// together. The relay then republishes, under the IDs stored with them, the
// events it had published after the backup's cursor, so Webhooks deduplicates
// them; a transition lost with the restore is not published again, a new
// transition gets a new ID, and the relay drains to the end instead of
// looping on a cursor move the restore undid.
func TestEventRelayAfterARestoreRepublishesUnderTheSameIDs(t *testing.T) {
	f := newPortFixture(t)
	ctx := t.Context()
	cs := &restorableStore{Store: f.cs, t: t}
	f.svc = f.serviceOn(cs)
	broker := &fakeBroker{}
	drain := func(want int) []publishedEvent {
		t.Helper()
		before := len(broker.published(t))
		n, err := NewEventRelay(cs, broker, nil).Drain(ctx)
		require.NoError(t, err)
		require.Equal(t, want, n)
		return broker.published(t)[before:]
	}

	r := f.rule(true)
	f.evaluate(r.ID) // opens
	opened := drain(1)
	f.evaluateMoved(r.ID) // occurs again: committed, not published yet
	mark := cs.backup()
	again := drain(1)
	f.evaluateMoved(r.ID) // occurs a third time: lost with the restore
	lost := drain(1)

	cs.restore(mark)
	republished := drain(1)
	assert.Equal(t, again[0].ID, republished[0].ID, "an event published after the backup's cursor goes out again under its stored ID")
	assert.NotEqual(t, opened[0].ID, republished[0].ID, "the backup's cursor already covered the open")

	f.evaluate(r.ID) // a new transition after the restore
	fresh := drain(1)
	assert.NotEqual(t, lost[0].ID, fresh[0].ID, "a new transition gets a new ID, never the lost one's")
	assert.Equal(t, EventTypeAlertUpdated, fresh[0].Type)
	drain(0)
}
