package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// contractPath is the v3 contract, the API the module ships.
const contractPath = "../../docs/drafts/openapi-v3.yaml"

// TestContractDeclaresTheBadIDAnswer: every contract operation on a rule or
// an alert answers a path ID that is not a UUID with 400, and the contract
// declares that 400, so a generated client handles it.
func TestContractDeclaresTheBadIDAnswer(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(contractPath)
	require.NoError(t, err)
	var contract struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &contract))

	b, _ := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{})
	methods := []string{"get", "post", "patch", "put", "delete"}
	checked := 0
	for path, ops := range contract.Paths {
		if !strings.Contains(path, "{ruleID}") && !strings.Contains(path, "{alertID}") {
			continue
		}
		target := strings.NewReplacer("{ruleID}", "not-a-uuid", "{alertID}", "not-a-uuid").Replace(path)
		for method, op := range ops {
			if !slices.Contains(methods, method) {
				continue
			}
			fields, _ := op.(map[string]any)
			responses, _ := fields["responses"].(map[string]any)
			checked++
			req := httptest.NewRequest(strings.ToUpper(method), target, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "%s %s answers a bad ID with 400", method, path)
			var e sharedapi.ErrorResponse
			sharedapi.Decode(t, rec.Body, &e)
			param := "ruleID"
			if strings.Contains(path, "{alertID}") {
				param = "alertID"
			}
			assert.Equal(t, ErrValidation, e.ErrorCode, "%s %s answers VALIDATION", method, path)
			assert.Equal(t, param, e.Details, "%s %s names the bad parameter", method, path)
			assert.Contains(t, responses, "400", "%s %s declares its 400", method, path)
		}
	}
	require.Positive(t, checked)
}
