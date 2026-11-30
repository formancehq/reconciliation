package templates

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGapAmount(t *testing.T) {
	require.Equal(t, "-50", GapAmount(map[string]any{"residual": "-50"}))
	require.Equal(t, "4500", GapAmount(map[string]any{"excursion": "4500", "residual": "x"}))
	require.Equal(t, "12", GapAmount(map[string]any{"spread": "12"}))
	require.Equal(t, "", GapAmount(map[string]any{"observedRate": "1.2"}), "exchange rate bounds report no gap")
	require.Equal(t, "", GapAmount(map[string]any{"residual": "1.5"}), "not an integer")
	require.Equal(t, "-7", GapAmountJSON(json.RawMessage(`{"residual":"-7"}`)))
	require.Equal(t, "", GapAmountJSON(nil))
	require.Equal(t, "", GapAmountJSON(json.RawMessage(`null`)))
}
