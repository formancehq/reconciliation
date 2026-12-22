package ledger

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// ListAccountsPage reads one page of the accounts matching filter, in address
// order, the greatest address first when descending is set. cursor is the next
// value a previous page returned, empty for the first page: the Ledger's page
// token is relative to the order, so every page of a walk must ask for the
// same one. next is empty on the last page.
func (c *Client) ListAccountsPage(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, cursor string, size int, descending bool) (accounts []*commonpb.Account, next string, err error) {
	stream, err := c.service.ListAccounts(ctx, &servicepb.ListAccountsRequest{
		Ledger:  ledgerName,
		Options: &commonpb.ListOptions{Filter: filter, PageSize: pageSize(size), Cursor: cursor, Reverse: descending},
	})
	if err != nil {
		return nil, "", fmt.Errorf("list accounts on %s: %w", ledgerName, err)
	}
	for {
		acct, rerr := stream.Recv()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, "", fmt.Errorf("recv account on %s: %w", ledgerName, rerr)
		}
		accounts = append(accounts, acct)
	}
	return accounts, nextCursorFromTrailer(stream.Trailer()), nil
}

// ListTransactionsPage reads one page of the transactions matching filter,
// newest first. cursor and next work as in ListAccountsPage.
func (c *Client) ListTransactionsPage(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, cursor string, size int) (txs []*commonpb.Transaction, next string, err error) {
	return c.ListTransactionsPageOrdered(ctx, ledgerName, filter, cursor, size, false)
}

// ListTransactionsPageOrdered is ListTransactionsPage, oldest first when
// oldestFirst is set. The Ledger's page token is relative to the order, so
// every page of a walk must ask for the same order.
func (c *Client) ListTransactionsPageOrdered(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, cursor string, size int, oldestFirst bool) (txs []*commonpb.Transaction, next string, err error) {
	stream, err := c.service.ListTransactions(ctx, &servicepb.ListTransactionsRequest{
		Ledger:  ledgerName,
		Options: &commonpb.ListOptions{Filter: filter, PageSize: pageSize(size), Cursor: cursor, Reverse: oldestFirst},
	})
	if err != nil {
		return nil, "", fmt.Errorf("list transactions on %s: %w", ledgerName, err)
	}
	for {
		tx, rerr := stream.Recv()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, "", fmt.Errorf("recv transaction on %s: %w", ledgerName, rerr)
		}
		txs = append(txs, tx)
	}
	return txs, nextCursorFromTrailer(stream.Trailer()), nil
}

func pageSize(size int) uint32 {
	if size <= 0 || size > 1000 {
		return queryPageSize
	}
	return uint32(size)
}
