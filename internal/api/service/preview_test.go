package service

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/models"
	"github.com/formancehq/reconciliation/internal/templates"
)

func TestPreviewRule_FailsOnTheCurrentBalancesAndStoresNothing(t *testing.T) {
	ledger := &orchestrationLedger{balances: map[string]map[string]*big.Int{
		"sub":     {"USD/2": big.NewInt(350)},
		"control": {"USD/2": big.NewInt(300)},
	}}
	svc, cs := newPortOn(t, ledger)

	preview, err := svc.PreviewRule(context.Background(), &PreviewRuleRequest{
		TemplateKind: models.TemplateBalanceEquation,
		TemplateSpec: paritySpec(t, "sub", "control", `"q"`, map[string]int64{"USD/2": 20}),
	})
	require.NoError(t, err)
	require.Equal(t, models.VerdictFail, preview.Verdict)
	require.False(t, preview.StartedAt.IsZero())
	outcomes := decodeRetainedOutcomes(t, preview.Evidence)
	require.Len(t, outcomes, 1)
	require.Equal(t, "50", outcomes[0].Evidence.Residual, "the evidence is the capture format")
	requireNothingStored(t, cs)

	ledger.balances["control"]["USD/2"] = big.NewInt(340)
	preview, err = svc.PreviewRule(context.Background(), &PreviewRuleRequest{
		TemplateKind: models.TemplateBalanceEquation,
		TemplateSpec: paritySpec(t, "sub", "control", `"q"`, map[string]int64{"USD/2": 20}),
	})
	require.NoError(t, err)
	require.Equal(t, models.VerdictPass, preview.Verdict, "a preview reads the balances of the moment")
	requireNothingStored(t, cs)
}

func TestPreviewRule_ReadFailureIsAnErrorPreview(t *testing.T) {
	ledger := &orchestrationLedger{failErr: errors.New("ledger unavailable")}
	svc, cs := newPortOn(t, ledger)

	preview, err := svc.PreviewRule(context.Background(), &PreviewRuleRequest{
		TemplateKind: models.TemplateBalanceEquation,
		TemplateSpec: paritySpec(t, "sub", "control", `"q"`, nil),
	})
	require.NoError(t, err, "a read failure is the preview's verdict, not a request error")
	require.Equal(t, models.VerdictError, preview.Verdict)
	require.Contains(t, preview.Error, "ledger unavailable")
	require.Equal(t, "read", preview.FailedStage)
	require.Empty(t, preview.Evidence)
	requireNothingStored(t, cs)
}

func TestPreviewRule_RejectsAnInvalidConfiguration(t *testing.T) {
	svc, cs := newPortOn(t, &orchestrationLedger{})

	for name, req := range map[string]*PreviewRuleRequest{
		"no template":  {TemplateSpec: json.RawMessage(`{}`)},
		"no spec":      {TemplateKind: models.TemplateBalanceEquation},
		"invalid spec": {TemplateKind: models.TemplateBalanceEquation, TemplateSpec: json.RawMessage(`{"sources":[]}`)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.PreviewRule(context.Background(), req)
			require.ErrorIs(t, err, templates.ErrInvalidSpec)
		})
	}
	requireNothingStored(t, cs)
}
