package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	"github.com/formancehq/go-libs/v5/pkg/service/health"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"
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

	svc := newMockService(t)
	router := newRouter(svc, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, discardLogger)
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

// denyAll refuses every token, so a route that answers 401 with it sits
// behind authentication.
type denyAll struct{}

func (denyAll) Authenticate(http.ResponseWriter, *http.Request) (bool, error) { return false, nil }

func (denyAll) AuthenticateOnControlPlane(*http.Request) (auth.ControlPlaneAgent, error) {
	return nil, errors.New("denied")
}

// TestShippedContractNamesWhatClientsGenerate: every operation carries the tag
// that names the SDK's group, and the security scheme the operations use is
// declared with the scopes they need.
func TestShippedContractNamesWhatClientsGenerate(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(shippedContract)
	require.NoError(t, err)
	var doc struct {
		Paths      map[string]map[string]yaml.Node `yaml:"paths"`
		Components struct {
			SecuritySchemes map[string]struct {
				Type  string `yaml:"type"`
				Flows struct {
					ClientCredentials struct {
						TokenURL string            `yaml:"tokenUrl"`
						Scopes   map[string]string `yaml:"scopes"`
					} `yaml:"clientCredentials"`
				} `yaml:"flows"`
			} `yaml:"securitySchemes"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	for path, items := range doc.Paths {
		for method, node := range items {
			if method == "parameters" {
				continue
			}
			var op struct {
				Tags     []string              `yaml:"tags"`
				Security []map[string][]string `yaml:"security"`
			}
			require.NoError(t, node.Decode(&op))
			assert.Equal(t, []string{"reconciliation.v3"}, op.Tags, "%s %s", method, path)
			for _, requirement := range op.Security {
				for name, scopes := range requirement {
					scheme, ok := doc.Components.SecuritySchemes[name]
					if !assert.True(t, ok, "%s %s: the scheme %s is declared", method, path, name) {
						continue
					}
					assert.Equal(t, "oauth2", scheme.Type)
					assert.NotEmpty(t, scheme.Flows.ClientCredentials.TokenURL)
					for _, scope := range scopes {
						assert.Contains(t, scheme.Flows.ClientCredentials.Scopes, scope, "%s %s", method, path)
					}
				}
			}
		}
	}
}

// TestContractScopesMatchTheMethodRule: the scopes openapi.yaml declares are
// the ones go-libs enforces. With --auth-check-scopes (the Operator's default
// in a Stack with Auth), a GET needs reconciliation:read or :write and any
// other method needs reconciliation:write. Every route behind authentication
// declares that scope, every public route declares none, every mounted route
// is in the contract and every contract operation is mounted. The v3 draft
// keeps its global bearer scheme on every route behind authentication.
func TestContractScopesMatchTheMethodRule(t *testing.T) {
	t.Parallel()

	type operation struct {
		Security *[]map[string][]string `yaml:"security"`
	}
	// load keeps the operations of each path, without its shared parameters.
	load := func(path string) map[string]map[string]operation {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		var doc struct {
			Paths map[string]map[string]yaml.Node `yaml:"paths"`
		}
		require.NoError(t, yaml.Unmarshal(raw, &doc))
		paths := map[string]map[string]operation{}
		for path, items := range doc.Paths {
			paths[path] = map[string]operation{}
			for method, node := range items {
				if method == "parameters" {
					continue
				}
				var op operation
				require.NoError(t, node.Decode(&op))
				paths[path][method] = op
			}
		}
		return paths
	}
	shipped := load("../../openapi.yaml")
	draft := load(contractPath)

	svc := newMockService(t)
	router := newRouter(svc, sharedapi.ServiceInfo{}, ModuleInfo{}, denyAll{}, AuthConfig{}, health.NewHealthController(), publish.InMemory(), audit.Config{}, discardLogger)

	mounted := map[string]bool{}
	require.NoError(t, chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := strings.ToLower(method) + " " + route
		mounted[key] = true
		if route == "/_healthcheck" {
			return nil // the go-libs health check, outside the contract
		}

		target := strings.NewReplacer("{ruleID}", uuid.NewString(), "{alertID}", uuid.NewString()).Replace(route)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(`{}`)))
		public := rec.Code != http.StatusUnauthorized

		op, ok := shipped[route][strings.ToLower(method)]
		if !assert.True(t, ok, "%s is in openapi.yaml", key) {
			return nil
		}
		if !assert.NotNil(t, op.Security, "%s declares its security in openapi.yaml", key) {
			return nil
		}
		if public {
			assert.Empty(t, *op.Security, "%s is public and declares no scope", key)
			return nil
		}
		want := "reconciliation:write"
		if method == http.MethodGet {
			want = "reconciliation:read"
		}
		assert.Equal(t, []map[string][]string{{"Authorization": {want}}}, *op.Security, "%s declares the scope the method needs", key)

		draftOp, ok := draft[route][strings.ToLower(method)]
		if assert.True(t, ok, "%s is in the v3 draft", key) {
			assert.Nil(t, draftOp.Security, "%s keeps the draft's global bearer scheme", key)
		}
		return nil
	}))

	for path, ops := range shipped {
		for method := range ops {
			assert.True(t, mounted[method+" "+path], "%s %s in openapi.yaml is mounted", method, path)
		}
	}
	require.Len(t, mounted, 19)
}
