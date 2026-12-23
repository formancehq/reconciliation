// Command e2e walks Reconciliation through its HTTP API as a customer would,
// against the real binary and a live Ledger v3. It seeds data ledgers, starts
// and restarts `reconciliation serve`, and reports every check that fails.
//
// It leaves its ledgers on the Ledger: never point it at a Ledger you care
// about. See README.md.
//
//	go build -o /tmp/recon . && go run ./tools/e2e -recon /tmp/recon -ledger 127.0.0.1:38888
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/ledger/ledgertest"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

var (
	reconBin   = flag.String("recon", "", "path to the reconciliation binary")
	ledgerAddr = flag.String("ledger", "127.0.0.1:38888", "Ledger v3 gRPC address")
	listen     = flag.String("listen", "127.0.0.1:38081", "address the service listens on")
	logDir     = flag.String("logs", os.TempDir(), "where the service logs go")
	only       = flag.String("only", "", "run only the phases whose name contains this")
)

// ---------------------------------------------------------------- reporting

var (
	failures []string
	passes   int
	mu       sync.Mutex
)

func check(name string, ok bool, format string, args ...any) bool {
	mu.Lock()
	defer mu.Unlock()
	if ok {
		passes++
		fmt.Printf("  ok    %s\n", name)
		return true
	}
	msg := fmt.Sprintf("%s: %s", name, fmt.Sprintf(format, args...))
	failures = append(failures, msg)
	fmt.Printf("  FAIL  %s\n", msg)
	return false
}

func phase(name string) bool {
	if *only != "" && !strings.Contains(name, *only) {
		return false
	}
	fmt.Printf("\n== %s\n", name)
	return true
}

func must(err error) {
	if err != nil {
		fmt.Println("FATAL:", err)
		stopServe(syscall.SIGTERM)
		os.Exit(2)
	}
}

// ---------------------------------------------------------------- HTTP

type resp struct {
	Status int
	Header http.Header
	Raw    []byte
	JSON   map[string]any
}

func (r resp) s(path ...string) string { return fmt.Sprint(get(r.JSON, path...)) }

func get(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func call(method, path string, body any, hdr ...string) resp {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://"+*listen+path, rd)
	must(err)
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	must(err)
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Header: res.Header, Raw: raw}
	if len(raw) > 0 && raw[0] == '{' {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		_ = d.Decode(&out.JSON)
		// A single entity comes as {"data": {...}} (openapi.yaml, *Response).
		if inner, ok := out.JSON["data"].(map[string]any); ok && len(out.JSON) == 1 {
			out.JSON = inner
		}
	}
	return out
}

func status(name string, r resp, want int) bool {
	return check(name, r.Status == want, "status %d, want %d: %s", r.Status, want, trunc(r.Raw))
}

func errCode(name string, r resp, want int, code string) bool {
	return check(name, r.Status == want && r.s("errorCode") == code, "got %d %s, want %d %s: %s", r.Status, r.s("errorCode"), want, code, trunc(r.Raw))
}

func trunc(b []byte) string {
	if len(b) > 400 {
		return string(b[:400]) + "…"
	}
	return string(b)
}

// data returns the items of a list answer, and fails a check when the answer
// is not a list.
func data(r resp) []map[string]any {
	items, ok := get(r.JSON, "cursor", "data").([]any)
	if !ok {
		check("a list answer", false, "%d %s", r.Status, trunc(r.Raw))
		return nil
	}
	var out []map[string]any
	for _, x := range items {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func q(filter string) string { return url.QueryEscape(filter) }

// ---------------------------------------------------------------- serve

var (
	serve    *exec.Cmd
	serveLog *os.File
	serveN   int
)

type serveOpts struct {
	scheduler bool
	publisher string
}

var controlLedger = "e2e-control-" + uuid.NewString()[:8]

func startServe(o serveOpts) {
	serveN++
	args := []string{"serve", "--listen", *listen, "--ledger-grpc-address", *ledgerAddr, "--ledger-insecure",
		"--ledger-control-v3-name", controlLedger, "--json-formatting-logger"}
	if o.scheduler {
		args = append(args, "--scheduler-enabled", "--scheduler-interval", "3s")
	}
	if o.publisher != "" {
		args = append(args, "--publisher-http-enabled", "--publisher-topic-mapping", "*:"+o.publisher)
	}
	var err error
	serveLog, err = os.Create(fmt.Sprintf("%s/e2e-serve-%d.log", *logDir, serveN))
	must(err)
	serve = exec.Command(*reconBin, args...)
	serve.Stdout, serve.Stderr = serveLog, serveLog
	must(serve.Start())
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if res, err := http.Get("http://" + *listen + "/_healthcheck"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == 200 {
				fmt.Printf("  (serve #%d up, log %s)\n", serveN, serveLog.Name())
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	must(fmt.Errorf("serve #%d did not come up, see %s", serveN, serveLog.Name()))
}

func stopServe(sig syscall.Signal) {
	if serve == nil || serve.Process == nil {
		return
	}
	_ = serve.Process.Signal(sig)
	_ = serve.Wait()
	serve = nil
	_ = serveLog.Close()
}

// ---------------------------------------------------------------- broker sink

type sink struct {
	mu   sync.Mutex
	msgs []map[string]any
	addr string
}

func newSink() *sink {
	s := &sink{}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	s.addr = "http://" + l.Addr().String() + "/events"
	go func() {
		_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				m = map[string]any{"_raw": string(raw)}
			}
			s.mu.Lock()
			s.msgs = append(s.msgs, m)
			s.mu.Unlock()
		}))
	}()
	return s
}

func (s *sink) eventIDs() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for _, m := range s.msgs {
		if id, ok := get(m, "payload", "event", "id").(string); ok {
			out[id]++
		}
	}
	return out
}

// ---------------------------------------------------------------- ledger seeding

type seed struct {
	c    *ledger.Client
	ctx  context.Context
	data string
	bank string
}

func (s *seed) send(dst, asset string, amount uint64, ref string) uint64 {
	_, err := s.c.Apply(s.ctx, &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: s.data,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
			Postings:  []*commonpb.Posting{{Source: "world", Destination: dst, Amount: commonpb.NewUint256FromUint64(amount), Asset: asset}},
			Reference: ref,
		}}},
	}}})
	must(err)
	txs, _, err := s.c.ListTransactionsPage(s.ctx, s.data, nil, "", 1)
	must(err)
	return txs[0].GetId()
}

func (s *seed) sendMany(dst string, assets []string) {
	var ps []*commonpb.Posting
	for _, a := range assets {
		ps = append(ps, &commonpb.Posting{Source: "world", Destination: dst, Amount: commonpb.NewUint256FromUint64(1), Asset: a})
	}
	_, err := s.c.Apply(s.ctx, &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
		Ledger: s.data,
		Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{Postings: ps}}},
	}}})
	must(err)
}

// batch books what a batch was reported and paid, and tags its account, in
// one request. The account may go below zero.
func (s *seed) batch(account string, reported, paid uint64, metadata map[string]string) {
	move := func(from, to string, amount uint64) *servicepb.Request {
		return &servicepb.Request{Type: &servicepb.Request_Apply{Apply: &servicepb.LedgerApplyRequest{
			Ledger: s.data,
			Action: &servicepb.LedgerAction{Data: &servicepb.LedgerAction_CreateTransaction{CreateTransaction: &servicepb.CreateTransactionPayload{
				Force:    true,
				Postings: []*commonpb.Posting{{Source: from, Destination: to, Amount: commonpb.NewUint256FromUint64(amount), Asset: "EUR/2"}},
			}}},
		}}}
	}
	reqs := []*servicepb.Request{move("world", account, reported), move(account, "bank:eur", paid)}
	if len(metadata) > 0 {
		values := map[string]*commonpb.MetadataValue{}
		for k, v := range metadata {
			values[k] = &commonpb.MetadataValue{Type: &commonpb.MetadataValue_StringValue{StringValue: v}}
		}
		reqs = append(reqs, ledgertest.AddMetadataRequest(s.data, account, values))
	}
	_, err := s.c.Apply(s.ctx, reqs...)
	must(err)
}

func (s *seed) closing(v int64) {
	must(ledgertest.SaveAccountMetadataValues(s.ctx, s.c, s.bank, "statement:closing",
		map[string]*commonpb.MetadataValue{"closingBalance": {Type: &commonpb.MetadataValue_IntValue{IntValue: v}}}))
}

// waitPreview polls the preview until it gives the wanted verdict, so the
// Ledger's reads have caught up with the seeding.
func waitPreview(kind string, spec any, want string) {
	deadline := time.Now().Add(20 * time.Second)
	var last resp
	for time.Now().Before(deadline) {
		last = call("POST", "/rules/preview", map[string]any{"templateKind": kind, "templateSpec": spec})
		if last.s("verdict") == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	check("preview reaches "+want, false, "last %d %s", last.Status, trunc(last.Raw))
}

// ---------------------------------------------------------------- main

func main() {
	flag.Parse()
	if *reconBin == "" {
		fmt.Println("-recon is required")
		os.Exit(2)
	}
	ctx := context.Background()
	c, err := ledger.NewClient(*ledgerAddr, nil)
	must(err)
	run := uuid.NewString()[:8]
	s := &seed{c: c, ctx: ctx, data: "e2e-" + run, bank: "e2e-" + run + "-bank"}
	must(ledgertest.CreateLedger(ctx, c, s.data, nil, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	must(c.CreateIndex(ctx, s.data, &servicepb.CreateIndexRequest{Id: commonpb.TxBuiltinIndexID(commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_REFERENCE)}))
	must(c.CreateIndex(ctx, s.data, &servicepb.CreateIndexRequest{Id: &commonpb.IndexID{Kind: &commonpb.IndexID_AccountBuiltin{
		AccountBuiltin: commonpb.AccountBuiltinIndex_ACCT_BUILTIN_INDEX_ASSET,
	}}}))
	must(ledgertest.CreateLedger(ctx, c, s.bank, []*commonpb.SetMetadataFieldTypeCommand{{
		TargetType: commonpb.TargetType_TARGET_TYPE_ACCOUNT, Key: "closingBalance", Type: commonpb.MetadataType_METADATA_TYPE_INT64,
	}}, nil, commonpb.ChartEnforcementMode_CHART_ENFORCEMENT_AUDIT))
	fmt.Printf("data ledgers %s, %s; control ledger %s\n", s.data, s.bank, controlLedger)

	// The books: each rule reads accounts of its own.
	s.send("held:main", "USD/2", 1000, "")
	s.send("owed:main", "USD/2", 1000, "")
	s.send("pos:eur", "EUR/2", 10000, "")
	s.send("val:usd", "USD/2", 11000, "")
	s.send("cons:main", "USD/2", 2500, "")
	s.closing(2500)
	s.send("cov:assets", "USD/2", 1100, "")
	s.send("cov:liab", "USD/2", 1000, "")
	s.send("bounds:main", "USD/2", 3000, "")
	s.batch("batch:more", 1_000_000, 997_500, map[string]string{"reportedAmount": "1000000", "network": "visa"})
	s.batch("batch:less", 1_000_000, 1_002_500, map[string]string{"reportedAmount": "1000000"})
	s.batch("batch:settled", 1_000_000, 1_000_000, map[string]string{"reportedAmount": "1000000"})
	s.batch("batch:unreadable", 1_000_000, 999_999, map[string]string{"reportedAmount": "10000.00"})

	sk := newSink()
	startServe(serveOpts{})
	defer stopServe(syscall.SIGTERM)

	r1 := scenarioRules(s)
	scenarioLifecycle(s, r1)
	scenarioRuleEdits(s, r1)
	scenarioLists(r1)
	scenarioIdempotency(s)
	scenarioErrors()
	scenarioAccountDifferences(s)

	// Restart with the scheduler and a broker: every event written so far goes out.
	if phase("restart with the scheduler and a broker") {
		stopServe(syscall.SIGTERM)
		startServe(serveOpts{scheduler: true, publisher: sk.addr})
		scenarioRelay(sk)
	}
	scenarioScheduler(s, sk)
	scenarioDeleteSweep(s, sk)

	fmt.Printf("\n%d checks passed, %d failed\n", passes, len(failures))
	for _, f := range failures {
		fmt.Println(" -", f)
	}
	stopServe(syscall.SIGTERM)
	if len(failures) > 0 {
		os.Exit(1)
	}
}
