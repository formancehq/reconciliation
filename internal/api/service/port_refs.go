package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/ledger"
	"github.com/formancehq/reconciliation/internal/store"
)

// TransactionRef names a ledger transaction, by ID or by reference, as the
// resolution of an alert cites it.
type TransactionRef struct {
	Ledger        string  `json:"ledger"`
	TransactionID *uint64 `json:"transactionID,omitempty"`
	Reference     string  `json:"reference,omitempty"`
	// raw is a reference sent as a plain string. It is kept only so that
	// validation can name it in its 400: a reference must be an object.
	raw string
}

// String is the reference as the alert's resolution lists it: ledger#id or
// ledger@reference.
func (r TransactionRef) String() string {
	switch {
	case r.raw != "":
		return r.raw
	case r.TransactionID != nil:
		return r.Ledger + "#" + strconv.FormatUint(*r.TransactionID, 10)
	}
	return r.Ledger + "@" + r.Reference
}

// UnmarshalJSON reads the object {ledger, transactionID | reference}. A plain
// string decodes too, so that validation refuses it with a message naming it.
func (r *TransactionRef) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte(`"`)) {
		*r = TransactionRef{}
		return json.Unmarshal(b, &r.raw)
	}
	type plain TransactionRef
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	*r = TransactionRef(p)
	return nil
}

// MarshalJSON writes the object form, or the string a caller sent.
func (r TransactionRef) MarshalJSON() ([]byte, error) {
	if r.raw != "" {
		return json.Marshal(r.raw)
	}
	type plain TransactionRef
	return json.Marshal(plain(r))
}

// TransactionRefs is the list of a resolution request.
type TransactionRefs []TransactionRef

// Strings lists the references as the alert's resolution stores them.
func (rs TransactionRefs) Strings() []string {
	if len(rs) == 0 {
		return nil
	}
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.String()
	}
	return out
}

// ErrTransactionRefMismatch means a transaction reference does not back the
// resolution: the transaction is missing, reverted, on a ledger the rule does
// not read, or older than the alert. Nothing was written (409).
var ErrTransactionRefMismatch = errors.New("transaction reference does not match")

// ParseTransactionRefs checks the form of each reference: a ledger, and
// exactly one of transactionID or reference. A malformed one is ErrValidation
// (400).
func ParseTransactionRefs(refs TransactionRefs) (TransactionRefs, error) {
	for i, r := range refs {
		switch {
		case r.raw != "":
			return nil, fmt.Errorf("%w: transactionRefs[%d]: %q must be an object {ledger, transactionID} or {ledger, reference}", ErrValidation, i, r.raw)
		case r.Ledger == "":
			return nil, fmt.Errorf("%w: transactionRefs[%d]: ledger is required", ErrValidation, i)
		case (r.TransactionID == nil) == (r.Reference == ""):
			return nil, fmt.Errorf("%w: transactionRefs[%d]: give exactly one of transactionID and reference", ErrValidation, i)
		case len(r.Ledger) > MaxRefBytes || len(r.Reference) > MaxRefBytes:
			return nil, fmt.Errorf("%w: transactionRefs[%d]: ledger and reference are at most %d bytes", ErrValidation, i, MaxRefBytes)
		}
	}
	return refs, nil
}

// CheckedTransaction is what the check needs to know about a transaction.
type CheckedTransaction struct {
	ID         uint64
	InsertedAt time.Time
	Reverted   bool
}

// TransactionChecker reads a transaction on a data ledger. A missing one is
// ledger.ErrTransactionNotFound.
type TransactionChecker interface {
	Transaction(ctx context.Context, ref TransactionRef) (CheckedTransaction, error)
}

// LedgerTransactions is the TransactionChecker on the Ledger client.
type LedgerTransactions struct{ Client *ledger.Client }

// Transaction implements TransactionChecker.
func (l LedgerTransactions) Transaction(ctx context.Context, ref TransactionRef) (CheckedTransaction, error) {
	var (
		tx interface {
			GetId() uint64
			GetReverted() bool
		}
		at  uint64
		err error
	)
	if ref.TransactionID != nil {
		t, e := l.Client.GetTransaction(ctx, ref.Ledger, *ref.TransactionID)
		tx, err = t, e
		at = t.GetInsertedAt().GetData()
	} else {
		t, e := l.Client.GetTransactionByReference(ctx, ref.Ledger, ref.Reference)
		tx, err = t, e
		at = t.GetInsertedAt().GetData()
	}
	if err != nil {
		return CheckedTransaction{}, err
	}
	return CheckedTransaction{ID: tx.GetId(), Reverted: tx.GetReverted(), InsertedAt: time.UnixMicro(int64(at)).UTC()}, nil
}

// checkTransactionRefs checks each reference before the resolution writes
// anything: the transaction exists and is committed (not reverted), sits on
// one of the rule's ledgers, and was committed after the current episode
// opened, since it is meant to fix it: a transaction that was already there
// when a resolved alert reopened did not fix what reopened it. The ledgers of
// a deleted rule are unknown: then only existence and time are checked.
func (s *PortService) checkTransactionRefs(ctx context.Context, refs TransactionRefs, alert controlstate.Entry) error {
	if s.refs == nil {
		return fmt.Errorf("%w: transaction references cannot be checked on this deployment", ErrResolutionNotChecked)
	}
	// An opening date that does not read back would skip its check.
	d := &decoder{f: alert.Fields}
	openedAt := d.stampOf(alertlife.FieldOpenedAt, alertlife.FieldFirstSeenAt)
	ruleID := d.uuid(alertlife.FieldRule, alert.Fields[alertlife.FieldRule])
	if d.err != nil {
		return fmt.Errorf("alert %s: %w", alert.Fields[alertlife.FieldID], d.err)
	}
	rule, err := s.loadRule(ctx, ruleID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	var ledgers []string
	if rule != nil {
		ev, err := s.templates.Get(rule.TemplateKind)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrResolutionNotChecked, err)
		}
		sources, err := ev.Queries(rule.TemplateSpec)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrResolutionNotChecked, err)
		}
		for _, src := range sources {
			ledgers = append(ledgers, src.Ledger)
		}
	}
	for i, r := range refs {
		if rule != nil && !slices.Contains(ledgers, r.Ledger) {
			return fmt.Errorf("%w: transactionRefs[%d]: ledger %q is not one of the rule's ledgers %v", ErrTransactionRefMismatch, i, r.Ledger, ledgers)
		}
	}
	// The reads are independent: run them at once, at most MaxTransactionRefs,
	// and answer the first reference in the request's order that fails, as a
	// walk one by one would.
	errs := make([]error, len(refs))
	var wg sync.WaitGroup
	for i, r := range refs {
		wg.Go(func() { errs[i] = s.checkTransactionRef(ctx, i, r, openedAt) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// checkTransactionRef reads one referenced transaction and checks it.
func (s *PortService) checkTransactionRef(ctx context.Context, i int, r TransactionRef, openedAt time.Time) error {
	tx, err := s.refs.Transaction(ctx, r)
	switch {
	case errors.Is(err, ledger.ErrTransactionNotFound):
		return fmt.Errorf("%w: transactionRefs[%d]: %s does not exist", ErrTransactionRefMismatch, i, r)
	case errors.Is(err, ledger.ErrNoReferenceIndex):
		return fmt.Errorf("%w: transactionRefs[%d]: ledger %q cannot find a transaction by reference (no reference index): cite its transactionID", ErrTransactionRefMismatch, i, r.Ledger)
	case err != nil:
		return fmt.Errorf("%w: transactionRefs[%d]: %v", ErrResolutionNotChecked, i, err)
	case tx.Reverted:
		return fmt.Errorf("%w: transactionRefs[%d]: %s is reverted", ErrTransactionRefMismatch, i, r)
	case !openedAt.IsZero() && tx.InsertedAt.Before(openedAt):
		return fmt.Errorf("%w: transactionRefs[%d]: %s was committed at %s, before the alert opened at %s",
			ErrTransactionRefMismatch, i, r, tx.InsertedAt.Format(time.RFC3339), openedAt.Format(time.RFC3339))
	}
	return nil
}
