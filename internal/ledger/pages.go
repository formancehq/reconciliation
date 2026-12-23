package ledger

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// nextCursorTrailerKey is the gRPC trailer the ledger sets with the opaque
// resume token when a streamed list has more pages (matches the ledger's
// NextCursorTrailerKey).
const nextCursorTrailerKey = "x-next-cursor"

// readPage calls fn on each item of one page of a streamed list, and returns
// the cursor of the next page, empty on the last one. An error of fn stops the
// read. It takes the stream and the error of the call that opened it.
func readPage[T any](stream grpc.ServerStreamingClient[T], err error, fn func(*T) error) (next string, _ error) {
	for err == nil {
		var item *T
		if item, err = stream.Recv(); err == nil {
			err = fn(item)
		}
	}
	if !errors.Is(err, io.EOF) {
		return "", err
	}
	if v := stream.Trailer().Get(nextCursorTrailerKey); len(v) > 0 {
		next = v[0]
	}
	return next, nil
}

// readAccounts calls fn on each account of one ListAccounts page.
func (c *Client) readAccounts(ctx context.Context, ledgerName string, opts *commonpb.ListOptions, fn func(*commonpb.Account) error) (next string, err error) {
	stream, err := c.service.ListAccounts(ctx, &servicepb.ListAccountsRequest{Ledger: ledgerName, Options: opts})
	if next, err = readPage(stream, err, fn); err != nil {
		return "", fmt.Errorf("list accounts on %s: %w", ledgerName, err)
	}
	return next, nil
}

// ListAccountsPage reads one page of the accounts matching filter, in address
// order, the greatest address first when descending is set. cursor is the next
// value a previous page returned, empty for the first page: the Ledger's page
// token is relative to the order, so every page of a walk must ask for the
// same one. next is empty on the last page.
func (c *Client) ListAccountsPage(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, cursor string, size int, descending bool) (accounts []*commonpb.Account, next string, err error) {
	opts := &commonpb.ListOptions{Filter: filter, PageSize: pageSize(size), Cursor: cursor, Reverse: descending}
	next, err = c.readAccounts(ctx, ledgerName, opts, func(a *commonpb.Account) error {
		accounts = append(accounts, a)
		return nil
	})
	return accounts, next, err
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
	next, err = readPage(stream, err, func(tx *commonpb.Transaction) error {
		txs = append(txs, tx)
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("list transactions on %s: %w", ledgerName, err)
	}
	return txs, next, nil
}

func pageSize(size int) uint32 {
	if size <= 0 || size > queryPageSize {
		return queryPageSize
	}
	return uint32(size)
}
