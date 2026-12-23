package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"
)

// The rule contract as openapi.yaml and api.md state it, on the service over
// memstate: the list filter, a PATCH of periodType and a DELETE's If-Match.
func TestHTTPRuleContract(t *testing.T) {
	t.Parallel()
	h, _ := memstateRouter(t)

	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	id := rule.Data.ID

	listed := func(t *testing.T, filter string) []string {
		t.Helper()
		rec := do(t, h, http.MethodGet, "/rules?"+filter, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page struct {
			Cursor struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			} `json:"cursor"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&page))
		ids := []string{}
		for _, r := range page.Cursor.Data {
			ids = append(ids, r.ID)
		}
		return ids
	}

	t.Run("the list matches an enabled state and a template", func(t *testing.T) {
		require.Equal(t, []string{id}, listed(t, "enabled=true"))
		require.Empty(t, listed(t, "enabled=false"))
		require.Equal(t, []string{id}, listed(t, "enabled=true&templateKind=balance_equation"))
		require.Empty(t, listed(t, "templateKind=balance_bounds"))
	})

	for name, filter := range map[string]string{
		"a name":                           "name=x",
		"a last verdict":                   "lastVerdict=fail",
		"an unknown template":              "templateKind=balance",
		"an enabled that is not a boolean": "enabled=yes",
	} {
		t.Run("the list refuses "+name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, "/rules?"+filter, "")
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}

	t.Run("a PATCH of periodType answers 400: the field is not editable", func(t *testing.T) {
		rec := do(t, h, http.MethodPatch, "/rules/"+id, `{"periodType":"daily"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "periodType")
	})

	t.Run("a DELETE with a stale If-Match answers 409 with the current ETag", func(t *testing.T) {
		rec := do(t, h, http.MethodDelete, "/rules/"+id, "", "If-Match", `"7"`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Equal(t, `"1"`, rec.Header().Get("ETag"))
		require.Equal(t, http.StatusNoContent, do(t, h, http.MethodDelete, "/rules/"+id, "", "If-Match", `"1"`).Code)
	})
}
