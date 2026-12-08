package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

// ErrTransactionNotFound means the ledger holds no such transaction.
var ErrTransactionNotFound = errors.New("transaction not found")

// ErrNoReferenceIndex means the ledger cannot look a transaction up by its
// reference: it has no reference index (Ledger v3 answers FailedPrecondition
// "index not found"). The transaction ID still works.
var ErrNoReferenceIndex = errors.New("the ledger has no transaction reference index")

// GetTransaction reads one committed transaction by ID. A transaction the
// ledger does not have, or a ledger that does not exist, is
// ErrTransactionNotFound.
func (c *Client) GetTransaction(ctx context.Context, ledgerName string, id uint64) (*commonpb.Transaction, error) {
	resp, err := c.service.GetTransaction(ctx, &servicepb.GetTransactionRequest{Ledger: ledgerName, TransactionId: id})
	if status.Code(err) == codes.NotFound {
		return nil, fmt.Errorf("%w: %s #%d", ErrTransactionNotFound, ledgerName, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get transaction %s #%d: %w", ledgerName, id, err)
	}
	if resp.GetTransaction() == nil {
		return nil, fmt.Errorf("%w: %s #%d", ErrTransactionNotFound, ledgerName, id)
	}
	return resp.GetTransaction(), nil
}

// GetTransactionByReference reads the committed transaction that holds a
// reference, through the reference index. A reference is unique for the life
// of a ledger.
func (c *Client) GetTransactionByReference(ctx context.Context, ledgerName, reference string) (*commonpb.Transaction, error) {
	txs, _, err := c.ListTransactionsPage(ctx, ledgerName, ledgerschema.FilterReference(reference), "", 2)
	if st, ok := status.FromError(errors.Unwrap(err)); ok && err != nil {
		switch {
		case st.Code() == codes.NotFound:
			return nil, fmt.Errorf("%w: %s reference %q", ErrTransactionNotFound, ledgerName, reference)
		case st.Code() == codes.FailedPrecondition && strings.Contains(st.Message(), "index not found"):
			return nil, fmt.Errorf("%w: %s", ErrNoReferenceIndex, ledgerName)
		}
	}
	if err != nil {
		return nil, err
	}
	for _, tx := range txs {
		if tx.GetReference() == reference {
			return tx, nil
		}
	}
	return nil, fmt.Errorf("%w: %s reference %q", ErrTransactionNotFound, ledgerName, reference)
}
