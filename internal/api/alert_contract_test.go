package api

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"
)

// shippedContract is the contract the release publishes (releases.yml).
const shippedContract = "../../openapi.yaml"

// schemaChecker checks a JSON answer against the shipped contract's schemas:
// every field it carries is declared, and every value of an enum is listed. A
// generated client that validates strictly reads such an answer.
type schemaChecker struct {
	schemas map[string]map[string]any
}

func loadSchemas(t *testing.T) schemaChecker {
	t.Helper()
	raw, err := os.ReadFile(shippedContract)
	require.NoError(t, err)
	var doc struct {
		Components struct {
			Schemas map[string]map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	return schemaChecker{schemas: doc.Components.Schemas}
}

func (c schemaChecker) resolve(t *testing.T, s map[string]any) map[string]any {
	t.Helper()
	if ref, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		resolved, ok := c.schemas[name]
		require.True(t, ok, "schema %s is declared", name)
		return c.resolve(t, resolved)
	}
	return s
}

func (c schemaChecker) check(t *testing.T, path string, s map[string]any, v any) {
	t.Helper()
	s = c.resolve(t, s)
	if enum, ok := s["enum"].([]any); ok {
		require.Contains(t, enum, v, "%s: the contract lists the value", path)
	}
	switch v := v.(type) {
	case map[string]any:
		props, ok := s["properties"].(map[string]any)
		if !ok {
			return // free-form, or a oneOf this check does not walk
		}
		for k, field := range v {
			ps, declared := props[k].(map[string]any)
			require.True(t, declared, "%s.%s: the contract declares the field", path, k)
			c.check(t, path+"."+k, ps, field)
		}
	case []any:
		if items, ok := s["items"].(map[string]any); ok {
			for _, item := range v {
				c.check(t, path+"[]", items, item)
			}
		}
	}
}

// TestAlertAnswersMatchTheShippedContract: an alert acknowledged, snoozed,
// then closed by its rule's deletion answers only what openapi.yaml declares,
// the actor of each action and the rule_deleted resolution included.
func TestAlertAnswersMatchTheShippedContract(t *testing.T) {
	t.Parallel()
	c := loadSchemas(t)
	h, _ := memstateRouter(t)

	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", `{}`).Code)
	var alerts struct {
		Cursor struct {
			Data []alertResponse `json:"data"`
		} `json:"cursor"`
	}
	require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &alerts))
	require.Len(t, alerts.Cursor.Data, 1)
	id := alerts.Cursor.Data[0].ID

	alert := func(t *testing.T) map[string]any {
		t.Helper()
		rec := do(t, h, http.MethodGet, "/alerts/"+id, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		c.check(t, "alert", map[string]any{"$ref": "#/components/schemas/Alert"}, body.Data)
		return body.Data
	}

	require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+id+"/ack", `{"note":"looking"}`).Code)
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	rec := do(t, h, http.MethodPost, "/alerts/"+id+"/snooze", `{"until":"`+until+`","note":"weekend"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	a := alert(t)
	require.Contains(t, a["ack"], "actor")
	require.Contains(t, a["snooze"], "actor")

	require.Equal(t, http.StatusNoContent, do(t, h, http.MethodDelete, "/rules/"+rule.Data.ID, "").Code)
	a = alert(t)
	resolution, _ := a["resolution"].(map[string]any)
	require.Equal(t, "rule_deleted", resolution["kind"])
	require.True(t, slices.Contains([]string{"RESOLVED"}, a["status"].(string)))
}
