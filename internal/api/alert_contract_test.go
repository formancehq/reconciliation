package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/engine"
)

// shippedContract is the contract the release publishes (releases.yml).
const shippedContract = "../../openapi.yaml"

// schemaChecker checks a JSON answer against the shipped contract's schemas:
// every field it carries is declared, every required field is there, and every
// value of an enum is listed. A generated client that validates strictly reads
// such an answer.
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

// resolve follows $ref and flattens allOf into one object schema.
func (c schemaChecker) resolve(t *testing.T, s map[string]any) map[string]any {
	t.Helper()
	if ref, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		resolved, ok := c.schemas[name]
		require.True(t, ok, "schema %s is declared", name)
		return c.resolve(t, resolved)
	}
	parts, ok := s["allOf"].([]any)
	if !ok {
		return s
	}
	merged := map[string]any{}
	props := map[string]any{}
	var required []any
	for _, part := range parts {
		r := c.resolve(t, part.(map[string]any))
		maps.Copy(merged, r)
		if p, ok := r["properties"].(map[string]any); ok {
			maps.Copy(props, p)
		}
		if q, ok := r["required"].([]any); ok {
			required = append(required, q...)
		}
	}
	if len(props) > 0 {
		merged["properties"], merged["required"] = props, required
	}
	return merged
}

// variant picks the schema of a oneOf that v is: by its discriminator, else
// the only one whose type, fields and enums v fits.
func (c schemaChecker) variant(t *testing.T, path string, s map[string]any, v any) map[string]any {
	t.Helper()
	if d, ok := s["discriminator"].(map[string]any); ok {
		obj, _ := v.(map[string]any)
		key, _ := obj[d["propertyName"].(string)].(string)
		ref, ok := d["mapping"].(map[string]any)[key].(string)
		require.True(t, ok, "%s: the contract maps %q", path, key)
		return c.resolve(t, map[string]any{"$ref": ref})
	}
	var found []map[string]any
	for _, o := range s["oneOf"].([]any) {
		if r := c.resolve(t, o.(map[string]any)); c.fits(t, r, v) {
			found = append(found, r)
		}
	}
	require.Len(t, found, 1, "%s: one variant of the contract fits %v", path, v)
	if _, nested := found[0]["oneOf"]; nested {
		return c.variant(t, path, found[0], v)
	}
	return found[0]
}

func (c schemaChecker) fits(t *testing.T, s map[string]any, v any) bool {
	t.Helper()
	if options, ok := s["oneOf"].([]any); ok {
		return slices.ContainsFunc(options, func(o any) bool { return c.fits(t, c.resolve(t, o.(map[string]any)), v) })
	}
	obj, isObject := v.(map[string]any)
	if !isObject {
		return s["type"] == "array"
	}
	required, _ := s["required"].([]any)
	for _, k := range required {
		if _, ok := obj[k.(string)]; !ok {
			return false
		}
	}
	props, _ := s["properties"].(map[string]any)
	for k, field := range obj {
		ps, declared := props[k].(map[string]any)
		if !declared && s["additionalProperties"] == false {
			return false
		}
		if enum, ok := ps["enum"].([]any); ok {
			if n, isNumber := field.(float64); isNumber {
				field = int(n)
			}
			if !slices.Contains(enum, field) {
				return false
			}
		}
	}
	return s["type"] == "object"
}

// request checks a request body against a schema of the contract.
func (c schemaChecker) request(t *testing.T, schema, body string) {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal([]byte(body), &v))
	c.check(t, schema, map[string]any{"$ref": "#/components/schemas/" + schema}, v)
}

func (c schemaChecker) check(t *testing.T, path string, s map[string]any, v any) {
	t.Helper()
	s = c.resolve(t, s)
	if _, ok := s["oneOf"]; ok {
		switch v.(type) {
		case map[string]any, []any:
			s = c.variant(t, path, s, v)
		default:
			return // a oneOf of scalar bounds
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		if n, isNumber := v.(float64); isNumber {
			v = int(n) // as YAML reads the enum
		}
		require.Contains(t, enum, v, "%s: the contract lists the value", path)
	}
	if text, isString := v.(string); isString {
		if pattern, ok := s["pattern"].(string); ok {
			require.Regexp(t, pattern, text, "%s: the value has the form the contract gives", path)
		}
	}
	switch v := v.(type) {
	case map[string]any:
		required, _ := s["required"].([]any)
		for _, k := range required {
			require.Contains(t, v, k, "%s: the answer carries the required field", path)
		}
		props, ok := s["properties"].(map[string]any)
		if !ok {
			return // free-form
		}
		for k, field := range v {
			ps, declared := props[k].(map[string]any)
			if !declared && s["additionalProperties"] == true {
				continue
			}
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

// TestAnswersMatchTheShippedContract: the module info, and for each template
// the rule, its preview, its evaluation, its captures, its timeline and its
// alert's events, answer only what openapi.yaml declares. The requests sent are
// the contract's too: a definition fits one variant of each oneOf, whether it
// creates a rule, previews one or edits one.
func TestAnswersMatchTheShippedContract(t *testing.T) {
	t.Parallel()
	c := loadSchemas(t)

	const sources = `"sources":[{"id":"sub","ledger":"sub","query":{"$match":{"address":"a"}},"asset":"USD/2"},
		{"id":"control","label":"Control","ledger":"control","query":{"$match":{"address":"a"}},"asset":"USD/2"}]`
	specs := map[string]string{
		"balance_equation":            `{` + sources + `,"terms":[{"source":"sub","coefficient":1},{"source":"control","coefficient":-1}]}`,
		"source_consensus":            `{` + sources + `}`,
		"exchange_rate_bounds":        `{` + sources + `,"baseSource":"sub","quoteSource":"control","rate":{"target":"1.999999999999999999","toleranceBps":1}}`,
		"coverage_ratio_bounds":       `{` + sources + `,"numeratorTerms":[{"source":"control","coefficient":1}],"denominatorTerms":[{"source":"sub","coefficient":1}],"ratio":{"min":"1","max":"2"}}`,
		"balance_bounds":              `{"source":{"id":"sub","ledger":"sub","query":{"$match":{"address":"a"}},"asset":"USD/2"},"bounds":{"USD/2":{"min":"1000"}}}`,
		"account_differences":         `{"accounts":{"id":"batches","ledger":"sub","query":{"$match":{"address":"batch:*"}},"asset":"USD/2"},"limit":{"bps":10,"of":"reported"},"contextKeys":["network","day"],"maxAccountsScanned":100}`,
		"account_differences/account": `{"accounts":{"id":"batches","ledger":"sub","query":{"$match":{"address":"batch:*"}},"asset":"USD/2"},"limit":{"max":"0"},"contextKeys":["network"],"alertPer":"account"}`,
	}
	kinds, _ := c.schemas["TemplateKind"]["enum"].([]any)
	checked := map[string]bool{}
	for name := range specs {
		kind, _, _ := strings.Cut(name, "/")
		checked[kind] = true
	}
	require.Len(t, kinds, len(checked), "every template of the contract is checked")

	answer := func(t *testing.T, h http.Handler, method, path, body, schema string, status int) map[string]any {
		t.Helper()
		rec := do(t, h, method, path, body)
		require.Equal(t, status, rec.Code, rec.Body.String())
		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		c.check(t, method+" "+schema, map[string]any{"$ref": "#/components/schemas/" + schema}, out)
		return out
	}
	items := func(t *testing.T, list map[string]any) []any {
		t.Helper()
		data, _ := list["cursor"].(map[string]any)["data"].([]any)
		require.NotEmpty(t, data)
		return data
	}

	for name, spec := range specs {
		kind, _, _ := strings.Cut(name, "/")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, l := memstateRouter(t)
			l.hold(
				engine.Holding{Address: "batch:a", Input: big.NewInt(100), Output: big.NewInt(30), Metadata: map[string]string{"reported": "100", "network": strings.Repeat("x", 200)}},
				engine.Holding{Address: "batch:b", Input: new(big.Int), Output: big.NewInt(70)},
			)
			answer(t, h, http.MethodGet, "/_info", "", "ServerInfo", http.StatusOK)

			definition := `"templateKind":"` + kind + `","templateSpec":` + spec
			c.request(t, "RuleRequest", `{"name":"r","labels":{"team":"ops"},`+definition+`}`)
			c.request(t, "RulePreviewRequest", `{`+definition+`}`)
			c.request(t, "RulePatchRequest", `{`+definition+`}`)
			c.request(t, "RulePatchRequest", `{"templateSpec":`+spec+`}`)
			preview := answer(t, h, http.MethodPost, "/rules/preview", `{`+definition+`}`, "RulePreviewResponse", http.StatusOK)
			require.Equal(t, "fail", preview["data"].(map[string]any)["verdict"])

			rule := answer(t, h, http.MethodPost, "/rules", `{"name":"r","labels":{"team":"ops"},`+definition+`}`, "RuleResponse", http.StatusCreated)
			id, _ := rule["data"].(map[string]any)["id"].(string)
			evaluated := answer(t, h, http.MethodPost, "/rules/"+id+"/evaluate", `{}`, "CaptureResponse", http.StatusOK)
			require.Equal(t, "fail", evaluated["data"].(map[string]any)["verdict"])

			items(t, answer(t, h, http.MethodGet, "/rules", "", "RulesCursorResponse", http.StatusOK))
			items(t, answer(t, h, http.MethodGet, "/rules/"+id+"/captures", "", "CapturesCursorResponse", http.StatusOK))
			items(t, answer(t, h, http.MethodGet, "/rules/"+id+"/timeline", "", "RuleActivitiesCursorResponse", http.StatusOK))
			alerts := items(t, answer(t, h, http.MethodGet, "/alerts", "", "AlertsCursorResponse", http.StatusOK))
			alertID, _ := alerts[0].(map[string]any)["id"].(string)

			// A checked resolution that passes is a capture of its own.
			if kind == "balance_equation" {
				require.Equal(t, http.StatusOK, do(t, h, http.MethodPatch, "/rules/"+id, `{"templateSpec":{`+sources+
					`,"terms":[{"source":"sub","coefficient":1},{"source":"control","coefficient":-2}]}}`).Code)
				require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/alerts/"+alertID+"/resolve", `{"note":"booked"}`).Code)
				captures := items(t, answer(t, h, http.MethodGet, "/rules/"+id+"/captures", "", "CapturesCursorResponse", http.StatusOK))
				require.Equal(t, "resolve", captures[0].(map[string]any)["trigger"])
				items(t, answer(t, h, http.MethodGet, "/rules/"+id+"/timeline", "", "RuleActivitiesCursorResponse", http.StatusOK))
			}
			items(t, answer(t, h, http.MethodGet, "/alerts/"+alertID+"/events", "", "AlertEventsCursorResponse", http.StatusOK))
		})
	}
}

// TestACaptureOnManyAssetsMatchesTheShippedContract: a rule on more assets than
// a capture holds in full answers the result and the gap of each one.
func TestACaptureOnManyAssetsMatchesTheShippedContract(t *testing.T) {
	t.Parallel()
	c := loadSchemas(t)
	h, l := memstateRouter(t)
	assets := []string{"USD/2"}
	for i := range 60 {
		assets = append(assets, fmt.Sprintf("A%c%c/2", 'A'+i/26, 'A'+i%26))
	}
	l.setAssets(assets)
	created := do(t, h, http.MethodPost, "/rules", `{"name":"all","templateKind":"balance_equation","templateSpec":{
		"sources":[{"id":"sub","ledger":"sub","query":{"$match":{"address":"a"}},"asset":"*"},{"id":"control","ledger":"control","query":{"$match":{"address":"a"}},"asset":"*"}],
		"terms":[{"source":"sub","coefficient":1},{"source":"control","coefficient":-1}]}}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)

	rec := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	c.check(t, "CaptureResponse", map[string]any{"$ref": "#/components/schemas/CaptureResponse"}, out)
	evidence, _ := out["data"].(map[string]any)["evidence"].(map[string]any)
	require.Equal(t, true, evidence["evidenceTruncated"])
	outcomes, _ := evidence["outcomes"].([]any)
	require.Len(t, outcomes, 61)
	require.Equal(t, map[string]any{"fingerprint": "asset:AAA/2", "passed": false, "amount": "50"}, outcomes[0])
}

// TestErrorCapturesMatchTheShippedContract: an evaluation that cannot read
// answers the error alone, and one that finds more alerts than the rule allows
// answers the error and what it found, as the captures list does.
func TestErrorCapturesMatchTheShippedContract(t *testing.T) {
	t.Parallel()
	c := loadSchemas(t)
	const definition = `"name":"batches","templateKind":"account_differences","templateSpec":{
		"accounts":{"id":"batches","ledger":"sub","query":{"$match":{"address":"batch:*"}},"asset":"USD/2"},"limit":{"max":"0"},"alertPer":"account",`
	for name, tc := range map[string]struct {
		limits, stage string
		found         bool
	}{
		"more accounts than the budget":    {`"maxAccountsScanned":1}`, "read", false},
		"more alerts than the rule allows": {`"maxAlerts":1}`, "commit", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, l := memstateRouter(t)
			l.hold(
				engine.Holding{Address: "batch:a", Input: big.NewInt(100), Output: new(big.Int)},
				engine.Holding{Address: "batch:b", Input: big.NewInt(70), Output: new(big.Int)},
			)
			created := do(t, h, http.MethodPost, "/rules", `{`+definition+tc.limits+`}`)
			require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
			var rule sharedapi.BaseResponse[ruleResponse]
			sharedapi.Decode(t, created.Body, &rule)
			path := "/rules/" + rule.Data.ID

			for _, answer := range []struct{ method, path, schema string }{
				{http.MethodPost, path + "/evaluate", "CaptureResponse"},
				{http.MethodGet, path + "/captures", "CapturesCursorResponse"},
			} {
				rec := do(t, h, answer.method, answer.path, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				var out map[string]any
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
				c.check(t, answer.schema, map[string]any{"$ref": "#/components/schemas/" + answer.schema}, out)
				capture, ok := out["data"].(map[string]any)
				if !ok {
					capture = out["cursor"].(map[string]any)["data"].([]any)[0].(map[string]any)
				}
				require.Equal(t, "error", capture["verdict"])
				require.Equal(t, tc.stage, capture["failedStage"])
				require.NotEmpty(t, capture["error"])
				_, found := capture["evidence"].([]any)
				require.Equal(t, tc.found, found, "%s: %v", answer.path, capture["evidence"])
			}
		})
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

// TestARepeatOnAnAcceptedAlertIsNotAReopen: an accepted alert reads as
// RESOLVED, and a failure its acceptance covers keeps it accepted, so the
// event is an occurrence. Only the failure that opens it again is a reopen. A
// failure that reports the same gap again sends no event.
func TestARepeatOnAnAcceptedAlertIsNotAReopen(t *testing.T) {
	t.Parallel()
	h, ledgers := memstateRouter(t)

	created := do(t, h, http.MethodPost, "/rules", parityRule)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	evaluate := func() {
		t.Helper()
		require.Equal(t, http.StatusOK, do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", `{}`).Code)
	}
	evaluate()
	var alerts struct {
		Cursor struct {
			Data []alertResponse `json:"data"`
		} `json:"cursor"`
	}
	require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &alerts))
	require.Len(t, alerts.Cursor.Data, 1)
	id := alerts.Cursor.Data[0].ID
	newest := func() alertEventResponse {
		t.Helper()
		var events struct {
			Cursor struct {
				Data []alertEventResponse `json:"data"`
			} `json:"cursor"`
		}
		require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts/"+id+"/events", "").Body.Bytes(), &events))
		require.NotEmpty(t, events.Cursor.Data)
		return events.Cursor.Data[0]
	}

	expires := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	rec := do(t, h, http.MethodPost, "/alerts/"+id+"/accept", `{"note":"known lag","expiresAt":"`+expires+`","limit":"80"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	evaluate()
	require.Equal(t, "accept", newest().Type, "the same gap again: nothing moved, no event")

	ledgers.set("sub", 120)
	evaluate()
	repeat := newest()
	require.Equal(t, "fail", repeat.Type)
	require.Equal(t, "ACCEPTED", *repeat.PrevStatus)
	require.Equal(t, "ACCEPTED", repeat.NewStatus)
	require.False(t, repeat.IsReopen, "the acceptance still holds")

	ledgers.set("sub", 500)
	evaluate()
	reopen := newest()
	require.Equal(t, "ACCEPTED", *reopen.PrevStatus)
	require.Equal(t, "OPEN", reopen.NewStatus)
	require.True(t, reopen.IsReopen, "the gap left the acceptance")
}

// TestTooManyAlertsSaysHowMany: evaluation.failed says how many alerts the
// evaluation would have opened, and a later run updates it.
func TestTooManyAlertsSaysHowMany(t *testing.T) {
	t.Parallel()
	contract := loadSchemas(t)
	h, ledgers := memstateRouter(t)
	currencies := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("C%c%c/2", 'A'+i/26, 'A'+i%26)
		}
		return out
	}

	created := do(t, h, http.MethodPost, "/rules", strings.ReplaceAll(parityRule, `"asset":"USD/2"`, `"asset":"*"`))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var rule sharedapi.BaseResponse[ruleResponse]
	sharedapi.Decode(t, created.Body, &rule)
	evaluate := func() {
		t.Helper()
		rec := do(t, h, http.MethodPost, "/rules/"+rule.Data.ID+"/evaluate", `{}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	alerts := func() []any {
		t.Helper()
		var body map[string]any
		require.NoError(t, json.Unmarshal(do(t, h, http.MethodGet, "/alerts", "").Body.Bytes(), &body))
		contract.check(t, "GET AlertsCursorResponse", contract.schemas["AlertsCursorResponse"], body)
		return body["cursor"].(map[string]any)["data"].([]any)
	}

	for _, planned := range []int{201, 230} { // the second is an occurrence
		ledgers.setAssets(currencies(planned))
		evaluate()
		found := alerts()
		require.Len(t, found, 1, "no data alert opened")
		alert := found[0].(map[string]any)
		require.Equal(t, "evaluation.failed", alert["fingerprint"])
		require.Equal(t, fmt.Sprintf("too many alerts to open: %d, the maximum is 200 per evaluation", planned), alert["error"])
	}

	ledgers.setAssets(currencies(1))
	evaluate()
	found := alerts()
	require.Len(t, found, 1)
	require.NotContains(t, found[0], "error", "a data alert has none")
}

// TestShippedContractHasNoStrayKey catches a description cut at its comma: in a
// YAML flow map, what follows the comma becomes a key with no value.
func TestShippedContractHasNoStrayKey(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(shippedContract)
	require.NoError(t, err)
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle != 0 {
			for i := 0; i < len(n.Content); i += 2 {
				require.NotEqual(t, "!!null", n.Content[i+1].Tag, "line %d: key %q has no value", n.Content[i].Line, n.Content[i].Value)
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
}
