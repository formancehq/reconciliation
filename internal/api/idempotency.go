package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/formancehq/go-libs/api"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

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
//   - Two concurrent requests both run, but the loser is refused at its
//     first commit, on the marker, having written nothing; it then answers
//     like a replay.
//   - A request that wrote nothing records its answer on a marker of its own
//     when that answer is final: a success with nothing to change (replayed
//     from the current state, like a write), or a refusal for good (409
//     INVALID_TRANSITION, TRANSACTION_REF_MISMATCH, or CONFLICT on a stale
//     If-Match), whose status and body the marker keeps and a replay repeats.
//     Its validation, authentication, not-found and 5xx answers record
//     nothing: a retry runs again.
const (
	headerIdempotencyKey   = "Idempotency-Key"
	headerIdempotentReplay = "Idempotent-Replay"
	maxIdempotencyKeyBytes = 256

	claimFingerprint = "fp"
	claimOperation   = "op"
	// claimStatus, claimBody and claimETag hold a recorded refusal; the
	// ETag a stale If-Match got, the version it was refused against.
	claimStatus = "status"
	claimBody   = "body"
	claimETag   = "etag"
)

// claimService is what the middleware needs from the service.
type claimService interface {
	LookupClaim(ctx context.Context, ref string) (controlstate.Claimed, bool, error)
	ReadClaim(ctx context.Context, seq uint64) (controlstate.Claimed, error)
	CommitClaim(ctx context.Context, in *controlstate.ClaimIntent, fields map[string]string) error
}

// replayFunc answers the replay of a request that was carried out: it reads
// what the request acted on, as it stands now, and answers with the
// operation's success status. held is the request's marker.
type replayFunc func(w http.ResponseWriter, r *http.Request, b backend.Backend, held controlstate.Claimed)

// idempotent wraps a write route. op names the operation: its method and
// route pattern.
func idempotent(b backend.Backend, op string, replay replayFunc, next http.HandlerFunc) http.HandlerFunc {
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
		cl, ok := b.GetService().(claimService)
		if !ok {
			// A service without a control ledger keeps no markers.
			next(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
		if err != nil {
			api.BadRequest(w, ErrMissingOrInvalidBody, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		subject, _ := service.SubjectFromContext(r.Context())
		ref := claimRef(subject, op, key)
		fp := fingerprint(r, op, body)
		ctx := r.Context()
		log := v5log.FromContext(ctx)
		answer := func(held controlstate.Claimed) { serveClaim(w, r, b, replay, held, fp) }

		held, found, err := cl.LookupClaim(ctx, ref)
		if err != nil {
			claimUnavailable(w, log, "lookup of "+op, err)
			return
		}
		if found {
			answer(held)
			return
		}

		in := controlstate.NewClaimIntent(ref, map[string]string{claimFingerprint: fp, claimOperation: op})
		rec := newRecorder()
		next(rec, r.WithContext(controlstate.WithClaimIntent(ctx, in)))

		if in.Committed() == 0 {
			if _, lost := in.ClaimedBy(); !lost {
				if extra, final := recordedWithoutWrite(r, rec); final {
					if err := cl.CommitClaim(ctx, in, extra); err != nil && !errors.Is(err, controlstate.ErrClaimed) {
						// The client still gets its answer; a retry runs again.
						log.Errorf("idempotency: recording the outcome of %s: %v", op, err)
					}
				}
			}
		}
		if by, lost := in.ClaimedBy(); lost {
			// Another request with this key committed first; this one wrote
			// nothing. Answer as its replay.
			held, err := readHeld(ctx, cl, ref, by)
			if err != nil {
				claimUnavailable(w, log, "read of the marker for "+op, err)
				return
			}
			answer(held)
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

// recordedWithoutWrite returns the marker fields of the answer of a request
// that wrote nothing, when that answer is its final outcome: a success that
// had nothing to change (a PATCH equal to the rule, an unsnooze of an alert
// not snoozed), or a refusal for good by the state it found. A retry of
// either must not run again on a state that moved since. A refusal keeps its
// status, body and ETag; one whose body is too long for a marker is not
// recorded.
func recordedWithoutWrite(r *http.Request, rec *recorder) (map[string]string, bool) {
	if rec.status >= http.StatusOK && rec.status < http.StatusMultipleChoices {
		return nil, true
	}
	if rec.status != http.StatusConflict || rec.body.Len() > controlstate.MaxClaimFieldBytes {
		return nil, false
	}
	var e api.ErrorResponse
	if json.Unmarshal(rec.body.Bytes(), &e) != nil {
		return nil, false
	}
	refusal := map[string]string{claimStatus: strconv.Itoa(rec.status), claimBody: rec.body.String()}
	if tag := rec.header.Get("ETag"); tag != "" {
		refusal[claimETag] = tag
	}
	switch e.ErrorCode {
	case ErrInvalidTransition, ErrTransactionRefMismatch:
		return refusal, true
	case ErrConflict:
		return refusal, r.Header.Get("If-Match") != ""
	}
	return nil, false
}

// readHeld reads the marker that refused this request's commit: by its
// position when the store named it, else by its reference.
func readHeld(ctx context.Context, cl claimService, ref string, seq uint64) (controlstate.Claimed, error) {
	if seq != 0 {
		return cl.ReadClaim(ctx, seq)
	}
	held, found, err := cl.LookupClaim(ctx, ref)
	if err == nil && !found {
		err = fmt.Errorf("marker %s refused the commit but cannot be read", ref)
	}
	return held, err
}

func claimUnavailable(w http.ResponseWriter, log v5log.Logger, what string, err error) {
	log.Errorf("idempotency: %s: %v", what, err)
	api.WriteErrorResponse(w, http.StatusServiceUnavailable, ErrUnavailable, errors.New("the control ledger is unavailable; retry the request with the same key"))
}

// serveClaim answers from a marker: a refusal it recorded, word for word, or
// else the replay of the request it carried out.
func serveClaim(w http.ResponseWriter, r *http.Request, b backend.Backend, replay replayFunc, held controlstate.Claimed, fp string) {
	if held.Fields[claimFingerprint] != fp {
		api.WriteErrorResponse(w, http.StatusConflict, ErrIdempotencyKeyReused,
			errors.New("this Idempotency-Key was used for another request; use a new key"))
		return
	}
	w.Header().Set(headerIdempotentReplay, "true")
	if status, err := strconv.Atoi(held.Fields[claimStatus]); err == nil {
		if tag := held.Fields[claimETag]; tag != "" {
			w.Header().Set("ETag", tag)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, held.Fields[claimBody])
		return
	}
	replay(w, r, b, held)
}

// The replays of the eight routes. A path parameter names the entity, else
// the marker does. An entity gone since answers as a GET would (404).

func replayCreatedRule(w http.ResponseWriter, r *http.Request, b backend.Backend, held controlstate.Claimed) {
	id, err := uuid.Parse(held.Fields[service.ClaimRuleField])
	if err != nil {
		markerUnreadable(w, r, held, err)
		return
	}
	rule, err := b.GetService().GetRule(r.Context(), id)
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	setRuleETag(w, rule)
	api.Created(w, renderRule(rule))
}

func replayRule(w http.ResponseWriter, r *http.Request, b backend.Backend, _ controlstate.Claimed) {
	id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		api.BadRequest(w, ErrInvalidID, err)
		return
	}
	rule, err := b.GetService().GetRule(r.Context(), id)
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	setRuleETag(w, rule)
	api.Ok(w, renderRule(rule))
}

// captureService reads one evaluation back.
type captureService interface {
	GetCapture(ctx context.Context, ruleID, evaluationID uuid.UUID, marker uint64) (*models.Capture, error)
}

func replayEvaluation(w http.ResponseWriter, r *http.Request, b backend.Backend, held controlstate.Claimed) {
	ruleID, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		api.BadRequest(w, ErrInvalidID, err)
		return
	}
	evaluationID, err := uuid.Parse(held.Fields[service.ClaimEvaluationField])
	if err != nil {
		markerUnreadable(w, r, held, err)
		return
	}
	cs, ok := b.GetService().(captureService)
	if !ok {
		markerUnreadable(w, r, held, errors.New("the service reads no capture by evaluation"))
		return
	}
	c, err := cs.GetCapture(r.Context(), ruleID, evaluationID, held.Seq)
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	api.Ok(w, renderCapture(c))
}

func replayAlert(w http.ResponseWriter, r *http.Request, b backend.Backend, _ controlstate.Claimed) {
	id, err := uuid.Parse(chi.URLParam(r, "alertID"))
	if err != nil {
		api.BadRequest(w, ErrInvalidID, err)
		return
	}
	alert, err := b.GetService().GetAlert(r.Context(), id)
	if err != nil {
		handleServiceErrors(w, r, err)
		return
	}
	setAlertETag(w, alert)
	api.Ok(w, renderAlert(alert))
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
