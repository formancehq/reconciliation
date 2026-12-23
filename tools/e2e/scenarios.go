package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

type rules struct {
	eq, rate, cons, cov, bounds string // rule IDs
	eqSpec                      map[string]any
}

func src(id, ledger, addr, asset string) map[string]any {
	return map[string]any{"id": id, "ledger": ledger, "query": map[string]any{"$match": map[string]any{"address": addr}}, "asset": asset}
}

func createRule(name string, body map[string]any) string {
	r := call("POST", "/rules", body)
	if !status("create "+name, r, 201) {
		return ""
	}
	check("create "+name+": ETag is the quoted version", r.Header.Get("ETag") == `"`+r.s("version")+`"`, "ETag %q, version %q", r.Header.Get("ETag"), r.s("version"))
	check("create "+name+": no liveness before a run", get(r.JSON, "lastEvaluatedAt") == nil && get(r.JSON, "lastVerdict") == nil, "%s", trunc(r.Raw))
	return r.s("id")
}

func evaluate(name, id string, wantVerdict string) resp {
	r := call("POST", "/rules/"+id+"/evaluate", nil)
	if status("evaluate "+name, r, 200) {
		check("evaluate "+name+": verdict "+wantVerdict, r.s("verdict") == wantVerdict, "verdict %s: %s", r.s("verdict"), trunc(r.Raw))
	}
	return r
}

// evaluateUntil re-runs an evaluation until the Ledger's reads show the
// seeding (they trail the writes by a little).
func evaluateUntil(name, id, want string) resp {
	var r resp
	for range 40 {
		r = call("POST", "/rules/"+id+"/evaluate", nil)
		if r.s("verdict") == want {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if status("evaluate "+name, r, 200) {
		check("evaluate "+name+": verdict "+want, r.s("verdict") == want, "verdict %s: %s", r.s("verdict"), trunc(r.Raw))
	}
	return r
}

func alertsOf(ruleID, extra string) []map[string]any {
	f := `{"$match":{"ruleID":"` + ruleID + `"}}`
	if extra != "" {
		f = `{"$and":[{"$match":{"ruleID":"` + ruleID + `"}},` + extra + `]}`
	}
	var out []map[string]any
	path := "/alerts?pageSize=100&query=" + q(f)
	for {
		r := call("GET", path, nil)
		if r.Status != 200 {
			check("list alerts of "+ruleID, false, "%d %s", r.Status, trunc(r.Raw))
			return nil
		}
		out = append(out, data(r)...)
		next, _ := get(r.JSON, "cursor", "next").(string)
		if next == "" {
			return out
		}
		path = "/alerts?cursor=" + q(next)
	}
}

func scenarioRules(s *seed) rules {
	var out rules
	if !phase("create one rule per template, preview first") {
		return out
	}
	out.eqSpec = map[string]any{
		"sources": []any{src("held", s.data, "held:main", "USD/2"), src("owed", s.data, "owed:main", "USD/2")},
		"terms":   []any{map[string]any{"source": "held", "coefficient": 1}, map[string]any{"source": "owed", "coefficient": -1}},
	}
	waitPreview("balance_equation", out.eqSpec, "PASS")
	p := call("POST", "/rules/preview", map[string]any{"templateKind": "balance_equation", "templateSpec": out.eqSpec})
	status("preview balance_equation", p, 200)
	check("preview has evidence, pit, startedAt, endedAt", get(p.JSON, "evidence") != nil && get(p.JSON, "pit") != nil && get(p.JSON, "startedAt") != nil && get(p.JSON, "endedAt") != nil, "%s", trunc(p.Raw))
	bad := call("POST", "/rules/preview", map[string]any{"templateKind": "balance_equation", "templateSpec": map[string]any{
		"sources": []any{src("held", "e2e-missing-ledger", "held:main", "USD/2"), src("owed", s.data, "owed:main", "USD/2")},
		"terms":   []any{map[string]any{"source": "held", "coefficient": 1}, map[string]any{"source": "owed", "coefficient": -1}},
	}})
	errCode("preview on a missing data ledger", bad, 400, "VALIDATION")
	check("preview on a missing data ledger names the ledger", strings.Contains(string(bad.Raw), "e2e-missing-ledger"), "%s", trunc(bad.Raw))
	empty := call("POST", "/rules/preview", map[string]any{"templateKind": "balance_equation", "templateSpec": map[string]any{
		"sources": []any{map[string]any{"id": "held", "ledger": s.data, "query": map[string]any{}, "asset": "USD/2"}, src("owed", s.data, "owed:main", "USD/2")},
		"terms":   []any{map[string]any{"source": "held", "coefficient": 1}, map[string]any{"source": "owed", "coefficient": -1}},
	}})
	errCode("preview with an empty query", empty, 400, "VALIDATION")

	out.eq = createRule("balance_equation", map[string]any{
		"name": "held equals owed", "templateKind": "balance_equation", "templateSpec": out.eqSpec,
		"severity": "high", "labels": map[string]any{"team": "treasury"},
	})
	out.rate = createRule("exchange_rate_bounds", map[string]any{
		"name": "eur-usd band", "templateKind": "exchange_rate_bounds", "templateSpec": map[string]any{
			"sources":    []any{src("eur", s.data, "pos:eur", "EUR/2"), src("usd", s.data, "val:usd", "USD/2")},
			"baseSource": "eur", "quoteSource": "usd", "rate": map[string]any{"target": "1.10", "toleranceBps": 25},
		},
	})
	out.cons = createRule("source_consensus", map[string]any{
		"name": "subledger vs bank", "templateKind": "source_consensus", "templateSpec": map[string]any{
			"sources": []any{src("subledger", s.data, "cons:main", "USD/2"),
				map[string]any{"id": "bank", "kind": "account_metadata", "ledger": s.bank, "query": map[string]any{"$match": map[string]any{"address": "statement:closing"}}, "metadataKey": "closingBalance", "asset": "USD/2"}},
			"tolerances": map[string]any{"USD/2": "100"},
		},
	})
	out.cov = createRule("coverage_ratio_bounds", map[string]any{
		"name": "coverage", "templateKind": "coverage_ratio_bounds", "templateSpec": map[string]any{
			"sources":          []any{src("assets", s.data, "cov:assets", "USD/2"), src("liab", s.data, "cov:liab", "USD/2")},
			"numeratorTerms":   []any{map[string]any{"source": "assets", "coefficient": 1}},
			"denominatorTerms": []any{map[string]any{"source": "liab", "coefficient": 1}},
			"ratio":            map[string]any{"min": "1.00", "max": "1.20"},
		},
	})
	out.bounds = createRule("balance_bounds", map[string]any{
		"name": "bounds every minute", "templateKind": "balance_bounds", "periodType": "daily",
		"schedule": map[string]any{"kind": "cron", "expr": "* * * * *"},
		"templateSpec": map[string]any{
			"source": map[string]any{"id": "main", "ledger": s.data, "query": map[string]any{"$match": map[string]any{"address": "bounds:main"}}, "asset": "USD/2"},
			"bounds": map[string]any{"USD/2": map[string]any{"min": "0", "max": "5000"}},
		},
	})

	g := call("GET", "/rules/"+out.eq, nil)
	status("get the rule", g, 200)
	check("get: labels kept", get(g.JSON, "labels", "team") == "treasury", "%s", trunc(g.Raw))
	check("get: severity kept", g.s("severity") == "high", "%s", g.s("severity"))
	check("get: periodType defaults to continuous", g.s("periodType") == "continuous", "%s", g.s("periodType"))
	check("get: enabled by default", g.s("enabled") == "true", "%s", g.s("enabled"))

	for name, id := range map[string]string{"exchange_rate_bounds": out.rate, "source_consensus": out.cons, "coverage_ratio_bounds": out.cov, "balance_bounds": out.bounds} {
		evaluateUntil(name, id, "pass")
	}
	// Each template fails as the books move.
	s.send("val:usd", "USD/2", 500, "")
	evaluateUntil("exchange_rate_bounds after a revaluation", out.rate, "fail")
	s.closing(2300)
	evaluateUntil("source_consensus past its tolerance", out.cons, "fail")
	s.closing(2450)
	evaluateUntil("source_consensus within its tolerance", out.cons, "pass")
	s.send("cov:liab", "USD/2", 200, "")
	evaluateUntil("coverage_ratio_bounds under its floor", out.cov, "fail")
	for _, id := range []string{out.rate, out.cov} {
		as := alertsOf(id, "")
		check("a failing rule has one open alert", len(as) == 1 && as[0]["status"] == "OPEN", "%v", as)
	}
	return out
}

func alertOf(ruleID string) map[string]any {
	as := alertsOf(ruleID, "")
	if len(as) != 1 {
		check("one active alert on "+ruleID, false, "got %d", len(as))
		return nil
	}
	return as[0]
}

func getAlert(id string) resp { return call("GET", "/alerts/"+id, nil) }

// refs counts the transaction references of an alert's resolution.
func refs(r resp) int {
	l, _ := get(r.JSON, "resolution", "transactionRefs").([]any)
	return len(l)
}

func scenarioLifecycle(s *seed, r rules) {
	if r.eq == "" || !phase("alert lifecycle on a continuous rule") {
		return
	}
	evaluateUntil("pass first", r.eq, "pass")
	check("no alert on a pass", len(alertsOf(r.eq, "")) == 0, "")
	rl := call("GET", "/rules/"+r.eq, nil)
	check("rule liveness after a run", rl.s("lastVerdict") == "pass" && get(rl.JSON, "lastEvaluatedAt") != nil && get(rl.JSON, "lastEvaluationID") != nil, "%s", trunc(rl.Raw))

	s.send("held:main", "USD/2", 50, "")
	ev := evaluateUntil("a break opens an alert", r.eq, "fail")
	check("the capture is notable with one transition", ev.s("notable") == "true" && ev.s("transitionCount") == "1", "%s", trunc(ev.Raw))
	a := alertOf(r.eq)
	if a == nil {
		return
	}
	id := a["id"].(string)
	check("alert OPEN, fingerprint asset:USD/2, period continuous", a["status"] == "OPEN" && a["fingerprint"] == "asset:USD/2" && a["periodID"] == "continuous", "%v", a)
	check("alert carries the rule's severity and labels", a["severity"] == "high" && get(a, "labels", "team") == "treasury", "%v", a)
	check("alert names the evaluation that opened it", a["lastEvaluationID"] == ev.s("evaluationID"), "%v vs %s", a["lastEvaluationID"], ev.s("evaluationID"))
	g := getAlert(id)
	v1 := g.s("version")
	check("GET alert ETag", g.Header.Get("ETag") == `"`+v1+`"`, "%q vs %q", g.Header.Get("ETag"), v1)

	ev2 := evaluate("a repeat failure", r.eq, "fail")
	check("a repeat is not notable", ev2.s("notable") == "false", "%s", trunc(ev2.Raw))
	check("an unchanged repeat records no occurrence", ev2.s("occurrencesUnchanged") == "1", "%s", trunc(ev2.Raw))
	g = getAlert(id)
	check("unchanged: count 1, version unchanged", g.s("occurrenceCount") == "1" && g.s("version") == v1, "count %s version %s (was %s)", g.s("occurrenceCount"), g.s("version"), v1)

	s.send("held:main", "USD/2", 1, "")
	evaluateUntil("the gap moves", r.eq, "fail")
	g = getAlert(id)
	v2 := g.s("version")
	check("a gap that moved: count 2, a new version", g.s("occurrenceCount") == "2" && v2 != v1, "count %s version %s (was %s)", g.s("occurrenceCount"), v2, v1)
	errCode("ack on the gap read before it moved", call("POST", "/alerts/"+id+"/ack", map[string]any{"note": "x"}, "If-Match", `"`+v1+`"`), 409, "CONFLICT")
	errCode("ack with by", call("POST", "/alerts/"+id+"/ack", map[string]any{"by": "me"}), 400, "VALIDATION")
	ack := call("POST", "/alerts/"+id+"/ack", map[string]any{"note": "looking"}, "If-Match", `"`+v2+`"`)
	if status("ack", ack, 200) {
		check("ack: ACKNOWLEDGED, actor anonymous", ack.s("status") == "ACKNOWLEDGED" && fmt.Sprint(get(ack.JSON, "ack", "actor", "source")) == "anonymous", "%s", trunc(ack.Raw))
		check("ack: ETag moves", ack.Header.Get("ETag") != `"`+v2+`"`, "%s", ack.Header.Get("ETag"))
	}
	errCode("ack twice", call("POST", "/alerts/"+id+"/ack", map[string]any{}), 409, "INVALID_TRANSITION")

	errCode("snooze in the past", call("POST", "/alerts/"+id+"/snooze", map[string]any{"until": time.Now().Add(-time.Hour).Format(time.RFC3339)}), 400, "VALIDATION")
	sn := call("POST", "/alerts/"+id+"/snooze", map[string]any{"until": time.Now().Add(time.Hour).Format(time.RFC3339), "note": "migration"})
	if status("snooze", sn, 200) {
		check("snooze: window present, status kept", get(sn.JSON, "snooze") != nil && sn.s("status") == "ACKNOWLEDGED", "%s", trunc(sn.Raw))
	}
	un := call("POST", "/alerts/"+id+"/unsnooze", nil)
	if status("unsnooze", un, 200) {
		check("unsnooze clears the window", get(un.JSON, "snooze") == nil, "%s", trunc(un.Raw))
	}
	before := call("GET", "/alerts/"+id+"/events?pageSize=100", nil)
	un2 := call("POST", "/alerts/"+id+"/unsnooze", map[string]any{})
	status("unsnooze when not snoozed", un2, 200)
	after := call("GET", "/alerts/"+id+"/events?pageSize=100", nil)
	check("unsnooze when not snoozed writes no event", len(data(before)) == len(data(after)), "%d then %d", len(data(before)), len(data(after)))

	errCode("resolve while the gap is still there", call("POST", "/alerts/"+id+"/resolve", map[string]any{"note": "fixed?"}), 409, "INVALID_TRANSITION")
	refused := call("GET", "/rules/"+r.eq+"/captures?pageSize=1", nil)
	if status("captures after a refused resolution", refused, 200) && len(data(refused)) == 1 {
		check("the refused resolution left a failed capture with trigger resolve", data(refused)[0]["trigger"] == "resolve" && data(refused)[0]["verdict"] == "fail", "%v", data(refused)[0])
	}
	oldTx := uint64(1)
	fix := s.send("owed:main", "USD/2", 51, "fix-"+id[:8])
	errCode("resolve citing a transaction older than the episode", call("POST", "/alerts/"+id+"/resolve", map[string]any{
		"transactionRefs": []any{map[string]any{"ledger": s.data, "transactionID": oldTx}}}), 409, "TRANSACTION_REF_MISMATCH")
	errCode("resolve citing a ledger the rule does not read", call("POST", "/alerts/"+id+"/resolve", map[string]any{
		"transactionRefs": []any{map[string]any{"ledger": s.bank, "transactionID": fix}}}), 409, "TRANSACTION_REF_MISMATCH")
	errCode("resolve with a string reference", call("POST", "/alerts/"+id+"/resolve", map[string]any{"transactionRefs": []any{"main#1"}}), 400, "VALIDATION")
	var res resp
	for range 40 { // the fix must be visible to the check
		res = call("POST", "/alerts/"+id+"/resolve", map[string]any{"note": "booked",
			"transactionRefs": []any{map[string]any{"ledger": s.data, "transactionID": fix}, map[string]any{"ledger": s.data, "reference": "fix-" + id[:8]}}})
		if res.Status != 409 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if status("resolve after the booking", res, 200) {
		check("resolved fixed_by_booking with both references", res.s("status") == "RESOLVED" && res.s("resolution", "kind") == "fixed_by_booking" &&
			refs(res) == 2, "%s", trunc(res.Raw))
	}
	caps := call("GET", "/rules/"+r.eq+"/captures?pageSize=1", nil)
	if status("captures", caps, 200) && len(data(caps)) == 1 {
		check("the checked resolution wrote a capture with trigger resolve", data(caps)[0]["trigger"] == "resolve", "%v", data(caps)[0])
	}

	s.send("held:main", "USD/2", 30, "")
	evaluateUntil("a new break reopens", r.eq, "fail")
	g = getAlert(id)
	check("reopened in place: same id, OPEN", g.s("status") == "OPEN" && g.s("id") == id, "%s", trunc(g.Raw))
	evs := call("GET", "/alerts/"+id+"/events?pageSize=1", nil)
	if len(data(evs)) == 1 {
		check("the newest event is the reopen", data(evs)[0]["isReopen"] == true, "%v", data(evs)[0])
	}

	refusedKey := fmt.Sprintf("e2e-refused-%d", time.Now().UnixNano())
	for _, name := range []string{"resolve while the gap is there, with a key", "the same request again"} {
		res := call("POST", "/alerts/"+id+"/resolve", map[string]any{"note": "booked"}, "Idempotency-Key", refusedKey)
		errCode(name, res, 409, "INVALID_TRANSITION")
		check(name+": it ran", res.Header.Get("Idempotent-Replay") == "", "%q", res.Header.Get("Idempotent-Replay"))
	}
	errCode("accept without a note", call("POST", "/alerts/"+id+"/accept", map[string]any{"expiresAt": time.Now().Add(24 * time.Hour).Format(time.RFC3339)}), 400, "VALIDATION")
	errCode("accept on a continuous rule without expiresAt", call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "lag"}), 400, "VALIDATION")
	errCode("accept past 90 days", call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "lag", "expiresAt": time.Now().Add(91 * 24 * time.Hour).Format(time.RFC3339)}), 400, "VALIDATION")
	errCode("accept with limit and marginBps", call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "lag", "limit": "100", "marginBps": 10, "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)}), 400, "VALIDATION")
	acc := call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "settlement lag", "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)})
	if status("accept exact", acc, 200) {
		check("accepted: RESOLVED accepted_by_business, amount 3000", acc.s("status") == "RESOLVED" && acc.s("resolution", "kind") == "accepted_by_business" &&
			acc.s("resolution", "acceptedAmount") == "30", "%s", trunc(acc.Raw))
	}
	byRule := `{"$match":{"ruleID":"` + r.eq + `"}}`
	listed := func(filter string) string {
		var ids []string
		for _, a := range data(call("GET", "/alerts?query="+q(filter), nil)) {
			ids = append(ids, fmt.Sprint(get(a, "id")))
		}
		return strings.Join(ids, ",")
	}
	check("the accepted filter lists the acceptance", listed(`{"$and":[`+byRule+`,{"$match":{"accepted":true}}]}`) == id, "")
	check("accepted=false leaves it out of the resolved", !strings.Contains(listed(`{"$and":[`+byRule+`,{"$match":{"accepted":false}},{"$match":{"status":"RESOLVED"}}]}`), id), "")
	evaluate("the same gap while accepted", r.eq, "fail")
	g = getAlert(id)
	check("an accepted alert stays accepted on the same amount", g.s("resolution", "kind") == "accepted_by_business", "%s", trunc(g.Raw))
	s.send("held:main", "USD/2", 1, "")
	evaluateUntil("a larger gap", r.eq, "fail")
	g = getAlert(id)
	check("exact acceptance reopens on another amount", g.s("status") == "OPEN", "%s", trunc(g.Raw))
	evs = call("GET", "/alerts/"+id+"/events?pageSize=1", nil)
	if len(data(evs)) == 1 {
		check("reopen reason amount_changed", get(data(evs)[0], "payload", "reason") == "amount_changed", "%v", data(evs)[0])
	}

	up := call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "lag", "marginBps": 5000, "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)})
	if status("accept up_to with a margin", up, 200) {
		check("up_to: mode, margin and amount kept", up.s("resolution", "acceptMode") == "up_to" && up.s("resolution", "acceptMarginBps") == "5000" && up.s("resolution", "acceptedAmount") == "31", "%s", trunc(up.Raw))
	}
	s.send("held:main", "USD/2", 10, "") // 41 <= 31 * 1.5 = 46.5
	evaluateUntil("a gap within the ceiling", r.eq, "fail")
	g = getAlert(id)
	check("up_to holds within the ceiling", g.s("resolution", "kind") == "accepted_by_business", "%s", trunc(g.Raw))
	s.send("held:main", "USD/2", 10, "") // 51 > 46
	evaluateUntil("a gap past the ceiling", r.eq, "fail")
	g = getAlert(id)
	check("up_to reopens past the ceiling", g.s("status") == "OPEN", "%s", trunc(g.Raw))

	status("accept up to a limit", call("POST", "/alerts/"+id+"/accept", map[string]any{"note": "lag", "limit": "100", "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)}), 200)
	tolerant := maps.Clone(r.eqSpec)
	tolerant["tolerances"] = map[string]any{"USD/2": "10"}
	status("PATCH what the rule checks", call("PATCH", "/rules/"+r.eq, map[string]any{"templateSpec": tolerant}), 200)
	evaluateUntil("the accepted gap under another tolerance", r.eq, "fail")
	g = getAlert(id)
	check("an acceptance ends when the rule checks something else", g.s("status") == "OPEN", "%s", trunc(g.Raw))
	evs = call("GET", "/alerts/"+id+"/events?pageSize=1", nil)
	check("reopen reason rule_changed", len(data(evs)) == 1 && get(data(evs)[0], "payload", "reason") == "rule_changed", "%s", trunc(evs.Raw))
	status("PATCH the check back", call("PATCH", "/rules/"+r.eq, map[string]any{"templateSpec": r.eqSpec}), 200)

	s.send("owed:main", "USD/2", 51, "")
	evaluateUntil("the books balance again", r.eq, "pass")
	g = getAlert(id)
	check("a pass auto-resolves", g.s("status") == "RESOLVED" && g.s("resolution", "kind") == "auto", "%s", trunc(g.Raw))
	errCode("ack a resolved alert", call("POST", "/alerts/"+id+"/ack", map[string]any{}), 409, "INVALID_TRANSITION")
	errCode("snooze a resolved alert", call("POST", "/alerts/"+id+"/snooze", map[string]any{"until": time.Now().Add(time.Hour).Format(time.RFC3339)}), 409, "INVALID_TRANSITION")

	all := call("GET", "/alerts/"+id+"/events?pageSize=100", nil)
	changes := call("GET", "/alerts/"+id+"/events?pageSize=100&view=changes", nil)
	check("view=changes hides the occurrences", len(data(changes)) < len(data(all)), "%d of %d", len(data(changes)), len(data(all)))
	for _, e := range data(changes) {
		if get(e, "payload", "action") == "alert.occurred" {
			check("no occurrence on view=changes", false, "%v", e)
		}
	}
	types := map[string]int{}
	for _, e := range data(all) {
		types[e["type"].(string)]++
	}
	for _, t := range []string{"fail", "ack", "snooze", "unsnooze", "resolve", "accept", "pass"} {
		check("alert events include "+t, types[t] > 0, "%v", types)
	}
	rs := call("GET", "/alerts?query="+q(`{"$and":[{"$match":{"ruleID":"`+r.eq+`"}},{"$match":{"status":"RESOLVED"}}]}`), nil)
	check("status RESOLVED lists the resolved alert", status("list resolved", rs, 200) && len(data(rs)) == 1, "%s", trunc(rs.Raw))
}

func scenarioRuleEdits(s *seed, r rules) {
	if r.eq == "" || !phase("rule edits") {
		return
	}
	g := call("GET", "/rules/"+r.eq, nil)
	v := g.s("version")
	rev := g.s("revision")
	errCode("PATCH with a stale If-Match", call("PATCH", "/rules/"+r.eq, map[string]any{"name": "x"}, "If-Match", `"999"`), 409, "CONFLICT")
	errCode("PATCH periodType", call("PATCH", "/rules/"+r.eq, map[string]any{"periodType": "daily"}), 400, "VALIDATION")
	errCode("PATCH an empty name", call("PATCH", "/rules/"+r.eq, map[string]any{"name": ""}), 400, "VALIDATION")
	errCode("PATCH a cron that never fires", call("PATCH", "/rules/"+r.eq, map[string]any{"schedule": map[string]any{"kind": "cron", "expr": "0 0 30 2 *"}}), 400, "VALIDATION")
	errCode("PATCH @every", call("PATCH", "/rules/"+r.eq, map[string]any{"schedule": map[string]any{"kind": "cron", "expr": "@every 1s"}}), 400, "VALIDATION")
	errCode("PATCH an invalid spec", call("PATCH", "/rules/"+r.eq, map[string]any{"templateSpec": map[string]any{"sources": []any{}}}), 400, "VALIDATION")
	errCode("PATCH a spec on a missing ledger", call("PATCH", "/rules/"+r.eq, map[string]any{"templateSpec": map[string]any{
		"sources": []any{src("held", "e2e-nope", "held:main", "USD/2"), src("owed", s.data, "owed:main", "USD/2")},
		"terms":   []any{map[string]any{"source": "held", "coefficient": 1}, map[string]any{"source": "owed", "coefficient": -1}},
	}}), 400, "VALIDATION")
	same := call("PATCH", "/rules/"+r.eq, map[string]any{"name": g.s("name")}, "If-Match", `"`+v+`"`)
	if status("no-op PATCH", same, 200) {
		check("a no-op PATCH keeps the version", same.s("version") == v, "%s vs %s", same.s("version"), v)
	}
	spec := map[string]any{}
	for k, x := range r.eqSpec {
		spec[k] = x
	}
	spec["tolerances"] = map[string]any{"USD/2": "100"}
	p := call("PATCH", "/rules/"+r.eq, map[string]any{"name": "held equals owed, 1 USD tolerance", "templateSpec": spec,
		"labels": map[string]any{"team": "ops"}, "schedule": map[string]any{"kind": "cron", "expr": "0 6 * * *", "tz": "Europe/Paris"}}, "If-Match", `"`+v+`"`)
	if status("PATCH name, spec, labels and schedule", p, 200) {
		check("PATCH: new version, new revision", p.s("version") != v && p.s("revision") != rev, "%s", trunc(p.Raw))
		check("PATCH: tolerances, labels and schedule kept", get(p.JSON, "templateSpec", "tolerances", "USD/2") == "100" && get(p.JSON, "labels", "team") == "ops" &&
			get(p.JSON, "schedule", "tz") == "Europe/Paris", "%s", trunc(p.Raw))
	}
	off := call("PATCH", "/rules/"+r.eq, map[string]any{"enabled": false})
	status("turn the rule off", off, 200)
	errCode("evaluate a rule that is off", call("POST", "/rules/"+r.eq+"/evaluate", nil), 409, "INVALID_TRANSITION")
	status("turn it back on", call("PATCH", "/rules/"+r.eq, map[string]any{"enabled": true, "schedule": map[string]any{"kind": "on_demand"}}), 200)
	s.send("held:main", "USD/2", 99, "")
	evaluateUntil("a gap within the new tolerance passes", r.eq, "pass")
	s.send("held:main", "USD/2", 2, "")
	evaluateUntil("past the tolerance fails", r.eq, "fail")
	s.send("owed:main", "USD/2", 101, "")
	evaluateUntil("balanced again", r.eq, "pass")

	tl := call("GET", "/rules/"+r.eq+"/timeline?category=rule&pageSize=100", nil)
	if status("timeline of rule changes", tl, 200) {
		kinds := map[string]int{}
		for _, e := range data(tl) {
			kinds[e["kind"].(string)]++
		}
		check("timeline: one created, the updates", kinds["rule.created"] == 1 && kinds["rule.updated"] == 5, "%v", kinds)
		var toggles int
		for _, e := range data(tl) {
			if get(e, "payload", "toggle") != nil {
				toggles++
			}
		}
		fmt.Printf("  (timeline: %d rule.updated payloads carry the toggle field)\n", toggles)
	}
}

func scenarioLists(r rules) {
	if r.eq == "" || !phase("lists, filters, cursors") {
		return
	}
	all := call("GET", "/rules/"+r.eq+"/captures?pageSize=100", nil)
	status("captures", all, 200)
	n := len(data(all))
	check("captures newest first", n > 3, "%d captures", n)
	var seen []string
	cur := ""
	for i := 0; i < 50; i++ {
		path := "/rules/" + r.eq + "/captures?pageSize=2"
		if cur != "" {
			path = "/rules/" + r.eq + "/captures?cursor=" + q(cur)
		}
		pg := call("GET", path, nil)
		if !status("captures page", pg, 200) {
			break
		}
		for _, c := range data(pg) {
			seen = append(seen, fmt.Sprint(c["transactionID"]))
		}
		cur, _ = get(pg.JSON, "cursor", "next").(string)
		if cur == "" {
			check("hasMore false on the last page", get(pg.JSON, "cursor", "hasMore") == false, "%s", trunc(pg.Raw))
			break
		}
	}
	check("paging by 2 reads every capture once", len(seen) == n, "%d vs %d", len(seen), n)
	asc := call("GET", "/rules/"+r.eq+"/captures?pageSize=100&order=asc", nil)
	if status("captures oldest first", asc, 200) && len(data(asc)) == n {
		check("order=asc reverses", fmt.Sprint(data(asc)[0]["transactionID"]) == seen[len(seen)-1], "")
	}
	fails := call("GET", "/rules/"+r.eq+"/captures?pageSize=100&verdict=fail", nil)
	if status("captures verdict=fail", fails, 200) {
		ok := len(data(fails)) > 0
		for _, c := range data(fails) {
			ok = ok && c["verdict"] == "fail"
		}
		check("verdict filter", ok, "%s", trunc(fails.Raw))
	}
	errCode("captures with an unknown verdict", call("GET", "/rules/"+r.eq+"/captures?verdict=bad", nil), 400, "VALIDATION")
	errCode("captures with an inverted range", call("GET", "/rules/"+r.eq+"/captures?afterTransactionID=10&beforeTransactionID=11", nil), 400, "VALIDATION")
	errCode("captures with a bad cursor", call("GET", "/rules/"+r.eq+"/captures?cursor=nope", nil), 400, "VALIDATION")
	// A cursor that decodes, with a position the Ledger cannot read.
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"list":"/rules/` + r.eq + `/captures","pageSize":10,"filters":{},"continue":"nope"}`))
	badCursor := call("GET", "/rules/"+r.eq+"/captures?cursor="+q(forged), nil)
	errCode("captures with a cursor the Ledger refuses", badCursor, 400, "VALIDATION")
	check("the refusal names the cursor", strings.Contains(badCursor.s("errorMessage"), "invalid cursor"), "%s", trunc(badCursor.Raw))
	errCode("alerts with a captures cursor", call("GET", "/alerts?cursor="+q(forged), nil), 400, "VALIDATION")

	chg := call("GET", "/rules/"+r.eq+"/timeline?view=changes&pageSize=100", nil)
	alltl := call("GET", "/rules/"+r.eq+"/timeline?pageSize=100", nil)
	check("timeline view=changes is shorter", status("timeline changes", chg, 200) && len(data(chg)) < len(data(alltl)), "%d vs %d", len(data(chg)), len(data(alltl)))
	errCode("timeline window over 31 days", call("GET", "/rules/"+r.eq+"/timeline?startTime="+q(time.Now().Add(-40*24*time.Hour).Format(time.RFC3339)), nil), 400, "VALIDATION")
	errCode("timeline periodID with category=rule", call("GET", "/rules/"+r.eq+"/timeline?category=rule&periodID=continuous", nil), 400, "VALIDATION")
	win := call("GET", "/rules/"+r.eq+"/timeline?pageSize=100&startTime="+q(time.Now().Add(-time.Hour).Format(time.RFC3339)), nil)
	check("timeline window of the last hour", status("timeline window", win, 200) && len(data(win)) == len(data(alltl)), "%d vs %d", len(data(win)), len(data(alltl)))

	list := call("GET", "/rules?pageSize=2", nil)
	if status("rules page", list, 200) {
		check("rules list carries alert counts", get(data(list)[0], "alerts") != nil, "%s", trunc(list.Raw))
		nxt, _ := get(list.JSON, "cursor", "next").(string)
		pg2 := call("GET", "/rules?cursor="+q(nxt), nil)
		check("rules second page", status("rules page 2", pg2, 200) && len(data(pg2)) > 0, "%s", trunc(pg2.Raw))
		// A rule's ID is a UUIDv7: it grows with the creation time.
		ids := []string{}
		for _, r := range slices.Concat(data(list), data(pg2)) {
			ids = append(ids, fmt.Sprint(r["id"]))
		}
		check("rules newest first across pages", slices.IsSortedFunc(ids, func(a, b string) int { return strings.Compare(b, a) }), "%v", ids)
	}
	big := call("GET", "/rules?pageSize=150", nil)
	check("pageSize 150 reads as 100", status("rules pageSize 150", big, 200) && big.s("cursor", "pageSize") == "100", "%s", big.s("cursor", "pageSize"))
	errCode("pageSize 0", call("GET", "/rules?pageSize=0", nil), 400, "VALIDATION")
	byKind := call("GET", "/rules?query="+q(`{"$match":{"templateKind":"source_consensus"}}`), nil)
	check("rules filtered by templateKind", status("rules by kind", byKind, 200) && len(data(byKind)) == 1 && data(byKind)[0]["id"] == r.cons, "%s", trunc(byKind.Raw))
	errCode("rules filter $or", call("GET", "/rules?query="+q(`{"$or":[{"$match":{"name":"a"}}]}`), nil), 400, "VALIDATION")
	errCode("rules filter lastVerdict", call("GET", "/rules?query="+q(`{"$match":{"lastVerdict":"fail"}}`), nil), 400, "VALIDATION")
	byID := call("GET", "/rules?query="+q(`{"$match":{"id":"`+r.cons+`"}}`), nil)
	check("rules filtered by id", status("rules by id", byID, 200) && len(data(byID)) == 1 && data(byID)[0]["id"] == r.cons, "%s", trunc(byID.Raw))
	errCode("alerts filter ruleId (wrong case)", call("GET", "/alerts?query="+q(`{"$match":{"ruleId":"x"}}`), nil), 400, "VALIDATION")
	errCode("alerts unknown parameter", call("GET", "/alerts?status=OPEN", nil), 400, "VALIDATION")
	body := call("GET", "/alerts", `{"$match":{"ruleID":"`+r.rate+`"}}`)
	check("alerts filter as the GET body", status("alerts by body", body, 200) && len(data(body)) == 1, "%s", trunc(body.Raw))
	sev := call("GET", "/alerts?query="+q(`{"$match":{"severity":"urgent"}}`), nil)
	errCode("alerts unknown severity", sev, 400, "VALIDATION")
}

func scenarioIdempotency(s *seed) {
	if !phase("Idempotency-Key") {
		return
	}
	body := map[string]any{"name": "idem", "templateKind": "balance_bounds", "templateSpec": map[string]any{
		"source": map[string]any{"id": "main", "ledger": s.data, "query": map[string]any{"$match": map[string]any{"address": "bounds:main"}}, "asset": "USD/2"},
		"bounds": map[string]any{"USD/2": map[string]any{"min": "0"}},
	}}
	key := "e2e-" + fmt.Sprint(time.Now().UnixNano())
	a := call("POST", "/rules", body, "Idempotency-Key", key)
	status("create under a key", a, 201)
	b := call("POST", "/rules", `{"templateKind":"balance_bounds","name":"idem","templateSpec":`+mustJSON(body["templateSpec"])+`}`, "Idempotency-Key", key)
	if status("replay with reordered keys", b, 201) {
		check("replay: same rule, Idempotent-Replay", b.s("id") == a.s("id") && b.Header.Get("Idempotent-Replay") == "true", "%s %s", b.s("id"), b.Header.Get("Idempotent-Replay"))
	}
	body["name"] = "idem 2"
	errCode("same key, another body", call("POST", "/rules", body, "Idempotency-Key", key), 409, "IDEMPOTENCY_KEY_REUSED")
	errCode("an empty key", call("POST", "/rules", body, "Idempotency-Key", ""), 400, "VALIDATION")
	errCode("a key of 257 characters", call("POST", "/rules", body, "Idempotency-Key", strings.Repeat("k", 257)), 400, "VALIDATION")

	id := a.s("id")
	k2 := key + "-eval"
	e1 := call("POST", "/rules/"+id+"/evaluate", nil, "Idempotency-Key", k2)
	e2 := call("POST", "/rules/"+id+"/evaluate", nil, "Idempotency-Key", k2)
	check("evaluate replay returns the same capture", e1.Status == 200 && e2.Status == 200 && e1.s("evaluationID") == e2.s("evaluationID") && e2.Header.Get("Idempotent-Replay") == "true", "%s / %s", trunc(e1.Raw), trunc(e2.Raw))

	// Two at once: one writes, the other answers as its replay.
	const races = 20
	replayed := func(r resp) bool { return r.Header.Get("Idempotent-Replay") == "true" }
	for i := range races {
		name, k := fmt.Sprintf("raced %d", i), fmt.Sprintf("%s-race-%d", key, i)
		var wg sync.WaitGroup
		var r1, r2 resp
		wg.Go(func() { r1 = call("PATCH", "/rules/"+id, map[string]any{"name": name}, "Idempotency-Key", k) })
		wg.Go(func() { r2 = call("PATCH", "/rules/"+id, map[string]any{"name": name}, "Idempotency-Key", k) })
		wg.Wait()
		if r1.Status != 200 || r2.Status != 200 || replayed(r1) == replayed(r2) {
			check("concurrent same-key PATCH: both 200, one replay", false, "race %d: %d %v / %d %v: %s", i, r1.Status, replayed(r1), r2.Status, replayed(r2), trunc(r2.Raw))
		}
	}
	tl := call("GET", "/rules/"+id+"/timeline?category=rule&pageSize=100", nil)
	check("each pair of raced PATCHes wrote once", len(data(tl)) == 1+races, "%d rule records", len(data(tl)))

	// Nothing to change: the key is kept by no one, so its retry runs.
	last := map[string]any{"name": fmt.Sprintf("raced %d", races-1)}
	n1 := call("PATCH", "/rules/"+id, last, "Idempotency-Key", key+"-noop")
	status("rename again", call("PATCH", "/rules/"+id, map[string]any{"name": "renamed"}), 200)
	n2 := call("PATCH", "/rules/"+id, last, "Idempotency-Key", key+"-noop")
	check("a PATCH with nothing to change keeps no key", n1.Status == 200 && !replayed(n1) && n2.Status == 200 && !replayed(n2) && n2.s("name") == last["name"], "%s / %s", trunc(n1.Raw), trunc(n2.Raw))

	d := call("DELETE", "/rules/"+id, nil, "Idempotency-Key", "x")
	check("DELETE ignores or refuses Idempotency-Key", d.Status == 204 || d.Status == 400, "%d %s", d.Status, trunc(d.Raw))
	status("DELETE again", call("DELETE", "/rules/"+id, nil), 204)
	rp := call("POST", "/rules/"+id+"/evaluate", nil, "Idempotency-Key", k2)
	check("replay of an evaluation of a deleted rule", rp.Status == 200 || rp.Status == 404, "%d %s", rp.Status, trunc(rp.Raw))
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func scenarioErrors() {
	if !phase("error contract") {
		return
	}
	errCode("unknown path", call("GET", "/nope", nil), 404, "NOT_FOUND")
	m := call("PUT", "/rules", nil)
	errCode("method not allowed", m, 405, "VALIDATION")
	check("405 Allow lists GET and POST", strings.Contains(m.Header.Get("Allow"), "GET") && strings.Contains(m.Header.Get("Allow"), "POST"), "%q", m.Header.Get("Allow"))
	bad := call("GET", "/rules/not-a-uuid", nil)
	errCode("rule ID not a UUID", bad, 400, "VALIDATION")
	check("details names ruleID", bad.s("details") == "ruleID", "%s", trunc(bad.Raw))
	errCode("alert ID not a UUID", call("POST", "/alerts/zz/ack", nil), 400, "VALIDATION")
	errCode("unknown rule", call("GET", "/rules/0193a4a0-0000-7000-8000-000000000000", nil), 404, "NOT_FOUND")
	errCode("unknown alert", call("GET", "/alerts/0193a4a0-0000-7000-8000-000000000000", nil), 404, "NOT_FOUND")
	errCode("ack an unknown alert", call("POST", "/alerts/0193a4a0-0000-7000-8000-000000000000/ack", map[string]any{}), 404, "NOT_FOUND")
	nj := call("POST", "/rules", "{not json")
	errCode("body not JSON", nj, 400, "VALIDATION")
	check("details body", nj.s("details") == "body", "%s", trunc(nj.Raw))
	errCode("unknown field", call("POST", "/rules", `{"name":"x","templateKind":"balance_bounds","templateSpec":{},"colour":"red"}`), 400, "VALIDATION")
	errCode("unknown templateKind", call("POST", "/rules", `{"name":"x","templateKind":"ledger_invariant","templateSpec":{}}`), 400, "VALIDATION")
	errCode("body over 1 MiB", call("POST", "/rules", `{"name":"`+strings.Repeat("a", 1<<20)+`"}`), 400, "VALIDATION")
	errCode("evaluate with a body field", call("POST", "/rules/0193a4a0-0000-7000-8000-000000000000/evaluate", `{"at":"2026-01-01T00:00:00Z"}`), 400, "VALIDATION")
	errCode("malformed query string", call("GET", "/alerts?status=%ZZ", nil), 400, "VALIDATION")
	info := call("GET", "/_info", nil)
	check("_info answers", info.Status == 200, "%d %s", info.Status, trunc(info.Raw))
}

// scenarioAccountDifferences checks each batch account alone: a positive, a
// negative, a settled and an unreadable one, then all of them written off.
func scenarioAccountDifferences(s *seed) {
	if !phase("a limit on each account") {
		return
	}
	spec := map[string]any{
		"accounts":    src("batches", s.data, "batch:*", "EUR/2"),
		"limit":       map[string]any{"bps": 10, "of": "reportedAmount"},
		"contextKeys": []any{"network"},
	}
	noIndex := call("POST", "/rules/preview", map[string]any{"templateKind": "account_differences", "templateSpec": map[string]any{
		"accounts": src("batches", s.bank, "statement:*", "EUR/2"), "limit": map[string]any{"max": "0"},
	}})
	errCode("preview on a ledger with no account-asset index", noIndex, 400, "VALIDATION")
	waitPreview("account_differences", spec, "FAIL")
	p := call("POST", "/rules/preview", map[string]any{"templateKind": "account_differences", "templateSpec": spec})
	countsThree := func(name string, r resp) {
		outcomes, _ := get(r.JSON, "evidence").([]any)
		if !check(name+": one outcome for the set", len(outcomes) == 1, "%s", trunc(r.Raw)) {
			return
		}
		var figures []string
		for _, k := range []string{"accountsRead", "accountsOk", "accountsWithin", "accountsAbove", "accountsUnreadable", "abovePositive", "aboveNegative"} {
			figures = append(figures, fmt.Sprint(get(outcomes[0], "evidence", k)))
		}
		check(name+": the figures, never netted", strings.Join(figures, " ") == "4 1 0 3 1 2501 -2500", "%v", figures)
		check(name+": the answer names no account", !strings.Contains(string(r.Raw), "batch:less"), "%s", trunc(r.Raw))
	}
	countsThree("preview", p)

	id := createRule("account_differences", map[string]any{"name": "settled batches", "templateKind": "account_differences", "templateSpec": spec})
	countsThree("evaluation", evaluateUntil("account_differences", id, "fail"))
	captures := call("GET", "/rules/"+id+"/captures", nil)
	check("the stored capture keeps the figures and names no account", strings.Contains(string(captures.Raw), `"accountsAbove":3`) && !strings.Contains(string(captures.Raw), "batch:less"), "%s", trunc(captures.Raw))
	a := alertOf(id)
	if a == nil {
		return
	}
	alert, _ := a["id"].(string)
	check("the alert names no account", !strings.Contains(mustJSON(a), "batch:less"), "%v", a)
	errCode("accept an alert with no stored list of accounts", call("POST", "/alerts/"+alert+"/accept", map[string]any{"note": "known", "expiresAt": time.Now().Add(time.Hour)}), 409, "INVALID_TRANSITION")
	status("acknowledge it", call("POST", "/alerts/"+alert+"/ack", map[string]any{"note": "looking"}), 200)

	// The same accounts with one alert per account.
	perAccount := map[string]any{"alertPer": "account"}
	for k, v := range spec {
		perAccount[k] = v
	}
	each := createRule("account_differences", map[string]any{"name": "each settled batch", "templateKind": "account_differences", "templateSpec": perAccount})
	evaluateUntil("account_differences, one alert per account", each, "fail")
	byAccount := map[string]string{}
	for _, a := range alertsOf(each, "") {
		byAccount[fmt.Sprint(get(a, "evidence", "account"))] = a["id"].(string)
	}
	check("one alert per account above its limit", len(byAccount) == 3 && byAccount["batch:more"] != "", "%v", byAccount)
	same := evaluateUntil("account_differences, unchanged", each, "fail")
	check("an unchanged run records no occurrence", same.s("occurrencesUnchanged") == "3", "%s", trunc(same.Raw))
	status("accept one account's alert", call("POST", "/alerts/"+byAccount["batch:more"]+"/accept", map[string]any{"note": "known", "expiresAt": time.Now().Add(time.Hour)}), 200)

	s.batch("batch:less", 2500, 0, nil)
	s.batch("batch:more", 0, 2500, nil)
	s.batch("batch:unreadable", 0, 1, nil)
	evaluateUntil("account_differences after the write-offs", id, "pass")
	closed := getAlert(alert)
	check("the alert resolves on its own", closed.s("status") == "RESOLVED" && closed.s("resolution", "kind") == "auto", "%s", trunc(closed.Raw))
	evaluateUntil("account_differences, one alert per account, after the write-offs", each, "pass")
	for account, alertID := range byAccount {
		a := getAlert(alertID)
		check(account+": its alert resolves on its own", a.s("status") == "RESOLVED" && a.s("resolution", "kind") == "auto", "%s", trunc(a.Raw))
	}
}

func scenarioRelay(sk *sink) {
	// Every alert event recorded so far, read through the API.
	want := map[string]string{}
	for _, st := range []string{"", `{"$match":{"status":"RESOLVED"}}`} {
		path := "/alerts?pageSize=100"
		if st != "" {
			path += "&query=" + q(st)
		}
		for _, a := range data(call("GET", path, nil)) {
			for _, e := range data(call("GET", "/alerts/"+a["id"].(string)+"/events?pageSize=100", nil)) {
				want[e["id"].(string)] = e["type"].(string)
			}
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	var got map[string]int
	for time.Now().Before(deadline) {
		got = sk.eventIDs()
		if len(got) >= len(want) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	missing := 0
	for id := range want {
		if got[id] == 0 {
			missing++
		}
	}
	check("the relay publishes every event recorded before a broker was set", len(want) > 0 && missing == 0, "%d of %d missing, %d published", missing, len(want), len(got))
	sk.mu.Lock()
	named := 0
	for _, m := range sk.msgs {
		fp, _ := get(m, "payload", "alert", "fingerprint").(string)
		if strings.HasPrefix(fp, "accounts:") && strings.Contains(mustJSON(m), "batch:less") {
			named++
		}
	}
	check("no published event of a rule with one alert per rule names an account", named == 0, "%d do", named)
	if len(sk.msgs) > 0 {
		m := sk.msgs[0]
		check("message shape: type, app, version, payload.alert/event", m["app"] == "reconciliation" && m["version"] == "v3" && get(m, "payload", "alert") != nil && get(m, "payload", "event") != nil && m["type"] != nil,
			"%v", m)
	}
	sk.mu.Unlock()
}

func scenarioScheduler(s *seed, sk *sink) {
	if !phase("scheduler: cron firing, acceptance expiry") {
		return
	}
	// A cron rule every minute fires without anyone asking.
	r := call("GET", "/rules?pageSize=100", nil)
	var id string
	for _, rule := range data(r) {
		if rule["name"] == "bounds every minute" {
			id = rule["id"].(string)
		}
	}
	if id == "" {
		check("find the cron rule", false, "%s", trunc(r.Raw))
		return
	}
	s.send("bounds:main", "USD/2", 5000, "") // past max 5000
	start := time.Now()
	var tick map[string]any
	for time.Since(start) < 150*time.Second {
		caps := call("GET", "/rules/"+id+"/captures?pageSize=1", nil)
		if d := data(caps); len(d) == 1 && d[0]["trigger"] == "scheduled" && d[0]["verdict"] == "fail" {
			tick = d[0]
			break
		}
		time.Sleep(2 * time.Second)
	}
	if !check("the scheduler evaluated the cron rule", tick != nil, "no scheduled failing capture in 150 s") {
		return
	}
	pit, _ := time.Parse(time.RFC3339Nano, tick["pit"].(string))
	// The service just restarted: a firing it missed is caught up at its first
	// poll, so the delay counts from the start when that comes last.
	due := pit.Truncate(time.Minute)
	if start.After(due) {
		due = start
	}
	check("a scheduled capture is read just after its firing", pit.Sub(due) < 5*time.Second, "pit %s, due %s", tick["pit"], due)
	a := alertOf(id)
	if a == nil {
		return
	}
	check("a daily rule files its alert under the day", a["periodID"] == time.Now().UTC().Format("2006-01-02"), "%v", a["periodID"])
	aid := a["id"].(string)
	errCode("a periodic rule refuses expiresAt", call("POST", "/alerts/"+aid+"/accept", map[string]any{"note": "x", "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)}), 400, "VALIDATION")
	acc := call("POST", "/alerts/"+aid+"/accept", map[string]any{"note": "known"})
	status("accept on a periodic rule without expiresAt", acc, 200)
	res := call("POST", "/alerts/"+aid+"/resolve", map[string]any{})
	errCode("resolve an accepted alert", res, 409, "INVALID_TRANSITION")

	// Expiry: accept a continuous alert for a few seconds, the sweep reopens it.
	rate := call("GET", "/rules?query="+q(`{"$match":{"templateKind":"exchange_rate_bounds"}}`), nil)
	rid := data(rate)[0]["id"].(string)
	ra := alertOf(rid)
	if ra == nil {
		return
	}
	exp := time.Now().Add(4 * time.Second)
	acc = call("POST", "/alerts/"+ra["id"].(string)+"/accept", map[string]any{"note": "short", "expiresAt": exp.Format(time.RFC3339Nano)})
	if !status("accept with a short expiry", acc, 200) {
		return
	}
	var g resp
	for time.Since(exp) < 30*time.Second {
		g = getAlert(ra["id"].(string))
		if g.s("status") == "OPEN" {
			break
		}
		time.Sleep(time.Second)
	}
	check("the sweep reopens an expired acceptance", g.s("status") == "OPEN", "%s", trunc(g.Raw))
	evs := call("GET", "/alerts/"+ra["id"].(string)+"/events?pageSize=1", nil)
	if len(data(evs)) != 1 {
		check("the reopen's event", false, "%s", trunc(evs.Raw))
		return
	}
	check("reopen reason acceptance_expired", get(data(evs)[0], "payload", "reason") == "acceptance_expired", "%v", data(evs)[0])
	time.Sleep(4 * time.Second)
	got := sk.eventIDs()
	evID := fmt.Sprint(data(evs)[0]["id"])
	check("the reopen is published", got[evID] > 0, "event %s not on the broker", evID)
}

func scenarioDeleteSweep(s *seed, sk *sink) {
	if !phase("delete: sweep, cut by a crash, finished at startup") {
		return
	}
	var assets []string
	for i := range 150 {
		assets = append(assets, fmt.Sprintf("X%c%c", 'A'+i/26, 'A'+i%26))
	}
	s.sendMany("many:a", assets)
	id := createRule("many assets", map[string]any{"name": "many", "templateKind": "balance_equation", "templateSpec": map[string]any{
		"sources": []any{src("a", s.data, "many:a", "*"), src("b", s.data, "many:b", "*")},
		"terms":   []any{map[string]any{"source": "a", "coefficient": 1}, map[string]any{"source": "b", "coefficient": -1}},
	}})
	if id == "" {
		return
	}
	var ev resp
	for range 40 {
		ev = call("POST", "/rules/"+id+"/evaluate", nil)
		if ev.s("transitionCount") == "150" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	check("150 failing assets open 150 alerts", ev.s("transitionCount") == "150", "%s", trunc(ev.Raw))
	rl := call("GET", "/rules?query="+q(`{"$match":{"id":"`+id+`"}}`), nil)
	check("the list counts 150 open", len(data(rl)) == 1 && fmt.Sprint(get(data(rl)[0], "alerts", "open")) == "150", "%s", trunc(rl.Raw))
	one := alertsOf(id, "")[0]["id"].(string)
	status("ack one of them", call("POST", "/alerts/"+one+"/ack", map[string]any{}), 200)
	first := call("GET", "/alerts?pageSize=100&query="+q(`{"$match":{"ruleID":"`+id+`"}}`), nil)
	next, _ := get(first.JSON, "cursor", "next").(string)
	last := call("GET", "/alerts?cursor="+q(next), nil)
	seen := map[any]bool{}
	for _, a := range slices.Concat(data(first), data(last)) {
		seen[a["id"]] = true
	}
	check("two pages list the 150 active alerts once", len(data(first)) == 100 && len(data(last)) == 50 && len(seen) == 150 && get(last.JSON, "cursor", "hasMore") == false,
		"%d + %d, %d distinct", len(data(first)), len(data(last)), len(seen))
	check("an acknowledged alert keeps its place in the list", len(data(first)) > 0 && data(first)[0]["id"] == one && data(first)[0]["status"] == "ACKNOWLEDGED", "%s", trunc(first.Raw))

	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("DELETE", "http://"+*listen+"/rules/"+id, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- -1
			return
		}
		_ = res.Body.Close()
		done <- res.StatusCode
	}()
	time.Sleep(60 * time.Millisecond)
	_ = serve.Process.Signal(syscall.SIGKILL)
	_ = serve.Wait()
	serve = nil
	_ = serveLog.Close()
	select {
	case d := <-done:
		fmt.Printf("  (the DELETE answered %d before the kill; -1 = cut)\n", d)
	case <-time.After(2 * time.Second):
		fmt.Println("  (the DELETE got no answer: killed in flight)")
	}
	startServe(serveOpts{scheduler: true, publisher: sk.addr})
	gr := call("GET", "/rules/"+id, nil)
	if gr.Status == 200 {
		fmt.Println("  (the kill landed before the deletion: delete again)")
		status("DELETE after the restart", call("DELETE", "/rules/"+id, nil), 204)
	} else {
		check("the rule is deleted", gr.Status == 404, "%d", gr.Status)
		fmt.Printf("  (active alerts right after the restart: %d)\n", len(alertsOf(id, "")))
	}
	var left int
	for range 60 {
		left = len(alertsOf(id, ""))
		if left == 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	check("startup recovery or the DELETE finishes the sweep", left == 0, "%d alerts still active", left)
	res := alertsOf(id, `{"$match":{"status":"RESOLVED"}}`)
	allDel := len(res) == 150
	for _, a := range res {
		allDel = allDel && get(a, "resolution", "kind") == "rule_deleted" && get(a, "snooze") == nil
	}
	check("150 alerts resolved rule_deleted", allDel, "%d resolved", len(res))
	errCode("accept an alert of a deleted rule", call("POST", "/alerts/"+one+"/accept", map[string]any{"note": "x", "expiresAt": time.Now().Add(time.Hour).Format(time.RFC3339)}), 409, "INVALID_TRANSITION")
	status("captures of a deleted rule stay readable", call("GET", "/rules/"+id+"/captures", nil), 200)
	tl := call("GET", "/rules/"+id+"/timeline?pageSize=1", nil)
	if status("timeline of a deleted rule", tl, 200) && len(data(tl)) == 1 {
		check("the timeline ends with rule.deleted", data(tl)[0]["kind"] == "rule.deleted", "%v", data(tl)[0]["kind"])
	}
	status("DELETE once more", call("DELETE", "/rules/"+id, nil), 204)
	errCode("evaluate a deleted rule", call("POST", "/rules/"+id+"/evaluate", nil), 404, "NOT_FOUND")

	time.Sleep(5 * time.Second)
	got := sk.eventIDs()
	var resolved int
	sk.mu.Lock()
	for _, m := range sk.msgs {
		if get(m, "payload", "alert", "ruleID") == id && m["type"] == "RESOLVED_ALERT" {
			resolved++
		}
	}
	sk.mu.Unlock()
	check("150 RESOLVED_ALERT messages for the sweep (at least once)", resolved >= 150, "%d", resolved)
	dups := 0
	for _, n := range got {
		if n > 1 {
			dups++
		}
	}
	fmt.Printf("  (broker: %d distinct events, %d published more than once)\n", len(got), dups)
}
