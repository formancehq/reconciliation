package api

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/api/service"
	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/models"
)

// Idempotency-Key (RFC 0022, Idempotency; Formance api-conventions,
// Idempotency). A write that takes the header is scoped by caller, operation
// and key. Its first commit on the control ledger carries a marker
// transaction, reference idem:{h}, with the request fingerprint, in the same
// batch as the write: the marker exists if and only if the write happened.
//
//   - A replay finds the marker before it runs: another fingerprint gets 409
//     IDEMPOTENCY_KEY_REUSED; the same one gets the operation's success
//     status with what the request acted on as it stands now, read like a
//     GET, and Idempotent-Replay: true. Nothing executes again. The marker
//     stores no response, so there is nothing to lose between the commit and
//     the answer.
//   - Two concurrent requests both run, and one of them writes: the other is
//     refused on the marker, or finds nothing left to do. A request that
//     wrote nothing therefore looks for the marker again, and answers like a
//     replay when it is there.
//   - A request that wrote nothing, refused or not, records nothing: a retry
//     runs again, on the state it finds. A caller who fixes what refused the
//     request sends the same one again.
const (
	headerIdempotencyKey   = "Idempotency-Key"
	headerIdempotentReplay = "Idempotent-Replay"
	maxIdempotencyKeyBytes = 256

	claimFingerprint = "fp"
	claimOperation   = "op"
	// claimRequest tells two sends of the same request apart. With the same
	// content, the control ledger would take one for a retry of the other and
	// tell both that they wrote.
	claimRequest = "request"
)

// replayFunc answers the replay of a request that was carried out: it reads
// what the request acted on, as it stands now, and answers with the
// operation's success status. held is the request's marker.
type replayFunc func(w http.ResponseWriter, r *http.Request, held controlstate.Claimed)

// readAgain replays a write on the rule or alert of its path: the GET of it.
func readAgain(get http.HandlerFunc) replayFunc {
	return func(w http.ResponseWriter, r *http.Request, _ controlstate.Claimed) { get(w, r) }
}

// idempotent wraps a write route. op names the operation: its method and
// route pattern.
func idempotent(svc backend.Service, op string, replay replayFunc, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(headerIdempotencyKey)
		if len(values) == 0 {
			next(w, r)
			return
		}
		key, err := parseIdempotencyKey(values)
		if err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
		if err != nil {
			badBody(w, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		subject, _ := service.SubjectFromContext(r.Context())
		ref := claimRef(subject, op, key)
		fp := fingerprint(r, op, body)
		ctx := r.Context()
		// replayed answers from the marker of the key, if any.
		replayed := func() bool {
			held, found, err := svc.LookupClaim(ctx, ref)
			switch {
			case err != nil:
				v5log.FromContext(ctx).Errorf("idempotency: lookup for %s: %v", op, err)
				api.WriteErrorResponse(w, http.StatusServiceUnavailable, ErrUnavailable, errors.New("the control ledger is unavailable; retry the request with the same key"))
			case found:
				serveClaim(w, r, replay, held, fp)
			}
			return err != nil || found
		}
		if replayed() {
			return
		}
		in := controlstate.NewClaimIntent(ref, map[string]string{claimFingerprint: fp, claimOperation: op, claimRequest: uuid.NewString()})
		rec := newRecorder()
		next(rec, r.WithContext(controlstate.WithClaimIntent(ctx, in)))
		// Another send of this request may have written in between.
		if !in.Committed() && replayed() {
			return
		}
		rec.flush(w)
	}
}

// parseIdempotencyKey accepts one header of 1 to 256 visible ASCII
// characters.
func parseIdempotencyKey(values []string) (string, error) {
	if len(values) != 1 {
		return "", fmt.Errorf("%s: send one header, not %d", headerIdempotencyKey, len(values))
	}
	key := values[0]
	if key == "" || len(key) > maxIdempotencyKeyBytes {
		return "", fmt.Errorf("%s: 1 to %d characters, got %d", headerIdempotencyKey, maxIdempotencyKeyBytes, len(key))
	}
	for _, c := range []byte(key) {
		if c < 0x21 || c > 0x7e {
			return "", fmt.Errorf("%s: visible ASCII characters only", headerIdempotencyKey)
		}
	}
	return key, nil
}

// claimRef scopes a key by caller and operation. The caller is the verified
// token subject, empty when authentication is off.
func claimRef(subject, op, key string) string {
	h := sha256.New()
	for _, part := range []string{subject, op, key} {
		_, _ = fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fingerprint hashes what the request asks: the operation, the path
// parameters, the query, If-Match and the body. A JSON body counts by its
// content, so key order and spacing do not change it.
func fingerprint(r *http.Request, op string, body []byte) string {
	h := sha256.New()
	part := func(s string) { _, _ = fmt.Fprintf(h, "%d:%s;", len(s), s) }
	part(op)
	if rc := chi.RouteContext(r.Context()); rc != nil {
		params := map[string]string{}
		for i, k := range rc.URLParams.Keys {
			params[k] = rc.URLParams.Values[i]
		}
		for _, k := range slices.Sorted(maps.Keys(params)) {
			part(k)
			part(params[k])
		}
	}
	part(r.URL.Query().Encode())
	part(r.Header.Get("If-Match"))
	part(string(canonicalJSON(body)))
	return hex.EncodeToString(h.Sum(nil))
}

func canonicalJSON(body []byte) []byte {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return body
	}
	out, err := json.Marshal(v) // sorts object keys
	if err != nil {
		return body
	}
	return out
}

// serveClaim answers from a marker: the replay of the request it carried out,
// or 409 when that was another request.
func serveClaim(w http.ResponseWriter, r *http.Request, replay replayFunc, held controlstate.Claimed, fp string) {
	if held.Fields[claimFingerprint] != fp {
		api.WriteErrorResponse(w, http.StatusConflict, ErrIdempotencyKeyReused,
			errors.New("this Idempotency-Key was used for another request; use a new key"))
		return
	}
	w.Header().Set(headerIdempotentReplay, "true")
	replay(w, r, held)
}

// replayCreatedRule and replayEvaluation read what the marker names: the
// request's path does not. A rule deleted since answers as a GET would (404).

func replayCreatedRule(svc backend.Service) replayFunc {
	return func(w http.ResponseWriter, r *http.Request, held controlstate.Claimed) {
		id, err := uuid.Parse(held.Fields[service.ClaimRuleField])
		if err != nil {
			markerUnreadable(w, r, held, err)
			return
		}
		rule, err := svc.GetRule(r.Context(), id)
		answerRule(w, r, api.Created, rule, err)
	}
}

func replayEvaluation(svc backend.Service) replayFunc {
	return func(w http.ResponseWriter, r *http.Request, held controlstate.Claimed) {
		evaluationID, err := uuid.Parse(held.Fields[service.ClaimEvaluationField])
		if err != nil {
			markerUnreadable(w, r, held, err)
			return
		}
		withID("ruleID", func(w http.ResponseWriter, r *http.Request, ruleID uuid.UUID) {
			answer(w, r, func() (*models.Capture, error) { return svc.GetCapture(r.Context(), ruleID, evaluationID, held.Seq) })
		})(w, r)
	}
}

// markerUnreadable answers a marker that lacks what its replay needs: a
// fault of the service, since every marker of the route carries it.
func markerUnreadable(w http.ResponseWriter, r *http.Request, held controlstate.Claimed, err error) {
	v5log.FromContext(r.Context()).Errorf("idempotency: marker %d of %s: %v", held.Seq, held.Fields[claimOperation], err)
	api.WriteErrorResponse(w, http.StatusInternalServerError, ErrInternal, errors.New("internal error"))
}

// recorder holds a handler's response until the middleware knows whether
// to send it.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newRecorder() *recorder { return &recorder{header: http.Header{}} }

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}

func (r *recorder) flush(w http.ResponseWriter) {
	maps.Copy(w.Header(), r.header)
	w.WriteHeader(cmp.Or(r.status, http.StatusOK))
	_, _ = w.Write(r.body.Bytes())
}
