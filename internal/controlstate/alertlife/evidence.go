package alertlife

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"unicode/utf8"
)

// Evidence budgets (RFC 0022, Evaluation behavior that changes: Evidence).
// Ledger v3 refuses a metadata value above 16 KiB, and more than 64 KiB on one
// account or transaction. Each field of an alert or a capture is one value.
// Evidence above its budget is replaced by a summary, so a large evidence never
// makes the evaluation fail its write. The API bounds what people type.
const (
	// OutcomeEvidenceBytes bounds the evidence of one outcome, as the alert
	// and the capture keep it.
	OutcomeEvidenceBytes = 4096
	// CaptureFieldBytes bounds each of the two capture fields that grow with the
	// data: the evidence of every outcome, and the transitions it lists.
	CaptureFieldBytes = 12 << 10
)

// FieldEvidenceSnapshot is the evidence an alert was accepted on, kept
// beside its current evidence.
const FieldEvidenceSnapshot = "evidenceSnapshot"

// TruncateEvidence returns raw when it fits budget. Otherwise it returns a
// summary that fits: evidenceTruncated, the digest and size of the full
// evidence, and the top-level scalar fields of a JSON object in key order,
// as many as fit. The result depends on raw and budget only.
func TruncateEvidence(raw string, budget int) string {
	if len(raw) <= budget {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	out := map[string]any{
		"evidenceTruncated": true,
		"evidenceDigest":    "sha256:" + hex.EncodeToString(sum[:]),
		"evidenceBytes":     len(raw),
	}
	encode := func() string {
		b, _ := json.Marshal(out) // a map of scalars always encodes
		return string(b)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &obj) == nil {
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			if _, taken := out[k]; taken {
				continue
			}
			var v any
			if json.Unmarshal(obj[k], &v) != nil {
				continue
			}
			switch v.(type) {
			case string, bool, float64:
			default:
				continue // only scalars: a nested value is what made it large
			}
			// Keep the exact text of a number: float64 would round it.
			out[k] = json.RawMessage(obj[k])
			if len(encode()) > budget {
				delete(out, k)
			}
		}
	}
	return encode()
}

// boundOutcomes caps the evidence each outcome carries. The amount was read
// from the full evidence before, so nothing the verdict uses changes.
func boundOutcomes(outcomes []Outcome) []Outcome {
	var out []Outcome
	for i, o := range outcomes {
		ev, ok := o.Extra[FieldEvidence]
		if !ok || len(ev) <= OutcomeEvidenceBytes {
			continue
		}
		if out == nil {
			out = slices.Clone(outcomes)
		}
		extra := maps.Clone(o.Extra)
		extra[FieldEvidence] = TruncateEvidence(ev, OutcomeEvidenceBytes)
		out[i].Extra = extra
	}
	if out == nil {
		return outcomes
	}
	return out
}

// boundCapture keeps the two capture fields that grow with the data within
// CaptureFieldBytes: its evidence becomes a summary, and the transitions it
// lists are cut from the end. transitionCount still counts them all, and every
// transition is also an activity record of its alert.
func boundCapture(capture map[string]string) {
	if ev, ok := capture[FieldEvidence]; ok {
		capture[FieldEvidence] = TruncateEvidence(ev, CaptureFieldBytes)
	}
	if len(capture["transitions"]) <= CaptureFieldBytes {
		return
	}
	var listed []CapturedTransition
	if json.Unmarshal([]byte(capture["transitions"]), &listed) != nil {
		return
	}
	for len(listed) > 0 && len(capture["transitions"]) > CaptureFieldBytes {
		listed = listed[:len(listed)-1]
		b, _ := json.Marshal(listed) // a slice of plain structs always encodes
		capture["transitions"] = string(b)
		capture["transitionsListed"] = strconv.Itoa(len(listed))
	}
}

// Stages at which an evaluation fails, recorded as failedStage on the
// capture and on the evaluation.failed meta-alert (RFC 0022).
const (
	StageRead     = "read"
	StageEvaluate = "evaluate"
	// StageCommit is a plan the store refused for good (ErrInvalid or
	// ErrRejected), such as one past the Ledger's metadata limits. The
	// failure is then recorded instead: a capture with the error, and
	// evaluation.failed.
	StageCommit = "commit"
)

// StageError is an evaluation failure with the stage it failed at.
type StageError struct {
	Stage string
	Err   error
}

func (e *StageError) Error() string { return e.Err.Error() }
func (e *StageError) Unwrap() error { return e.Err }

// ErrorBytes bounds the error message a capture and a meta-alert keep: an
// unbounded message would push the batch past the Ledger's metadata limit, so
// the failure would record nothing.
const ErrorBytes = 1024

// errorFacts returns the bounded message of an evaluation failure and its
// stage ("evaluate" when the evaluator did not say).
func errorFacts(err error) (msg, stage string) {
	msg = err.Error()
	if len(msg) > ErrorBytes {
		cut := ErrorBytes
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "…"
	}
	stage = StageEvaluate
	var se *StageError
	if errors.As(err, &se) && se.Stage != "" {
		stage = se.Stage
	}
	return msg, stage
}
