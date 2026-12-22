//go:build it

package api

import (
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate/ledgerstate"
	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/templates"
)

// ledgerRouter is the production wiring on a live Ledger v3: a control ledger
// of its own, on the reconciliation chart (STRICT), provisioned like a start.
func ledgerRouter(t *testing.T) (http.Handler, *balances) {
	t.Helper()
	addr := os.Getenv("RECON_LEDGER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8888"
	}
	client, err := ledger.NewClient(addr, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	name := "recon-it-idem-" + uuid.NewString()[:8]
	t.Cleanup(func() { _ = ledgertest.DeleteLedger(context.Background(), client, name) })
	st := ledgerstate.New(client, name, ledgerstate.Recon{})
	require.NoError(t, st.Claim(t.Context()))
	require.NoError(t, st.Provision(t.Context()))

	l := &balances{by: map[string]*big.Int{"sub": big.NewInt(100), "control": big.NewInt(50)}}
	res := engine.Resolvers{Ledger: l}
	eng, err := engine.New(res, engine.DefaultLimits)
	require.NoError(t, err)
	svc := service.NewPortService(st, eng, templates.DefaultRegistry(), res)
	return newRouter(backend.NewDefaultBackend(svc), sharedapi.ServiceInfo{}, ModuleInfo{},
		auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger), l
}

func TestIntegration_IdempotencyKeyOnTheControlLedger(t *testing.T) {
	h, l := ledgerRouter(t)

	first := do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "it-create")
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	requireReplay(t, first, do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "it-create"))
	other := do(t, h, http.MethodPost, "/rules", strings.Replace(parityRule, `"parity"`, `"other"`, 1), headerIdempotencyKey, "it-create")
	require.Equal(t, http.StatusConflict, other.Code)
	assert.Equal(t, ErrIdempotencyKeyReused, errorCode(t, other))
	assert.Equal(t, 1, countRules(t, h))

	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, first.Body, &rule)
	ev := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "", headerIdempotencyKey, "it-eval")
	require.Equal(t, http.StatusOK, ev.Code, ev.Body.String())
	evAgain := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "", headerIdempotencyKey, "it-eval")
	require.Equal(t, http.StatusOK, evAgain.Code, evAgain.Body.String())
	var c1, c2 sharedapi.BaseResponse[captureResponse]
	sharedapi.Decode(t, ev.Body, &c1)
	sharedapi.Decode(t, evAgain.Body, &c2)
	assert.Equal(t, c1.Data.EvaluationID, c2.Data.EvaluationID, "the replay reads the first evaluation back")
	assert.Equal(t, c1.Data.TransactionID, c2.Data.TransactionID)

	list := do(t, h, http.MethodGet, "/alerts", "")
	var alerts sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, list.Body, &alerts)
	require.Len(t, alerts.Cursor.Data, 1)
	ack := "/alerts/" + alerts.Cursor.Data[0].ID + "/ack"

	acked := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "it-ack")
	require.Equal(t, http.StatusOK, acked.Code, acked.Body.String())
	requireReplay(t, acked, do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "it-ack"))

	refused := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "it-ack-2")
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	l.set("control", 100)
	resolved := do(t, h, http.MethodPost, "/alerts/"+alerts.Cursor.Data[0].ID+"/resolve", `{"note":"done"}`)
	require.Equal(t, http.StatusOK, resolved.Code, resolved.Body.String())
	retried := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "it-ack-2")
	require.Equal(t, http.StatusConflict, retried.Code, retried.Body.String())
	assert.Empty(t, retried.Header().Get(headerIdempotentReplay), "a refusal is not recorded: it ran again")

	again := do(t, h, http.MethodPost, ack, `{}`, headerIdempotencyKey, "it-ack")
	require.Equal(t, http.StatusOK, again.Code, again.Body.String())
	var now sharedapi.BaseResponse[alertResponse]
	sharedapi.Decode(t, again.Body, &now)
	assert.Equal(t, "RESOLVED", now.Data.Status, "a replay reads the alert as it is now")

	t.Run("concurrent requests with one key run once", func(t *testing.T) {
		const n = 6
		recs := make([]*httptest.ResponseRecorder, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { recs[i] = do(t, h, http.MethodPost, "/rules", parityRule, headerIdempotencyKey, "it-race") })
		}
		wg.Wait()
		for _, rec := range recs {
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			assert.JSONEq(t, recs[0].Body.String(), rec.Body.String())
		}
		assert.Equal(t, 2, countRules(t, h))
	})
}
