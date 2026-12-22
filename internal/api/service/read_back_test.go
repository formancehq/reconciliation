package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/memstate"
)

// downStore is a control ledger that commits but cannot be read.
type downStore struct{ *memstate.Store }

func (downStore) Load(context.Context, ...controlstate.Key) (controlstate.Snapshot, error) {
	return nil, controlstate.ErrUnavailable
}

// The read-back after a checked resolution pauses between its tries, not after
// the last one, and stops pausing when the request is gone: it held the
// handler 600 ms whatever happened.
func TestTheReadBackAfterAnActionWaitsOnlyWhileItMatters(t *testing.T) {
	t.Parallel()
	s := &PortService{cs: downStore{memstate.New()}}
	key := controlstate.Key{Kind: "alert", ID: "a"}

	t.Run("every try fails", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		_, err := s.readBack(t.Context(), key, nil)
		require.ErrorIs(t, err, ErrRecordedReadFailed)
		require.Less(t, time.Since(start), 450*time.Millisecond, "100 + 200 ms between three tries")
	})
	t.Run("the request goes away", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(20*time.Millisecond, cancel)
		start := time.Now()
		_, err := s.readBack(ctx, key, nil)
		require.ErrorIs(t, err, ErrRecordedReadFailed)
		require.Less(t, time.Since(start), 80*time.Millisecond)
	})
}
